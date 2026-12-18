package web

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/Crunging/Ludock/internal/apperr"
	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/identity"
	"github.com/Crunging/Ludock/internal/servers"
	"github.com/Crunging/Ludock/internal/web/views"
)

const savedServerCounts = `(SELECT COUNT(*) FROM backups WHERE server_id=s.id AND state='complete'),
  (SELECT COUNT(*) FROM schedules WHERE server_id=s.id), (SELECT COUNT(*) FROM server_grants WHERE server_id=s.id)`

// A server that switched from a recognized image to a custom one can have
// saved sharing even if an administrator never added or removed it.
func (s *Server) savedServers(ctx context.Context, containers []servers.Unmanaged) (map[string]views.ReturningServer, error) {
	var keys []string
	for _, container := range containers {
		if !container.ControlsHost {
			keys = append(keys, container.External)
		}
	}
	if len(keys) == 0 {
		return nil, nil
	}
	encoded, _ := json.Marshal(keys)
	rows, err := s.App.DB.QueryContext(ctx, `SELECT s.external_identity, s.custom_name,
    CASE WHEN s.status='missing' AND NOT (`+identity.RemovedServer+`) THEN s.panel_name ELSE '' END, `+savedServerCounts+`
    FROM logical_servers s WHERE s.host_id = (SELECT id FROM docker_hosts WHERE name='local')
      AND s.external_identity IN (SELECT value FROM json_each(?))`, string(encoded))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	saved := map[string]views.ReturningServer{}
	for rows.Next() {
		var external string
		var data views.ReturningServer
		if err := rows.Scan(&external, &data.CustomName, &data.MissingName, &data.Backups, &data.Schedules, &data.People); err != nil {
			return nil, err
		}
		saved[external] = data
	}
	return saved, rows.Err()
}

// addServersView lists addable containers, or returns an error once the
// session is no longer an administrator's.
func (s *Server) addServersView(r *http.Request, request *Request) (views.AddServersView, error) {
	var v views.AddServersView
	ctx := r.Context()
	containers, err := s.App.Observer.Unmanaged(ctx)
	if err != nil {
		v.Error = "Ludock can’t list containers right now. Check the connection in Settings → System."
		if _, public := apperr.As(err); public {
			v.Error = publicMessage(err)
		}
	} else {
		v.Containers = containers
		if v.Saved, err = s.savedServers(ctx, containers); err != nil {
			v.Error = "Ludock couldn’t check for saved sharing, schedules, or backups. Refresh the list to try again."
		}
	}
	// The account may have changed while Ludock was listing containers.
	if err := s.recheckAdmin(ctx, request); err != nil {
		return views.AddServersView{}, err
	}
	return v, nil
}

// unmanagedFragment lists the containers an administrator can add.
func (s *Server) unmanagedFragment(w http.ResponseWriter, r *http.Request, request *Request) {
	v, err := s.addServersView(r, request)
	if err != nil {
		s.fail(w, r, request, err)
		return
	}
	if isAPI(r) {
		if v.Error != "" {
			s.fail(w, r, request, apperr.New("DISCOVERY_FAILED", 503, v.Error))
			return
		}
		writeJSON(w, 200, unmanagedReply(v))
		return
	}
	render(w, r, http.StatusOK, views.AddServers(v))
}

// addServer makes Ludock manage a container an administrator picked.
func (s *Server) addServer(w http.ResponseWriter, r *http.Request, request *Request) {
	choice := r.PostFormValue("container")
	if isAPI(r) {
		var err error
		choice, err = s.candidate(r, request, choice)
		if err != nil {
			s.fail(w, r, request, err)
			return
		}
	}
	server, err := s.App.Servers.Add(r.Context(), request.User().ID, request.Principal.TokenHash,
		choice, r.PostFormValue("game"), s.auditEntry(request))
	if err == nil {
		go s.App.Events.ServerListChanged(context.Background(), server.ID)
	}
	err = authz.AdminMutationError(err)
	if isAPI(r) {
		if err != nil {
			s.fail(w, r, request, err)
			return
		}
		writeJSON(w, 201, object{"id": server.ID, "name": server.DisplayName})
		return
	}
	// An account that is no longer an administrator sees no containers.
	if public, ok := apperr.As(err); ok && (public.Status == http.StatusUnauthorized || public.Status == http.StatusForbidden) {
		s.fail(w, r, request, err)
		return
	}
	v, viewErr := s.addServersView(r, request)
	if viewErr != nil {
		s.fail(w, r, request, viewErr)
		return
	}
	if err != nil {
		v.Error = publicMessage(err)
	} else {
		v.Added = &views.AddedServer{ID: server.ID, Name: server.DisplayName}
		w.Header().Set("HX-Trigger", "servers-changed")
	}
	render(w, r, http.StatusOK, views.AddServers(v))
}

// removeServer takes a server out of Ludock and returns to the list.
func (s *Server) removeServer(w http.ResponseWriter, r *http.Request, request *Request) {
	server, err := s.App.Servers.Remove(r.Context(), request.User().ID, request.Principal.TokenHash, r.PathValue("id"), s.auditEntry(request))
	if err != nil {
		s.fail(w, r, request, authz.AdminMutationError(err))
		return
	}
	go s.App.Events.ServerListChanged(context.Background(), server.ID)
	if s.reply(w, r, nil, nil) {
		return
	}
	w.Header().Set("HX-Redirect", "/")
	w.WriteHeader(http.StatusOK)
}

func (s *Server) auditEntry(request *Request) db.AuditEntry {
	return db.AuditEntry{UserID: request.User().ID, IPAddress: request.Client.IP}
}
