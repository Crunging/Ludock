package web

import (
	"bytes"
	"cmp"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/a-h/templ"

	"github.com/Crunging/Ludock/internal/api"
	"github.com/Crunging/Ludock/internal/app"
	"github.com/Crunging/Ludock/internal/apperr"
	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/backups"
	"github.com/Crunging/Ludock/internal/datasize"
	"github.com/Crunging/Ludock/internal/files"
	"github.com/Crunging/Ludock/internal/helper"
	"github.com/Crunging/Ludock/internal/identity"
	"github.com/Crunging/Ludock/internal/servers"
	"github.com/Crunging/Ludock/internal/textutil"
	"github.com/Crunging/Ludock/internal/web/views"
)

func fileTarget(action *app.ServerAction) files.Target {
	return files.Target{ServerID: action.Logical.ID, ContainerID: action.Container.ID, Name: action.Container.Name, GameType: action.Container.GameType,
		Roots: action.Container.FileRoots}
}

// sortEntries keeps folders first; a value shown as a dash stays last in
// either direction. Names are collated once each.
func sortEntries(entries []helper.FileEntry, order string) {
	descending := strings.HasSuffix(order, "-desc")
	type keyed struct {
		entry helper.FileEntry
		key   []byte
	}
	names := make([]string, len(entries))
	for index, entry := range entries {
		names[index] = entry.Name
	}
	keys := textutil.NaturalKeys(names)
	sorted := make([]keyed, len(entries))
	for index, entry := range entries {
		sorted[index] = keyed{entry, keys[index]}
	}
	slices.SortStableFunc(sorted, func(leftKeyed, rightKeyed keyed) int {
		left, right := leftKeyed.entry, rightKeyed.entry
		if folders := cmp.Compare(boolInt(right.Type == "directory"), boolInt(left.Type == "directory")); folders != 0 {
			return folders
		}
		names := cmp.Or(bytes.Compare(leftKeyed.key, rightKeyed.key), strings.Compare(left.Name, right.Name))
		direction := 1
		if descending {
			direction = -1
		}
		if strings.HasPrefix(order, "name-") {
			return names * direction
		}
		value := func(entry helper.FileEntry) (float64, bool) {
			if strings.HasPrefix(order, "size-") {
				return float64(entry.Size), entry.Type == "file"
			}
			return entry.ModifiedAt, entry.ModifiedAt > 0
		}
		leftValue, leftOK := value(left)
		rightValue, rightOK := value(right)
		switch {
		case !leftOK && !rightOK:
			return names
		case !leftOK:
			return 1
		case !rightOK:
			return -1
		}
		return cmp.Or(cmp.Compare(leftValue, rightValue)*direction, names)
	})
	for index := range sorted {
		entries[index] = sorted[index].entry
	}
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func listingLimit(value string) int {
	n, err := strconv.Atoi(value)
	if err != nil || n < 1 {
		return views.FilePage
	}
	return min(n, api.MaxListing)
}

// filesView lists one folder. Discovery outages and missing access replace
// the browser with an error. Without wait, a folder that first needs a helper
// started is left for the page to load.
func (s *Server) filesView(r *http.Request, request *Request, options servers.SnapshotOptions, wait bool) views.FilesView {
	query := r.URL.Query()
	f := views.FilesView{ServerID: r.PathValue("id"), Filter: query.Get("q"), Sort: query.Get("sort"), Path: query.Get("path")}
	if limit, _ := s.App.Advanced.UploadLimit(r.Context()); limit > 0 {
		f.MaxUploadRaw, f.MaxUpload = limit, datasize.Format(limit)
	}
	if !slices.Contains([]string{"name-asc", "name-desc", "size-desc", "size-asc", "modified-desc", "modified-asc"}, f.Sort) {
		f.Sort = "name-asc"
	}
	f.Limit = listingLimit(query.Get("limit"))
	snapshot, err := s.App.Servers.Snapshot(r.Context(), request.User(), f.ServerID, options)
	if err != nil {
		f.Error = publicMessage(err)
		if authz.Hidden(err) {
			f.Hidden = err
		}
		return f
	}
	view := snapshot.Server
	f.ServerName, f.GameType = view.DisplayName, view.GameType
	f.Status, f.Error, f.ReviewContainers = s.serverPageStatus(r.Context(), snapshot)
	if snapshot.DiscoveryUnavailable {
		f.Error = "Ludock can’t reach Docker to show the files. Try again once it can."
		return f
	}
	if view.BindingStatus != identity.StatusActive {
		return f
	}
	if !can(view, authz.FilesRead) {
		f.Error, f.Refused = "You can’t open this server’s files. Ask an administrator for access to them.", true
		return f
	}
	f.CanManage = can(view, authz.FilesWrite)
	f.Roots = view.FileRoots
	requested := query.Get("root")
	if index := slices.IndexFunc(f.Roots, func(root files.Root) bool { return root.ID == requested }); index >= 0 {
		f.Root = f.Roots[index]
	} else if requested != "" && (isAPI(r) || r.Header.Get("HX-Request") != "") {
		// A stale page's refresh keeps showing only the folder it showed.
		f.Root.ID = requested
		f.ListError = "This data folder is no longer available. Reload the page."
		return f
	} else if len(f.Roots) == 0 {
		return f
	} else {
		f.Root = f.Roots[0]
	}
	if !wait && !s.App.Files.Ready(view.Container.ID, f.Root) {
		// A path that can't be one is refused at once below.
		if path, err := files.NormalizeRelativePath(f.Path); err == nil {
			f.Path, f.Pending = path, true
			return f
		}
	}
	action, err := s.startAction(r, request, f.ServerID, authz.FilesRead)
	if err != nil {
		f.ListError = publicMessage(err)
		return f
	}
	defer action.Done()
	listing, err := s.App.Files.List(action.Ctx, fileTarget(action), f.Root.ID, f.Path, action.Assert)
	if err != nil {
		f.ListError = publicMessage(err)
		return f
	}
	f.BindingRevision = action.Logical.BindingRevision
	f.Path = listing.Path
	f.Total = len(listing.Entries)
	if f.CanManage {
		f.Names = make([]string, len(listing.Entries))
		for index, entry := range listing.Entries {
			f.Names[index] = entry.Name
		}
	}
	search := strings.ToLower(strings.TrimSpace(f.Filter))
	for _, entry := range listing.Entries {
		if strings.Contains(strings.ToLower(entry.Name), search) {
			f.Entries = append(f.Entries, entry)
		}
	}
	sortEntries(f.Entries, f.Sort)
	// Large folders render a page at a time.
	f.Matched = len(f.Entries)
	f.Entries = f.Entries[:min(len(f.Entries), f.Limit)]
	return f
}

func (s *Server) filesPage(w http.ResponseWriter, r *http.Request, request *Request) {
	// Files has no event stream to catch a start or replacement in Docker.
	f := s.filesView(r, request, servers.SnapshotOptions{Fresh: true}, isAPI(r) || r.URL.Query().Has("wait"))
	if f.Hidden != nil {
		s.fail(w, r, request, f.Hidden)
		return
	}
	if isAPI(r) {
		var err error
		switch {
		case f.Refused:
			err = apperr.New("ACCESS_DENIED", 403, f.Error)
		case f.Error != "":
			err = apperr.New("FILES_UNAVAILABLE", 409, f.Error)
		case f.ListError != "":
			err = apperr.New("FOLDER_UNAVAILABLE", 409, f.ListError)
		}
		roots := make([]object, 0, len(f.Roots))
		for _, root := range f.Roots {
			roots = append(roots, object{"id": root.ID, "name": root.Name})
		}
		if f.Entries == nil {
			f.Entries = []helper.FileEntry{}
		}
		s.reply(w, r, object{"root": f.Root.ID, "roots": roots, "path": f.Path, "items": f.Entries, "total": f.Total, "matched": f.Matched, "canWrite": f.CanManage, "bindingRevision": f.BindingRevision, "uploadLimit": f.MaxUploadRaw}, err)
		return
	}
	title := f.ServerName
	if title == "" {
		title = "Server files"
	}
	page := s.page(r, request, title+" files")
	page.Path = "/"
	page.Scripts = []string{"files.js"}
	render(w, r, http.StatusOK, views.FilesPage(page, f))
}

func (s *Server) filesList(w http.ResponseWriter, r *http.Request, request *Request) {
	source := htmxSource(r)
	refresh := source == "files-refresh" || source == "files-retry"
	f := s.filesView(r, request, servers.SnapshotOptions{Fresh: refresh}, true)
	// A missing server has a new status. A failed folder read must keep the old folder picker.
	updateHeading := refresh && f.ServerName != "" && f.ListError == ""
	if f.Error != "" {
		f.ListError = f.Error
	}
	// Keep the open folder and its view across reloads.
	if source != "file-list" && f.Root.ID != "" && f.ListError == "" {
		w.Header().Set("HX-Replace-Url", "/files/"+f.ServerID+"?"+f.ListQuery())
	}
	status := http.StatusOK
	if public, ok := apperr.As(f.Hidden); ok {
		status = public.Status
	}
	if updateHeading {
		render(w, r, status, views.FilesRefresh(f))
		return
	}
	render(w, r, status, views.FileList(f))
}

func (s *Server) fileDialog(w http.ResponseWriter, r *http.Request, request *Request) {
	query := r.URL.Query()
	snapshot, err := s.App.Servers.Summary(r.Context(), request.User(), r.PathValue("id"))
	if err == nil && !can(snapshot.Server, authz.FilesWrite) {
		err = apperr.New("FORBIDDEN", 403, "You can’t do that")
	}
	if err != nil {
		s.fail(w, r, request, err)
		return
	}
	view := snapshot.Server
	path, err := files.NormalizeRelativePath(query.Get("path"))
	if err != nil {
		s.fail(w, r, request, err)
		return
	}
	d := views.FileDialog{ServerID: view.ID, ServerName: view.DisplayName, Action: query.Get("action"), Path: path,
		Type: query.Get("type"), BindingRevision: fileRevision(query.Get("bindingRevision"))}
	if d.Action == "delete-selection" {
		if err := files.CheckSelection(d.Path, query["name"]); err != nil {
			s.fail(w, r, request, err)
			return
		}
	}
	index := slices.IndexFunc(view.FileRoots, func(root files.Root) bool { return root.ID == query.Get("root") })
	if index < 0 || !slices.Contains([]string{"create", "rename", "delete", "unpack", "delete-selection"}, d.Action) {
		s.fail(w, r, request, files.Error("ROOT_NOT_FOUND", 404))
		return
	}
	d.Root = view.FileRoots[index]
	if d.Action == "delete-selection" {
		d.Names = query["name"]
	} else if d.Action != "create" {
		d.Name = d.Path[strings.LastIndex(d.Path, "/")+1:]
	}
	if d.Action == "rename" {
		d.Value = d.Name
	}
	render(w, r, http.StatusOK, views.FileActionDialog(d))
}

// canonicalPath is the path a file change used, which the audit records
// instead of the request's spelling of it.
func canonicalPath(value string) string {
	normalized, _ := files.NormalizeRelativePath(value)
	return normalized
}

var fileAudit = map[string]string{"create": "server.file.directory.created", "rename": "server.file.renamed", "delete": "server.file.deleted",
	"delete-selection": "server.file.deleted", "unpack": "server.file.unpacked"}

// unconfirmed reports whether a failed file write may still have completed:
// the failure came after the helper could have committed it.
func unconfirmed(err error) bool {
	public, ok := apperr.As(err)
	return !ok || public.Status >= 500 && public.Code != "HELPER_IMAGE_OUTDATED"
}

func fileRevision(value string) int64 {
	revision, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return -1
	}
	return revision
}

