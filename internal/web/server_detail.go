package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Crunging/Ludock/internal/apperr"
	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/games"
	"github.com/Crunging/Ludock/internal/history"
	"github.com/Crunging/Ludock/internal/identity"
	"github.com/Crunging/Ludock/internal/monitor"
	"github.com/Crunging/Ludock/internal/ops"
	"github.com/Crunging/Ludock/internal/resources"
	"github.com/Crunging/Ludock/internal/schedules"
	"github.com/Crunging/Ludock/internal/servers"
	"github.com/Crunging/Ludock/internal/textutil"
	"github.com/Crunging/Ludock/internal/web/views"
)

func (s *Server) serverPageStatus(ctx context.Context, snapshot *servers.Snapshot) (status views.Status, problem string, reviewContainers bool) {
	view := snapshot.Server
	if view.BindingStatus == identity.StatusMissing {
		if removed, _ := s.App.Identity.Removed(ctx, view.ID); removed {
			return views.RemovedStatus(), "This server was removed from Ludock.", !snapshot.DiscoveryUnavailable
		}
	}
	status = views.ServerStatus(view.State, view.Health, view.Exit)
	return status, views.BindingNote(view.BindingStatus, view.UnrecognizedImage), view.UnrecognizedImage
}

// detail reads one server for its detail page. Tabs follow the viewer's
// capabilities; an unknown or hidden tab shows the overview. Only the
// overview shows resource statistics, which take a Docker sample to read.
func (s *Server) detail(r *http.Request, request *Request, id, tab string, options servers.SnapshotOptions) (*views.ServerDetail, error) {
	ctx := r.Context()
	snapshot, err := s.App.Servers.Snapshot(ctx, request.User(), id, options)
	if err != nil {
		return nil, err
	}
	view := snapshot.Server
	admin := request.User().Role == db.RoleAdmin
	d := &views.ServerDetail{Row: s.serverRow(r, request, *view, false, snapshot.DiscoveryUnavailable), Stats: snapshot.Stats, StatsPending: snapshot.StatsPending,
		DiscoveryUnavailable: snapshot.DiscoveryUnavailable, Admin: admin, Now: db.Now()}
	if d.DiscoveryUnavailable {
		d.DockerProblem = s.dockerProblem()
	}
	d.Row.ShowPlayers = true
	if problem, err := s.App.Monitor.ProblemFor(ctx, view.ID, d.Now); err != nil {
		log.Warn("Could not read server outages")
	} else {
		d.Row.Outage = problem
	}
	if can(view, authz.ConsoleExecute) && view.BindingStatus == "active" {
		d.Row.Players.ServerID, d.Row.Players.Moderation = view.ID, moderation(view.Container)
	}
	manageSchedules := can(view, authz.SchedulesManage) || (admin && view.Can(authz.ServerView))
	d.Tabs = []views.DetailTab{{ID: "overview", Label: "Overview"}, {ID: "activity", Label: "Activity"}}
	if admin || can(view, authz.BackupsCreate) {
		d.Tabs = append(d.Tabs, views.DetailTab{ID: "backups", Label: "Backups"})
	}
	if manageSchedules {
		d.Tabs = append(d.Tabs, views.DetailTab{ID: "schedules", Label: "Schedules"})
	}
	if admin {
		d.Tabs = append(d.Tabs, views.DetailTab{ID: "update", Label: "Update"}, views.DetailTab{ID: "sharing", Label: "Sharing"})
	}
	// A server removed from Ludock stays missing, kept for its backups.
	if admin && view.BindingStatus == identity.StatusMissing {
		d.Removed, _ = s.App.Identity.Removed(ctx, view.ID)
		d.Row.Removed = d.Removed
	}
	if view.BindingStatus == identity.StatusActive && (admin || can(view, authz.BackupsCreate)) {
		d.UndoBlocked = s.undoBlocked(ctx, view.ID)
		d.Row.CanBackup = d.Row.CanBackup && !d.UndoBlocked
	}
	d.Tab = "overview"
	if slices.ContainsFunc(d.Tabs, func(item views.DetailTab) bool { return item.ID == tab }) {
		d.Tab = tab
	}
	if d.Tab == "backups" || d.Tab == "update" {
		d.DataActions = dataActions(snapshot, d.UndoBlocked)
		d.PlayerWarning = s.playerWarning(ctx, id, view.Container)
	}
	return d, nil
}

