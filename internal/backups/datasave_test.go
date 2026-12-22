package backups

import (
	"archive/tar"
	"bytes"
	"context"
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/db/dbtest"
	"github.com/Crunging/Ludock/internal/docker"
	"github.com/Crunging/Ludock/internal/docker/fakedocker"
	"github.com/Crunging/Ludock/internal/self"
	"github.com/Crunging/Ludock/internal/servers"
)

func newDataFixture(t *testing.T) *copyFixture {
	t.Helper()
	f := newCopyFixture(t)
	if err := f.s.DB.CreateUser(ctx, db.UserRecord{User: db.User{ID: "owner", Username: "owner", Role: db.RoleAdmin}}); err != nil {
		t.Fatal(err)
	}
	return f
}

// dataFiles lists the saves in folder, oldest first.
func dataFiles(t *testing.T, folder string) []string {
	t.Helper()
	entries, err := os.ReadDir(folder)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "ludock-data-") {
			names = append(names, entry.Name())
		}
	}
	return names
}

func setDataTime(t *testing.T, at time.Time) {
	t.Helper()
	before := dataNow
	t.Cleanup(func() { dataNow = before })
	dataNow = func() time.Time { return at }
}

func TestFirstDataSaveWaitsForSetup(t *testing.T) {
	f := newCopyFixture(t)
	if err := f.s.SaveData(ctx); err != nil {
		t.Fatal(err)
	}
	if files := dataFiles(t, f.main); len(files) != 0 {
		t.Fatal("saved before the first administrator existed", files)
	}
}

// Saving writes one owner-only tar of the database and key into the backup
// folder, and it isn't a game backup: no record, no space in their totals.
// The next save waits for the day to pass or for a change worth keeping.
func TestSaveDataWritesOwnerOnlyArchive(t *testing.T) {
	f := newDataFixture(t)
	if err := f.s.SaveData(ctx); err != nil {
		t.Fatal(err)
	}
	names := dataFiles(t, f.main)
	if len(names) != 1 || !dataName.MatchString(names[0]) {
		t.Fatal("saved", names)
	}
	info, err := os.Stat(filepath.Join(f.main, names[0]))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal("save isn't owner-only", info.Mode(), err)
	}
	file, _ := os.Open(filepath.Join(f.main, names[0]))
	defer file.Close()
	var entries []string
	for reader := tar.NewReader(file); ; {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, header.Name)
	}
	if !slices.Equal(entries, []string{"ludock.db", "ludock.db.identity-key/", "ludock.db.identity-key/key"}) {
		t.Fatal("archive holds", entries)
	}
	var rows int
	f.s.DB.QueryRow("SELECT COUNT(*) FROM backups").Scan(&rows)
	if used, _, _ := f.s.ArchiveBytes(ctx); rows != 0 || used != 0 {
		t.Fatal("the save counts as a game backup", rows, used)
	}
	data := f.s.Status(ctx).Data
	if data.SavedAt == 0 || data.Problem != "" || !data.NeedsCopy || data.CopiedAt != 0 {
		t.Fatal("status", data)
	}

	// Not due again yet, even after a change, until dataSoonest has passed.
	f.add(t, "world", time.Now().UnixMilli())
	if err := f.s.SaveData(ctx); err != nil || len(dataFiles(t, f.main)) != 1 {
		t.Fatal("saved again at once", err)
	}
	track, _ := f.s.dataTrack(ctx, dataSaveKey, f.main)
	track.At -= dataSoonest.Milliseconds()
	f.s.DB.SetSetting(ctx, nil, dataSaveKey, track)
	if due, err := f.s.dataDue(ctx, track, f.main, time.Now()); err != nil || !due {
		t.Fatal("a new game backup doesn't make a save due", err)
	}
	f.s.DB.Exec("DELETE FROM backups")
	if due, err := f.s.dataDue(ctx, track, f.main, time.Now()); err != nil || due {
		t.Fatal("a save is due with nothing changed", err)
	}
}