var errFileListChanged = apperr.New("SERVER_BINDING_CHANGED", http.StatusConflict, "The server changed in Docker or this page is out of date. Reload Files and check the folder before trying again.")

// A replacement can keep the same folder ID. Check the revision before
// taking locks that could interrupt work on the replacement.
func (s *Server) startFileWrite(r *http.Request, request *Request, revision int64) (*app.ServerAction, error) {
	id := r.PathValue("id")
	// Negative revisions skip the binding check. Old pages must reload instead.
	if revision < 0 {
		if _, err := s.App.Authz.Assert(r.Context(), request.User(), id, authz.FilesWrite); err != nil {
			return nil, err
		}
		return nil, errFileListChanged
	}
	action, err := s.App.StartAction(r.Context(), request.Principal, id, authz.FilesWrite, revision)
	if apperr.Is(err, errFileListChanged.Code) {
		return nil, errFileListChanged
	}
	return action, err
}

func (s *Server) startFileChange(w http.ResponseWriter, r *http.Request, request *Request, revision int64) *app.ServerAction {
	action, err := s.startFileWrite(r, request, revision)
	if err == errFileListChanged && !isAPI(r) {
		render(w, r, errFileListChanged.Status, views.FileChangeExpired(errFileListChanged.Message))
	} else if err != nil {
		s.fail(w, r, request, err)
	}
	return action
}

