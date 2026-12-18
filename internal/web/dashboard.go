package web

import (
	"context"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/identity"
	"github.com/Crunging/Ludock/internal/ops"
	"github.com/Crunging/Ludock/internal/resources"
	"github.com/Crunging/Ludock/internal/servers"
	"github.com/Crunging/Ludock/internal/update"
	"github.com/Crunging/Ludock/internal/web/views"
)

func can(view *servers.View, capability authz.Capability) bool {
	return view.Can(authz.ServerView) && view.Can(capability)
}

// backupSummary: a create grant shows the latest backup's time and size,
// never the archives.
func backupSummary(user *db.SessionUser, view *servers.View) bool {
	return (user.Role == db.RoleAdmin && view.Can(authz.ServerView)) || can(view, authz.BackupsRead) || can(view, authz.BackupsCreate)
}

type listMode uint8

const (
	fullList listMode = iota
	refreshList
	serverPicker
)

func (s *Server) serverList(r *http.Request, request *Request, mode listMode) views.ServerList {
	ctx := r.Context()
	list := views.ServerList{Admin: request.User().Role == db.RoleAdmin, Username: request.User().Username,
		Search: r.URL.Query().Get("search"), State: r.URL.Query().Get("state"), AddOpen: r.URL.Query().Has("add")}
	if mode == serverPicker {
		list.Search, list.State = "", ""
	}
	// With no viewers, there's no Docker event stream to update the list.
	// Reusing it when the first page opens can show old controls for a minute.
	read := s.App.Servers.List
	if mode == fullList && !s.App.Events.Watched() {
		read = s.App.Servers.ListNow
	}
	all, err := read(ctx, request.User())
	if err != nil {
		list.DiscoveryUnavailable, list.DockerProblem = true, s.dockerProblem()
		all, _ = s.App.Servers.ListSaved(ctx, request.User())
	}
	list.Total = len(all)
	if !list.Admin && mode != serverPicker {
		paused, unavailable, err := s.App.Authz.InactiveShares(ctx, request.User())
		if err != nil {
			log.Warn("Could not read unavailable shares")
		}
		list.ShareUnavailable = unavailable
		for _, server := range paused {
			list.Paused = append(list.Paused, authz.PausedMessage(server.DisplayName)+".")
		}
	}
	problems, err := s.App.Monitor.Problems(ctx, db.Now())
	if err != nil {
		log.Warn("Could not read server outages")
	}
	search := strings.ToLower(strings.TrimSpace(list.Search))
	states := map[string]bool{}
	for index := range all {
		view := &all[index]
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
	checks := mode != serverPicker && list.Admin && s.App.Checks.Enabled(ctx)
	now := db.Now()
	recent, err := s.App.Resources.RecentCPU(ctx, all, now)
	if err != nil {
		log.Warn("Could not read recent CPU samples")
	}
	var blocked map[string]bool
	if mode != serverPicker {
		blocked = s.undoBlockedAmong(ctx, all)
	}
	for index := range all {
		view := all[index]
		row := s.serverRow(r, request, view, list.ShowBackup, list.DiscoveryUnavailable)
		row.ShowPlayers, row.Outage = list.ShowPlayers, problems[view.ID]
		list.Fleet = append(list.Fleet, row.Status())
		if list.State != "" && list.State != "all" && view.State != list.State {
			continue
		}
		searched := view.DisplayName + " " + view.GameName + " " + view.GameType
		// Only administrators can search by details from Docker.
		if list.Admin {
			searched += " " + view.Image + " " + view.Name + " " + view.DetectedName
		}
		if !strings.Contains(strings.ToLower(searched), search) {
			continue
		}
		// Samples use the start of the minute. A previous run's last
		// reading mustn't look like current load after a restart.
		if points := recent[view.ID]; len(points) > 0 && !list.DiscoveryUnavailable {
			last := points[len(points)-1].At
			if last >= view.StateSince && now-last < 2*resources.Interval {
				row.CPU = points
			}
		}
		row.CanBackup = row.CanBackup && !blocked[view.ID]
		if checks && !list.DiscoveryUnavailable {
			check := s.App.Checks.Status(ctx, view.ID, view.Container.ID)
			row.ImageUpdate = check != nil && check.State == update.CheckAvailable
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
		if reading := s.App.Players.Get(view.ID, view.Container); reading != nil && !reading.Starting() {
			row.Players.Reading = reading
		}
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
	views.Dashboard(page, s.serverList(r, request, fullList)).Render(r.Context(), w)
}

func (s *Server) serversFragment(w http.ResponseWriter, r *http.Request, request *Request) {
	if htmxTarget(r) == "server-switcher" {
		list := s.serverList(r, request, serverPicker)
		render(w, r, http.StatusOK, views.PickerResponse(list, r.URL.Query().Get("selected")))
		return
	}
	list := s.serverList(r, request, refreshList)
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
	if isAPI(r) {
		if err == nil {
			if view.Admin {
				err = s.recheckAdmin(r.Context(), request)
			} else {
				_, err = s.Auth.Recheck(r.Context(), request.Principal)
			}
		}
		s.reply(w, r, attentionReply(view), err)
		return
	}
	html(w)
	views.NeedsAttention(view).Render(r.Context(), w)
}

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
