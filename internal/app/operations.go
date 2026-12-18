package app

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"slices"

	"github.com/Crunging/Ludock/internal/apperr"
	"github.com/Crunging/Ludock/internal/auth"
	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/backups"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/jobs"
	"github.com/Crunging/Ludock/internal/ops"
	"github.com/Crunging/Ludock/internal/servers"
)

// Operation is a user's request. Only the application constructs persisted
// job inputs, including evidence of confirmation and the resolved binding.
type Operation struct {
	Kind, ServerID, RequestKey                 string
	BindingRevision                            int64
	ExpectedStopped, WarnPlayers, CreateBackup bool
	BackupID, Root, Item                       string
	DataMoved, ForceRecreate                   bool
	Confirmation                               string
}

func (o Operation) options(actor string) ops.EnqueueOptions {
	input := map[string]any{}
	opts := ops.EnqueueOptions{ServerID: o.ServerID, ActorID: actor, Kind: o.Kind, IdempotencyKey: o.RequestKey, Input: input}
	if o.RequestKey != "" {
		// The client observes these again on retry, often after the first
		// request has stopped or replaced the game.
		o.ExpectedStopped, o.BindingRevision = false, 0
		o.RequestKey = ""
		data, _ := json.Marshal(o)
		sum := sha256.Sum256(data)
		input[ops.RequestHash] = hex.EncodeToString(sum[:])
	}
	return opts
}

// Submitted keeps the target that was actually checked, even on a stale
// confirmation. Clients must not silently repeat a request against a new one.
type Submitted struct {
	Job    *ops.Job
	Name   string
	NoData bool
}

func (a *App) ResolveFresh(ctx context.Context, actor *auth.Principal, id string, capability authz.Capability) (*servers.Context, *db.SessionUser, error) {
	resolved, err := a.Servers.ResolveAuthorized(ctx, &actor.User, id, capability, -1)
	if err != nil {
		return nil, nil, err
	}
	current, err := a.Auth.Recheck(ctx, actor)
	if err != nil {
		return nil, nil, err
	}
	if _, err := a.Authz.Assert(ctx, &current.User, id, capability); err != nil {
		return nil, nil, err
	}
	return resolved, &current.User, nil
}

func (o Operation) capability() authz.Capability {
	switch o.Kind {
	case ops.KindStart:
		return authz.ServerStart
	case ops.KindStop:
		return authz.ServerStop
	case ops.KindRestart:
		return authz.ServerRestart
	case ops.KindBackup:
		return authz.BackupsCreate
	case ops.KindRestore, ops.KindUndoRestore:
		return authz.BackupsRestore
	case ops.KindUpdate:
		if o.ForceRecreate {
			return authz.ServerRecreate
		}
		return authz.ServerUpdate
	}
	return ""
}

func (a *App) Submit(ctx context.Context, actor *auth.Principal, client auth.Client, o Operation) (Submitted, error) {
	var result Submitted
	id := o.ServerID
	opts := o.options(actor.User.ID)
	input := opts.Input
	// Checking a saved archive still works after its container disappears.
	if o.Kind == ops.KindBackupCheck {
		logical, err := a.Authz.Assert(ctx, &actor.User, id, authz.BackupsRead)
		if err != nil {
			return result, err
		}
		if result.Job, err = opts.Previous(ctx, a.DB); result.Job != nil || err != nil {
			return result, err
		}
		backup, err := a.Backups.Get(ctx, id, o.BackupID)
		if err != nil {
			return result, err
		}
		input["backupId"], input["backupCreatedAt"] = backup.ID, backup.CreatedAt
		opts.BindingRevision = logical.BindingRevision
		result.Job, err = a.enqueue(ctx, actor, opts)
		return result, err
	}
	capability := o.capability()
	if capability == "" {
		return result, apperr.New("INVALID_OPERATION", 400, "Unknown server action.")
	}
	resolved, user, err := a.ResolveFresh(ctx, actor, id, capability)
	if err != nil {
		return result, err
	}
	c := resolved.Container
	result.Name, result.NoData = c.DisplayName, len(c.FileRoots) == 0
	if o.Kind == ops.KindRestart && o.CreateBackup {
		if _, err = a.Authz.Assert(ctx, user, id, authz.BackupsCreate); err != nil {
			return result, err
		}
	}
	if result.Job, err = opts.Previous(ctx, a.DB); result.Job != nil || err != nil {
		return result, err
	}
	if err = c.Refusal(o.Kind); err != nil {
		return result, err
	}
	if o.Kind != ops.KindStart && o.Kind != ops.KindUndoRestore && o.BindingRevision != resolved.Logical.BindingRevision {
		return result, apperr.New("SERVER_BINDING_CHANGED", 409, "The server changed in Docker or this page is out of date. Check the server and try again.")
	}
	// A confirmation on a stopped game didn't mention disconnecting players.
	if o.ExpectedStopped && c.State == "running" && !a.Servers.Restarting(ctx, id, c) {
		return result, apperr.New("SERVER_STARTED", 409, "The server is running now. Confirm again if you’re ready to disconnect anyone playing.")
	}
	if (o.WarnPlayers || o.Kind == ops.KindUndoRestore) && c.State == "running" && jobs.CanWarn(c) && o.Kind != ops.KindStart {
		input[jobs.WarnInput] = true
	}
	switch o.Kind {
	case ops.KindRestart:
		if o.CreateBackup {
			if err = jobs.AssertRunningForBackupRestart(c.State); err != nil {
				return result, err
			}
			input["createBackup"] = true
		}
	case ops.KindRestore:
		if err := a.restoreInput(ctx, resolved, o, input); err != nil {
			return result, err
		}
	case ops.KindUpdate:
		if !o.CreateBackup && o.Confirmation != c.DisplayName {
			return result, apperr.New("CONFIRMATION_REQUIRED", 400, "Type the server name to confirm skipping backup")
		}
	}
	if o.Kind == ops.KindBackup || ((o.Kind == ops.KindRestart || o.Kind == ops.KindUpdate) && o.CreateBackup) {
		if problem := a.Backups.KnownProblem(id, resolved.Logical.BindingRevision, &c); problem != nil {
			return result, problem
		}
	}
	if o.Kind == ops.KindUpdate {
		if _, err = a.Updates.Check(ctx, resolved); err != nil {
			return result, err
		}
		current, err := a.Auth.Recheck(ctx, actor)
		if err != nil {
			return result, err
		}
		if err = auth.RequireAdmin(current); err != nil {
			return result, err
		}
		if _, err = a.Authz.Assert(ctx, &current.User, id, capability); err != nil {
			return result, err
		}
		update := map[string]any{"createBackup": o.CreateBackup, "forceRecreate": o.ForceRecreate}
		if err = a.DB.WriteAudit(context.WithoutCancel(ctx), nil, db.AuditEntry{UserID: actor.User.ID, IPAddress: client.IP, Action: "server.update.confirmed", TargetType: "server", TargetID: id, Details: update}); err != nil {
			log.Error("Could not record update confirmation")
		}
		if !o.CreateBackup {
			update["skipBackupConfirmation"] = o.Confirmation
			input[jobs.ConfirmedInput] = true
		}
		input["request"] = update
	}
	opts.BindingRevision = resolved.Logical.BindingRevision
	result.Job, err = a.enqueue(ctx, actor, opts)
	return result, err
}