// Each type takes one byte, offset by posting each name as "row" instead of
// "name". A large selection still fits the same form limit.
func selectionTypes(codes string) []string {
	if len(codes) > files.MaxSelection {
		return nil
	}
	kind := map[byte]string{'d': "directory", 'f': "file", 's': "symlink"}
	types := make([]string, len(codes))
	for index := range types {
		types[index] = kind[codes[index]]
	}
	return types
}

// fileChange runs a folder creation, rename, deletion, or unpack and reports
// the result over the dialog: client errors keep it open with the draft.
func (s *Server) fileChange(kind string) func(http.ResponseWriter, *http.Request, *Request) {
	return func(w http.ResponseWriter, r *http.Request, request *Request) {
		root, path, name := r.PostFormValue("root"), r.PostFormValue("path"), r.PostFormValue("name")
		d := views.FileDialog{ServerID: r.PathValue("id"), Action: kind, Path: path, Type: r.PostFormValue("type"), Value: name}
		if kind == "delete-selection" {
			d.Names = r.PostForm["row"]
		} else if kind != "create" {
			d.Name = path[strings.LastIndex(path, "/")+1:]
		}
		d.BindingRevision = fileRevision(r.PostFormValue("bindingRevision"))
		action := s.startFileChange(w, r, request, d.BindingRevision)
		if action == nil {
			return
		}
		defer action.Done()
		d.ServerName = action.Container.DisplayName
		if index := slices.IndexFunc(action.Container.FileRoots, func(item files.Root) bool { return item.ID == root }); index >= 0 {
			d.Root = action.Container.FileRoots[index]
		}
		target := fileTarget(action)
		var err error
		var message string
		details := map[string]any{"root": root, "path": canonicalPath(path)}
		switch kind {
		case "create":
			err = s.App.Files.Mkdir(action.Ctx, target, root, path, name, action.Assert)
			message, details["name"] = "Created “"+name+"”.", name
		case "rename":
			err = s.App.Files.Rename(action.Ctx, target, root, path, name, action.Assert)
			message, details["newName"] = "Renamed “"+d.Name+"” to “"+name+"”.", name
		case "delete":
			err = s.App.Files.Delete(action.Ctx, target, root, path, d.Type, action.Assert)
			message = "Deleted “" + d.Name + "”."
		case "delete-selection":
			err = s.App.Files.DeleteSelection(action.Ctx, target, root, path, d.Names, selectionTypes(d.Type), action.Assert)
			message, details["names"] = "Deleted "+views.ItemCount(len(d.Names))+".", d.Names
		case "unpack":
			// The reserve is the backup setting restores keep on game disks; it
			// applies whether or not backups are set up.
			reserve := int64(backups.DefaultReserve)
			var settings *backups.Settings
			if settings, _, err = s.App.Backups.SavedSettings(action.Ctx); err == nil {
				if settings != nil {
					reserve = settings.ReserveBytes
				}
				var result *helper.UnpackResult
				if result, err = s.App.Files.Unpack(action.Ctx, target, root, path, reserve, action.Assert); err == nil {
					message = "Unpacked “" + d.Name + "” into “" + result.Name + "”."
					if result.Skipped > 0 {
						message += " Left out links and special files: " + views.ItemCount(result.Skipped) + "."
					}
					details["folder"], details["files"], details["skipped"] = result.Name, result.Files, result.Skipped
				}
			}
		}
		subject := "“" + d.Name + "”"
		switch kind {
		case "create":
			subject = "“" + name + "”"
		case "delete-selection":
			subject = "the selected items"
		}
		s.fileOutcome(w, r, request, action, err, fileAudit[kind], details, message, subject, func(message string) templ.Component {
			if apperr.Is(err, "FILE_TYPE_CHANGED") {
				if d.Type == "" {
					message = errFileListChanged.Message
				}
				return views.FileChangeExpired(message)
			}
			d.Error = message
			return views.FileActionDialog(d)
		})
	}
}

