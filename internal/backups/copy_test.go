package backups

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Crunging/Ludock/internal/apperr"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/db/dbtest"
	"github.com/Crunging/Ludock/internal/docker"
	"github.com/Crunging/Ludock/internal/docker/fakedocker"
	"github.com/Crunging/Ludock/internal/identity"
	"github.com/Crunging/Ludock/internal/locks"
	"github.com/Crunging/Ludock/internal/mountinfo"
	"github.com/Crunging/Ludock/internal/self"
)

type copyFixture struct {
	s                 *Service
	main, copies      string
	other             string // a third approved folder
	serverID, binding string
	settings          Settings
	failures          []string
	engine            *fakedocker.Engine
}

// newCopyFixture has a backup folder and two other folders, all mounted into
// Ludock's container, with settings that copy to the first of the others.
func newCopyFixture(t *testing.T) *copyFixture {
	t.Helper()
	d := dbtest.Open(t)
	store := &identity.Store{DB: d}
	list, err := store.Reconcile(ctx, []identity.Observation{{ContainerID: "mc", Name: "mc", DisplayName: "Minecraft", GameType: "minecraft"}}, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	f := &copyFixture{main: filepath.Join(base, "backups"), copies: filepath.Join(base, "copies"), other: filepath.Join(base, "other"),
		serverID: list[0].ID, binding: list[0].BindingFingerprint}
	for _, folder := range []string{f.main, f.copies, f.other} {
		os.Mkdir(folder, 0o755)
	}
	engine, err := fakedocker.Start(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { engine.Close() })
	f.engine = engine
	engine.AddContainer(fakedocker.GameOptions{ID: "ludock", Name: "ludock", Image: image, Running: true, Mounts: []docker.MountPoint{
		{Type: "bind", Source: f.main, Destination: f.main, RW: true}, {Type: "bind", Source: f.copies, Destination: f.copies, RW: true},
		{Type: "bind", Source: f.other, Destination: f.other, RW: true}}})
	client := docker.New(engine.Socket)
	f.s = &Service{DB: d, Docker: client, Storage: &Storage{Roots: []string{f.main, f.copies, f.other}, Own: self.New(client, "ludock")}, Locks: locks.New()}
	f.s.CopyFailed = func(_ context.Context, _ *sql.Tx, _, _, problem string) error {
		f.failures = append(f.failures, problem)
		return nil
	}
	f.settings = Settings{Destination: f.main, CopyTo: f.copies}
	if _, err := d.Exec(`INSERT INTO settings(key,value_json) VALUES('backups',?)`,
		`{"destination":"`+f.main+`","maxBytes":0,"reserveBytes":0,"copyTo":"`+f.copies+`"}`); err != nil {
		t.Fatal(err)
	}
	return f
}

// Cache the mounts before entering synctest. An idle Docker connection
// inside the test would prevent its clock from advancing.
func (f *copyFixture) withVirtualTime(t *testing.T, run func(*testing.T)) {
	t.Helper()
	if _, err := f.s.Storage.Own.Read(ctx); err != nil {
		t.Fatal(err)
	}
	// A stalled call can still read the hook until synctest joins its goroutine.
	defer func() { testHook = nil }()
	synctest.Test(t, run)
}

// add records a backup whose archive holds content.
func (f *copyFixture) add(t *testing.T, content string, createdAt int64) Backup {
	t.Helper()
	sum := sha256.Sum256([]byte(content))
	backup := Backup{ID: identity.NewUUID(), ServerID: f.serverID, CreatedAt: createdAt, State: "complete",
		Size: int64(len(content)), Checksum: hex.EncodeToString(sum[:])}
	if err := os.WriteFile(filepath.Join(f.main, backup.ID+".tar"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Record(ctx, backup, f.binding, f.main); err != nil {
		t.Fatal(err)
	}
	return backup
}

func (f *copyFixture) retarget(folder string) error {
	return f.s.DB.Tx(ctx, func(tx *sql.Tx) error {
		return retarget(ctx, tx, Settings{Destination: f.main, CopyTo: folder})
	})
}

func (f *copyFixture) row(t *testing.T, id string) (state string, attempts int, nextAt int64, problem string) {
	t.Helper()
	if err := f.s.DB.QueryRow("SELECT copy_state,copy_attempts,copy_next_at,copy_error FROM backups WHERE id=?", id).
		Scan(&state, &attempts, &nextAt, &problem); err != nil {
		t.Fatal(err)
	}
	return state, attempts, nextAt, problem
}

// due makes every waiting copy due now, as if its backoff had passed.
func (f *copyFixture) due(t *testing.T) {
	t.Helper()
	if _, err := f.s.DB.Exec("UPDATE backups SET copy_next_at=0"); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// Ludock restarted during a copy: the attempt was counted and a partial file
// was left. The new process waits out the backoff, then replaces the partial
// with a verified copy dated as its backup, and makes it only once.
func TestCopyResumesAfterRestart(t *testing.T) {
	f := newCopyFixture(t)
	backup := f.add(t, "world data", time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC).UnixMilli())
	partial := filepath.Join(f.copies, backup.ID+".tar.1a2b3c4d.partial")
	os.WriteFile(partial, []byte("world"), 0o600)
	f.s.DB.Exec("UPDATE backups SET copy_attempts=1, copy_next_at=? WHERE id=?", time.Now().Add(time.Minute).UnixMilli(), backup.ID)

	restarted := &Service{DB: f.s.DB, Docker: f.s.Docker, Storage: &Storage{Roots: f.s.Storage.Roots, Own: self.New(f.s.Docker, "ludock")},
		Locks: locks.New()}
	if err := restarted.CopyDue(ctx); err != nil {
		t.Fatal(err)
	}
	if state, attempts, _, _ := f.row(t, backup.ID); state != "pending" || attempts != 1 {
		t.Fatal("copied before the interrupted attempt's backoff", state, attempts)
	}
	f.due(t)
	if err := restarted.CopyDue(ctx); err != nil {
		t.Fatal(err)
	}
	state, attempts, _, _ := f.row(t, backup.ID)
	copied, _ := os.ReadFile(filepath.Join(f.copies, backup.ID+".tar"))
	if state != "complete" || attempts != 2 || string(copied) != "world data" || exists(partial) {
		t.Fatal(state, attempts, string(copied), exists(partial))
	}
	if info, err := os.Stat(filepath.Join(f.copies, backup.ID+".tar")); err != nil || info.ModTime().UnixMilli() != backup.CreatedAt {
		t.Fatal("the copy isn't dated as its backup", info.ModTime(), err)
	}
	f.due(t)
	if err := restarted.CopyDue(ctx); err != nil {
		t.Fatal(err)
	}
	if _, again, _, _ := f.row(t, backup.ID); again != 2 {
		t.Fatal("copied a complete copy again")
	}

	// A restart between publishing a copy and recording it: the copy is
	// adopted, even with the original gone since.
	renamed := f.add(t, "world data", 2)
	os.Rename(filepath.Join(f.main, renamed.ID+".tar"), filepath.Join(f.copies, renamed.ID+".tar"))
	if err := restarted.CopyDue(ctx); err != nil {
		t.Fatal(err)
	}
	if state, _, _, _ := f.row(t, renamed.ID); state != "complete" {
		t.Fatal("did not adopt the published copy", state)
	}
}

// A copy can finish after the owner turns copies off. An earlier copy
// or a rebuilt original may be all that's left.
func TestTurningOffCopiesDuringVerification(t *testing.T) {
	for _, when := range []string{"existing", "appears during the write", "new", "rebuilding the original"} {
		t.Run(when, func(t *testing.T) {
			f := newDataFixture(t)
			backup := f.add(t, "world data", 1)
			name := backup.ID + ".tar"
			original, target := filepath.Join(f.main, name), filepath.Join(f.copies, name)
			if when == "existing" {
				if err := os.Rename(original, target); err != nil {
					t.Fatal(err)
				}
			}
			if when == "rebuilding the original" {
				if err := f.s.CopyDue(ctx); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(original); err != nil {
					t.Fatal(err)
				}
				choose := f.chooseFolders(t)
				choose(f.copies, f.main)
				target = original
			}
			testHook = func(point string) {
				if point != "verifying" {
					return
				}
				testHook = nil
				if when == "appears during the write" {
					if err := os.Rename(original, target); err != nil {
						t.Error(err)
					}
				}
				if err := f.retarget(""); err != nil {
					t.Error(err)
				}
			}
			defer func() { testHook = nil }()
			if err := f.s.CopyDue(ctx); err != nil {
				t.Fatal(err)
			}
			if state, _, _, _ := f.row(t, backup.ID); state != "" || exists(target) != (when != "new") {
				t.Fatal("copy state", state, "file present", exists(target))
			}
		})
	}
}

// A missing second folder never touches the backup: each attempt records
// why, the copy is reported once after several attempts, and it is made
// once the folder is back.
func TestCopyFailingFolder(t *testing.T) {
	f := newDataFixture(t)
	admin := &db.SessionUser{ID: "owner", Role: db.RoleAdmin}
	token := dbtest.Session(t, f.s.DB, admin.ID)
	backup := f.add(t, "world data", 1)
	os.Remove(f.copies)
	var previous int64
	for attempt := 1; attempt <= copyAttemptsBeforeAlert+1; attempt++ {
		if err := f.s.CopyDue(ctx); err != nil {
			t.Fatal(err)
		}
		state, attempts, nextAt, problem := f.row(t, backup.ID)
		want := "pending"
		if attempt >= copyAttemptsBeforeAlert {
			want = "failed"
		}
		if state != want || attempts != attempt || problem != errCopyMissing.Message || nextAt <= time.Now().UnixMilli() {
			t.Fatal(attempt, state, attempts, problem, nextAt)
		}
		if queued, err := f.s.RetryCopy(ctx, f.serverID, backup.ID, previous, admin, token); err != nil || queued {
			t.Fatal("retry from an old page", queued, err)
		}
		if queued, err := f.s.RetryCopy(ctx, f.serverID, backup.ID, nextAt, admin, token); err != nil || !queued {
			t.Fatal("retry", queued, err)
		}
		previous = nextAt
	}
	if len(f.failures) != 1 || f.failures[0] != errCopyMissing.Message {
		t.Fatal("reported", f.failures)
	}
	if got, err := f.s.Get(ctx, f.serverID, backup.ID); err != nil || got.State != "complete" {
		t.Fatal("the backup itself changed", err)
	}
	os.Mkdir(f.copies, 0o755)
	if err := f.s.CopyDue(ctx); err != nil {
		t.Fatal(err)
	}
	if state, _, _, problem := f.row(t, backup.ID); state != "complete" || problem != "" || !exists(filepath.Join(f.copies, backup.ID+".tar")) {
		t.Fatal(state, problem)
	}
}

// A copy counts only when it matches the original: an archive changed or
// cut short since it was made, a written copy that reads back differently, and a copy that
// stops making progress all leave nothing behind.
func TestCopyVerification(t *testing.T) {
	f := newCopyFixture(t)
	backup := f.add(t, "world data", 1)
	cut := f.add(t, "world data", 2)
	os.WriteFile(filepath.Join(f.main, backup.ID+".tar"), []byte("WORLD DATA"), 0o600)
	os.Truncate(filepath.Join(f.main, cut.ID+".tar"), 0)
	if err := f.s.CopyDue(ctx); err != nil {
		t.Fatal(err)
	}
	for _, changed := range []Backup{backup, cut} {
		if state, _, _, problem := f.row(t, changed.ID); state != "pending" || problem != errCopySource.Message {
			t.Fatal(state, problem)
		}
	}
	if entries, _ := os.ReadDir(f.copies); len(entries) != 0 {
		t.Fatal("left a copy of a changed archive", entries)
	}

	dir, err := f.s.Storage.pin(f.copies)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.close()
	os.WriteFile(filepath.Join(f.copies, "written"), []byte("world dat4"), 0o600)
	if err := verifyFile(ctx, dir, "written", backup.Size, backup.Checksum); !apperr.Is(err, "BACKUP_COPY_MISMATCH") {
		t.Fatal(err)
	}

	stalled, cancel := context.WithCancel(ctx)
	source := io.MultiReader(bytes.NewReader([]byte("world")), readerFunc(func([]byte) (int, error) {
		cancel()
		return 0, nil
	}), bytes.NewReader([]byte(" data")))
	_, err = f.s.Storage.copyFile(stalled, source, f.copies, backup.ID+".tar", backup.Size, backup.Checksum, 0, nil, time.Time{}, nil)
	if !apperr.Is(err, "BACKUP_COPY_STALLED") || exists(filepath.Join(f.copies, backup.ID+".tar.partial")) {
		t.Fatal(err)
	}
}

type readerFunc func([]byte) (int, error)

func (r readerFunc) Read(p []byte) (int, error) { return r(p) }

// Retention and deletion remove a backup's copy with it, kept backups keep
// theirs, and a copy whose folder is unavailable is removed once it is back.
// Retention removes copies through the copier, never on the backup's path.
// A backup missing from its folder is read from its copy.
func TestRemovingABackupRemovesItsCopy(t *testing.T) {
	f := newCopyFixture(t)
	var list []Backup
	for index := range 5 {
		list = append(list, f.add(t, "world data", int64(index+1)*60_000))
	}
	if err := f.s.CopyDue(ctx); err != nil {
		t.Fatal(err)
	}
	copyOf := func(backup Backup) string { return filepath.Join(f.copies, backup.ID+".tar") }
	for _, backup := range list {
		if !exists(copyOf(backup)) {
			t.Fatal("no copy of", backup.ID)
		}
	}
	// list is oldest first: keep the oldest; the second expires.
	f.s.DB.Exec("UPDATE backups SET kept_at=1 WHERE id=?", list[0].ID)
	if err := f.s.Prune(ctx, f.serverID, f.settings, list[4].ID); err != nil {
		t.Fatal(err)
	}
	// The copier removes copies, so retention never waits on the second
	// folder.
	if !exists(copyOf(list[1])) {
		t.Fatal("retention touched the second folder")
	}
	if err := f.s.CopyDue(ctx); err != nil {
		t.Fatal(err)
	}
	if exists(copyOf(list[1])) || !exists(copyOf(list[0])) {
		t.Fatal("retention left the expired copy or removed the kept one")
	}

	os.Remove(filepath.Join(f.main, list[2].ID+".tar"))
	missing, _ := f.s.Get(ctx, f.serverID, list[2].ID)
	if folder, _ := f.s.ArchiveFolder(missing); folder != f.copies || !missing.FromCopy {
		t.Fatal("not read from the copy", folder)
	}
	archive, err := f.s.Open(ctx, f.serverID, list[2].ID, false)
	if err != nil {
		t.Fatal(err)
	}
	content, _ := io.ReadAll(archive)
	archive.Close()
	if string(content) != "world data" {
		t.Fatal(string(content))
	}

	unplugged := f.copies + "-unplugged"
	os.Rename(f.copies, unplugged)
	if _, err := f.s.Delete(ctx, f.serverID, list[3].ID, false, nil); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(f.main, list[3].ID+".tar")) {
		t.Fatal("kept the archive while the second folder was away")
	}
	if err := f.s.CopyDue(ctx); err != nil {
		t.Fatal(err)
	}
	if found, _ := f.s.Exists(ctx, list[3].ID, false); !found {
		t.Fatal("forgot a copy it could not remove")
	}
	os.Rename(unplugged, f.copies)
	if err := f.s.CopyDue(ctx); err != nil {
		t.Fatal(err)
	}
	if found, _ := f.s.Exists(ctx, list[3].ID, false); found || exists(copyOf(list[3])) {
		t.Fatal("did not remove the copy once its folder was back")
	}
}

// Choosing a second folder queues a copy of every backup without one, and
// turning it off stops copies not made yet; settings can't put the copy in
// the backup folder.
func TestChoosingTheSecondFolder(t *testing.T) {
	f := newCopyFixture(t)
	f.s.DB.Exec(`UPDATE settings SET value_json=json_remove(value_json,'$.copyTo') WHERE key='backups'`)
	backup := f.add(t, "world data", 1)
	if state, _, _, _ := f.row(t, backup.ID); state != "" {
		t.Fatal(state)
	}
	if err := f.retarget(f.copies); err != nil {
		t.Fatal(err)
	}
	if state, _, _, _ := f.row(t, backup.ID); state != "pending" {
		t.Fatal(state)
	}
	if err := f.retarget(""); err != nil {
		t.Fatal(err)
	}
	if state, _, _, _ := f.row(t, backup.ID); state != "" {
		t.Fatal(state)
	}
	for _, folder := range []string{f.main, filepath.Join(f.main, "copies")} {
		os.MkdirAll(folder, 0o755)
		if err := f.s.ValidateCopyFolder(ctx, Settings{Destination: f.main, CopyTo: folder}); !apperr.Is(err, "BACKUP_COPY_OVERLAP") {
			t.Fatal(folder, err)
		}
	}
	if err := f.s.ValidateCopyFolder(ctx, Settings{Destination: f.main, CopyTo: f.copies}); err != nil {
		t.Fatal(err)
	}
	// Another container path for the backup folder's host folder is no
	// second copy.
	alias := filepath.Join(filepath.Dir(f.main), "alias")
	os.Mkdir(alias, 0o755)
	f.s.Storage.Roots = append(f.s.Storage.Roots, alias)
	f.engine.Update("ludock", func(c *fakedocker.Container) {
		c.Mounts = append(c.Mounts, docker.MountPoint{Type: "bind", Source: f.main, Destination: alias, RW: true})
	})
	// A running container's mounts can't change, so this is a new Ludock.
	f.s.Storage.Own = self.New(f.s.Docker, "ludock")
	if err := f.s.ValidateCopyFolder(ctx, Settings{Destination: f.main, CopyTo: alias}); !apperr.Is(err, "BACKUP_COPY_OVERLAP") {
		t.Fatal(err)
	}
}

// A folder mounted at /backups-copy is approved beside the configured roots,
// but not when backups are off or when the folder is only a directory.
func TestCopyRootApprovedWhenMounted(t *testing.T) {
	table := "36 35 98:0 /mnt1 /backups rw - ext4 /dev/root rw\n"
	previous := mountinfo.Table
	mountinfo.Table = func() ([]byte, error) { return []byte(table), nil }
	t.Cleanup(func() { mountinfo.Table = previous })
	storage := &Storage{Roots: []string{"/backups"}}
	if roots := storage.ApprovedRoots(); len(roots) != 1 {
		t.Fatal(roots)
	}
	table += "37 35 98:1 /nas /backups-copy rw - nfs nas:/x rw\n"
	if roots := storage.ApprovedRoots(); len(roots) != 2 || roots[1] != CopyRoot {
		t.Fatal(roots)
	}
	if roots := (&Storage{}).ApprovedRoots(); len(roots) != 0 {
		t.Fatal("offered a second folder with backups off", roots)
	}
}

// A found copy folder starts second copies when no choice was made, but a
// choice saved while the folder was being checked wins, and an
// administrator's choice of none sticks.
func TestFoundCopyFolderStartsCopies(t *testing.T) {
	f := newCopyFixture(t)
	f.s.DB.Exec(`UPDATE settings SET value_json=json_remove(value_json,'$.copyTo') WHERE key='backups'`)
	f.s.Storage.DevCopyRoot = f.other
	backup := f.add(t, "world data", 1)
	stale, _, _ := f.s.SavedSettings(ctx)
	chosen := Settings{Destination: f.main, CopyChosen: true}
	if err := f.s.DB.SetSetting(ctx, nil, settingsKey, chosen); err != nil {
		t.Fatal(err)
	}
	if err := f.s.startCopies(ctx, *stale); err != nil {
		t.Fatal(err)
	}
	if saved, _, _ := f.s.SavedSettings(ctx); *saved != chosen {
		t.Fatal("overrode a choice saved meanwhile:", saved)
	}
	if err := f.s.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	if saved, _, _ := f.s.SavedSettings(ctx); saved.CopyTo != "" {
		t.Fatal("overrode a choice of no second copy:", saved)
	}
	if err := f.s.DB.SetSetting(ctx, nil, settingsKey, *stale); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	if saved, _, _ := f.s.SavedSettings(ctx); saved.CopyTo != f.other || saved.CopyChosen {
		t.Fatal("didn't start copies to the found folder:", saved)
	}
	if state, _, _, _ := f.row(t, backup.ID); state != "pending" {
		t.Fatal("existing backup not queued for a copy:", state)
	}
	if status := f.s.Status(ctx); !status.CopyFound || status.CopyTo != f.other {
		t.Fatalf("%+v", status)
	}
	// Settings removed while the folder was checked are a changed choice too.
	f.s.DB.Exec(`DELETE FROM settings WHERE key='backups'`)
	if err := f.s.startCopies(ctx, *stale); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := f.s.SavedSettings(ctx); found {
		t.Fatal("brought back removed settings")
	}
}

// The second copy is turned off and on while an attempt that will fail is
// running: the new request starts over, so the old attempt neither records
// its failure on it nor reports it.
func TestCopyFailureAfterRetargetIsDropped(t *testing.T) {
	f := newCopyFixture(t)
	backup := f.add(t, "world data", 1)
	f.s.DB.Exec("UPDATE backups SET copy_attempts=? WHERE id=?", copyAttemptsBeforeAlert-1, backup.ID)
	os.Remove(f.copies)
	testHook = func(point string) {
		if point != "copying" {
			return
		}
		testHook = nil
		for _, folder := range []string{"", f.copies} {
			if err := f.retarget(folder); err != nil {
				t.Error(err)
			}
		}
	}
	t.Cleanup(func() { testHook = nil })
	if err := f.s.CopyDue(ctx); err != nil {
		t.Fatal(err)
	}
	if state, attempts, _, problem := f.row(t, backup.ID); state != "pending" || attempts != 0 || problem != "" || len(f.failures) != 0 {
		t.Fatal(state, attempts, problem, f.failures)
	}
}

// Lower the reserve after the first copy has read it but before it fails.
func TestCopyUsesNewReserve(t *testing.T) {
	f := newDataFixture(t)
	full := f.settings
	full.ReserveBytes = maxSetting
	if err := f.s.DB.SetSetting(ctx, nil, settingsKey, full); err != nil {
		t.Fatal(err)
	}
	first := f.add(t, "first", 1)
	next := f.add(t, "next", 2)
	testHook = func(point string) {
		if point == "copying" {
			testHook = nil
			admin := &db.SessionUser{ID: "owner", Role: db.RoleAdmin}
			if _, err := f.s.SaveSettings(ctx, f.settings, admin, dbtest.Session(t, f.s.DB, admin.ID)); err != nil {
				t.Fatal(err)
			}
		}
	}
	defer func() { testHook = nil }()
	if err := f.s.CopyDue(ctx); err != nil {
		t.Fatal(err)
	}
	if state, attempts, retry, problem := f.row(t, first.ID); state != "pending" || attempts != 1 || retry != 0 || problem != "" {
		t.Error("first copy should be ready to retry", state, attempts, retry, problem)
	}
	if state, _, _, problem := f.row(t, next.ID); state != "complete" {
		t.Error("the next backup still used the old reserve", state, problem)
	}
}

// The administrator moves the second copy to another folder. Backups already
// copied to the old one are copied again, and until then the page doesn't
// call them saved; the old copy still stands in for a missing archive and is
// the source of the new one. Once the new copy is made the old file is left
// where it is, untracked. Turning the copy off keeps the copy tracked, so it
// is still removed with its backup.
func TestChangingTheSecondFolderCopiesAgain(t *testing.T) {
	f := newCopyFixture(t)
	backup := f.add(t, "world data", 1)
	if err := f.s.CopyDue(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.retarget(f.other); err != nil {
		t.Fatal(err)
	}
	if state, attempts, _, _ := f.row(t, backup.ID); state != "pending" || attempts != 0 {
		t.Fatal("still counted as saved in the old folder", state, attempts)
	}
	os.Remove(filepath.Join(f.main, backup.ID+".tar"))
	missing, err := f.s.Get(ctx, f.serverID, backup.ID)
	if err != nil {
		t.Fatal(err)
	}
	if folder, _ := f.s.ArchiveFolder(missing); folder != f.copies || !missing.FromCopy {
		t.Fatal("the old copy no longer stands in", folder)
	}
	if err := f.s.CopyDue(ctx); err != nil {
		t.Fatal(err)
	}
	moved, _ := os.ReadFile(filepath.Join(f.other, backup.ID+".tar"))
	if state, _, _, problem := f.row(t, backup.ID); state != "complete" || string(moved) != "world data" {
		t.Fatal(state, problem, string(moved))
	}
	old := filepath.Join(f.copies, backup.ID+".tar")
	if !exists(old) {
		t.Fatal("removed the copy in the old folder")
	}

	if err := f.retarget(""); err != nil {
		t.Fatal(err)
	}
	if state, _, _, _ := f.row(t, backup.ID); state != "" {
		t.Fatal("still counted as saved with no folder chosen", state)
	}
	if _, err := f.s.Delete(ctx, f.serverID, backup.ID, false, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.s.CopyDue(ctx); err != nil {
		t.Fatal(err)
	}
	if found, _ := f.s.Exists(ctx, backup.ID, false); found || exists(filepath.Join(f.other, backup.ID+".tar")) || !exists(old) {
		t.Fatal("the tracked copy wasn't removed with its backup, or the untracked one was", found)
	}
}

// A second folder stops responding mid-write, with the write blocked where
// cancellation can't reach it. The copier gives the attempt up, records it,
// and returns, as does a shutdown; nothing else is started in that folder
// until the stuck write returns. The abandoned attempt then neither
// publishes nor leaves its partial file, and the next attempt succeeds.
func TestStuckSecondFolderIsAbandoned(t *testing.T) {
	f := newCopyFixture(t)
	backup := f.add(t, "world data", 1)
	f.withVirtualTime(t, func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)
		var writes atomic.Int32
		testHook = func(point string) {
			if point == "writing" && writes.Add(1) <= 2 {
				<-release
			}
		}

		started := time.Now()
		if err := f.s.CopyDue(ctx); err != nil {
			t.Fatal(err)
		}
		if waited := time.Since(started); waited < copyStall || waited > 2*copyStall {
			t.Fatal("unexpected wait for the stalled copy", waited)
		}
		if state, attempts, _, problem := f.row(t, backup.ID); state != "pending" || attempts != 1 || problem != errCopyStalled.Message {
			t.Fatal(state, attempts, problem)
		}

		f.due(t)
		if err := f.s.CopyDue(ctx); err != nil {
			t.Fatal(err)
		}
		if _, attempts, _, problem := f.row(t, backup.ID); attempts != 2 || problem != errCopyStalled.Message || writes.Load() != 1 {
			t.Fatal("started more I/O in a stuck folder", attempts, problem, writes.Load())
		}
		release <- struct{}{}
		synctest.Wait()
		if entries, err := os.ReadDir(f.copies); err != nil || len(entries) != 0 {
			t.Fatal("the abandoned attempt left files", entries, err)
		}

		// Shut down while the second write is blocked.
		f.due(t)
		stopping, stop := context.WithCancel(ctx)
		defer stop()
		done := make(chan error, 1)
		go func() { done <- f.s.CopyDue(stopping) }()
		synctest.Wait()
		if writes.Load() != 2 {
			t.Fatal("the next write never started")
		}
		started = time.Now()
		stop()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if waited := time.Since(started); waited != 0 {
			t.Fatal("shutdown waited on a stuck write", waited)
		}
		release <- struct{}{}
		synctest.Wait()

		f.due(t)
		if err := f.s.CopyDue(ctx); err != nil {
			t.Fatal(err)
		}
		if state, _, _, _ := f.row(t, backup.ID); state != "complete" {
			t.Fatal(state)
		}
	})
}

// Publishing keeps a valid copy already in place, as an attempt waking after
// a newer one finds, and replaces an invalid one.
func TestPublishNeverReplacesAValidCopy(t *testing.T) {
	f := newCopyFixture(t)
	dir, err := f.s.Storage.pin(f.copies)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.close()
	sum := sha256.Sum256([]byte("world data"))
	checksum := hex.EncodeToString(sum[:])
	final := filepath.Join(f.copies, "copy.tar")
	inode := func() uint64 {
		info, err := os.Stat(final)
		if err != nil {
			t.Fatal(err)
		}
		return info.Sys().(*syscall.Stat_t).Ino
	}
	os.WriteFile(final, []byte("world data"), 0o600)
	kept := inode()
	os.WriteFile(filepath.Join(f.copies, "copy.tar.a.partial"), []byte("world data"), 0o600)
	if _, err := publish(ctx, dir, "copy.tar.a.partial", "copy.tar", 10, checksum, nil); err != nil || inode() != kept {
		t.Fatal("replaced a valid copy", err)
	}
	os.WriteFile(final, []byte("WORLD DATA"), 0o600)
	os.WriteFile(filepath.Join(f.copies, "copy.tar.b.partial"), []byte("world data"), 0o600)
	if _, err := publish(ctx, dir, "copy.tar.b.partial", "copy.tar", 10, checksum, nil); err != nil {
		t.Fatal(err)
	}
	if content, _ := os.ReadFile(final); string(content) != "world data" {
		t.Fatal("kept an invalid copy", string(content))
	}
	if entries, _ := os.ReadDir(f.copies); len(entries) != 1 {
		t.Fatal("left partial files", entries)
	}
}

// The second folder is a share that has stopped responding: each look at the
// storage summary reports it without waiting, and only one free-space
// reading is ever left waiting on it.
func TestStuckFolderIsMeasuredOnce(t *testing.T) {
	f := newCopyFixture(t)
	f.withVirtualTime(t, func(t *testing.T) {
		var started atomic.Int32
		testHook = func(point string) {
			if point == "measuring" {
				started.Add(1)
				<-t.Context().Done()
			}
		}
		start := time.Now()
		for range 3 {
			if status := f.s.Status(ctx); status.CopyIssue != errCopyStalled.Message {
				t.Fatal(status.CopyIssue)
			}
		}
		if waited := time.Since(start); waited != measureWait || started.Load() != 1 {
			t.Fatal("readings piled up on a stuck folder", started.Load(), waited)
		}
	})
}

// Backups were saved in five folders over time, and every share has stopped
// responding: the storage summary stops looking once one wait is spent and
// counts the rest as recorded.
func TestStuckFoldersBoundTheStorageSummary(t *testing.T) {
	f := newCopyFixture(t)
	for index := range 5 {
		backup := f.add(t, "world data", int64(index))
		folder := filepath.Join(f.other, string(rune('a'+index)))
		if _, err := f.s.DB.Exec("UPDATE backups SET destination=? WHERE id=?", folder, backup.ID); err != nil {
			t.Fatal(err)
		}
	}
	f.withVirtualTime(t, func(t *testing.T) {
		testHook = func(point string) {
			if point == "reaching" {
				<-t.Context().Done()
			}
		}
		started := time.Now()
		status := f.s.Status(ctx)
		if elapsed := time.Since(started); elapsed > 3*measureWait || !status.Unlisted || status.ArchiveBytes != 50 {
			t.Fatal(elapsed, status.Unlisted, status.ArchiveBytes)
		}
	})
}

// Reading a large copy back to verify it takes longer than the stall limit
// while never stopping: it is progress, so the copy finishes instead of
// being abandoned and retried forever.
func TestSlowVerificationIsNotAStall(t *testing.T) {
	f := newCopyFixture(t)
	backup := f.add(t, strings.Repeat("world data ", 20_000), 1)
	f.withVirtualTime(t, func(t *testing.T) {
		testHook = func(point string) {
			if point == "verifying" {
				select {
				case <-time.After(copyStall / 2):
				case <-t.Context().Done():
				}
			}
		}
		started := time.Now()
		if err := f.s.CopyDue(ctx); err != nil {
			t.Fatal(err)
		}
		if time.Since(started) <= copyStall {
			t.Fatal("verification finished before the stall limit")
		}
	})
	if state, _, _, problem := f.row(t, backup.ID); state != "complete" {
		t.Fatal(state, problem)
	}
}

func (f *copyFixture) chooseFolders(t *testing.T) func(string, string) Settings {
	t.Helper()
	admin := &db.SessionUser{ID: "owner", Role: db.RoleAdmin}
	token := dbtest.Session(t, f.s.DB, admin.ID)
	return func(main, second string) Settings {
		t.Helper()
		saved, err := f.s.SaveSettings(ctx, Settings{Destination: main, CopyTo: second, CopyChosen: true}, admin, token)
		if err != nil {
			t.Fatal(err)
		}
		return saved
	}
}

// After the owner chooses the surviving disk as the backup folder, the
// original may still come back. Retention must leave its archives alone.
func TestBackupsInALostFolder(t *testing.T) {
	f := newDataFixture(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	choose := f.chooseFolders(t)
	choose(f.main, f.copies+"/")
	var list []Backup
	for index := range 5 {
		list = append(list, f.add(t, "world data", int64(index+1)*60_000))
	}
	must(f.s.CopyDue(ctx))
	lost := f.main + "-lost"
	must(os.Rename(f.main, lost))
	// An unmounted disk can leave its folder empty, not gone.
	must(os.Mkdir(f.main, 0o755))
	must(f.s.Prune(ctx, f.serverID, Settings{Destination: f.copies, CopyChosen: true}, list[4].ID))
	must(f.s.CopyDue(ctx))
	for _, backup := range list {
		if found, _ := f.s.Exists(ctx, backup.ID, true); !found {
			t.Fatal("retention removed a backup missing from an empty folder", backup.ID)
		}
	}
	must(os.Remove(f.main))
	settings := choose(f.copies+"/.", f.other)
	copyOf := func(backup Backup) string { return filepath.Join(f.copies, backup.ID+".tar") }

	must(f.s.Prune(ctx, f.serverID, settings, list[4].ID))
	must(f.s.FinishDeletions(ctx))
	must(f.s.CopyDue(ctx))
	for _, backup := range list {
		if found, _ := f.s.Exists(ctx, backup.ID, true); !found || !exists(copyOf(backup)) {
			t.Fatal("retention hid or removed a backup it couldn't reach", backup.ID)
		}
	}

	// Unplug the new second disk. Older backups must still open on the
	// disk that became the backup folder, even after turning copies off.
	if !exists(filepath.Join(f.other, list[4].ID+".tar")) {
		t.Fatal("the new second copy was never made")
	}
	must(os.Rename(f.other, f.other+"-away"))
	listed, err := f.s.List(ctx, f.serverID)
	must(err)
	must(f.s.Locate(listed))
	if !listed[0].FolderAway || !listed[0].FromCopy {
		t.Fatal("lost access to the archive in the new backup folder")
	}
	choose(f.copies, "")
	status := f.s.Status(ctx)
	latest := status.Latest[f.serverID]
	if latest.CreatedAt != listed[0].CreatedAt || latest.Missing || latest.Unchecked || !latest.FromCopy || !status.Unlisted {
		t.Fatal("coverage missed the second copy or the unavailable folder", latest, status.Unlisted)
	}
	must(os.Rename(f.other+"-away", f.other))

	// The next disk needs a file that only the previous copy can supply.
	must(os.Remove(copyOf(list[2])))
	next := filepath.Join(f.other, "next")
	must(os.Mkdir(next, 0o755))
	choose(f.copies, next)
	// The copier has never written to this folder.
	unrelated := filepath.Join(next, list[3].ID+".tar")
	must(os.WriteFile(unrelated, []byte("unrelated"), 0o600))
	_, err = f.s.Delete(ctx, f.serverID, list[3].ID, true, nil)
	must(err)
	must(f.s.CopyDue(ctx))
	if !exists(unrelated) {
		t.Fatal("deleted a file before attempting any copy there")
	}
	if !exists(filepath.Join(next, list[2].ID+".tar")) {
		t.Fatal("lost the source of the next copy")
	}
	must(os.Rename(next, next+"-away"))

	if _, err := f.s.Delete(ctx, f.serverID, list[0].ID, false, nil); !apperr.Is(err, "BACKUP_FOLDER_AWAY") {
		t.Fatal("deleted without saying the archive stays behind", err)
	}
	if found, _ := f.s.Exists(ctx, list[0].ID, true); !found {
		t.Fatal("a refused deletion changed the backup")
	}
	left, err := f.s.Delete(ctx, f.serverID, list[0].ID, true, nil)
	if err != nil || !left {
		t.Fatal(left, err)
	}
	must(f.s.CopyDue(ctx))
	if exists(copyOf(list[0])) {
		t.Fatal("kept the archive in the backup folder while the second disk was away")
	}
	must(os.Rename(next+"-away", next))
	must(f.s.CopyDue(ctx))
	if found, _ := f.s.Exists(ctx, list[0].ID, false); found || exists(filepath.Join(next, list[0].ID+".tar")) {
		t.Fatal("kept the record or the second copy")
	}
	if !exists(filepath.Join(lost, list[0].ID+".tar")) {
		t.Fatal("touched the old folder")
	}

	// Switch back to the original disk. Once the new pair is verified,
	// deleting a backup leaves the former copy alone.
	must(os.Rename(lost, f.main))
	choose(f.main, f.other)
	must(f.s.CopyDue(ctx))
	if left, err := f.s.Delete(ctx, f.serverID, list[1].ID, true, nil); err != nil || left || exists(filepath.Join(f.main, list[1].ID+".tar")) {
		t.Fatal(left, err)
	}
	must(f.s.CopyDue(ctx))
	if !exists(copyOf(list[1])) {
		t.Fatal("removed a copy in a folder no longer in use")
	}
}

func TestCopyToReplacementDisk(t *testing.T) {
	f := newDataFixture(t)
	backup := f.add(t, "world data", 1)
	other := f.add(t, "another world", 2)
	if err := f.s.CopyDue(ctx); err != nil {
		t.Fatal(err)
	}
	// The surviving disk becomes the backup folder. A replacement at the
	// old path has room for the first backup and a name clash for the other.
	archive := filepath.Join(f.main, backup.ID+".tar")
	clash := filepath.Join(f.main, other.ID+".tar")
	if err := os.Remove(archive); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(clash, []byte("unrelated"), 0o600); err != nil {
		t.Fatal(err)
	}
	choose := f.chooseFolders(t)
	choose(f.copies+"/.", f.main)
	choose(f.other, f.main)
	if state, _, _, _ := f.row(t, backup.ID); state != "" {
		t.Fatal("queued a rebuild from an unrelated disk", state)
	}
	choose(f.copies+"/.", f.main)
	if err := f.s.CopyDue(ctx); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(archive)
	if state, _, _, problem := f.row(t, backup.ID); state != "complete" || string(data) != "world data" {
		t.Fatal("did not rebuild the missing archive", state, problem)
	}
	stored, err := f.s.Get(ctx, f.serverID, backup.ID)
	if err != nil {
		t.Fatal(err)
	}
	if dir, err := f.s.ReadFolder(stored, true); err != nil || dir != f.copies {
		t.Fatal("read the original twice", err)
	}
	data, _ = os.ReadFile(clash)
	if _, _, _, problem := f.row(t, other.ID); problem == "" || string(data) != "unrelated" {
		t.Fatal("did not protect the existing file and report the conflict", problem)
	}

	// Removing the backup while the replacement is unplugged must leave
	// the archive on it alone, even when the disk comes back.
	away := f.main + "-away"
	if err := os.Rename(f.main, away); err != nil {
		t.Fatal(err)
	}
	if left, err := f.s.Delete(ctx, f.serverID, backup.ID, true, nil); err != nil || !left {
		t.Fatal(left, err)
	}
	if err := os.Rename(away, f.main); err != nil {
		t.Fatal(err)
	}
	if err := f.s.CopyDue(ctx); err != nil || !exists(archive) || exists(filepath.Join(f.copies, backup.ID+".tar")) {
		t.Fatal("removed the wrong archive", err)
	}
}

// A server whose lock is held has a full query's worth of older copies
// due. Another server's copy is still made in the same pass, and the busy
// server's are attempted once it is free.
func TestCopyDueSkipsBusyServers(t *testing.T) {
	f := newCopyFixture(t)
	list, err := (&identity.Store{DB: f.s.DB}).Reconcile(ctx, []identity.Observation{
		{ContainerID: "mc", Name: "mc", DisplayName: "Minecraft", GameType: "minecraft"},
		{ContainerID: "mc2", Name: "mc2", DisplayName: "Minecraft 2", GameType: "minecraft"}}, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	for index := range copyLimit {
		if _, err := f.s.DB.Exec(`INSERT INTO backups(id,server_id,binding_fingerprint,destination,roots_json,size,checksum,created_at,state,game_type,
      copy_destination,copy_state) VALUES(?,?,'x',?,'[]',1,'',?,'complete','',?,'pending')`,
			identity.NewUUID(), f.serverID, f.main, index+1, f.copies); err != nil {
			t.Fatal(err)
		}
	}
	idle := f.add(t, "world data", time.Now().UnixMilli())
	other := list[0].ID
	if other == f.serverID {
		other = list[1].ID
	}
	f.s.DB.Exec("UPDATE backups SET server_id=? WHERE id=?", other, idle.ID)
	release, err := f.s.Locks.Acquire([]string{locks.ServerKey(f.serverID)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.CopyDue(ctx); err != nil {
		t.Fatal(err)
	}
	if state, _, _, _ := f.row(t, idle.ID); state != "complete" {
		t.Fatal("the idle server's copy waited behind a busy one", state)
	}
	release()
	if err := f.s.CopyDue(ctx); err != nil {
		t.Fatal(err)
	}
	var waiting int
	f.s.DB.QueryRow("SELECT COUNT(*) FROM backups WHERE copy_attempts=0 AND copy_state<>'complete'").Scan(&waiting)
	if waiting != 0 {
		t.Fatal("copies of the server that was busy were never attempted", waiting)
	}
}

// Two of a day's backups lost their archives, one cut to nothing and one
// gone, as a hand-cleaned folder would leave them; the cut one's second copy
// is now a folder, and the other still has its second copy. Another server's
// kept backup lost its archive too. Retention keeps the newest three that
// can be restored, so the earlier ones stay, and the total limit doesn't
// count the lost archives. The lost ones stay listed, marked missing, and
// can't be read. With the second folder unreachable, the backup read from it
// can't be confirmed and takes no place in the rule either.
func TestRetentionCountsReadableBackups(t *testing.T) {
	f := newCopyFixture(t)
	at := func(day, hour int) int64 { return time.Date(2026, 1, day, hour, 0, 0, 0, time.Local).UnixMilli() }
	earlier := f.add(t, "world data", at(9, 12))
	a, b, c := f.add(t, "world data", at(10, 10)), f.add(t, "world data", at(10, 11)), f.add(t, "world data", at(10, 12))
	if err := f.s.CopyDue(ctx); err != nil {
		t.Fatal(err)
	}
	// Another server's kept backup.
	servers, err := (&identity.Store{DB: f.s.DB}).Reconcile(ctx, []identity.Observation{
		{ContainerID: "mc", Name: "mc", DisplayName: "Minecraft", GameType: "minecraft"},
		{ContainerID: "mc2", Name: "mc2", DisplayName: "Minecraft 2", GameType: "minecraft"}}, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	other := servers[0].ID
	if other == f.serverID {
		other = servers[1].ID
	}
	kept := f.add(t, "world data", at(8, 12))
	f.s.DB.Exec("UPDATE backups SET kept_at=1, server_id=? WHERE id=?", other, kept.ID)
	for _, path := range []string{filepath.Join(f.copies, b.ID+".tar"), filepath.Join(f.main, c.ID+".tar"),
		filepath.Join(f.main, kept.ID+".tar")} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Truncate(filepath.Join(f.main, b.ID+".tar"), 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(f.copies, b.ID+".tar"), 0o700); err != nil {
		t.Fatal(err)
	}
	newest := f.add(t, "world data", at(10, 13))
	// Six rows of 10 bytes, four archives: the next needs 11 bytes, and room
	// is 15 bytes, or less counting a lost one.
	settings := f.settings
	settings.MaxBytes = 55
	prune := func() {
		t.Helper()
		if err := f.s.Prune(ctx, f.serverID, settings, newest.ID); err != nil {
			t.Fatal(err)
		}
		for _, backup := range []Backup{earlier, a, b, c, newest} {
			if found, _ := f.s.Exists(ctx, backup.ID, true); !found {
				t.Fatal("retention removed a backup that can be restored, or a lost one", backup.ID)
			}
		}
	}
	prune()
	listed, err := f.s.List(ctx, f.serverID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.Locate(listed); err != nil {
		t.Fatal(err)
	}
	for _, backup := range listed {
		if lost := backup.ID == b.ID; backup.Missing != lost || backup.FromCopy != (backup.ID == c.ID) {
			t.Fatalf("%+v", backup)
		}
	}
	// The records alone reach the limit; the archives found leave room, so
	// the Backups tab offers the next backup.
	if _, err := f.s.DB.Exec(`UPDATE settings SET value_json=json_set(value_json,'$.maxBytes',55) WHERE key='backups'`); err != nil {
		t.Fatal(err)
	}
	if issues := f.s.Status(ctx).Issues; len(issues) != 0 {
		t.Fatal(issues)
	}
	// At the disk's reserve, the advice leaves out the lost kept backup:
	// releasing it would free nothing.
	reserve := func(bytes int64) {
		t.Helper()
		if _, err := f.s.DB.Exec(`UPDATE settings SET value_json=json_set(value_json,'$.reserveBytes',?) WHERE key='backups'`, bytes); err != nil {
			t.Fatal(err)
		}
	}
	reserve(1 << 50)
	if issues := f.s.Status(ctx).Issues; len(issues) != 1 || issues[0].Code != codeDisk || strings.Contains(issues[0].Message, "Kept backups") {
		t.Fatal(issues)
	}
	reserve(f.settings.ReserveBytes)
	if total, _, err := f.s.FoundBytes(ctx); err != nil || total != 40 {
		t.Fatal(total, err)
	}
	// The cut archive is never read.
	if _, err := f.s.Open(ctx, f.serverID, b.ID, false); !errors.Is(err, errArchiveMissing) {
		t.Fatal(err)
	}
	if err := os.Rename(f.copies, f.copies+"-away"); err != nil {
		t.Fatal(err)
	}
	// Admitting a backup still counts the archive it can't look for.
	if total, _, err := f.s.FoundBytes(ctx); err != nil || total != 50 {
		t.Fatal(total, err)
	}
	if _, err := f.s.Open(ctx, f.serverID, b.ID, false); !errors.Is(err, errArchiveMissing) {
		t.Fatal(err)
	}
	// Its second copy may be intact in the folder that is away, so it isn't
	// called lost, and isn't offered as readable either.
	if listed, err = f.s.List(ctx, f.serverID); err != nil {
		t.Fatal(err)
	}
	f.s.Locate(listed)
	for _, backup := range listed {
		if backup.ID == b.ID && (backup.Missing || !backup.CopyAway) {
			t.Fatalf("%+v", backup)
		}
	}
	prune()
}

// A backup folder that stops responding is given up on within a few seconds,
// so the Backups tab and a restore holding the server's locks don't wait on
// it. Until the stuck look returns, others fail at once instead of piling up.
func TestStalledBackupFolderIsGivenUp(t *testing.T) {
	f := newCopyFixture(t)
	backup := f.add(t, "world data", 60_000)
	listed, err := f.s.List(ctx, f.serverID)
	if err != nil {
		t.Fatal(err)
	}
	f.withVirtualTime(t, func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)
		var looks atomic.Int32
		testHook = func(point string) {
			if point == "reaching" && looks.Add(1) == 1 {
				<-release
			}
		}
		started := time.Now()
		if err := f.s.Locate(listed); !errors.Is(err, errFolderStalled) {
			t.Fatal(err)
		}
		if waited := time.Since(started); waited < measureWait || waited > 2*measureWait {
			t.Fatal("unexpected wait for the backup folder", waited)
		}
		started = time.Now()
		if _, err := f.s.ArchiveFolder(&listed[0]); !errors.Is(err, errFolderStalled) || !listed[0].FolderAway {
			t.Fatal("a stuck folder isn't offered for removal", err)
		}
		if _, err := f.s.Delete(ctx, f.serverID, backup.ID, false, nil); !errors.Is(err, errFolderStalled) {
			t.Fatal(err)
		}
		if waited := time.Since(started); waited != 0 || looks.Load() != 1 {
			t.Fatal("looks waited on a stuck folder", waited, looks.Load())
		}
		release <- struct{}{}
		synctest.Wait()
		if folder, err := f.s.ArchiveFolder(&listed[0]); err != nil || folder != f.main {
			t.Fatal(folder, err)
		}
		if found, _ := f.s.Exists(ctx, backup.ID, true); !found {
			t.Fatal("a stuck folder changed the backup")
		}

		// A restore must also give up if reading the archive stalls.
		testHook = func(point string) {
			if point == "reaching" {
				<-t.Context().Done()
			}
		}
		if _, err := f.s.validateIn(&listed[0], f.main, "", ""); !errors.Is(err, errFolderStalled) {
			t.Fatal(err)
		}
	})
	if f.s.Storage.folders.busyIn(f.main, laneLook) != 0 {
		t.Fatal("the stalled read never returned")
	}
}

// A folder that answers the look before a removal and then freezes holds the
// deletion, and the locks it has, only for copyStall. The removal given up
// on changes nothing when it finally runs: the backup stays, and deleting it
// again works.
func TestStalledRemovalIsGivenUp(t *testing.T) {
	f := newCopyFixture(t)
	backup := f.add(t, "world data", 60_000)
	allowed := func(*sql.Tx) error { return nil }
	f.withVirtualTime(t, func(t *testing.T) {
		var looks atomic.Int32
		testHook = func(point string) {
			if point == "reaching" && looks.Add(1) == 2 {
				<-t.Context().Done()
			}
		}
		started := time.Now()
		if _, err := f.s.Delete(ctx, f.serverID, backup.ID, false, allowed); !errors.Is(err, errFolderStalled) {
			t.Fatal(err)
		}
		if waited := time.Since(started); waited < copyStall || waited > 2*copyStall {
			t.Fatal("unexpected wait for the stalled deletion", waited)
		}
	})
	if found, _ := f.s.Exists(ctx, backup.ID, true); !found {
		t.Fatal("a removal given up on marked the backup")
	}
	if _, err := os.Stat(filepath.Join(f.main, backup.ID+".tar")); err != nil {
		t.Fatal("a removal given up on removed the archive", err)
	}
	if left, err := f.s.Delete(ctx, f.serverID, backup.ID, false, allowed); err != nil || left {
		t.Fatal(left, err)
	}
	if _, err := os.Stat(filepath.Join(f.main, backup.ID+".tar")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

// A folder that answers a look and then freezes while its archive is read
// fails the read after readStall instead of holding it forever, as for a
// restore that already stopped the server, a browse, or a download; an
// archive that keeps answering reads to its end.
func TestStalledArchiveReadIsGivenUp(t *testing.T) {
	f := newCopyFixture(t)
	backup := f.add(t, "world data", 300_000)
	previous := readArchive
	t.Cleanup(func() { readArchive = previous })
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var reads atomic.Int32
		readArchive = func(file *os.File, p []byte) (int, error) {
			if reads.Add(1) == 2 {
				<-release
			}
			return file.Read(p)
		}
		archive, err := f.s.Storage.Open(f.main, backup.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer archive.Close()
		defer close(release)

		started := time.Now()
		if _, err := io.Copy(io.Discard, struct{ io.Reader }{archive}); !errors.Is(err, errFolderStalled) {
			t.Fatal(err)
		}
		if _, err := archive.Read(make([]byte, 1)); !errors.Is(err, errFolderStalled) {
			t.Fatal(err)
		}
		archive.Close()
		release <- struct{}{}
		<-archive.exited
		if waited := time.Since(started); waited != readStall {
			t.Fatal("a stuck read held its reader", waited)
		}

		whole, err := f.s.Storage.Open(f.main, backup.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer whole.Close()
		if n, err := io.Copy(io.Discard, struct{ io.Reader }{whole}); err != nil || n != backup.Size || n == 0 {
			t.Fatal(n, err)
		}
	})
}

// busyIn reports the claims and abandoned calls in a folder's lane.
func (g *folderGuard) busyIn(folder string, l lane) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	if counts := g.busy[folder]; counts != nil {
		return counts[l]
	}
	return 0
}

// The backup folder, the second folder, or Docker stops answering while an
// administrator opens Settings or saves it: the storage summary says which
// within a few seconds, and the save fails with that reason, changing
// nothing.
func TestSettingsGiveUpOnStuckFoldersAndDocker(t *testing.T) {
	for _, c := range []struct {
		name string
		// Zero stalls Docker. Otherwise the numbered folder lookup stalls.
		stuck  int32
		status string
		save   error
		limit  time.Duration
	}{
		{"backup folder", 1, errFolderStalled.Message, errFolderStalled, 2 * measureWait},
		{"second folder", 2, "", errCopyStalled, 2 * saveWait},
		{"Docker", 0, errDockerStalled.Message, errDockerStalled, 2 * time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newCopyFixture(t)
			check := func(t *testing.T) {
				started := time.Now()
				if c.status != "" {
					status := f.s.Status(ctx)
					if len(status.Issues) != 1 || status.Issues[0].Message != c.status {
						t.Fatalf("%+v", status.Issues)
					}
				}
				settings := Settings{Destination: f.main, CopyTo: f.other}
				before, _, _ := f.s.SavedSettings(ctx)
				if _, err := f.s.SaveSettings(ctx, settings, &db.SessionUser{ID: "admin", Role: db.RoleAdmin}, "token"); !errors.Is(err, c.save) {
					t.Fatal(err)
				}
				if after, _, _ := f.s.SavedSettings(ctx); *after != *before {
					t.Fatal("changed settings:", after)
				}
				if waited := time.Since(started); waited > c.limit {
					t.Fatal("waited", waited)
				}
			}
			if c.stuck == 0 {
				// The silent socket needs a real clock.
				defer func(measure, save time.Duration) { measureWait, saveWait = measure, save }(measureWait, saveWait)
				measureWait, saveWait = 200*time.Millisecond, 200*time.Millisecond
				client := docker.New(silentSocket(t))
				f.s.Docker, f.s.Storage.Own = client, self.New(client, "ludock")
				check(t)
				return
			}
			f.withVirtualTime(t, func(t *testing.T) {
				var looks atomic.Int32
				testHook = func(point string) {
					if point == "reaching" && looks.Add(1) == c.stuck {
						<-t.Context().Done()
					}
				}
				check(t)
			})
		})
	}
}

// silentSocket is a Docker socket that accepts connections and never answers.
func silentSocket(t *testing.T) string {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "silent.sock")
	if len(socket) > 100 {
		dir, err := os.MkdirTemp("/tmp", "ldk-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		socket = filepath.Join(dir, "silent.sock")
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() {
		listener.Close()
		<-done
	})
	go func() {
		defer close(done)
		var held []net.Conn
		defer func() {
			for _, conn := range held {
				conn.Close()
			}
		}()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			held = append(held, conn)
		}
	}()
	return socket
}
