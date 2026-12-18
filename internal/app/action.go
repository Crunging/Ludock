package app

import (
	"context"
	"time"

	"github.com/Crunging/Ludock/internal/apperr"
	"github.com/Crunging/Ludock/internal/auth"
	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/servers"
)

// ServerAction is the context of a direct server action. The server ID is a
// logical ID: Docker is reached only through the resolved binding, and the
// resource locks last until Done, after the response and helper cleanup.
type ServerAction struct {
	*servers.Context
	Ctx    context.Context
	assert func() error
	done   func()
}

// Assert rechecks the session, the capability, and the binding.
func (a *ServerAction) Assert() error { return a.assert() }

func (a *ServerAction) Done() { a.done() }

var errRequestClosed = apperr.New("REQUEST_CLOSED", 409, "Request closed")

func (a *App) StartAction(parent context.Context, actor *auth.Principal, serverID string, capability authz.Capability, revision int64) (*ServerAction, error) {
	// Reading files confirms the one container it reads against its saved
	// binding; the page already discovered the fleet a moment before, and a
	// listing per keystroke of the filter should not discover it again.
	resolve := a.Servers.ResolveAuthorized
	if capability == authz.FilesRead {
		resolve = a.Servers.VerifyAuthorized
	}
	resolved, err := resolve(parent, &actor.User, serverID, capability, revision)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancelCause(parent)
	assert := func() error {
		if ctx.Err() != nil {
			if cause := context.Cause(ctx); cause != nil && cause != context.Canceled {
				return cause
			}
			return errRequestClosed
		}
		current, err := a.Auth.Recheck(context.WithoutCancel(ctx), actor)
		if err != nil {
			return err
		}
		if _, err := a.Authz.Assert(context.WithoutCancel(ctx), &current.User, resolved.Logical.ID, capability); err != nil {
			return err
		}
		_, err = a.Identity.ResolveBinding(context.WithoutCancel(ctx), resolved.Logical.ID, resolved.Logical.BindingRevision)
		return err
	}
	if err := assert(); err != nil {
		cancel(nil)
		return nil, err
	}
	release, err := a.Locks.AcquirePreempting(ctx, resolved.LockKeys, nil)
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
	action := &ServerAction{Context: resolved, Ctx: ctx, assert: assert}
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