// fileOutcome reports a file change made from a dialog: a refusal shows the
// dialog again with its reason; a success, or a result that could not be
// confirmed, is audited and shown above the folder.
func (s *Server) fileOutcome(w http.ResponseWriter, r *http.Request, request *Request, action *app.ServerAction, err error, event string,
	details map[string]any, success, subject string, dialog func(string) templ.Component) {
	kind := "success"
	if err != nil {
		public, ok := apperr.As(err)
		if ok && public.Status == http.StatusUnauthorized {
			s.fail(w, r, request, err)
			return
		}
		if !unconfirmed(err) {
			if s.reply(w, r, nil, err) {
				return
			}
			render(w, r, public.Status, dialog(public.Message))
			return
		}
		details["confirmed"] = false
		kind, success = "error", "The result for "+subject+" could not be confirmed. The change may have completed. Review the folder before starting another action."
	}
	s.audit(r, request, event, action.Logical.ID, details)
	if isAPI(r) {
		if err != nil {
			err = apperr.New("CHANGE_UNCONFIRMED", 503, success)
		}
		s.reply(w, r, object{"message": success}, err)
		return
	}
	// Listing takes the server's locks again.
	action.Done()
	listing := r.Clone(r.Context())
	listing.URL = &url.URL{Path: r.URL.Path, RawQuery: r.PostFormValue("list")}
	list := s.filesView(listing, request, servers.SnapshotOptions{}, true)
	if list.Error != "" {
		list.ListError = list.Error
	}
	w.Header().Set("HX-Retarget", "#file-feedback")
	w.Header().Set("HX-Reswap", "innerHTML")
	w.Header().Set("HX-Trigger", "files-updated")
	render(w, r, http.StatusOK, views.FileOutcome(kind, success, list))
}

