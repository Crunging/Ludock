package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Crunging/Ludock/internal/authz"

	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/events"
	"github.com/Crunging/Ludock/internal/identity"
	"github.com/Crunging/Ludock/internal/jobs"
	"github.com/Crunging/Ludock/internal/logging"
	"github.com/Crunging/Ludock/internal/ops"
	"github.com/Crunging/Ludock/internal/servers"
	"github.com/Crunging/Ludock/internal/update"
	"github.com/Crunging/Ludock/internal/web/views"
)

func html(w http.ResponseWriter) { w.Header().Set("Content-Type", "text/html; charset=utf-8") }

func can(view *servers.View, capability authz.Capability) bool {
	return view.Can(authz.ServerView) && view.Can(capability)
}

// backupSummary: a create grant shows the latest backup's time and size,
// never the archives.
func backupSummary(user *db.SessionUser, view *servers.View) bool {
	return (user.Role == db.RoleAdmin && view.Can(authz.ServerView)) || can(view, authz.BackupsRead) || can(view, authz.BackupsCreate)
}

func (s *Server) serverList(r *http.Request, request *Request) views.ServerList {
	ctx := r.Context()
	list := views.ServerList{Admin: request.User().Role == db.RoleAdmin, Username: request.User().Username,
		Search: r.URL.Query().Get("search"), State: r.URL.Query().Get("state"), AddOpen: r.URL.Query().Has("add")}
	all, err := s.App.Servers.List(ctx, request.User())
	if err != nil {
		list.DiscoveryUnavailable, list.DockerProblem = true, s.dockerProblem()
		all, _ = s.App.Servers.ListSaved(ctx, request.User())
	}
	list.Total = len(all)
	if !list.Admin {
		paused, err := s.App.Authz.Paused(ctx, request.User())
		if err != nil {
			log.Warn("Could not list paused servers")
		}
		for _, server := range paused {
			list.Paused = append(list.Paused, authz.PausedMessage(server.DisplayName)+".")
		}
	}
	down := s.downServers(ctx, all)
	search := strings.ToLower(strings.TrimSpace(list.Search))
	states := map[string]bool{}
	for index := range all {
		view := &all[index]
		status := views.ServerRow{Server: *view, Down: down[view.ID]}.Status()
		list.Fleet = append(list.Fleet, views.FleetBlock{Name: view.DisplayName, Label: status.Label, Tone: status.Tone})
		states[view.State] = true
		if backupSummary(request.User(), view) {
			list.ShowBackup = true
		}
		if (view.Console != nil && view.Console.ListsPlayers) || view.Query != nil {
			list.ShowPlayers = true
		}
	}
	if list.State != "" && list.State != "all" {
		states[list.State] = true
	}
	for state := range states {
		list.States = append(list.States, state)
	}
	sort.Strings(list.States)
	checks := list.Admin && s.App.Checks.Enabled(ctx)
	blocked := s.undoBlockedAmong(ctx, all)
	for index := range all {
		view := all[index]
		if list.State != "" && list.State != "all" && view.State != list.State {
			continue
		}
		searched := view.DisplayName + " " + view.GameName + " " + view.GameType
		// Members never see an image, so they can't search by one either.
		if list.Admin {
			searched += " " + view.Image
		}
		if !strings.Contains(strings.ToLower(searched), search) {
			continue
		}
		row := s.serverRow(r, request, view, list.ShowBackup, list.DiscoveryUnavailable)
		row.ShowPlayers, row.Down = list.ShowPlayers, down[view.ID]
		row.CanBackup = row.CanBackup && !blocked[view.ID]
		if check := s.App.Checks.Status(ctx, view.ID, view.Container.ID); checks && !list.DiscoveryUnavailable && check != nil {
			row.ImageUpdate = check.State == update.CheckAvailable
		}
		list.Rows = append(list.Rows, row)
	}
	return list
}

// undoBlockedAmong reports which servers of a list have a restore that
// stopped partway and can't be undone, which refuses data work. One query
// finds the servers with such a restore, normally none, and only those are
// checked further.
func (s *Server) undoBlockedAmong(ctx context.Context, list []servers.View) map[string]bool {
	pending, err := s.App.Jobs.PendingRestoreServers(ctx)
	if err != nil {
		log.Warn("Could not list restores that stopped partway")
		return nil
	}
	blocked := map[string]bool{}
	for index := range list {
		if id := list[index].ID; pending[id] && list[index].BindingStatus == identity.StatusActive {
			blocked[id] = s.undoBlocked(ctx, id)
		}
	}
	return blocked
}

