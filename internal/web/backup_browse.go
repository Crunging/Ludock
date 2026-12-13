package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Crunging/Ludock/internal/apperr"
	"github.com/Crunging/Ludock/internal/auth"
	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/backups"
	"github.com/Crunging/Ludock/internal/ops"
	"github.com/Crunging/Ludock/internal/servers"
	"github.com/Crunging/Ludock/internal/web/views"
)

// backupBrowser lists one folder of a backup for an administrator who can
// read the server's archives; check confirms that access again after the
// scan, which can take a while.
func (s *Server) backupBrowser(r *http.Request, serverID, backupID string, check func() error) *views.BackupBrowser {
	query := r.URL.Query()
	browser := &views.BackupBrowser{ServerID: serverID, Path: query.Get("path"), Filter: strings.TrimSpace(query.Get("q")),
		Limit: views.FilePage, CopyOnly: query.Get("copy") == "1"}
	if limit, err := strconv.Atoi(query.Get("limit")); err == nil && limit > views.FilePage {
		browser.Limit = min(limit, 1<<20)
	}
	backup, err := s.App.Backups.Get(r.Context(), serverID, backupID)
	if err != nil {
		browser.Error = publicMessage(err)
		return browser
	}
	folder, err := s.App.Backups.ReadFolder(backup, browser.CopyOnly)
	if err != nil {
		// The look can take seconds; access is confirmed again first.
		if refused := check(); refused != nil {
			err = refused
		}
		return &views.BackupBrowser{ServerID: serverID, Error: publicMessage(err)}
	}
	browser.Backup, browser.Roots = *backup, backup.Roots
	if len(backup.Roots) == 0 {
		browser.Error = "This backup holds no data folders."
		return browser
	}
	browser.Root = backup.Roots[0]
	if index := slices.IndexFunc(backup.Roots, func(root backups.Root) bool { return root.ID == query.Get("root") }); index >= 0 {
		browser.Root = backup.Roots[index]
	}
	entries, err := s.App.Backups.Storage.ListFolder(folder, backup.ID, backup.Roots, browser.Root.ID, browser.Path, browser.Filter)
	// Access lost during the scan shows nothing of the backup, not even
	// whether the folder exists.
	if refused := check(); refused != nil {
		return &views.BackupBrowser{ServerID: serverID, Error: publicMessage(refused)}
	}
	if err != nil {
		browser.TryCopy = backup.CanTryCopy(err)
		browser.Error = publicMessage(err)
		return browser
	}
	browser.Total = len(entries)
	browser.Entries = entries[:min(len(entries), browser.Limit)]
	return browser
}

func (s *Server) fitBrowser(ctx context.Context, view *servers.View, browser *views.BackupBrowser) {
	if !browser.CanRestore || browser.Backup.ID == "" {
		return
	}
	browser.Fit = s.backupFits(ctx, view, []backups.Backup{browser.Backup})[browser.Backup.ID]
	browser.BindingRevision = view.BindingRevision
	if browser.Fit.Refusal == "" && backupBlocked(view) {
		if view.BackupProblem == view.FolderProblem {
			browser.WithoutBackup = true
		} else {
			browser.Fit = backups.Fit{Refusal: view.BackupProblem.Message}
		}
	}
	browser.CanRestore = browser.Fit.Refusal == ""
}

// backupFolder updates the rows and the restore guidance from the same scan.
func (s *Server) backupFolder(w http.ResponseWriter, r *http.Request, request *Request) {
	id := r.PathValue("id")
	if _, err := s.App.Authz.Assert(r.Context(), request.User(), id, authz.BackupsRead); err != nil {
		s.fail(w, r, request, err)
		return
	}
	snapshot, err := s.App.Servers.Summary(r.Context(), request.User(), id)
	if err != nil {
		s.fail(w, r, request, err)
		return
	}
	browser := s.backupBrowser(r, id, r.PathValue("backup"), s.archiveAccess(r.Context(), request, id))
	browser.RestorePaused = snapshot.Server.ActiveOperation != nil || s.undoBlocked(r.Context(), id)
	browser.CanRestore = !browser.RestorePaused && restoreOffered(snapshot.Server, snapshot.DiscoveryUnavailable)
	browser.PlayerWarning = s.playerWarning(r.Context(), id, snapshot.Server.Container)
	s.fitBrowser(r.Context(), snapshot.Server, browser)
	// Tabs opened before the upgrade swap just the rows.
	if htmxTarget(r) == "backup-folder" {
		render(w, r, http.StatusOK, views.BackupFolder(*browser))
		return
	}
	render(w, r, http.StatusOK, views.BackupBrowserView(*browser))
}