// filePreview shows a file inline, reading at most files.PreviewLimit, and
// with edit=1 opens it in the editor. A request from inside the dialog gets
// only the dialog's content.
func (s *Server) filePreview(w http.ResponseWriter, r *http.Request, request *Request) {
	query := r.URL.Query()
	id, root, path := r.PathValue("id"), query.Get("root"), query.Get("path")
	action, err := s.startAction(r, request, id, authz.FilesRead)
	if err != nil {
		s.fail(w, r, request, err)
		return
	}
	defer action.Done()
	p := s.previewView(action, id, root, path)
	if p.CanEdit, err = s.App.Authz.Has(action.Ctx, request.User(), id, authz.FilesWrite); err != nil {
		s.fail(w, r, request, err)
		return
	}
	preview, err := s.App.Files.Preview(action.Ctx, fileTarget(action), root, path, action.Assert)
	if err != nil {
		public, ok := apperr.As(err)
		if ok && public.Status == http.StatusUnauthorized {
			s.fail(w, r, request, err)
			return
		}
		p.Error = publicMessage(err)
	} else {
		setPreview(&p, preview)
		p.Editing = query.Get("edit") == "1" && p.CanEdit && p.Kind == files.PreviewText && p.Editable
	}
	if isAPI(r) {
		s.reply(w, r, object{"name": p.Name, "size": p.Size, "kind": p.Kind, "text": p.Text, "canEdit": p.CanEdit && p.Editable, "version": p.Version, "crlf": p.CRLF, "bom": p.BOM, "bindingRevision": p.BindingRevision}, err)
		return
	}
	if htmxTarget(r) == "file-action" {
		render(w, r, http.StatusOK, views.FilePreviewContent(p))
		return
	}
	render(w, r, http.StatusOK, views.FilePreviewDialog(p))
}