func dataActions(snapshot *servers.Snapshot, undoBlocked bool) views.DataActions {
	view := snapshot.Server
	return views.DataActions{
		Busy:    view.ActiveOperation != nil,
		Blocked: view.BindingStatus != identity.StatusActive || snapshot.DiscoveryUnavailable || undoBlocked,
		Gone:    view.BindingStatus == identity.StatusMissing && !snapshot.DiscoveryUnavailable,
	}
}

// undoBlocked reports a restore that stopped partway and that Ludock refuses
// to undo, and so refuses data work, until the server's data folders and
// game are back as it found them. It compares the container as discovery
// sees it, whose data folders a viewer's own view may leave out, and reports
// nothing while discovery is unavailable.
func (s *Server) undoBlocked(ctx context.Context, id string) bool {
	// Most servers have none, and need no look at Docker.
	if pending, err := s.App.Jobs.HasPendingRestore(ctx, id); err == nil && !pending {
		return false
	}
	logical, err := s.App.Identity.Get(ctx, id)
	if err != nil || logical == nil || logical.Status != identity.StatusActive {
		return false
	}
	current, err := s.App.Servers.Refresh(ctx)
	container, found := current[logical.ContainerID]
	if err != nil || !found {
		return false
	}
	blocked, err := s.App.Jobs.UndoBlocked(ctx, &servers.Context{Logical: logical, Container: container})
	return err == nil && blocked
}

// overview adds the overview's monitoring and next schedule.
func (s *Server) overview(r *http.Request, request *Request, d *views.ServerDetail) error {
	ctx := r.Context()
	id := d.Row.Server.ID
	if err := s.App.DB.QueryRowContext(ctx, "SELECT player_note FROM logical_servers WHERE id=?", id).Scan(&d.PlayerNote); err != nil {
		return err
	}
	monitoring, err := s.App.Monitor.Overview(ctx, id)
	if err != nil {
		return err
	}
	d.Availability, d.Recovery, d.Disk, d.ResourceAlerts = monitoring.Availability, monitoring.Recovery, monitoring.Disk, monitoring.Resources
	server := d.Row.Server
	if d.Row.Game.Running {
		d.EmptyStopAt = s.App.Monitor.EmptyStopAt(&server, d.Availability, d.Now)
	}
	if d.Availability.State.IntentionallyStopped {
		d.StoppedEmpty, err = s.App.Monitor.StoppedEmpty(ctx, server.ID, server.Container, server.BindingRevision)
		if err != nil {
			return err
		}
	}
	d.FolderPaths = can(&d.Row.Server, authz.FilesRead)
	if slices.ContainsFunc(d.Tabs, func(tab views.DetailTab) bool { return tab.ID == "schedules" }) {
		d.ShowSchedule = true
		if list, err := s.App.Schedules.List(ctx, request.User(), id); err == nil {
			d.SchedulesReady = true
			for index := range list {
				item := &list[index]
				if item.Enabled && item.NextRunAt != 0 && (d.NextSchedule == nil || item.NextRunAt < d.NextSchedule.NextRunAt) {
					d.NextSchedule = item
				}
				if item.Enabled && item.NextRunUnavailableReason != "" {
					d.Suspended++
				}
				if item.WaitingUntil != 0 && d.WaitingSchedule == nil {
					d.WaitingSchedule = item
					d.WaitingCancel = s.App.Schedules.CanCancelWait(ctx, request.User(), item)
				}
			}
		}
	}
	return nil
}

