package jobs

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Crunging/Ludock/internal/helper"
	"github.com/Crunging/Ludock/internal/locks"
	"github.com/Crunging/Ludock/internal/ops"
)

func (f *fixture) itemBackup(t *testing.T) (backupID, rootID string) {
	t.Helper()
	backup := f.run(t, "backup", nil)
	if backup.Status != ops.Succeeded {
		t.Fatalf("%+v", backup)
	}
	row, err := f.jobs.Backups.Get(ctx, f.serverID, backup.Result.BackupID)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(f.data, "world", "level.dat"), []byte("newer"), 0o644)
	os.WriteFile(filepath.Join(f.data, "world", "today.dat"), []byte("today"), 0o644)
	return row.ID, row.Roots[0].ID
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return string(data)
}

func (f *fixture) staged() bool {
	entries, _ := os.ReadDir(f.data)
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".ludock-restore-") {
			return true
		}
	}
	return false
}

// Restoring one file needs no typed name, replaces only it, takes no safety
// backup unless asked, and returns the server to running; a failed swap
// puts the current copy back.
func TestRestoreItem(t *testing.T) {
	t.Parallel()
	f := setup(t)
	link := filepath.Join(f.data, "world", "alias")
	if err := os.Symlink("../missing", link); err != nil {
		t.Fatal(err)
	}
	backupID, rootID := f.itemBackup(t)
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	input := map[string]any{"backupId": backupID, "root": rootID, "item": "world/level.dat"}
	f.mu.Lock()
	f.failStep = helper.RestoreMoveNew
	f.mu.Unlock()
	if failed := f.run(t, "restore", input); failed.Status != ops.Failed || read(t, filepath.Join(f.data, "world", "level.dat")) != "newer" ||
		f.staged() || !f.running() {
		t.Fatalf("%+v", failed)
	}
	f.mu.Lock()
	f.failStep = ""
	f.mu.Unlock()
	restored := f.run(t, "restore", input)
	if restored.Status != ops.Succeeded || restored.Result.SafetyBackupID != "" || f.staged() || !f.running() {
		t.Fatalf("%+v", restored)
	}
	if read(t, filepath.Join(f.data, "world", "level.dat")) != "original" || read(t, filepath.Join(f.data, "world", "today.dat")) != "today" {
		t.Fatal("restored more or less than the chosen file")
	}
	if list, _ := f.jobs.Backups.List(ctx, f.serverID); len(list) != 1 {
		t.Fatal("took a safety backup of everything:", len(list))
	}
	os.WriteFile(filepath.Join(f.data, "world", "level.dat"), []byte("newest"), 0o644)
	input["createBackup"] = true
	backedUp := f.run(t, "restore", input)
	if backedUp.Status != ops.Succeeded || backedUp.Result.SafetyBackupID == "" || backedUp.Result.RestoredItem != "world/level.dat" ||
		f.staged() || !f.running() || read(t, filepath.Join(f.data, "world", "level.dat")) != "original" {
		t.Fatalf("%+v", backedUp)
	}
	safety, err := f.jobs.Backups.Get(ctx, f.serverID, backedUp.Result.SafetyBackupID)
	if err != nil || safety.Reason != "restore" || safety.State != "complete" {
		t.Fatal(safety, err)
	}
	input["item"], input["createBackup"] = "world", false
	if job := f.run(t, "restore", input); job.Status != ops.Succeeded {
		t.Fatal(job.Error)
	}
	if target, err := os.Readlink(link); err != nil || target != "../missing" {
		t.Fatal("folder restore lost its link")
	}
}

