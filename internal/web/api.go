package web

import (
	"net/http"
	"strings"

	"github.com/Crunging/Ludock/internal/api"
	"github.com/Crunging/Ludock/internal/apperr"
	"github.com/Crunging/Ludock/internal/auth"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/history"
	"github.com/Crunging/Ludock/internal/ops"
	"github.com/Crunging/Ludock/internal/web/views"
)

type object map[string]any

// Both clients enter through the same handler, including for streamed files
// and the console. Only the presentation of the result differs.
func (s *Server) endpoint(pattern string, handler http.HandlerFunc) {
	s.mux.HandleFunc(pattern, handler)
	method, path, _ := strings.Cut(pattern, " ")
	s.mux.HandleFunc(method+" "+api.Prefix+strings.TrimPrefix(path, "/fragments"), handler)
}

func isAPI(r *http.Request) bool {
	return strings.HasPrefix(r.URL.Path, api.Prefix+"/")
}

func apiFailure(w http.ResponseWriter, public *apperr.Error) {
	retryAfter(w, public)
	writeJSON(w, public.Status, api.Failure{Error: api.Problem{Code: public.Code, Message: public.Message, RetryAfterMs: public.RetryAfterMs}})
}

// reply answers an API request before the handler constructs an HTML view.
// A rejected command keeps its actual status even if the form would be
// rendered again with inline validation messages.
func (s *Server) reply(w http.ResponseWriter, r *http.Request, data any, err error) bool {
	if !isAPI(r) {
		return false
	}
	if err != nil {
		s.fail(w, r, nil, err)
	} else {
		if data == nil {
			data = object{"ok": true}
		}
		writeJSON(w, http.StatusOK, data)
	}
	return true
}

func (s *Server) adminReply(w http.ResponseWriter, r *http.Request, request *Request, data any) {
	s.reply(w, r, data, s.recheckAdmin(r.Context(), request))
}

func (s *Server) setupStatus(w http.ResponseWriter, r *http.Request) {
	state, err := s.Auth.SetupState(r.Context())
	s.reply(w, r, object{"setupRequired": state.Required, "codeNeeded": state.CodeNeeded}, err)
}

func signedIn(w http.ResponseWriter, r *http.Request, principal *auth.Principal, next string) {
	setSessionCookie(w, r, principal.Token)
	if isAPI(r) {
		writeJSON(w, http.StatusOK, userReply(&principal.User))
		return
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func userReply(user *db.SessionUser) object {
	return object{"id": user.ID, "username": user.Username, "role": user.Role}
}

func accountReply(request *Request, view views.AccountView) object {
	result := userReply(request.User())
	result["twoFactor"] = view.TwoFactor.On
	result["recoveryCodesLeft"] = view.TwoFactor.RecoveryLeft
	sessions := make([]object, 0, len(view.Sessions))
	for _, session := range view.Sessions {
		sessions = append(sessions, object{"id": session.ID, "current": session.Current, "ip": session.IPAddress, "client": session.UserAgent, "createdAt": session.CreatedAt, "expiresAt": session.ExpiresAt, "lastSeenAt": session.LastSeenAt})
	}
	result["sessions"] = sessions
	return result
}

func actorName(a *history.Actor) string {
	if a == nil {
		return ""
	}
	return views.ActorLabel(a)
}

// Never serialize the job itself. The recovery journal and inputs contain
// Docker identifiers, private paths and command text.
func operationReply(job *ops.Job, admin bool) object {
	result := job.Result
	result.CancelledBy = ""
	if !admin {
		result.Reply, result.RestoredRoot, result.RestoredItem, result.LeftOut = "", "", "", ""
		result.BackupID, result.RestoredBackupID, result.SafetyBackupID, result.CheckedCopyID, result.Checksum = "", "", "", "", ""
	}
	return object{"id": job.ID, "serverId": job.ServerID, "kind": job.Kind, "status": job.Status, "phase": job.Phase, "createdAt": job.CreatedAt, "updatedAt": job.UpdatedAt, "problem": job.Error, "result": result}
}

func historyReply(h views.HistoryView) object {
	rows := make([]object, 0, len(h.Operations)+len(h.Entries))
	for _, o := range h.Operations {
		item := operationReply(&ops.Job{ID: o.ID, ServerID: o.ServerID, Kind: o.Kind, Status: o.Status, Phase: o.Phase, CreatedAt: o.CreatedAt, UpdatedAt: o.UpdatedAt, Error: o.Error, Result: o.Result}, h.Admin)
		item["server"], item["actor"], item["canCancel"], item["cancelledBy"] = h.Names[o.ServerID], actorName(o.Actor), h.Cancellable[o.ID], actorName(o.CancelledBy)
		rows = append(rows, item)
	}
	for _, e := range h.Entries {
		summary := h.Summarize(e)
		item := object{"id": e.ID, "actor": summary.Actor, "action": e.Action, "label": summary.Label, "status": e.Status,
			"operationId": e.OperationID, "targetType": e.TargetType, "target": summary.Target, "createdAt": e.CreatedAt, "since": summary.Since, "cancelledBy": summary.CancelledBy}
		if e.TargetType == "user" || e.TargetType == "server" {
			item["targetId"] = e.TargetID
		}
		rows = append(rows, item)
	}
	return object{"items": rows, "next": h.Next}
}