// activity reads the recent operations of a server, filtered in the page.
func (s *Server) activity(r *http.Request, request *Request, id string, query url.Values) views.ActivityView {
	a := views.ActivityView{ServerID: id, Status: query.Get("status"), Kind: query.Get("kind"), SelectedID: query.Get("operation"),
		Admin: request.User().Role == db.RoleAdmin, Tab: "activity"}
	operations, _, err := s.App.History.Operations(r.Context(), request.User(), history.Query{ServerID: id, From: -1, To: -1})
	if err != nil {
		a.Error = publicMessage(err)
	}
	a.Total = len(operations)
	kinds := map[string]bool{}
	if a.Kind != "" {
		kinds[a.Kind] = true
	}
	a.AlreadyOffered = a.Status == "already_current"
	for _, operation := range operations {
		kinds[operation.Kind] = true
		a.AlreadyOffered = a.AlreadyOffered || operation.Status == "already_current"
		active := operation.Status == "queued" || operation.Status == "running"
		a.Active = a.Active || active
		if operation.Kind == ops.KindUpdate && operation.Status == ops.AlreadyCurrent {
			a.AlreadyCurrent = true
		}
		if (a.Status == "" || operation.Status == a.Status) && (a.Kind == "" || operation.Kind == a.Kind) {
			a.Visible = append(a.Visible, operation)
		} else if active {
			a.HiddenActive = true
		}
	}
	for kind := range kinds {
		a.Kinds = append(a.Kinds, kind)
	}
	slices.Sort(a.Kinds)
	// A run waiting for players to leave is shown to people who see schedules.
	if manages, _ := s.App.Authz.Has(r.Context(), request.User(), id, authz.SchedulesManage); manages || a.Admin {
		list, _ := s.App.Schedules.List(r.Context(), request.User(), id)
		if index := slices.IndexFunc(list, func(item schedules.Schedule) bool { return item.WaitingUntil != 0 }); index >= 0 {
			a.Waiting = &list[index]
			a.WaitingCancel = s.App.Schedules.CanCancelWait(r.Context(), request.User(), a.Waiting)
		}
	}
	a.Cancellable = s.cancellable(r, request.User(), a.Visible)
	if a.SelectedID != "" {
		s.selectOperation(r, &a)
	}
	return a
}

var detailTabs = []string{"activity", "backups", "schedules", "update", "sharing"}

func (s *Server) serverDetail(w http.ResponseWriter, r *http.Request, request *Request) {
	tab := r.URL.Query().Get("tab")
	// With no pages open, Ludock wasn't listening for Docker events.
	d, err := s.detail(r, request, r.PathValue("id"), tab, servers.SnapshotOptions{
		Stats: !slices.Contains(detailTabs, tab), Recent: true,
		Fresh: !isHTMX(r) && !s.App.Events.Watched(),
	})
	if err == nil && d.Tab != tab && r.URL.Query().Get("operation") != "" {
		// Work linked to a tab the viewer can't open shows in Activity.
		tab = "activity"
		d, err = s.detail(r, request, r.PathValue("id"), tab, servers.SnapshotOptions{})
	}
	if err == nil && d.Tab == "overview" && slices.Contains(detailTabs, tab) {
		// A hidden tab falls back to the overview, which shows statistics.
		d, err = s.detail(r, request, r.PathValue("id"), "overview", servers.SnapshotOptions{Stats: true, Recent: true})
	}
	if err == nil {
		switch d.Tab {
		case "activity":
			d.Activity = s.activity(r, request, d.Row.Server.ID, r.URL.Query())
			d.Activity.Archives = d.Admin && can(&d.Row.Server, authz.BackupsRead)
		case "backups":
			d.Backups = s.backupsView(r, request, d)
			d.Operation = d.Backups.Operation.SelectedID
		case "schedules":
			d.Schedules = s.schedulesView(r, request, d, true)
		case "update":
			d.Recreate = r.URL.Query().Get("recreate") == "1"
		case "sharing":
			d.Sharing, err = s.sharingView(r, request, d.Row.Server.ID)
		case "overview":
			if err = s.overview(r, request, d); err == nil {
				d.Resources, err = s.App.Resources.History(r.Context(), request.User(), d.Row.Server.ID,
					resources.RangeFor(r.URL.Query().Get("range")), db.Now())
			}
		}
	}
	if err != nil {
		s.fail(w, r, request, err)
		return
	}
	if d.Operation == "" && d.Backups.Browse == nil {
		d.Operation = r.URL.Query().Get("operation")
	}
	if d.Admin && d.Row.Server.BindingStatus == identity.StatusMissing && !d.Removed {
		if all, err := s.App.Servers.ListForMove(r.Context()); err == nil {
			if index := slices.IndexFunc(all, func(server identity.Server) bool { return server.ID == d.Row.Server.ID }); index >= 0 {
				d.TakeOver = s.takeOverOffer(r.Context(), &all[index], all, d.Row.Server.UnrecognizedImage)
			}
		}
	}
	if isHTMX(r) {
		switch htmxTarget(r) {
		case "detail-body":
			render(w, r, http.StatusOK, views.DetailTitle(d.Row.Server.DisplayName), views.DetailBody(*d))
			return
		case "backups-tab":
			if d.Tab == "backups" {
				render(w, r, http.StatusOK, views.DetailTitle(d.Row.Server.DisplayName), views.BackupsTab(d.Backups))
				return
			}
		}
	}
	page := s.page(r, request, d.Row.Server.DisplayName)
	page.Path = "/"
	render(w, r, http.StatusOK, views.ServerDetailPage(page, *d, s.serverList(r, request, serverPicker)))
}

