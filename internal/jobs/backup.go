package jobs

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/backups"
	"github.com/Crunging/Ludock/internal/docker"
	"github.com/Crunging/Ludock/internal/identity"
	"github.com/Crunging/Ludock/internal/locks"
	"github.com/Crunging/Ludock/internal/notify"
	"github.com/Crunging/Ludock/internal/ops"
	"github.com/Crunging/Ludock/internal/servers"
)

// createStoppedBackup writes a backup of a stopped server. The caller holds
// every data and storage lock and owns restoring the running state.
func (j *Jobs) createStoppedBackup(ctx context.Context, server *servers.Context, job *ops.Context) (*backups.Backup, error) {
	if server.Container.FolderProblem != nil {
		return nil, server.Container.FolderProblem
	}
	settings, err := j.Backups.ForBackup(ctx)
	if err != nil {
		return nil, err
	}
	if err := j.Backups.AssertSeparateDestination(ctx, server.Observation, settings); err != nil {
		return nil, err
	}
	if err := j.assertStopped(ctx, server, job); err != nil {
		return nil, err
	}
	bytes := j.Backups.ArchiveBytes
	if settings.MaxBytes > 0 {
		bytes = j.Backups.FoundBytes
	}
	used, kept, err := bytes(ctx)
	if err != nil {
		return nil, err
	}
	if err := j.Backups.Storage.AssertSpace(settings.Destination, settings.ReserveBytes, 0); err != nil {
		return nil, backups.ExplainCapacity(err, kept)
	}
	available, err := backups.Remaining(settings, used, kept)
	if err != nil {
		return nil, err
	}
	id := identity.NewUUID()
	if err := job.Progress("backing_up", func(r *ops.Recovery) {
		r.BackupID, r.BackupDestination, r.BackupComplete = id, settings.Destination, false
	}, nil); err != nil {
		return nil, err
	}
	var data *backups.DataHelper
	recorded := false
	defer func() {
		if data != nil {
			data.Cleanup()
		}
		if err := job.Progress(job.Job.Phase, func(r *ops.Recovery) { r.DataHelperID = "" }, nil); err != nil {
			log.Warn("Could not save a backup helper's removal; recovery will look for it again")
		}
	}()
	copyOnce := func() (*backups.Backup, error) {
		if err := j.dataAuthority(ctx, server, job); err != nil {
			return nil, err
		}
		data, err = j.Backups.Helpers.NewDataHelper(ctx, server, true, job.Job.ID)
		if err != nil {
			return nil, err
		}
		if err := job.Progress("backing_up", func(r *ops.Recovery) { r.DataHelperID = data.Container }, nil); err != nil {
			return nil, err
		}
		var mu sync.Mutex
		var stoppedFailure error
		assertCopy := func() error {
			mu.Lock()
			failure := stoppedFailure
			mu.Unlock()
			if failure != nil {
				return failure
			}
			if err := j.assertStopped(ctx, server, job); err != nil {
				return err
			}
			return j.dataAuthority(ctx, server, job)
		}
		watch, stop := context.WithCancel(ctx)
		watched := make(chan struct{})
		go func() {
			defer close(watched)
			ticker := time.NewTicker(j.poll())
			defer ticker.Stop()
			for {
				select {
				case <-watch.Done():
					return
				case <-ticker.C:
					if err := assertCopy(); err != nil {
						mu.Lock()
						if stoppedFailure == nil {
							stoppedFailure = err
						}
						mu.Unlock()
						// Stop the copy at once; cleanup also runs later.
						data.Cleanup()
						return
					}
				}
			}
		}()
		size, checksum, err := j.Backups.Helpers.WriteSnapshot(ctx, server, data, settings, id, available, assertCopy,
			func() error { return j.dataAuthority(ctx, server, job) })
		err = backups.ExplainCapacity(err, kept)
		stop()
		<-watched
		mu.Lock()
		failure := stoppedFailure
		mu.Unlock()
		if failure != nil {
			return nil, failure
		}
		if err != nil {
			return nil, err
		}
		// WriteSnapshot validated every entry it wrote and hashed the bytes it
		// synced, so the archive is not read again while the server is down;
		// a restore validates it in full before changing data.
		if err := assertCopy(); err != nil {
			return nil, err
		}
		backup := &backups.Backup{ID: id, ServerID: server.Logical.ID, Roots: data.Roots, GameType: server.Container.GameType, Size: size, Checksum: checksum,
			CreatedAt: time.Now().UnixMilli(), State: "complete"}
		if kind := job.Job.Kind; kind == ops.KindRestore || kind == ops.KindUpdate {
			backup.Reason = kind
		}
		if err := j.Backups.Record(ctx, *backup, server.Logical.BindingFingerprint, settings.Destination); err != nil {
			return nil, err
		}
		recorded = true
		// Saved only after the row commits; backupCompleted trusts it.
		if err := job.Progress("backup_complete", func(r *ops.Recovery) { r.BackupComplete = true }, nil); err != nil {
			log.Warn("Could not save a backup's completion marker; its record is already saved")
		}
		source, _ := text(job.Job.Input["backupId"])
		// The backup is complete whatever becomes of older ones, which the next
		// backup tries to remove again.
		if err := j.Backups.Prune(ctx, server.Logical.ID, settings, id, source); err != nil {
			log.Warn("Could not remove every old backup; retrying after the next one")
		}
		return backup, nil
	}
	var backup *backups.Backup
	var since time.Time
	for attempt := 1; ; attempt++ {
		backup, err = copyOnce()
		// A 5xx answer means Docker is there but failing, which copying again
		// won't fix.
		if err == nil || recorded || attempt == 3 || !docker.Unavailable(err) || docker.StatusCode(err) >= 500 || !j.Docker.WaitForDocker(ctx, err, &since) {
			break
		}
		// Docker went away mid-copy. Copy again only once every helper that
		// may still write is gone and the partial archive is removed.
		if data != nil {
			data.Cleanup()
			data = nil
		}
		if cleanupErr := j.removeOperationHelpers(ctx, job); cleanupErr != nil {
			break
		}
		if j.Backups.Storage.RemoveAttempt(settings.Destination, id) != nil {
			break
		}
		if stoppedErr := j.assertStopped(ctx, server, job); stoppedErr != nil {
			err = stoppedErr
			break
		}
	}
	j.Backups.NoteHostMount(server, err)
	if err != nil && !recorded {
		removeErr := j.Backups.Storage.RemoveAttempt(settings.Destination, id)
		// Record an archive that could not be removed as deleting, so Prune and
		// Delete retry it.
		if removeErr != nil {
			if recordErr := j.Backups.RecordDeleting(context.WithoutCancel(ctx), id, server.Logical.ID, server.Logical.BindingFingerprint,
				settings.Destination); recordErr != nil {
				log.Warn("Could not remove or record a failed backup's archive; it may use backup storage until removed")
			}
		}
	}
	return backup, err
}

