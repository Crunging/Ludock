package web

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/Crunging/Ludock/internal/app"
	"github.com/Crunging/Ludock/internal/apperr"
	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/jobs"
	"github.com/Crunging/Ludock/internal/ops"
	"github.com/Crunging/Ludock/internal/servers"
	"github.com/Crunging/Ludock/internal/web/views"
)

func (s *Server) submit(kind string) func(http.ResponseWriter, *http.Request, *Request) {
	return func(w http.ResponseWriter, r *http.Request, request *Request) {
		value := r.PostFormValue
		revision, err := strconv.ParseInt(value("bindingRevision"), 10, 64)
		if err != nil {
			revision = -1
		}
		command := app.Operation{Kind: kind, ServerID: r.PathValue("id"), RequestKey: requestKey(r),
			BindingRevision: revision, ExpectedStopped: value("expectedStopped") == "true", WarnPlayers: value(jobs.WarnInput) == "true",
			CreateBackup: value("createBackup") == "true", ForceRecreate: value("forceRecreate") == "true", Confirmation: value("confirmation"),
			BackupID: value("backupId"), Root: value("root"), Item: value("item"), DataMoved: value(jobs.MovedInput) == "true"}
		if isAPI(r) && r.PostForm.Has("requestKey") && command.RequestKey == "" {
			s.fail(w, r, request, apperr.New("INVALID_REQUEST_KEY", 400, "Use 1–128 letters, digits, dots, underscores or dashes for the request key."))
			return
		}
		if kind == ops.KindUpdate {
			command.Confirmation = value("skipBackupConfirmation")
		}
		if kind == ops.KindBackupCheck {
			command.BackupID = r.PathValue("backup")
		}
		result, err := s.App.Submit(r.Context(), request.Principal, request.Client, command)
		if err != nil {
			if !isAPI(r) && operationConflict(w, r, command, result, err) {
				return
			}
			s.fail(w, r, request, err)
			return
		}
		if isAPI(r) {
			writeJSON(w, http.StatusAccepted, operationReply(result.Job, request.User().Role == db.RoleAdmin))
			return
		}
		switch kind {
		case ops.KindUndoRestore:
			if !fromDetail(r) {
				w.Header().Set("HX-Trigger", "servers-changed")
				render(w, r, http.StatusOK, views.Alert("success", "Undoing the restore of "+result.Name+". Its Activity shows how it goes."))
				return
			}
		case ops.KindStart, ops.KindStop, ops.KindRestart:
			if !fromDetail(r) {
				changed(w)
				return
			}
		}
		followOperation(w, command.ServerID, result.Job)
		changed(w)
	}
}

// Refresh only the controls that made an outdated promise. Keep the conflict
// notice outside any panel that is about to be replaced.
func operationConflict(w http.ResponseWriter, r *http.Request, o app.Operation, result app.Submitted, err error) bool {
	switch {
	case apperr.Is(err, "SERVER_BINDING_CHANGED"):
		switch o.Kind {
		case ops.KindUpdate:
			w.Header().Set("HX-Retarget", "closest #update-panel")
			w.Header().Set("HX-Reswap", "innerHTML")
			render(w, r, http.StatusConflict, views.UpdateChanged(o.ServerID))
			return true
		case ops.KindStop, ops.KindRestart:
			w.Header().Set("HX-Trigger", "servers-changed")
		default:
			w.Header().Set("HX-Retarget", "#detail-status")
			w.Header().Set("HX-Trigger", "servers-changed, actions-changed")
		}
	case apperr.Is(err, "SERVER_STARTED"):
		w.Header().Set("HX-Trigger", "servers-changed")
	case apperr.Is(err, "CONFIRMATION_REQUIRED") && renamed(r, o.Confirmation, result.Name):
		if o.Kind == ops.KindUpdate {
			render(w, r, http.StatusBadRequest, views.Renamed(result.Name, "#skip-backup-confirmation", views.SkipBackupConfirmation(result.Name, result.NoData, false)))
		} else {
			render(w, r, http.StatusBadRequest, views.Renamed(result.Name, "#restore-confirmation", views.RestoreConfirmation(result.Name)))
		}
		return true
	}
	return false
}

func (s *Server) resolveFresh(r *http.Request, request *Request, id string, capability authz.Capability) (*servers.Context, *db.SessionUser, error) {
	return s.App.ResolveFresh(r.Context(), request.Principal, id, capability)
}

// Distinguish a stale confirmation from a typo.
func renamed(r *http.Request, typed, name string) bool {
	shown := r.PostFormValue("shownName")
	return isHTMX(r) && typed != "" && typed == shown && shown != name
}

func (s *Server) playerWarning(ctx context.Context, id string, c servers.Container) views.PlayerWarning {
	// Docker reports running between crashes. The first exit dates the
	// loop, so an older form yields to it and a later recovery wins.
	if s.App.Servers.Restarting(ctx, id, c) {
		return views.PlayerWarning{StateSince: c.DownSince}
	}
	return views.PlayerWarning{Running: c.State == "running", Warn: warnOffer(c), StateSince: c.StateSince}
}

// The job checks who is online when it runs.
func warnOffer(container servers.Container) bool {
	return container.State == "running" && jobs.CanWarn(container)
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

func followOperation(w http.ResponseWriter, serverID string, job *ops.Job) {
	showInPage(w, views.OperationPath(serverID, job.Kind, job.ID))
}

func showInPage(w http.ResponseWriter, path string) {
	var location strings.Builder
	encoder := json.NewEncoder(&location)
	encoder.SetEscapeHTML(false)
	encoder.Encode(map[string]string{"path": path, "target": "#detail-body", "select": "#detail-body", "swap": "outerHTML"})
	w.Header().Set("HX-Location", strings.TrimSpace(location.String()))
}

// The empty response clears the action error while server lists refresh.
func changed(w http.ResponseWriter) {
	w.Header().Set("HX-Trigger", "servers-changed")
	html(w)
	w.WriteHeader(http.StatusOK)
}

func fromDetail(r *http.Request) bool { return htmxTarget(r) == "detail-status" }