func (s *Server) detailLive(w http.ResponseWriter, r *http.Request, request *Request) {
	query := r.URL.Query()
	tab := query.Get("tab")
	d, err := s.detail(r, request, r.PathValue("id"), tab, servers.SnapshotOptions{})
	// If access ended, the whole page or tab that lost access has to go.
	if htmxTarget(r) == "detail-live" && (authz.Hidden(err) || err == nil && tab != "" && tab != d.Tab) {
		if s.reply(w, r, nil, nil) {
			return
		}
		w.Header().Set("HX-Refresh", "true")
	}
	if err != nil {
		s.fail(w, r, request, err)
		return
	}
	d.Operation = query.Get("operation")
	server := &d.Row.Server
	was := query.Get("active")
	ended := was != "" && (server.ActiveOperation == nil || server.ActiveOperation.ID != was)
	// A backup can finish between header refreshes. Keep, Release and
	// Delete never show as running work.
	if ended {
		w.Header().Set("HX-Trigger", "operation-finished")
	} else if d.Tab == "backups" && d.Admin && !d.DataActions.Busy && query.Has("archives") &&
		can(server, authz.BackupsRead) && !s.sameBackups(r.Context(), server.ID, query.Get("archives")) {
		w.Header().Set("HX-Trigger", "backups-changed")
	}
	// Replace the progress panel with its result in this response. An older
	// poll still in flight can then only update the detached panel.
	var finished *views.ActivityView
	if ended && was == d.Operation && (d.Tab == "activity" || d.Tab == "backups") {
		a := views.ActivityView{ServerID: server.ID, SelectedID: was, Tab: d.Tab, Archives: d.Admin && can(server, authz.BackupsRead)}
		s.selectOperation(r, &a)
		if a.Selected != nil && !views.ActiveStatus(a.Selected.Status) {
			finished = &a
		}
	}
	render(w, r, http.StatusOK, views.DetailUpdate(*d, finished))
}

func (s *Server) detailOverview(w http.ResponseWriter, r *http.Request, request *Request) {
	d, err := s.detail(r, request, r.PathValue("id"), "overview", servers.SnapshotOptions{Stats: true, Recent: !r.URL.Query().Has("wait")})
	if err == nil {
		err = s.overview(r, request, d)
	}
	if err != nil {
		s.fail(w, r, request, err)
		return
	}
	render(w, r, http.StatusOK, views.OverviewLive(*d))
}

