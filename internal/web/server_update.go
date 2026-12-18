package web

import (
	"cmp"
	"context"
	"database/sql"
	"net/http"
	"time"

	"github.com/Crunging/Ludock/internal/apperr"
	"github.com/Crunging/Ludock/internal/auth"
	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/games"
	"github.com/Crunging/Ludock/internal/ops"
	"github.com/Crunging/Ludock/internal/servers"
	"github.com/Crunging/Ludock/internal/update"
	"github.com/Crunging/Ludock/internal/web/views"
)

func (s *Server) updatePanel(w http.ResponseWriter, r *http.Request, request *Request) {
	id := r.PathValue("id")
	capability := authz.ServerUpdate
	// Refresh first so the name and backup choices come from the same
	// container as the image on the form.
	resolved, _, err := s.resolveFresh(r, request, id, capability)
	d, detailErr := s.detail(r, request, id, "update", servers.SnapshotOptions{})
	if detailErr != nil {
		s.fail(w, r, request, detailErr)
		return
	}
	view := &d.Row.Server
	u := views.UpdateView{ServerID: id, ServerName: view.DisplayName, CanBackup: canBeBackedUp(view) && can(view, authz.BackupsCreate) && !d.UndoBlocked,
		NoData: view.NoDataFolders && view.FolderProblem == nil, BackupBlocked: view.BackupProblem != nil,
		DataActions: d.DataActions, Recreate: r.URL.Query().Get("recreate") == "1",
		DeletedOnStop: view.Refuses(ops.KindUpdate), Removed: d.Removed, UnrecognizedImage: view.UnrecognizedImage}
	if err == nil && view.BindingRevision == resolved.Logical.BindingRevision {
		result := s.App.Updates.Capability(r.Context(), resolved, func() bool {
			if s.App.Locks.ServerBusy(id) {
				return true
			}
			snapshot, err := s.App.Servers.Summary(r.Context(), request.User(), id)
			return err != nil || snapshot.Server.ActiveOperation != nil
		})
		result.UpdatesOnStart = result.UpdatesOnStart && !resolved.Container.Refuses(ops.KindRestart)
		if _, err = s.recheckAdminCapability(r, request, id, capability); err == nil {
			u.Capability = &result
			u.BindingRevision = resolved.Logical.BindingRevision
			u.PlayerWarning = s.playerWarning(r.Context(), id, resolved.Container)
			u.ChecksOff = !s.App.Checks.Enabled(r.Context())
			u.Check = s.App.Checks.Status(r.Context(), id, resolved.Container.ID)
		}
	}
	if err != nil {
		if public, ok := apperr.As(err); ok && (public.Status == http.StatusUnauthorized || authz.Hidden(err)) {
			s.fail(w, r, request, err)
			return
		}
	}
	if s.reply(w, r, updateReply(u), err) {
		return
	}
	render(w, r, http.StatusOK, views.UpdatePanel(u))
}

func (s *Server) checkImage(w http.ResponseWriter, r *http.Request, request *Request) {
	id := r.PathValue("id")
	resolved, _, err := s.resolveFresh(r, request, id, authz.ServerUpdate)
	if err == nil {
		err = s.recheckAdmin(r.Context(), request)
	}
	if err != nil {
		s.fail(w, r, request, err)
		return
	}
	capability := &update.Capability{}
	if integration := games.ImageIntegration(resolved.Container.Image); integration != nil {
		capability.UpdatesOnStart = integration.UpdatesOnStart
	}
	u := views.UpdateView{ServerID: id, ChecksOff: !s.App.Checks.Enabled(r.Context()), Capability: capability}
	if !u.ChecksOff {
		ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
		var refused error
		u.Check = s.App.Checks.CheckNow(ctx, id, resolved.Container, func() error {
			refused = s.App.DB.Tx(ctx, func(tx *sql.Tx) error {
				return s.App.Authz.AssertIn(ctx, tx, request.User().ID, request.Principal.TokenHash, id, authz.ServerUpdate)
			})
			return refused
		})
		cancel()
		// The admin can lose access while waiting for another check.
		if err := cmp.Or(refused, s.recheckAdmin(r.Context(), request)); err != nil {
			s.fail(w, r, request, err)
			return
		}
		u.ChecksOff = !s.App.Checks.Enabled(r.Context())
	}
	if s.reply(w, r, updateReply(u), nil) {
		return
	}
	// A current image folds the update form away.
	w.Header().Set("HX-Trigger", "image-checked")
	render(w, r, http.StatusOK, views.ImageCheck(u))
}

func (s *Server) recheckAdminCapability(r *http.Request, request *Request, id string, capability authz.Capability) (*db.SessionUser, error) {
	current, err := s.App.Auth.Recheck(r.Context(), request.Principal)
	if err != nil {
		return nil, err
	}
	if err := auth.RequireAdmin(current); err != nil {
		return nil, err
	}
	if _, err := s.App.Authz.Assert(r.Context(), &current.User, id, capability); err != nil {
		return nil, err
	}
	return &current.User, nil
}
