package web

import (
	"context"
	"net/http"
	"time"

	"github.com/Crunging/Ludock/internal/apperr"
	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/servers"
)

// serverAction is the context of a direct server action. The URL ID is a
// logical ID: Docker is reached only through the resolved binding, and the
// resource locks last until Done, after the response and helper cleanup.
type serverAction struct {
	*servers.Context
	Ctx    context.Context
	cancel context.CancelCauseFunc
	assert func() error
	done   func()
}

// Assert rechecks the session, the capability, and the binding.
func (a *serverAction) Assert() error { return a.assert() }

func (a *serverAction) Done() { a.done() }

var errRequestClosed = apperr.New("REQUEST_CLOSED", 409, "Request closed")

func (s *Server) startAction(r *http.Request, request *Request, serverID string, capability authz.Capability) (*serverAction, error) {
	return s.startActionAtRevision(r, request, serverID, capability, -1)
}

func (s *Server) startActionAtRevision(r *http.Request, request *Request, serverID string, capability authz.Capability, revision int64) (*serverAction, error) {
	app := s.App
	// Reading files confirms the one container it reads against its saved
	// binding; the page already discovered the fleet a moment before, and a
	// listing per keystroke of the filter should not discover it again.
	resolve := app.Servers.ResolveAuthorized
	if capability == authz.FilesRead {
		resolve = app.Servers.VerifyAuthorized
	}
	resolved, err := resolve(r.Context(), request.User(), serverID, capability, revision)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancelCause(r.Context())
	assert := func() error {
		if ctx.Err() != nil {
			if cause := context.Cause(ctx); cause != nil && cause != context.Canceled {
				return cause
			}
			return errRequestClosed
		}
		current, err := app.Auth.Recheck(context.WithoutCancel(ctx), request.Principal)
		if err != nil {
			return err
		}
		if _, err := app.Authz.Assert(context.WithoutCancel(ctx), &current.User, resolved.Logical.ID, capability); err != nil {
			return err
		}
		_, err = app.Identity.ResolveBinding(context.WithoutCancel(ctx), resolved.Logical.ID, resolved.Logical.BindingRevision)
		return err
	}
	if err := assert(); err != nil {
		cancel(nil)
		return nil, err
	}
	release, err := app.Locks.AcquirePreempting(ctx, resolved.LockKeys, nil)
	if err != nil {
		cancel(nil)
		return nil, err
	}
	stop := make(chan struct{})
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := assert(); err != nil {
					cancel(err)
					return
				}
			}
		}
	}()
	action := &serverAction{Context: resolved, Ctx: ctx, cancel: cancel, assert: assert}
	finished := false
	action.done = func() {
		if finished {
			return
		}
		finished = true
		close(stop)
		release()
		cancel(nil)
	}
	return action, nil
}