func TestDataSaveAfterSetupChanges(t *testing.T) {
	for _, c := range []struct {
		action string
		due    bool
	}{
		{"server.note.changed", true},
		{"server.added", true},
		{"server.change.confirmed", true},
		{"server.update.confirmed", false},
		{"server.restart.succeeded", false},
		{"checklist.dismissed", true},
		{"auth.link.used", true},
		{"auth.link.failed", false},
	} {
		t.Run(c.action, func(t *testing.T) {
			s := Service{DB: dbtest.Open(t)}
			if err := s.DB.WriteAudit(ctx, nil, db.AuditEntry{Action: c.action}); err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			track := dataTrack{At: now.Add(-dataSoonest).UnixMilli()}
			if due, err := s.dataDue(ctx, track, "", now); err != nil || due != c.due {
				t.Fatalf("save due after ten minutes = %v, want %v (err %v)", due, c.due, err)
			}
		})
	}
}

// A save made while the clock ran ahead doesn't hold back the next ones once
// it is corrected.
func TestSaveDataAfterClockCorrected(t *testing.T) {
	f := newDataFixture(t)
	now := time.Now()
	for _, at := range []time.Time{now.AddDate(1, 0, 0), now} {
		setDataTime(t, at)
		if err := f.s.SaveData(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if names := dataFiles(t, f.main); len(names) != 2 || names[0] != dataFileName(now) {
		t.Fatal("no save after the clock was corrected", names)
	}
}

// Each folder keeps the newest three saves and the newest of each of the
// last seven days.
func TestDataKeeps(t *testing.T) {
	var names []string
	start := time.Date(2026, 11, 20, 23, 0, 0, 0, time.UTC)
	for day := range 10 {
		for hour := range 3 {
			names = append(names, dataFileName(start.Add(-time.Duration(day)*24*time.Hour-time.Duration(hour)*time.Hour)))
		}
	}
	keep := dataKeeps(names, time.UTC)
	var kept []string
	for _, name := range names {
		if keep[name] {
			kept = append(kept, name)
		}
	}
	want := []string{"ludock-data-20261120-230000.tar", "ludock-data-20261120-220000.tar", "ludock-data-20261120-210000.tar",
		"ludock-data-20261119-230000.tar", "ludock-data-20261118-230000.tar", "ludock-data-20261117-230000.tar",
		"ludock-data-20261116-230000.tar", "ludock-data-20261115-230000.tar", "ludock-data-20261114-230000.tar"}
	if !slices.Equal(kept, want) {
		t.Fatalf("kept %v", kept)
	}
}

// A save interrupted by a restart left a partial file in the backup folder
// and a work folder beside the database. Neither looks like a save; the next
// save removes both, and not other partial files, even one of another
// installation's save in the same second. A save stopped by shutdown records
// no failure.
func TestSaveDataInterrupted(t *testing.T) {
	f := newDataFixture(t)
	partial := filepath.Join(f.main, "ludock-data-20261119-010203.tar.1a2b3c4d.partial")
	os.WriteFile(partial, []byte("half"), 0o600)
	if err := f.s.DB.SetSetting(ctx, nil, dataSaveKey, dataTrack{Writing: filepath.Base(partial), WritingIn: f.main}); err != nil {
		t.Fatal(err)
	}
	another := filepath.Join(f.main, "ludock-data-20261118-010203.tar.5e6f7a8b.partial")
	os.WriteFile(another, []byte("half"), 0o600)
	sameSecond := filepath.Join(f.main, "ludock-data-20261119-010203.tar.9c8d7e6f.partial")
	os.WriteFile(sameSecond, []byte("half"), 0o600)
	var seq int
	var name, database string
	f.s.DB.QueryRow("PRAGMA database_list").Scan(&seq, &name, &database)
	work := filepath.Join(filepath.Dir(database), ".ludock-save-0123456789abcdef")
	os.Mkdir(work, 0o700)
	os.WriteFile(filepath.Join(work, "copy.db"), []byte("half"), 0o600)
	if names, _ := f.s.Storage.dataSaves(f.main); len(names) != 0 {
		t.Fatal("a partial file counts as a save", names)
	}

	stopped, cancel := context.WithCancel(ctx)
	testHook = func(point string) {
		if point == "saving" {
			cancel()
		}
	}
	t.Cleanup(func() { testHook = nil })
	if err := f.s.SaveData(stopped); err != nil {
		t.Fatal(err)
	}
	// The stopped attempt's I/O ends on its own goroutine.
	for f.s.Storage.folders.busyIn(f.main, laneWork) > 0 {
		time.Sleep(time.Millisecond)
	}
	if track, _ := f.s.dataTrack(ctx, dataSaveKey, f.main); track.Failures != 0 || track.At != 0 {
		t.Fatal("shutdown recorded as a save or a failure", track)
	}
	for _, name := range dataFiles(t, f.main) {
		if dataName.MatchString(name) {
			t.Fatal("a stopped save published", name)
		}
	}

	if err := f.s.SaveData(ctx); err != nil {
		t.Fatal(err)
	}
	names := dataFiles(t, f.main)
	if len(names) != 3 || names[0] != filepath.Base(another) || names[1] != filepath.Base(sameSecond) || !dataName.MatchString(names[2]) || exists(work) {
		t.Fatal("after the interrupted save", names, exists(work))
	}
}

// A missing backup folder fails saving quietly: each attempt records why
// and waits, one alert goes out after several, and game backups' readiness
// doesn't change. The next save after the folder is back succeeds.
func TestSaveDataFailingFolder(t *testing.T) {
	f := newDataFixture(t)
	admin := &db.SessionUser{ID: "owner", Role: db.RoleAdmin}
	token := dbtest.Session(t, f.s.DB, admin.ID)
	var alerts []string
	f.s.DataFailed = func(_ context.Context, _ *sql.Tx, key, message string) error {
		alerts = append(alerts, key+" "+message)
		return nil
	}
	os.Remove(f.main)
	for attempt := 1; attempt <= copyAttemptsBeforeAlert+1; attempt++ {
		if err := f.s.SaveData(ctx); err != nil {
			t.Fatal(err)
		}
		track, _ := f.s.dataTrack(ctx, dataSaveKey, f.main)
		if track.Failures != attempt || track.NextAt <= time.Now().UnixMilli() || !strings.Contains(track.Problem, "missing") {
			t.Fatal(attempt, track)
		}
		// Only an explicit retry can skip the wait.
		if err := f.s.SaveData(ctx); err != nil {
			t.Fatal(err)
		}
		if again, _ := f.s.dataTrack(ctx, dataSaveKey, f.main); again.Failures != attempt {
			t.Fatal("retried before its backoff", again)
		}
		if attempt <= copyAttemptsBeforeAlert {
			if queued, err := f.s.RetryData(ctx, admin, token); err != nil || !queued {
				t.Fatal("retry", queued, err)
			}
		}
	}
	if len(alerts) != 1 || !strings.HasPrefix(alerts[0], "data-save-failed:") || !strings.Contains(alerts[0], "own data") {
		t.Fatal("alerts", alerts)
	}
	status := f.s.Status(ctx)
	if !strings.Contains(status.Data.Problem, "couldn’t save its own data") {
		t.Fatal("status", status.Data)
	}
	os.Mkdir(f.main, 0o755)
	status = f.s.Status(ctx)
	if len(status.Issues) != 0 {
		t.Fatal("saving Ludock's data affects game backups", status.Issues)
	}
	woke := false
	f.s.WakeSave = func() { woke = true }
	if _, err := f.s.SaveSettings(ctx, f.settings, admin, token); err != nil || !woke || !f.s.DataSavePending(ctx, 0) {
		t.Fatal("saving settings did not request a retry", err)
	}
	if err := f.s.SaveData(ctx); err != nil {
		t.Fatal(err)
	}
	if track, _ := f.s.dataTrack(ctx, dataSaveKey, f.main); track.Failures != 0 || track.Alerted || len(dataFiles(t, f.main)) != 1 {
		t.Fatal("after the folder came back", track)
	}
}

// A full backup folder stops at the free-space reserve, leaving nothing.
func TestSaveDataKeepsTheReserve(t *testing.T) {
	f := newDataFixture(t)
	full := f.settings
	full.ReserveBytes = maxSetting
	if err := f.s.DB.SetSetting(ctx, nil, settingsKey, full); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SaveData(ctx); err != nil {
		t.Fatal(err)
	}
	track, _ := f.s.dataTrack(ctx, dataSaveKey, f.main)
	if track.Failures != 1 || !strings.Contains(track.Problem, "minimum free space") || len(dataFiles(t, f.main)) != 0 {
		t.Fatal(track, dataFiles(t, f.main))
	}

	// Lower the reserve while the next attempt still uses the old one.
	setDataTime(t, time.UnixMilli(track.NextAt))
	testHook = func(step string) {
		if step == "saving" {
			admin := &db.SessionUser{ID: "owner", Role: db.RoleAdmin}
			if _, err := f.s.SaveSettings(ctx, f.settings, admin, dbtest.Session(t, f.s.DB, admin.ID)); err != nil {
				t.Fatal(err)
			}
		}
	}
	defer func() { testHook = nil }()
	if err := f.s.SaveData(ctx); err != nil || !f.s.DataSavePending(ctx, 0) {
		t.Fatal("the old reserve delayed the retry", err)
	}
}

// ownSave writes a save of this installation's data into folder as name.
func (f *copyFixture) ownSave(t *testing.T, folder, name string) {
	t.Helper()
	snapshot, err := f.s.DB.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer snapshot.Close()
	file, err := os.OpenFile(filepath.Join(folder, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := io.Copy(file, snapshot); err != nil {
		t.Fatal(err)
	}
}

// otherSave is a save with another installation's key, as a beta's is.
func otherSave(t *testing.T) []byte {
	t.Helper()
	var archive bytes.Buffer
	writer := tar.NewWriter(&archive)
	for name, body := range map[string][]byte{"ludock.db": []byte("beta"), "ludock.db.identity-key/key": bytes.Repeat([]byte{7}, 32)} {
		writer.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o600, Size: int64(len(body))})
		writer.Write(body)
	}
	writer.Close()
	return archive.Bytes()
}

// The second folder gets each save, verified, and keeps the same saves the
// backup folder does. Files this installation didn't write, such as a
// beta's saves, game backups, and partial files in a folder a fresh install
// was given, stay as they were. With the backup folder lost, the copies stay.
func TestCopyDataFollowsSaves(t *testing.T) {
	f := newDataFixture(t)
	// Midday, so the four saves a minute apart are of one day whenever this
	// runs: a day holds on to its newest save.
	day := time.Now().AddDate(0, 0, -30)
	old := time.Date(day.Year(), day.Month(), day.Day(), 12, 0, 0, 0, time.Local)
	others := map[string][]byte{
		dataFileName(old.Add(-48 * time.Hour)):                     otherSave(t),
		dataFileName(old.Add(-47 * time.Hour)):                     otherSave(t),
		dataFileName(old.Add(-46*time.Hour)) + ".0a1b2c3d.partial": []byte("half"),
		"0c6f3f5e-6a7b-4c1d-9e2f-3a4b5c6d7e8f.tar":                 []byte("a game backup"),
	}
	for _, folder := range []string{f.main, f.copies} {
		for name, body := range others {
			os.WriteFile(filepath.Join(folder, name), body, 0o600)
		}
	}
	for index := range 4 {
		name := dataFileName(old.Add(time.Duration(index) * time.Minute))
		for _, folder := range []string{f.main, f.copies} {
			f.ownSave(t, folder, name)
		}
	}
	for range 2 {
		if err := f.s.SaveData(ctx); err != nil {
			t.Fatal(err)
		}
		if err := f.s.CopyData(ctx); err != nil {
			t.Fatal(err)
		}
		setDataTime(t, dataNow().Add(dataEvery))
	}
	for _, folder := range []string{f.main, f.copies} {
		for name, body := range others {
			if kept, err := os.ReadFile(filepath.Join(folder, name)); err != nil || !bytes.Equal(kept, body) {
				t.Fatal("changed a file Ludock didn’t write", folder, name, err)
			}
		}
	}
	ours := func(folder string) []string {
		return slices.DeleteFunc(dataFiles(t, folder), func(name string) bool { _, other := others[name]; return other })
	}
	main, copies := ours(f.main), ours(f.copies)
	if !slices.Equal(main, copies) || len(main) != dataKeepNewest || main[0] != dataFileName(old.Add(3*time.Minute)) {
		t.Fatalf("backup folder has %v, second folder %v", main, copies)
	}
	newest := main[len(main)-1]
	original, _ := os.ReadFile(filepath.Join(f.main, newest))
	copied, _ := os.ReadFile(filepath.Join(f.copies, newest))
	if string(original) != string(copied) {
		t.Fatal("the copy differs from the save")
	}
	if track, _ := f.s.dataTrack(ctx, dataCopyKey, f.copies); track.Name != newest || track.Folder != f.copies {
		t.Fatal("copy track", track)
	}

	// Lose the backup folder between a new save and its copy.
	if err := f.s.SaveData(ctx); err != nil {
		t.Fatal(err)
	}
	os.RemoveAll(f.main)
	os.Mkdir(f.main, 0o755)
	if err := f.s.CopyData(ctx); err != nil {
		t.Fatal(err)
	}
	if after := ours(f.copies); !slices.Equal(after, copies) {
		t.Fatal("losing the backup folder removed copies", after)
	}
	if track, _ := f.s.dataTrack(ctx, dataCopyKey, f.copies); track.Failures != 1 || track.Problem != errCopySource.Message {
		t.Fatal(track)
	}
	if data := f.s.Status(ctx).Data; !strings.Contains(data.Problem, "second copy") {
		t.Fatal("status", data)
	}
	f.settings.Destination = f.other
	if data := f.s.dataStatus(ctx, f.settings); data != (DataSaveStatus{}) {
		t.Fatal("a new backup folder inherited the lost folder's copy failure", data)
	}
}

// A backup folder that a game server mounts, even read-only, would let it and
// its file helpers read the save, so nothing is written there.
func TestSaveDataRefusesGameData(t *testing.T) {
	f := newDataFixture(t)
	f.engine.AddContainer(fakedocker.GameOptions{ID: "mc", Name: "mc", Image: "itzg/minecraft-server", Running: true,
		Mounts: []docker.MountPoint{{Type: "bind", Source: f.main, Destination: "/data", RW: false}}})
	f.s.Observer = &servers.Observer{Docker: f.s.Docker, Own: self.New(nil, "")}
	if err := f.s.SaveData(ctx); err != nil {
		t.Fatal(err)
	}
	track, _ := f.s.dataTrack(ctx, dataSaveKey, f.main)
	if track.Failures != 1 || !strings.Contains(track.Problem, "overlaps game data") || len(dataFiles(t, f.main)) != 0 {
		t.Fatal(track, dataFiles(t, f.main))
	}
}

// A save damaged in the backup folder after it was verified isn't copied,
// and the second folder keeps the copies it has.
func TestCopyDataChecksTheSnapshot(t *testing.T) {
	f := newDataFixture(t)
	if err := f.s.SaveData(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.s.CopyData(ctx); err != nil {
		t.Fatal(err)
	}
	first := dataFiles(t, f.copies)
	copied := f.s.Status(ctx).Data.CopiedAt
	setDataTime(t, dataNow().Add(dataEvery))
	if err := f.s.SaveData(ctx); err != nil {
		t.Fatal(err)
	}
	saved, _ := f.s.dataTrack(ctx, dataSaveKey, f.main)
	os.WriteFile(filepath.Join(f.main, saved.Name), []byte("damaged"), 0o600)
	if err := f.s.CopyData(ctx); err != nil {
		t.Fatal(err)
	}
	if track, _ := f.s.dataTrack(ctx, dataCopyKey, f.copies); track.Failures != 1 || track.Problem != errCopySource.Message {
		t.Fatal(track)
	}
	if after := dataFiles(t, f.copies); !slices.Equal(after, first) {
		t.Fatal("second folder after a damaged save", after)
	}
	if data := f.s.Status(ctx).Data; copied == 0 || data.CopiedAt != copied || !data.NeedsCopy || data.Problem == "" || data.Waiting() {
		t.Fatal("missing previous copy or failure", data)
	}
}

// Failures in one backup folder don't delay the first save in the folder
// chosen instead.
func TestSaveDataNewFolderSavesAtOnce(t *testing.T) {
	f := newDataFixture(t)
	os.Remove(f.main)
	if err := f.s.SaveData(ctx); err != nil {
		t.Fatal(err)
	}
	woke := false
	f.s.WakeSave = func() { woke = true }
	admin := &db.SessionUser{ID: "owner", Role: db.RoleAdmin}
	if _, err := f.s.SaveSettings(ctx, Settings{Destination: f.other}, admin, dbtest.Session(t, f.s.DB, admin.ID)); err != nil {
		t.Fatal(err)
	}
	if !woke || !f.s.DataSavePending(ctx, 0) {
		t.Fatal("choosing a new folder did not request its first save")
	}
	if err := f.s.SaveData(ctx); err != nil {
		t.Fatal(err)
	}
	if len(dataFiles(t, f.other)) != 1 {
		t.Fatal("the new folder waited for the old one's retry")
	}
	if data := f.s.Status(ctx).Data; data.SavedAt == 0 || data.Problem != "" || data.Waiting() {
		t.Fatal("status", data)
	}
}

// Another installation saving into the same folders saved in the same
// second, and so did an earlier save of this one's with other data: both
// keep their names and contents, and this save, and its second copy, take
// the next free second instead. After the backup folder changes, a save
// there that takes the copied save's name is copied again, beside it.
func TestSaveDataKeepsAnotherInstallationsSave(t *testing.T) {
	f := newDataFixture(t)
	at := time.Date(2026, 11, 20, 3, 15, 0, 0, time.UTC)
	setDataTime(t, at)
	second := func(n int) string { return dataFileName(at.Add(time.Duration(n) * time.Second)) }
	other := otherSave(t)
	for _, folder := range []string{f.main, f.copies, f.other} {
		os.WriteFile(filepath.Join(folder, second(0)), other, 0o600)
	}
	os.WriteFile(filepath.Join(f.copies, second(1)), other, 0o600)
	for _, folder := range []string{f.main, f.other} {
		f.ownSave(t, folder, second(1))
	}
	earlier, _ := os.ReadFile(filepath.Join(f.main, second(1)))
	f.s.DB.SetSetting(ctx, nil, "changed", true)
	if err := f.s.SaveData(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.s.CopyData(ctx); err != nil {
		t.Fatal(err)
	}
	for folder, own := range map[string]string{f.main: second(2), f.copies: second(2)} {
		if body, _ := os.ReadFile(filepath.Join(folder, second(0))); !bytes.Equal(body, other) {
			t.Fatal("replaced another installation's save in", folder)
		}
		if !f.s.Storage.isOwnSave(folder, own, f.s.DB.IsOwnSave) {
			t.Fatal("no save of this installation's at", folder, own, dataFiles(t, folder))
		}
	}
	if body, _ := os.ReadFile(filepath.Join(f.main, second(1))); !bytes.Equal(body, earlier) {
		t.Fatal("replaced an earlier save with other data")
	}
	if data := f.s.Status(ctx).Data; data.Problem != "" || data.CopiedAt != at.UnixMilli() || data.NeedsCopy {
		t.Fatal("first copy", data)
	}

	f.s.DB.Exec(`UPDATE settings SET value_json=json_set(value_json,'$.destination',?) WHERE key='backups'`, f.other)
	if err := f.s.SaveData(ctx); err != nil {
		t.Fatal(err)
	}
	if !f.s.DataSavePending(ctx, at.UnixMilli()) || f.s.DataSavePending(ctx, 0) {
		t.Fatal("the same name with different contents needs a new copy")
	}
	if err := f.s.CopyData(ctx); err != nil {
		t.Fatal(err)
	}
	if data := f.s.Status(ctx).Data; data.Problem != "" || data.NeedsCopy {
		t.Fatal("replacement copy", data)
	}
	saved, _ := os.ReadFile(filepath.Join(f.other, second(2)))
	if copied, _ := os.ReadFile(filepath.Join(f.copies, second(3))); len(saved) == 0 || !bytes.Equal(copied, saved) {
		t.Fatal("the new folder's save wasn't copied", dataFiles(t, f.copies))
	}
}