func (s *Server) previewView(action *app.ServerAction, id, root, path string) views.FilePreview {
	p := views.FilePreview{ServerID: id, BindingRevision: action.Logical.BindingRevision, Root: root, File: path, Name: path[strings.LastIndex(path, "/")+1:],
		Limit: datasize.Format(files.PreviewLimit), Download: "/files/" + id + "/download?" + url.Values{"root": {root}, "path": {path}}.Encode()}
	if index := slices.IndexFunc(action.Container.FileRoots, func(item files.Root) bool { return item.ID == root }); index >= 0 {
		p.Path = strings.TrimSuffix(action.Container.FileRoots[index].Path, "/") + "/" + path
	}
	return p
}

func setPreview(p *views.FilePreview, preview *files.Preview) {
	p.Name, p.Size, p.Kind, p.Text = preview.Name, preview.Size, preview.Kind, preview.Text
	p.Editable, p.Version, p.CRLF, p.BOM = preview.Editable, preview.Version, preview.CRLF, preview.BOM
}

// fileSave replaces a previewed text file with the editor's text, sent raw
// (application/octet-stream) with line breaks as LF, like an upload. It
// answers with the dialog's content: the new preview, or the editor with
// the submitted text and the reason it was not saved.
func (s *Server) fileSave(w http.ResponseWriter, r *http.Request, request *Request) {
	kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if kind != "application/octet-stream" {
		if isAPI(r) {
			apiFailure(w, apperr.New("UNSUPPORTED_MEDIA_TYPE", 415, "Use application/octet-stream."))
			return
		}
		http.Error(w, "Saves must use application/octet-stream", http.StatusUnsupportedMediaType)
		return
	}
	query := r.URL.Query()
	id, root, path := r.PathValue("id"), query.Get("root"), query.Get("path")
	crlf, bom := query.Get("crlf") == "1", query.Get("bom") == "1"
	// The body is read before the action rechecks access and takes the locks.
	controller := http.NewResponseController(w)
	controller.SetReadDeadline(time.Now().Add(time.Minute))
	body, err := io.ReadAll(io.LimitReader(r.Body, files.PreviewLimit+1))
	if err != nil {
		s.fail(w, r, request, apperr.New("INVALID_REQUEST", 400, "Invalid save request"))
		return
	}
	// These refusals answer with an alert only, so the editor keeps the draft.
	// A truncated body is refused before normalizing could shrink it.
	tooLarge := apperr.New("TEXT_TOO_LARGE", 413, "The file would be over "+datasize.Format(files.PreviewLimit)+", so it can’t be saved here.")
	if len(body) > files.PreviewLimit {
		s.fail(w, r, request, tooLarge)
		return
	}
	// The whole body is read; a passing deadline would cancel the save.
	controller.SetReadDeadline(time.Time{})
	if !utf8.Valid(body) || bytes.IndexByte(body, 0) >= 0 {
		s.fail(w, r, request, apperr.New("INVALID_TEXT", 400, "The text can’t be saved as a text file."))
		return
	}
	content := files.EditedContent(string(body), crlf, bom)
	if len(content) > files.PreviewLimit {
		s.fail(w, r, request, tooLarge)
		return
	}
	action, err := s.startFileWrite(r, request, fileRevision(query.Get("bindingRevision")))
	if err != nil {
		s.fail(w, r, request, err)
		return
	}
	defer action.Done()
	p := s.previewView(action, id, root, path)
	p.CanEdit, p.Editable, p.Editing, p.Unsaved = true, true, true, true
	p.Kind, p.Text, p.Version, p.CRLF, p.BOM, p.Size = files.PreviewText, string(body), query.Get("version"), crlf, bom, int64(len(body))
	if err := s.App.Files.Save(action.Ctx, fileTarget(action), root, path, content, p.Version, action.Assert); err != nil {
		public, ok := apperr.As(err)
		if ok && public.Status == http.StatusUnauthorized {
			s.fail(w, r, request, err)
			return
		}
		details := map[string]any{"root": root, "path": canonicalPath(path), "size": len(content)}
		if unconfirmed(err) {
			// The draft stays in the editor in case the write did not happen.
			details["confirmed"] = false
			s.audit(r, request, "server.file.edited", action.Logical.ID, details)
			p.Error = "The save of “" + p.Name + "” could not be confirmed. It may have completed. Copy your text, then reopen the file to check it before saving again."
			if s.reply(w, r, nil, apperr.New("CHANGE_UNCONFIRMED", 503, p.Error)) {
				return
			}
			render(w, r, http.StatusOK, views.FilePreviewContent(p))
			return
		}
		if s.reply(w, r, nil, err) {
			return
		}
		p.Error = public.Message
		render(w, r, public.Status, views.FilePreviewContent(p))
		return
	}
	s.audit(r, request, "server.file.edited", action.Logical.ID, map[string]any{"root": root, "path": canonicalPath(path), "size": len(content)})
	saved, _ := files.ReadPreview(bytes.NewReader(content))
	if s.reply(w, r, object{"version": saved.Version, "size": len(content)}, nil) {
		return
	}
	saved.Name, saved.Size = p.Name, int64(len(content))
	p = s.previewView(action, id, root, path)
	setPreview(&p, &saved)
	p.CanEdit, p.Notice = true, "Saved “"+p.Name+"”."
	render(w, r, http.StatusOK, views.FilePreviewContent(p))
}