func (a *App) restoreInput(ctx context.Context, resolved *servers.Context, o Operation, input map[string]any) error {
	backup, err := a.Backups.Get(ctx, o.ServerID, o.BackupID)
	if err != nil {
		return err
	}
	selective := o.Root != "" || o.Item != ""
	if selective {
		if clean, err := backups.CleanPath(o.Item); err != nil || clean == "" || !slices.ContainsFunc(backup.Roots, func(r backups.Root) bool { return r.ID == o.Root }) {
			return apperr.New("UNSAFE_PATH", 400, "That path isn’t allowed.")
		}
		input["root"], input["item"] = o.Root, o.Item
	}
	problem := a.Backups.KnownProblem(o.ServerID, resolved.Logical.BindingRevision, &resolved.Container)
	if problem != nil && problem != backups.ErrNoRoots && (!selective || o.CreateBackup || problem != resolved.Container.FolderProblem) {
		return problem
	}
	fit := backups.FitFor(backup, resolved)
	if fit.Refusal != "" {
		return apperr.New("BACKUP_FOLDERS_DIFFER", 409, fit.Refusal)
	}
	if fit.Moved {
		if !o.DataMoved {
			return apperr.New("CONFIRMATION_REQUIRED", 400, "This backup was taken when the server’s data lived somewhere else. Reload the page and confirm the restore again.")
		}
		input[jobs.MovedInput] = true
	}
	if !selective {
		if o.Confirmation != resolved.Container.DisplayName {
			return apperr.New("CONFIRMATION_REQUIRED", 400, "Type the server name to confirm the restore")
		}
		input["confirmation"], input[jobs.ConfirmedInput] = o.Confirmation, true
	} else if o.CreateBackup {
		input["createBackup"] = true
	}
	input["backupId"] = o.BackupID
	return nil
}

func (a *App) enqueue(ctx context.Context, actor *auth.Principal, o ops.EnqueueOptions) (*ops.Job, error) {
	// Check the exact session in the insert transaction. Once accepted,
	// the runner owns the operation, even if the caller disconnects.
	caps := jobs.StartCapabilities(&ops.Job{Kind: o.Kind, Input: o.Input})
	var job *ops.Job
	write := func(tx *sql.Tx) error {
		if err := a.Authz.AssertIn(ctx, tx, actor.User.ID, actor.TokenHash, o.ServerID, caps...); err != nil {
			return err
		}
		var err error
		job, err = a.Runner.Enqueue(ctx, tx, o)
		return err
	}
	var err error
	switch o.Kind {
	case ops.KindBackupCheck, ops.KindRestore, ops.KindUpdate, ops.KindUndoRestore:
		err = a.DB.AdminMutation(ctx, actor.User.ID, actor.TokenHash, db.Now(), write)
	default:
		err = a.DB.Tx(ctx, write)
	}
	if err != nil {
		return nil, authz.AdminMutationError(err)
	}
	a.DB.PruneAuditIfNeeded(ctx)
	a.Runner.Wake()
	return job, nil
}