// A pending copy can't stand in for two damaged archives. Once the previous
// copy is intact, a check can verify it without stopping the game and a
// restore can use it while the new copy is still pending.
func TestRestoreItemFromPreviousCopy(t *testing.T) {
	t.Parallel()
	f := setup(t)
	id, root := f.itemBackup(t)
	name := id + ".tar"
	original := filepath.Join(f.backupTo, name)
	data, err := os.ReadFile(original)
	if err != nil {
		t.Fatal(err)
	}
	damaged := bytes.Replace(data, []byte("original"), []byte("tampered"), 1)
	previous, pending := filepath.Join(f.backupTo, "previous"), filepath.Join(f.backupTo, "pending")
	for folder, contents := range map[string][]byte{f.backupTo: damaged, previous: damaged, pending: data} {
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, name), contents, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.jobs.DB.Exec("UPDATE backups SET copy_previous=?, copy_destination=?, copy_state='pending' WHERE id=?", previous, pending, id); err != nil {
		t.Fatal(err)
	}
	input := map[string]any{"backupId": id, "root": root, "item": "world/level.dat", WarnInput: true}
	players := f.withPlayers(0)
	started := f.engine.Container(f.game).State.StartedAt
	failed := f.run(t, "restore", input)
	if reads, _ := players.counts(); failed.Status != ops.Failed || !strings.Contains(failed.Error, "checksum") ||
		reads != 0 || !f.running() || f.engine.Container(f.game).State.StartedAt != started || read(t, filepath.Join(f.data, "world", "level.dat")) != "newer" {
		t.Fatalf("%+v, %d player checks", failed, reads)
	}
	if err := os.WriteFile(filepath.Join(previous, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
	checked := f.run(t, ops.KindBackupCheck, map[string]any{"backupId": id})
	if reads, _ := players.counts(); checked.Status != ops.Succeeded || !strings.Contains(checked.Result.Guidance, "second copy") ||
		reads != 0 || !f.running() || f.startedAt() != started || read(t, filepath.Join(f.data, "world", "level.dat")) != "newer" {
		t.Fatalf("%+v, %d player checks", checked, reads)
	}
	restored := f.run(t, "restore", input)
	if restored.Status != ops.Succeeded || !restored.Result.RestoredFromCopy || read(t, filepath.Join(f.data, "world", "level.dat")) != "original" ||
		read(t, filepath.Join(f.data, "world", "today.dat")) != "today" || !f.running() {
		t.Fatalf("%+v", restored)
	}
}

// Forged paths, a path through a symbolic link, and a missing folder are
// refused before the server stops.
func TestRestoreItemRefusesUnsafePaths(t *testing.T) {
	t.Parallel()
	f := setup(t)
	backupID, rootID := f.itemBackup(t)
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "level.dat"), []byte("outside"), 0o644)
	for _, item := range []string{"../escape", "/etc/passwd", "world/../../x", "", "world//level.dat", ".ludock-restore-x/item"} {
		job := f.run(t, "restore", map[string]any{"backupId": backupID, "confirmation": "mc", "root": rootID, "item": item})
		if job.Status != ops.Failed || !strings.Contains(job.Error, "path isn’t allowed") || !f.running() {
			t.Fatalf("%q: %+v", item, job)
		}
	}
	if job := f.run(t, "restore", map[string]any{"backupId": backupID, "confirmation": "mc", "root": "root-9", "item": "world"}); job.Status != ops.Failed {
		t.Fatal("restored into an unknown root")
	}
	if job := f.run(t, "restore", map[string]any{"backupId": backupID, "confirmation": "mc", "root": rootID, "item": "world/missing.dat"}); job.Status != ops.Failed ||
		!strings.Contains(job.Error, "isn’t in this backup") {
		t.Fatalf("%+v", job)
	}
	// The current world folder becomes a link to data outside the root.
	os.RemoveAll(filepath.Join(f.data, "world"))
	os.Symlink(outside, filepath.Join(f.data, "world"))
	job := f.run(t, "restore", map[string]any{"backupId": backupID, "confirmation": "mc", "root": rootID, "item": "world/level.dat"})
	if job.Status != ops.Failed || !strings.Contains(job.Error, "can’t be replaced safely") || !f.running() ||
		read(t, filepath.Join(outside, "level.dat")) != "outside" {
		t.Fatalf("%+v", job)
	}
	os.Remove(filepath.Join(f.data, "world"))
	job = f.run(t, "restore", map[string]any{"backupId": backupID, "confirmation": "mc", "root": rootID, "item": "world/level.dat"})
	if job.Status != ops.Failed || !strings.Contains(job.Error, "no longer exists") || !f.running() {
		t.Fatalf("%+v", job)
	}
}