func contentDisposition(name string) string {
	fallback := strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e || r == '"' || r == '\\' {
			return '_'
		}
		return r
	}, name)
	if len(fallback) > 180 {
		fallback = fallback[:180]
	}
	if fallback == "" {
		fallback = "download"
	}
	return `attachment; filename="` + fallback + `"; filename*=UTF-8''` + url.PathEscape(name)
}

// fileDownload streams a file, or a folder as tar. Access is rechecked
// between chunks; the locks last until the helper is removed.
func (s *Server) fileDownload(w http.ResponseWriter, r *http.Request, request *Request) {
	query := r.URL.Query()
	root, path := query.Get("root"), query.Get("path")
	action, err := s.startAction(r, request, r.PathValue("id"), authz.FilesRead)
	if err != nil {
		s.fail(w, r, request, err)
		return
	}
	defer action.Done()
	download, err := s.App.Files.OpenDownload(action.Ctx, fileTarget(action), root, path, action.Assert)
	if err != nil {
		s.fail(w, r, request, err)
		return
	}
	defer download.Close()
	s.audit(r, request, "server.file.downloaded", action.Logical.ID, map[string]any{"root": root, "path": canonicalPath(path)})
	s.streamDownload(w, action, download)
}

// streamDownload sends an open download, rechecking access between chunks.
func (s *Server) streamDownload(w http.ResponseWriter, action *app.ServerAction, download *files.Download) {
	w.Header().Set("Content-Disposition", contentDisposition(download.Name))
	if download.Type == "directory" {
		w.Header().Set("Content-Type", "application/x-tar")
	} else {
		w.Header().Set("Content-Type", "application/octet-stream")
		if download.Size >= 0 {
			w.Header().Set("Content-Length", strconv.FormatInt(download.Size, 10))
		}
	}
	copyChecked(w, download, action.Assert, action.Ctx.Done())
}