// downServers are the servers that stopped without anyone stopping them and
// whose outage alert is due, so pages call them down as the alert does.
func (s *Server) downServers(ctx context.Context, list []servers.View) map[string]bool {
	problems, err := s.App.Monitor.Problems(ctx, db.Now())
	if err != nil {
		log.Warn("Could not read server outages")
		return nil
	}
	down := map[string]bool{}
	for _, view := range list {
		// The saved state must still be the one the outage recorded.
		if problem := problems[view.ID]; problem != nil && problem.State == view.State && views.LifecycleAction(view.State) == "start" {
			down[view.ID] = true
		}
	}
	return down
}

// canBeBackedUp: the server has data folders Ludock can reach, and stopping
// it for a backup doesn't delete it.
func canBeBackedUp(view *servers.View) bool {
	return view.BackupProblem == nil && !view.NoDataFolders && !view.Refuses(ops.KindBackup)
}

func (s *Server) serverRow(r *http.Request, request *Request, view servers.View, showBackup, stale bool) views.ServerRow {
	action := views.LifecycleAction(view.State)
	active := view.BindingStatus == "active"
	row := views.ServerRow{Server: view, Address: views.ConnectAddress(view.Connection, r.Host), ShowBackup: showBackup,
		Disabled: stale || view.ActiveOperation != nil || !active,
		CanStart: action == "start" && can(&view, authz.ServerStart), CanStop: action == "stop" && !view.Refuses(ops.KindStop) && can(&view, authz.ServerStop),
		CanRestart: view.State == "running" && !view.Refuses(ops.KindRestart) && can(&view, authz.ServerRestart),
		CanBackup:  canBeBackedUp(&view) && can(&view, authz.BackupsCreate),
		CanFiles:   can(&view, authz.FilesRead) && len(view.FileRoots) > 0, BackupSummary: backupSummary(request.User(), &view),
		BackupsTab: request.User().Role == db.RoleAdmin || can(&view, authz.BackupsCreate)}
	// A saved state is not live, so it has no players.
	consoleLists := view.Console != nil && view.Console.ListsPlayers
	row.Players = views.PlayersView{Listed: consoleLists || view.Query != nil, Running: view.State == "running" && active && !stale}
	if row.Players.Listed && row.Players.Running {
		if consoleLists {
			row.Players.Console = view.Console.Name
		}
		if view.Query != nil {
			row.Players.Query = view.Query.Name()
		}
		row.Players.Reading = s.App.Players.Get(view.ID, view.Container)
	}
	if row.CanStop || row.CanRestart {
		row.Warn, row.Online = warnOffer(view.Container), s.onlineNow(view.ID, view.Container)
	}
	row.Game = views.GameView{Running: row.Players.Running, Off: view.QueryOff}
	switch {
	case view.Query != nil:
		row.Game.Query = view.Query.Name()
		row.Game.State, row.Game.AnsweredAt = s.App.Players.Game(view.ID, view.Container)
	case view.HealthAnswers:
		row.Game.Query, row.Game.Health = "health check", true
		row.Game.State, row.Game.AnsweredAt = s.App.Players.Game(view.ID, view.Container)
	}
	// The button is named for the page it opens first.
	switch {
	case can(&view, authz.ConsoleExecute) && view.Console != nil:
		row.ConsoleLabel = "Console"
	case can(&view, authz.LogsRead):
		row.ConsoleLabel = "Logs"
	case can(&view, authz.ConsoleShell):
		row.ConsoleLabel = "Shell"
	}
	return row
}

func (s *Server) dashboard(w http.ResponseWriter, r *http.Request, request *Request) {
	page := s.page(r, request, "Servers")
	page.ServerTools = true
	html(w)
	views.Dashboard(page, s.serverList(r, request)).Render(r.Context(), w)
}

func (s *Server) serversFragment(w http.ResponseWriter, r *http.Request, request *Request) {
	list := s.serverList(r, request)
	// Every list request carries the filters as they are, so each keeps the
	// address bar in step; going back to the list or reloading it keeps them.
	if htmxTarget(r) == "servers" {
		page := url.Values{}
		if list.Search != "" {
			page.Set("search", list.Search)
		}
		if list.State != "" && list.State != "all" {
			page.Set("state", list.State)
		}
		target := "/"
		if len(page) > 0 {
			target += "?" + page.Encode()
		}
		w.Header().Set("HX-Replace-Url", target)
	}
	html(w)
	views.ServerListResponse(list).Render(r.Context(), w)
}

