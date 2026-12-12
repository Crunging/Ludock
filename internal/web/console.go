package web

import (
	"net/http"
	"slices"

	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/ops"
	"github.com/Crunging/Ludock/internal/servers"
	"github.com/Crunging/Ludock/internal/web/views"
)

// consolePage shows Docker logs, a game console, or an administrator shell.
// The socket authorizes on its own; the page only decides what to offer.
func (s *Server) consolePage(w http.ResponseWriter, r *http.Request, request *Request) {
	// The console doesn't follow server events. A stale stopped state
	// would leave commands disabled even after a reload.
	snapshot, err := s.App.Servers.Snapshot(r.Context(), request.User(), r.PathValue("id"), servers.SnapshotOptions{Fresh: true})
	if err != nil {
		s.fail(w, r, request, err)
		return
	}
	view := snapshot.Server
	c := views.ConsoleView{ServerID: view.ID, ServerName: view.DisplayName, State: view.State, Health: view.Health, Exit: view.Exit,
		Running: view.State == "running", BindingActive: view.BindingStatus == "active" && !snapshot.DiscoveryUnavailable,
		CanStart: can(view, authz.ServerStart) && views.LifecycleAction(view.State) == "start",
		CanStop:  can(view, authz.ServerStop) && views.LifecycleAction(view.State) == "stop" && !view.Refuses(ops.KindStop)}
	if snapshot.DiscoveryUnavailable {
		c.Unavailable = "Ludock can’t reach this server right now."
	} else {
		c.Unavailable = views.BindingNote(view.BindingStatus, view.UnrecognizedImage)
	}
	if can(view, authz.LogsRead) {
		c.Modes = append(c.Modes, "logs")
	}
	if can(view, authz.ConsoleExecute) && view.Console != nil {
		c.Modes = append(c.Modes, "game")
		c.Placeholder, c.Quick = view.Console.CommandPlaceholder, view.Console.Commands
	}
	if can(view, authz.ConsoleShell) {
		c.Modes = append(c.Modes, "shell")
	}
	c.Mode = r.URL.Query().Get("mode")
	if !slices.Contains(c.Modes, c.Mode) {
		switch {
		case slices.Contains(c.Modes, "game"):
			c.Mode = "game"
		case slices.Contains(c.Modes, "logs"):
			c.Mode = "logs"
		default:
			c.Mode = "shell"
		}
	}
	if c.Mode != "game" {
		c.Quick = nil
	}
	if slices.Contains(c.Modes, c.Mode) && c.BindingActive && (c.Mode == "logs" || c.Running) {
		c.Socket = "/ws/console/" + view.ID + "?mode=" + c.Mode
	}
	page := s.page(r, request, view.DisplayName+" console")
	page.Console = true
	page.Path = "/"
	page.Styles = []string{"vendor/xterm.css"}
	page.Scripts = []string{"vendor/xterm.js", "vendor/xterm-addon-fit.js", "console.js"}
	render(w, r, http.StatusOK, views.ConsolePage(page, c))
}