func (s *Server) detailResources(w http.ResponseWriter, r *http.Request, request *Request) {
	history, err := s.App.Resources.History(r.Context(), request.User(), r.PathValue("id"),
		resources.RangeFor(r.URL.Query().Get("range")), db.Now())
	if err != nil {
		s.fail(w, r, request, err)
		return
	}
	if isAPI(r) {
		points := make([]object, 0, len(history.Points))
		for _, p := range history.Points {
			points = append(points, object{"at": p.At, "cpu": p.CPU, "cpuPeak": p.CPUPeak, "memory": p.Memory, "memoryPeak": p.MemoryPeak})
		}
		writeJSON(w, 200, object{"items": points, "range": history.Range.Key, "start": history.Start, "end": history.End, "cpu": history.CPU, "cpuPeak": history.CPUPeak, "memory": history.Memory, "memoryPeak": history.MemoryPeak})
		return
	}
	render(w, r, http.StatusOK, views.ResourceHistory(*history))
}

func (s *Server) detailOperation(w http.ResponseWriter, r *http.Request, request *Request) {
	id := r.PathValue("id")
	if _, err := s.App.Authz.Assert(r.Context(), request.User(), id, authz.ServerView); err != nil {
		s.fail(w, r, request, err)
		return
	}
	a := views.ActivityView{ServerID: id, SelectedID: r.PathValue("operation"), Tab: "activity"}
	if request.User().Role == db.RoleAdmin {
		_, err := s.App.Authz.Assert(r.Context(), request.User(), id, authz.BackupsRead)
		a.Archives = err == nil
	}
	if r.URL.Query().Get("tab") == "backups" {
		a.Tab = "backups"
	}
	s.selectOperation(r, &a)
	// The panel polls only while the work is active, so this is the first
	// answer since it finished: the tab and the server's state catch up.
	if a.Selected != nil && !views.ActiveStatus(a.Selected.Status) {
		w.Header().Set("HX-Trigger", "operation-finished, servers-changed")
	}
	render(w, r, http.StatusOK, views.SelectedOperation(a))
}

// selectOperation reads one operation of the server on its own: a link can
// point beyond the recent list.
func (s *Server) selectOperation(r *http.Request, a *views.ActivityView) {
	job, err := s.App.Runner.Get(r.Context(), a.SelectedID)
	if err != nil || job == nil || job.ServerID != a.ServerID {
		a.SelectedError = "This activity doesn’t exist, or you can’t see it."
		return
	}
	a.Selected = job
	a.SelectedCancelledBy = s.canceller(r, job)
	if request, _ := r.Context().Value(contextKey{}).(*Request); request != nil && s.App.Jobs.CanCancel(r.Context(), request.User(), job) {
		if a.Cancellable == nil {
			a.Cancellable = map[string]bool{}
		}
		a.Cancellable[job.ID] = true
	}
}

func (s *Server) detailActivity(w http.ResponseWriter, r *http.Request, request *Request) {
	id := r.PathValue("id")
	if _, err := s.App.Authz.Assert(r.Context(), request.User(), id, authz.ServerView); err != nil {
		s.fail(w, r, request, err)
		return
	}
	query := r.URL.Query()
	query.Del("operation")
	a := s.activity(r, request, id, query)
	// Keep the address bar on the page, so reloads and shared links keep
	// the filters.
	page := url.Values{"tab": {"activity"}}
	if a.Status != "" {
		page.Set("status", a.Status)
	}
	if a.Kind != "" {
		page.Set("kind", a.Kind)
	}
	if htmxSource(r) != "activity-list" {
		w.Header().Set("HX-Replace-Url", "/servers/"+id+"?"+page.Encode())
	}
	render(w, r, http.StatusOK, views.ActivityList(a))
}