// downloadBackupFile streams one file out of a backup, rechecking access as
// a whole-archive download does.
func (s *Server) downloadBackupFile(w http.ResponseWriter, r *http.Request, request *Request) {
	ctx := r.Context()
	id, backupID := r.PathValue("id"), r.PathValue("backup")
	query := r.URL.Query()
	root, item := query.Get("root"), query.Get("path")
	check := s.archiveAccess(ctx, request, id)
	if _, err := s.App.Authz.Assert(ctx, request.User(), id, authz.BackupsRead); err != nil {
		s.fail(w, r, request, err)
		return
	}
	backup, err := s.App.Backups.Get(ctx, id, backupID)
	if err == nil {
		err = check()
	}
	if err != nil {
		s.fail(w, r, request, err)
		return
	}
	folder, err := s.App.Backups.ReadFolder(backup, query.Get("copy") == "1")
	if err != nil {
		s.fail(w, r, request, err)
		return
	}
	started := false
	err = s.App.Backups.Storage.ReadFile(folder, backup.ID, backup.Roots, root, item, func(size int64, body io.Reader) error {
		if err := check(); err != nil {
			return err
		}
		started = true
		w.Header().Set("Content-Disposition", contentDisposition(path.Base(item)))
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		s.audit(r, request, "backup.file_downloaded", id, map[string]any{"backupId": backupID, "root": root, "path": item})
		copyChecked(w, body, check, nil)
		return nil
	})
	if err != nil {
		if started {
			panic(http.ErrAbortHandler)
		}
		s.fail(w, r, request, err)
	}
}

// archiveAccess confirms the session still belongs to an administrator who
// can read the server's backups.
func (s *Server) archiveAccess(ctx context.Context, request *Request, id string) func() error {
	return func() error {
		current, err := s.App.Auth.Recheck(context.WithoutCancel(ctx), request.Principal)
		if err == nil {
			err = auth.RequireAdmin(current)
		}
		if err == nil {
			_, err = s.App.Authz.Assert(context.WithoutCancel(ctx), &current.User, id, authz.BackupsRead)
		}
		return err
	}
}

// copyChecked streams a download, checking access again every second and
// as soon as done closes; a revoked session or grant cuts it off.
func copyChecked(w http.ResponseWriter, source io.Reader, check func() error, done <-chan struct{}) {
	controller := http.NewResponseController(w)
	buffer := make([]byte, 256*1024)
	checked := time.Now()
	for {
		controller.SetWriteDeadline(time.Now().Add(time.Minute))
		n, err := source.Read(buffer)
		// Check after the read, which can block on slow storage and still
		// return buffered bytes once revocation closes the stream, so no
		// chunk is sent more than a second after access was last confirmed.
		if n > 0 && (closed(done) || time.Since(checked) >= time.Second) {
			if check() != nil {
				panic(http.ErrAbortHandler)
			}
			checked = time.Now()
		}
		if n > 0 {
			if _, writeErr := w.Write(buffer[:n]); writeErr != nil {
				return
			}
		}
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			// The body has started; only an aborted connection can tell the
			// browser that the download is incomplete.
			panic(http.ErrAbortHandler)
		}
	}
}

func closed(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}

// restoreItemInput checks a selective restore's root and item against the
// backup; empty values mean a whole restore.
func restoreItemInput(backup *backups.Backup, root, item string) (map[string]any, error) {
	if root == "" && item == "" {
		return nil, nil
	}
	if clean, err := backups.CleanPath(item); err != nil || clean == "" ||
		!slices.ContainsFunc(backup.Roots, func(candidate backups.Root) bool { return candidate.ID == root }) {
		return nil, apperr.New("UNSAFE_PATH", http.StatusBadRequest, "That path isn’t allowed.")
	}
	return map[string]any{"root": root, "item": item}, nil
}

// restoreOffered is whether the backups tab offers restores for a server.
func restoreOffered(view *servers.View, discoveryUnavailable bool) bool {
	return can(view, authz.BackupsRestore) && !view.Refuses(ops.KindRestore) && view.BindingStatus == "active" && !discoveryUnavailable && view.ActiveOperation == nil
}