// assertBackupPossible runs every check a backup can fail without the server
// stopping.
func (j *Jobs) assertBackupPossible(ctx context.Context, server *servers.Context, job *ops.Context) error {
	if err := j.Backups.AssertReady(ctx, server); err != nil {
		return err
	}
	stages, err := j.Backups.AssertOwnMounts(ctx, server, job.Job.ID)
	if err != nil {
		return err
	}
	// Backups leave restore stages out, so the previous data an unfinished
	// restore keeps in one is in no backup; Activity says so. A later check,
	// such as after a warning, replaces an earlier one's finding.
	holder := ""
	if len(stages) > 0 {
		holder = stages[0].Holder()
	}
	if holder == job.Job.Recovery.LeftOut {
		return nil
	}
	return job.Progress(job.Job.Phase, func(r *ops.Recovery) { r.LeftOut = holder }, nil)
}

// backsUpFirst reports work that backs up before its own stop.
func backsUpFirst(job *ops.Context) bool {
	return job.Job.Kind == ops.KindBackup || (job.Job.Kind == ops.KindRestart && job.Job.Input["createBackup"] == true)
}

func (j *Jobs) runBackupCheck(ctx context.Context, job *ops.Context) (*ops.Result, error) {
	return job.WithLocks([]string{locks.ServerKey(job.Job.ServerID), locks.StorageKey}, func() (*ops.Result, error) {
		check := func() error { return j.assertCapability(ctx, job, authz.BackupsRead) }
		if err := check(); err != nil {
			return nil, err
		}
		id, _ := text(job.Job.Input["backupId"])
		backup, err := j.Backups.Get(ctx, job.Job.ServerID, id)
		if err != nil {
			return nil, err
		}
		if err := job.Progress("checking_archive", nil, nil); err != nil {
			return nil, err
		}
		_, _, err = j.Backups.ValidateRestore(backup, "", "", check)
		if denied := check(); denied != nil {
			return nil, denied
		}
		if err != nil {
			return nil, err
		}
		result := &ops.Result{Guidance: "Ludock verified the original archive’s contents and checksum. No files were restored."}
		if backup.FromCopy {
			result.CheckedCopyID = backup.ID
			result.Guidance = "The original is unavailable or damaged. Ludock verified the contents and checksum of the second copy."
		}
		return result, nil
	})
}