func (s *Server) attentionFragment(w http.ResponseWriter, r *http.Request, request *Request) {
	view := views.AttentionView{Admin: request.User().Role == db.RoleAdmin}
	result, err := s.App.Attention.List(r.Context(), request.User(), time.Now().UnixMilli())
	if err != nil {
		log.Warn("The attention check failed", causeFields(err)...)
		view.Error = "Couldn’t check what needs attention. Try again."
	} else {
		view.DiscoveryUnavailable = result.DiscoveryUnavailable
		if view.DiscoveryUnavailable {
			view.DockerProblem = s.dockerProblem()
		}
		for _, item := range result.Items {
			// Role ceilings stay applied to administrator-only workflows.
			if item.Kind == "binding" && request.User().Role != db.RoleAdmin {
				continue
			}
			if item.Kind == "restore" {
				item.UndoBlocked = s.undoBlocked(r.Context(), item.ServerID)
			}
			view.Items = append(view.Items, item)
		}
		if view.Admin {
			view.TakeOvers = s.takeOvers(r.Context(), view.Items)
		}
	}
	html(w)
	views.NeedsAttention(view).Render(r.Context(), w)
}

// changed tells htmx lists to refresh and clears the action error area.
func changed(w http.ResponseWriter) {
	w.Header().Set("HX-Trigger", "servers-changed")
	html(w)
	w.WriteHeader(http.StatusOK)
}

func fromDetail(r *http.Request) bool { return htmxTarget(r) == "detail-status" }

func (s *Server) audit(r *http.Request, request *Request, action, serverID string, details map[string]any) {
	entry := db.AuditEntry{UserID: request.User().ID, Action: action, TargetType: "settings", Details: details, IPAddress: request.Client.IP}
	if serverID != "" {
		entry.TargetType, entry.TargetID = "server", serverID
	}
	if details == nil {
		entry.Details = nil
	}
	// The action already happened; a lost entry is logged, never hidden.
	if err := s.App.DB.WriteAudit(context.WithoutCancel(r.Context()), nil, entry); err != nil {
		log.Error("Could not write an audit entry", logging.F("action", action))
	}
}

func (s *Server) queueLifecycle(kind string) func(http.ResponseWriter, *http.Request, *Request) {
	return func(w http.ResponseWriter, r *http.Request, request *Request) {
		capability := authz.Capability("server." + kind)
		createBackup := kind == ops.KindRestart && r.PostFormValue("createBackup") == "true"
		resolved, user, err := s.resolveFresh(r, request, r.PathValue("id"), capability)
		// Refused before the backup checks, whose refusals would mislead.
		if err == nil {
			err = resolved.Container.Refusal(kind)
		}
		if err == nil && createBackup {
			if _, err = s.App.Authz.Assert(r.Context(), user, resolved.Logical.ID, authz.BackupsCreate); err == nil {
				err = jobs.AssertRunningForBackupRestart(resolved.Container.State)
			}
			if err == nil {
				if problem := s.App.Backups.KnownProblem(resolved.Logical.ID, resolved.Logical.BindingRevision, &resolved.Container); problem != nil {
					err = problem
				}
			}
		}
		if err != nil {
			s.fail(w, r, request, err)
			return
		}
		input := map[string]any{}
		if createBackup {
			input["createBackup"] = true
		}
		if warnRequested(r, resolved.Container) {
			input[jobs.WarnInput] = true
		}
		job, err := s.queue(r, request, resolved, user, kind, input)
		if err != nil {
			s.fail(w, r, request, err)
			return
		}
		if fromDetail(r) {
			followOperation(w, resolved.Logical.ID, job)
		}
		changed(w)
	}
}

// warnOffer is whether work that takes a server down offers to warn players
// first. Whether anyone is online is decided when the work runs, not from
// the page.
func warnOffer(container servers.Container) bool {
	return container.State == "running" && jobs.CanWarn(container)
}

// warnRequested: the form asked to warn players, and the server offers it.
func warnRequested(r *http.Request, container servers.Container) bool {
	return r.PostFormValue(jobs.WarnInput) == "true" && warnOffer(container)
}

// onlineNow is how many players a running server has, or 0 when none are
// or Ludock doesn't know.
func (s *Server) onlineNow(id string, container servers.Container) int {
	if container.State != "running" {
		return 0
	}
	online, known := s.App.Players.Online(id, container)
	if !known {
		return 0
	}
	return online
}

// requestKey is the optional idempotency key of a form submission.
func requestKey(r *http.Request) string {
	key := r.PostFormValue("requestKey")
	if key == "" || len(key) > 128 || strings.IndexFunc(key, func(c rune) bool {
		return !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '-')
	}) >= 0 {
		return ""
	}
	return key
}

