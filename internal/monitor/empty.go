package monitor

import (
	"context"
	"database/sql"
	"time"

	"github.com/Crunging/Ludock/internal/apperr"
	"github.com/Crunging/Ludock/internal/identity"
	"github.com/Crunging/Ludock/internal/locks"
	"github.com/Crunging/Ludock/internal/ops"
	"github.com/Crunging/Ludock/internal/servers"
)

func EmptyStopOffered(container servers.Container) bool {
	return container.Query != nil && !container.Refuses(ops.KindStop)
}

// EmptyStopAt is the earliest a server can stop unless someone joins. A fresh
// count still has to confirm it stayed empty that long.
func (s *Service) EmptyStopAt(server *servers.View, a *Availability, now int64) int64 {
	if !a.Policy.StopEmpty || s.Players == nil || !EmptyStopOffered(server.Container) || server.SharingPaused ||
		server.Health == "starting" || server.Health == "unhealthy" ||
		s.suppressed(server.ID, a.Policy, a.State.SuppressedUntil, now, server.ActiveOperation != nil) {
		return 0
	}
	since := s.Players.Get(server.ID, server.Container).EmptySince(now)
	if since == 0 {
		return 0
	}
	return since + int64(a.Policy.EmptyMinutes)*time.Minute.Milliseconds()
}

func (s *Service) stopEmpty(ctx context.Context, server identity.Server, container servers.Container, r *row, policy Policy, now int64) {
	if s.Players == nil || s.Runner == nil {
		return
	}
	since, through := s.Players.EmptySince(server.ID, container, now)
	if since == 0 || through-since < int64(policy.EmptyMinutes)*time.Minute.Milliseconds() {
		return
	}
	// The startup fence and a person holding the server both take
	// precedence over queueing an automatic stop.
	if s.Locks != nil {
		release, err := s.Locks.Acquire([]string{locks.ServerKey(server.ID)}, nil)
		if err != nil {
			return
		}
		defer release()
	}
	err := s.DB.Tx(ctx, func(tx *sql.Tx) error {
		var same bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM availability WHERE server_id=? AND policy_json=? AND "+asRead+")",
			append([]any{server.ID, r.policy}, r.asRead()...)...).Scan(&same); err != nil || !same {
			return err
		}
		_, err := s.Runner.Enqueue(ctx, tx, ops.EnqueueOptions{ServerID: server.ID, ActorID: ops.EmptyStopActor, Kind: ops.KindStop,
			BindingRevision: server.BindingRevision, Input: map[string]any{"run": container.StateSince, "emptySince": since, "emptyMinutes": policy.EmptyMinutes}})
		return err
	})
	if err == nil {
		s.Runner.Wake()
	} else if !apperr.Is(err, "OPERATION_CONFLICT") {
		log.Warn("Could not queue an empty server's stop")
	}
}

// StoppedEmpty matches the run Docker says exited, including after Ludock
// restarts or someone starts and stops the container between monitor checks.
func (s *Service) StoppedEmpty(ctx context.Context, serverID string, container servers.Container, revision int64) (bool, error) {
	if container.Exit == nil || container.Exit.Started == 0 {
		return false, nil
	}
	var stopped bool
	err := s.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM operations WHERE server_id=? AND actor_id=? AND kind='stop'
		AND json_extract(recovery_json,'$.stopSettled')=1 AND binding_revision=? AND json_extract(recovery_json,'$.containerId')=?
		AND json_extract(recovery_json,'$.stopInitialStartedAt')=?)`, serverID, ops.EmptyStopActor, revision, container.ID,
		container.Exit.Started).Scan(&stopped)
	return stopped, err
}