// configureAvailability saves monitoring settings (administrators only).
func (s *Server) configureAvailability(w http.ResponseWriter, r *http.Request, request *Request) {
	id := r.PathValue("id")
	if _, err := s.App.Authz.Assert(r.Context(), request.User(), id, authz.ServerView); err != nil {
		s.fail(w, r, request, err)
		return
	}
	invalid := apperr.New("INVALID_REQUEST", 400,
		"Enter a wait before alerting of 10 to 86400 seconds, alert levels of 50 to 99%, a memory time of 1 to 60 minutes, and an empty-server time of 5 to 1440 minutes.")
	values := map[string]any{"enabled": r.PostFormValue("enabled") == "true", "maintenance": r.PostFormValue("maintenance") == "true",
		"diskAlert": r.PostFormValue("diskAlert") == "true", "memoryAlert": r.PostFormValue("memoryAlert") == "true",
		"recover": r.PostFormValue("recover") == "true"}
	// The switch is left off the form while Ludock can't tell whether the
	// game supports recovery, such as during a Docker outage; that is not
	// the administrator turning it off.
	recoverOffered := r.PostFormValue("recoverOffered") == "true"
	_, emptyOffered := r.PostForm["emptyMinutes"]
	if !recoverOffered || !emptyOffered {
		saved, err := s.App.Monitor.Get(r.Context(), id)
		if err != nil {
			s.fail(w, r, request, err)
			return
		}
		if !recoverOffered {
			values["recover"] = saved.Policy.Recover
		}
		if !emptyOffered {
			values["stopEmpty"], values["emptyMinutes"] = saved.Policy.StopEmpty, saved.Policy.EmptyMinutes
		}
	}
	numbers := []string{"graceSeconds", "diskPercent", "memoryPercent", "memoryMinutes"}
	if emptyOffered {
		values["stopEmpty"] = r.PostFormValue("stopEmpty") == "true"
		numbers = append(numbers, "emptyMinutes")
	}
	for _, name := range numbers {
		value, err := strconv.ParseFloat(r.PostFormValue(name), 64)
		if err != nil {
			s.fail(w, r, request, invalid)
			return
		}
		values[name] = value
	}
	raw, _ := json.Marshal(values)
	policy, err := monitor.ParsePolicy(raw)
	if err != nil {
		s.fail(w, r, request, invalid)
		return
	}
	if _, err := s.App.Monitor.Configure(r.Context(), request.User().ID, request.Principal.TokenHash, id, policy); err != nil {
		err = authz.AdminMutationError(err)
		s.fail(w, r, request, err)
		return
	}
	s.audit(r, request, "availability.configured", id, nil)
	if s.reply(w, r, nil, nil) {
		return
	}
	w.Header().Set("HX-Trigger", "availability-changed")
	render(w, r, http.StatusOK, views.Alert("success", "Monitoring settings saved."))
}

func (s *Server) saveServerName(w http.ResponseWriter, r *http.Request, request *Request) {
	revision, err := strconv.ParseInt(r.PostFormValue("bindingRevision"), 10, 64)
	if err != nil || !r.PostForm.Has("name") || !r.PostForm.Has("previousName") {
		s.fail(w, r, request, apperr.New("INVALID_REQUEST", 400, "Reload the page to edit the name."))
		return
	}
	name := r.PostFormValue("name")
	if !utf8.ValidString(name) || strings.IndexFunc(name, unicode.IsControl) >= 0 || textutil.Length(name) > 100 {
		s.fail(w, r, request, apperr.New("INVALID_REQUEST", 400, "Enter a name of up to 100 characters on one line."))
		return
	}
	name = servers.NormalizeName(name)
	s.saveServerDetail(w, r, request, "server.name.changed",
		apperr.New("NAME_CHANGED", 409, "The server or its name changed. Reload to see the latest name before saving."),
		"UPDATE logical_servers SET custom_name=? WHERE id=? AND status='active' AND custom_name=? AND binding_revision=?",
		name, r.PathValue("id"), r.PostFormValue("previousName"), revision)
}

func (s *Server) saveJoinAddress(w http.ResponseWriter, r *http.Request, request *Request) {
	address := strings.TrimSpace(r.PostFormValue("address"))
	revision, err := strconv.ParseInt(r.PostFormValue("bindingRevision"), 10, 64)
	if err != nil || !r.PostForm.Has("address") || !r.PostForm.Has("previousAddress") {
		s.fail(w, r, request, apperr.New("INVALID_REQUEST", 400, "Reload the page to edit the join address."))
		return
	}
	if address != "" {
		parsed := games.ParseAddress(address)
		if parsed == nil {
			s.fail(w, r, request, apperr.New("INVALID_REQUEST", 400, "Enter the address players use, with a port if needed, such as play.example.com:30000. Docker’s 0.0.0.0 and :: won’t work here."))
			return
		}
		address = views.ConnectAddress(&servers.Connection{Host: parsed.Host, Port: parsed.Port}, "")
	}
	// Live refreshes preserve an open draft, even after a replacement or another admin's edit.
	s.saveServerDetail(w, r, request, "server.address.changed",
		apperr.New("ADDRESS_CHANGED", 409, "The server or its join address changed. Reload to see the latest address before saving."),
		"UPDATE logical_servers SET join_address=? WHERE id=? AND status='active' AND join_address=? AND binding_revision=?",
		address, r.PathValue("id"), r.PostFormValue("previousAddress"), revision)
}