func (j *Jobs) runBackup(ctx context.Context, job *ops.Context) (*ops.Result, error) {
	server, err := j.resolve(ctx, job, authz.BackupsCreate, true)
	if err != nil {
		return nil, err
	}
	// The second copy is made once the server is back as it was and its
	// locks are released.
	defer j.Backups.WakeCopies()
	return job.WithLocks(append(slices.Clone(server.LockKeys), locks.StorageKey), func() (result *ops.Result, err error) {
		if err := j.assertCapability(ctx, job, authz.BackupsCreate); err != nil {
			return nil, err
		}
		if err := j.assertBackupPossible(ctx, server, job); err != nil {
			return nil, err
		}
		defer func() {
			if restoreErr := j.restoreInitialState(context.WithoutCancel(ctx), server, job); restoreErr != nil && err == nil {
				err = restoreErr
			}
		}()
		backup, err := func() (*backups.Backup, error) {
			if err := j.stopForBackup(ctx, server, job); err != nil {
				return nil, err
			}
			return j.createStoppedBackup(ctx, server, job)
		}()
		if err != nil {
			// Work cut by shutdown is reported when Ludock starts again.
			if ctx.Err() == nil {
				j.notify(notify.FailedWork, "backup-failed:"+job.Job.ID, server.Container.DisplayName+": backup failed. Its Activity says why.")
			}
			return nil, err
		}
		return withSave(job, &ops.Result{BackupID: backup.ID, Size: backup.Size, Checksum: backup.Checksum}), nil
	})
}

// backupCompleted trusts the completion marker, which is saved only after the
// backup row commits, and otherwise checks the row. A failed lookup counts as
// incomplete, which keeps the server stopped.
func (j *Jobs) backupCompleted(ctx context.Context, job *ops.Context) bool {
	if job.Job.Recovery.BackupComplete {
		return true
	}
	if job.Job.Recovery.BackupID == "" {
		return false
	}
	complete, err := j.Backups.Exists(ctx, job.Job.Recovery.BackupID, true)
	return err == nil && complete
}

func (j *Jobs) removeUnpublished(ctx context.Context, job *ops.Context) error {
	id, destination := job.Job.Recovery.BackupID, job.Job.Recovery.BackupDestination
	if id == "" || destination == "" {
		return nil
	}
	// Only a backup known to have no row is unpublished.
	if recorded, err := j.Backups.Exists(ctx, id, false); err != nil || recorded {
		return err
	}
	return j.Backups.Storage.RemoveAttempt(destination, id)
}

func (j *Jobs) recoverBackup(ctx context.Context, job *ops.Context) error {
	return j.withRecoveryLocks(ctx, job, func(server *servers.Context) error {
		if err := j.removeUnpublished(ctx, job); err != nil {
			return err
		}
		return j.restoreInitialState(ctx, server, job)
	})
}
