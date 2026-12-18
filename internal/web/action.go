package web

import (
	"net/http"

	"github.com/Crunging/Ludock/internal/app"
	"github.com/Crunging/Ludock/internal/authz"
)

func (s *Server) startAction(r *http.Request, request *Request, serverID string, capability authz.Capability) (*app.ServerAction, error) {
	return s.App.StartAction(r.Context(), request.Principal, serverID, capability, -1)
}