// Event streams stay open for a session, so like consoles they are limited.
const (
	maxStreams           = 512
	maxStreamsPerUser    = 32
	maxStreamsPerSession = 16
	// reservedAdminStreams stay free for administrators, so members can't
	// take every stream.
	reservedAdminStreams = maxStreamsPerUser
)

type streamCounts struct {
	mu             sync.Mutex
	total, members int
	user, session  map[string]int
}

func (c *streamCounts) admit(userID, tokenHash string, admin bool) (int, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.user == nil {
		c.user, c.session = map[string]int{}, map[string]int{}
	}
	switch {
	case c.session[tokenHash] >= maxStreamsPerSession:
		return http.StatusTooManyRequests, "Event stream session limit reached"
	case c.user[userID] >= maxStreamsPerUser:
		return http.StatusTooManyRequests, "Event stream user limit reached"
	case c.total >= maxStreams:
		return http.StatusServiceUnavailable, "Event stream limit reached"
	case !admin && c.members >= maxStreams-reservedAdminStreams:
		return http.StatusServiceUnavailable, "Event stream capacity reserved for administrators"
	}
	c.total++
	if !admin {
		c.members++
	}
	c.user[userID]++
	c.session[tokenHash]++
	return 0, ""
}

func (c *streamCounts) release(userID, tokenHash string, admin bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.total--
	if !admin {
		c.members--
	}
	if c.user[userID]--; c.user[userID] == 0 {
		delete(c.user, userID)
	}
	if c.session[tokenHash]--; c.session[tokenHash] == 0 {
		delete(c.session, tokenHash)
	}
}

// events streams server changes as SSE until the session ends. Only logical
// IDs are sent.
func (s *Server) events(w http.ResponseWriter, r *http.Request, request *Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming unsupported", http.StatusInternalServerError)
		return
	}
	user := request.User()
	admin := user.Role == db.RoleAdmin
	if status, message := s.openStreams.admit(user.ID, request.Principal.TokenHash, admin); status != 0 {
		http.Error(w, message, status)
		return
	}
	defer s.openStreams.release(user.ID, request.Principal.TokenHash, admin)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	messages := make(chan string, 64)
	closed := make(chan struct{})
	var once = make(chan struct{}, 1)
	server := r.URL.Query().Get("server")
	subscriber := &events.Subscriber{
		Validate: func(ctx context.Context) *db.SessionUser {
			principal, err := s.App.Auth.Session(ctx, request.Principal.Token)
			if err != nil || principal == nil {
				return nil
			}
			return &principal.User
		},
		Send: func(event events.Event) {
			id := event.ServerID
			if id != "" && server != "" && server != id {
				return
			}
			select {
			case messages <- id:
			default:
			}
		},
		Close: func(string) {
			select {
			case once <- struct{}{}:
				close(closed)
			default:
			}
		},
	}
	// A server's page shows only that server's players; a server the viewer
	// can't see is followed by nobody.
	visible := true
	if server != "" {
		seen, err := s.App.Authz.Has(r.Context(), user, server, authz.ServerView)
		visible = err == nil && seen
		subscriber.Follows = func(id string) bool { return visible && id == server }
	}
	unsubscribe := s.App.Events.Subscribe(subscriber)
	defer unsubscribe()
	// The page was rendered before its stream opened, so a change in between
	// starts the stream, which reloads what the page shows.
	if told := r.URL.Query().Get("told"); visible && told != "" && told != strconv.FormatUint(s.App.Events.Told(), 10) {
		messages <- server
	}
	fmt.Fprint(w, "retry: 5000\n\n")
	flusher.Flush()
	heartbeat := time.NewTicker(25 * time.Second)
	defer heartbeat.Stop()
	shutdown := s.streamsDone()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-shutdown:
			return
		case <-closed:
			fmt.Fprint(w, "event: expired\ndata: signin\n\n")
			flusher.Flush()
			return
		case id := <-messages:
			// The dashboard checklist also listens for global refreshes.
			if server == "" {
				fmt.Fprint(w, "event: server\ndata:\n\n")
			}
			if id == "" {
				fmt.Fprint(w, "event: refresh\ndata:\n\n")
			} else if server != "" {
				fmt.Fprintf(w, "event: server-%s\ndata:\n\n", id)
			}
			flusher.Flush()
		case <-heartbeat.C:
			if principal, _ := s.App.Auth.Session(r.Context(), request.Principal.Token); principal == nil {
				fmt.Fprint(w, "event: expired\ndata: signin\n\n")
				flusher.Flush()
				return
			}
			fmt.Fprint(w, ": keep-alive\n\n")
			flusher.Flush()
		}
	}
}