func (s *Server) savePlayerNote(w http.ResponseWriter, r *http.Request, request *Request) {
	revision, err := strconv.ParseInt(r.PostFormValue("bindingRevision"), 10, 64)
	// Browsers normalize line endings even in hidden fields. Keep the original note exact.
	previous, noteErr := strconv.Unquote(r.PostFormValue("previousNote"))
	if err != nil || noteErr != nil || !r.PostForm.Has("note") {
		s.fail(w, r, request, apperr.New("INVALID_REQUEST", 400, "Reload the page to edit the note for players."))
		return
	}
	note := strings.ReplaceAll(r.PostFormValue("note"), "\r\n", "\n")
	if !utf8.ValidString(note) || strings.ContainsRune(note, '\x00') || utf8.RuneCountInString(note) > 500 {
		s.fail(w, r, request, apperr.New("INVALID_REQUEST", 400, "Enter a note of up to 500 characters."))
		return
	}
	s.saveServerDetail(w, r, request, "server.note.changed",
		apperr.New("NOTE_CHANGED", 409, "The server or its note changed. Copy your draft and reload to see the latest note before saving."),
		"UPDATE logical_servers SET player_note=? WHERE id=? AND player_note=? AND binding_revision=?",
		note, r.PathValue("id"), previous, revision)
}

func (s *Server) saveServerDetail(w http.ResponseWriter, r *http.Request, request *Request, action string, changed error, update string, args ...any) {
	ctx := r.Context()
	id := r.PathValue("id")
	err := s.App.DB.AdminMutation(ctx, request.User().ID, request.Principal.TokenHash, db.Now(), func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, update, args...)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count == 0 {
			return changed
		}
		return s.App.DB.WriteAudit(ctx, tx, db.AuditEntry{UserID: request.User().ID, Action: action,
			TargetType: "server", TargetID: id, IPAddress: request.Client.IP})
	})
	if err != nil {
		s.fail(w, r, request, authz.AdminMutationError(err))
		return
	}
	go s.App.Events.Changed(context.Background(), id)
	if s.reply(w, r, nil, nil) {
		return
	}
	w.Header().Set("HX-Refresh", "true")
	w.WriteHeader(http.StatusOK)
}

// confirmChange gives back shared access that a change to the server's game
// or data folders paused (administrators only).
func (s *Server) confirmChange(w http.ResponseWriter, r *http.Request, request *Request) {
	ctx := r.Context()
	id := r.PathValue("id")
	revision, err := strconv.ParseInt(r.PostFormValue("bindingRevision"), 10, 64)
	if err != nil {
		s.fail(w, r, request, apperr.New("INVALID_REQUEST", 400, "Reload the page and try again"))
		return
	}
	// The confirmation is for the server as Docker has it now.
	if _, err := s.App.Servers.RefreshNow(ctx); err != nil {
		s.fail(w, r, request, err)
		return
	}
	if err := s.recheckAdmin(ctx, request); err != nil {
		s.fail(w, r, request, err)
		return
	}
	if err := s.App.Identity.ResumeSharing(ctx, request.User().ID, request.Principal.TokenHash, id, revision); err != nil {
		s.fail(w, r, request, authz.AdminMutationError(err))
		return
	}
	s.audit(r, request, "server.change.confirmed", id, nil)
	go s.App.Events.ServerListChanged(context.Background(), id)
	if s.reply(w, r, nil, nil) {
		return
	}
	w.Header().Set("HX-Refresh", "true")
	render(w, r, http.StatusOK, views.Alert("success", "Confirmed. Everyone you shared this server with can use it again."))
}