// A selective restore interrupted after its swap, with the replaced copy
// still staged, is rolled back on startup: the backup's copy is set aside,
// the current copy returns, the stage is removed, the server starts again,
// and Activity says it was undone and where the backup's copy went.
func TestRestoreItemInterrupted(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"replaced"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			f := setup(t)
			backupID, rootID := f.itemBackup(t)
			logical, _ := f.jobs.Identity.Get(ctx, f.serverID)
			f.runner.Stop()
			job, err := f.runner.Enqueue(ctx, nil, ops.EnqueueOptions{ServerID: f.serverID, ActorID: "admin", Kind: "restore",
				BindingRevision: logical.BindingRevision, Input: map[string]any{"backupId": backupID, "confirmation": "mc", "root": rootID, "item": "world/level.dat"}})
			if err != nil {
				t.Fatal(err)
			}
			if err := f.jobs.Docker.Stop(ctx, f.game, nil); err != nil {
				t.Fatal(err)
			}
			stopped, err := f.jobs.Docker.Inspect(ctx, f.game)
			if err != nil {
				t.Fatal(err)
			}
			stage := filepath.Join(f.data, ".ludock-restore-"+job.ID)
			os.MkdirAll(filepath.Join(stage, "new", "world"), 0o700)
			os.MkdirAll(filepath.Join(stage, "old"), 0o700)
			// The backup's copy is live and the current one waits in the stage.
			os.Rename(filepath.Join(f.data, "world", "level.dat"), filepath.Join(stage, "old", "item"))
			os.WriteFile(filepath.Join(f.data, "world", "level.dat"), []byte("original"), 0o644)
			status := "replacing"
			journal, _ := json.Marshal(map[string]any{"status": status, "roots": []map[string]any{
				{"root": map[string]any{"id": rootID, "path": f.data}, "item": "world/level.dat", "phase": phase}}})
			running := true
			recovery, _ := json.Marshal(ops.Recovery{ContainerID: logical.ContainerID, Fingerprint: logical.BindingFingerprint,
				LockKeys: []string{locks.ServerKey(f.serverID)}, InitialRunning: &running, StopStarted: true, StopSettled: true,
				StoppedStartedAt: stopped.State.StartedAt, DataUnsafe: true, Restore: journal})
			if _, err := f.jobs.DB.Exec("UPDATE operations SET status='running',phase='restore_"+status+"',recovery_json=? WHERE id=?", string(recovery), job.ID); err != nil {
				t.Fatal(err)
			}
			if err := f.runner.Start(ctx, nil); err != nil {
				t.Fatal(err)
			}
			recovered, _ := f.runner.Get(ctx, job.ID)
			if recovered.Status != ops.Interrupted || !strings.Contains(recovered.Error, "restarted") ||
				recovered.Result.Guidance != "The restore was undone: the server’s data is as it was. "+asideNote(&ops.Context{Job: recovered})+" Ludock asked Docker to start the server, and it is running." {
				t.Fatalf("%+v", recovered)
			}
			if read(t, filepath.Join(f.data, "world", "level.dat")) != "newer" || read(t, filepath.Join(f.data, "world", "today.dat")) != "today" ||
				read(t, filepath.Join(f.data, helper.SetAsideName(job.ID), "level.dat")) != "original" || f.staged() || !f.running() {
				t.Fatal("recovery did not return the current copy, or didn't keep the backup's", read(t, filepath.Join(f.data, "world", "level.dat")), f.staged(), f.running())
			}
		})
	}
}

// A restore interrupted after its cleanup finished says it had finished.
func TestRestoreInterruptedAfterCleanup(t *testing.T) {
	t.Parallel()
	f := setup(t)
	backupID, rootID := f.itemBackup(t)
	logical, _ := f.jobs.Identity.Get(ctx, f.serverID)
	f.runner.Stop()
	job, err := f.runner.Enqueue(ctx, nil, ops.EnqueueOptions{ServerID: f.serverID, ActorID: "admin", Kind: "restore",
		BindingRevision: logical.BindingRevision, Input: map[string]any{"backupId": backupID, "confirmation": "mc", "root": rootID, "item": "world/level.dat"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.jobs.Docker.Stop(ctx, f.game, nil); err != nil {
		t.Fatal(err)
	}
	stopped, _ := f.jobs.Docker.Inspect(ctx, f.game)
	running := true
	recovery, _ := json.Marshal(ops.Recovery{ContainerID: logical.ContainerID, Fingerprint: logical.BindingFingerprint,
		LockKeys: []string{"server:" + f.serverID}, InitialRunning: &running, StopStarted: true, StopSettled: true,
		StoppedStartedAt: stopped.State.StartedAt, Restore: json.RawMessage(`{"status":"cleaned"}`)})
	if _, err := f.jobs.DB.Exec("UPDATE operations SET status='running',phase='restore_cleaned',recovery_json=? WHERE id=?", string(recovery), job.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.runner.Start(ctx, nil); err != nil {
		t.Fatal(err)
	}
	recovered, _ := f.runner.Get(ctx, job.ID)
	if recovered.Status != ops.Succeeded || recovered.Result.Guidance != "Ludock restarted while this ran, after the restore had finished: what it restored is in place. Ludock asked Docker to start the server, and it is running." || !f.running() {
		t.Fatalf("%+v", recovered)
	}
}
