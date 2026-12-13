package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/Crunging/Ludock/internal/apperr"
	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/jobs"
	"github.com/Crunging/Ludock/internal/ops"
	"github.com/Crunging/Ludock/internal/servers"
	"github.com/Crunging/Ludock/internal/web/views"
)

func (s *Server) queueLifecycle(kind string) func(http.ResponseWriter, *http.Request, *Request) {
	return func(w http.ResponseWriter, r *http.Request, request *Request) {
		capability := authz.Capability("server." + kind)
		createBackup := kind == ops.KindRestart && r.PostFormValue("createBackup") == "true"
		resolved, user, err := s.resolveFresh(r, request, r.PathValue("id"), capability)
		// Refused before the backup checks, whose refusals would mislead.
		if err == nil {
			err = resolved.Container.Refusal(kind)
		}
		if err == nil && servers.StopsServer(kind) && bindingChanged(r, resolved) {
			w.Header().Set("HX-Trigger", "servers-changed")
			err = errServerChanged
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

func (s *Server) resolveFresh(r *http.Request, request *Request, id string, capability authz.Capability) (*servers.Context, *db.SessionUser, error) {
	resolved, err := s.App.Servers.ResolveAuthorized(r.Context(), request.User(), id, capability, -1)
	if err != nil {
		return nil, nil, err
	}
	current, err := s.App.Auth.Recheck(r.Context(), request.Principal)
	if err != nil {
		return nil, nil, err
	}
	if _, err := s.App.Authz.Assert(r.Context(), &current.User, id, capability); err != nil {
		return nil, nil, err
	}
	return resolved, &current.User, nil
}

var errServerChanged = apperr.New("SERVER_BINDING_CHANGED", http.StatusConflict, "The server changed in Docker or this page is out of date. Check the server and try again.")

// A missing revision from an older page counts as a change.
func bindingChanged(r *http.Request, resolved *servers.Context) bool {
	return r.PostFormValue("bindingRevision") != strconv.FormatInt(resolved.Logical.BindingRevision, 10)
}

func (s *Server) confirmedServer(w http.ResponseWriter, r *http.Request, request *Request, capability authz.Capability) (*servers.Context, *db.SessionUser) {
	id := r.PathValue("id")
	resolved, user, err := s.resolveFresh(r, request, id, capability)
	if err != nil {
		s.fail(w, r, request, err)
		return nil, nil
	}
	// If the replacement is running, confirming the old form again can't help.
	updating := capability == authz.ServerUpdate || capability == authz.ServerRecreate
	if updating && bindingChanged(r, resolved) {
		// A newer panel may already be open when this response arrives.
		w.Header().Set("HX-Retarget", "closest #update-panel")
		w.Header().Set("HX-Reswap", "innerHTML")
		render(w, r, http.StatusConflict, views.UpdateChanged(id))
		return nil, nil
	}
	// A confirmation shown while the game was stopped didn't mention disconnecting players.
	if r.PostFormValue("expectedStopped") == "true" && !bindingChanged(r, resolved) && s.playerWarning(r.Context(), id, resolved.Container).Running {
		w.Header().Set("HX-Trigger", "servers-changed")
		s.fail(w, r, request, apperr.New("SERVER_STARTED", http.StatusConflict, "The server is running now. Confirm again if you’re ready to disconnect anyone playing."))
		return nil, nil
	}
	return resolved, user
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

func warnRequested(r *http.Request, container servers.Container) bool {
	return r.PostFormValue(jobs.WarnInput) == "true" && warnOffer(container)
}

func (s *Server) enqueue(w http.ResponseWriter, r *http.Request, request *Request, resolved *servers.Context, user *db.SessionUser,
	kind string, input map[string]any) {
	if (kind == ops.KindBackup || kind == ops.KindRestore) && bindingChanged(r, resolved) {
		// Keep the error outside the panel that replaces the stale controls.
		w.Header().Set("HX-Retarget", "#detail-status")
		w.Header().Set("HX-Trigger", "servers-changed, actions-changed")
		s.fail(w, r, request, errServerChanged)
		return
	}
	job, err := s.queue(r, request, resolved, user, kind, input)
	if err != nil {
		s.fail(w, r, request, err)
		return
	}
	followOperation(w, resolved.Logical.ID, job)
	changed(w)
}

func (s *Server) queue(r *http.Request, request *Request, resolved *servers.Context, user *db.SessionUser,
	kind string, input map[string]any) (*ops.Job, error) {
	if err := resolved.Container.Refusal(kind); err != nil {
		return nil, err
	}
	options := ops.EnqueueOptions{ServerID: resolved.Logical.ID, ActorID: user.ID, Kind: kind,
		BindingRevision: resolved.Logical.BindingRevision, Input: input, IdempotencyKey: requestKey(r)}
	// Check the exact session when enqueuing. The runner only knows the account.
	capabilities := jobs.StartCapabilities(&ops.Job{Kind: kind, Input: input})
	var job *ops.Job
	write := func(tx *sql.Tx) error {
		err := s.App.Authz.AssertIn(r.Context(), tx, user.ID, request.Principal.TokenHash, resolved.Logical.ID, capabilities...)
		if err == nil {
			job, err = s.App.Runner.Enqueue(r.Context(), tx, options)
		}
		return err
	}
	var err error
	if kind == ops.KindBackupCheck || kind == ops.KindRestore || kind == ops.KindUpdate || kind == ops.KindUndoRestore {
		err = s.App.DB.AdminMutation(r.Context(), user.ID, request.Principal.TokenHash, db.Now(), write)
	} else {
		err = s.App.DB.Tx(r.Context(), write)
	}
	if err != nil {
		return nil, authz.AdminMutationError(err)
	}
	s.App.DB.PruneAuditIfNeeded(r.Context())
	s.App.Runner.Wake()
	return job, nil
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
