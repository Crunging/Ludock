package backups

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/Crunging/Ludock/internal/apperr"
	"github.com/Crunging/Ludock/internal/db"
)

// Ludock saves its own data (the database and identity key, from
// db.Snapshot) into the backup folder whenever backup storage is on, and the
// copier puts each save in the second folder too. Saves are plain files
// named ludock-data-<UTC time>.tar with no row in the backups table, so game
// backups' listing, retention, kept and size rules, browsing, and restores
// never see them; only the free-space reserve applies. Each folder keeps
// its own newest saves, pruned only right after a newer save is verified
// there, so a lost backup folder never removes the copies in the second.
// Only saves holding this installation's identity key are pruned: a folder
// can hold another's, such as a beta's.

const (
	dataEvery = 24 * time.Hour
	// dataSoonest is the shortest time between saves, when something worth
	// keeping changed since the last.
	dataSoonest    = 10 * time.Minute
	dataKeepNewest = 3
	dataKeepDays   = 7
	dataSaveKey    = "data-save"
	dataCopyKey    = "data-save-copy"
)

var dataName = regexp.MustCompile(`^ludock-data-\d{8}-\d{6}\.tar$`)

const dataStamp = "20060102-150405"

// Tests advance the save clock through retries and daily saves.
var dataNow = time.Now

func dataFileName(at time.Time) string { return "ludock-data-" + at.UTC().Format(dataStamp) + ".tar" }

// nextDataName is the save name a second after name's.
func nextDataName(name string) string {
	at, err := time.Parse(dataStamp, strings.TrimSuffix(strings.TrimPrefix(name, "ludock-data-"), ".tar"))
	if err != nil {
		return name
	}
	return dataFileName(at.Add(time.Second))
}

// dataTrack is the state of saving into one folder: the last save that
// succeeded, with the snapshot's own size and checksum, and the failures
// since in FailedIn.
type dataTrack struct {
	At           int64  `json:"at"`
	Name         string `json:"name"`
	Folder       string `json:"folder"`
	Size         int64  `json:"size"`
	Checksum     string `json:"checksum"`
	FailedIn     string `json:"failedIn,omitempty"`
	Failures     int    `json:"failures,omitempty"`
	FailingSince int64  `json:"failingSince,omitempty"`
	Problem      string `json:"problem,omitempty"`
	NextAt       int64  `json:"nextAt,omitempty"`
	Alerted      bool   `json:"alerted,omitempty"`
	// Writing is the partial file of a save being written into WritingIn,
	// so after a restart only it is removed.
	Writing   string `json:"writing,omitempty"`
	WritingIn string `json:"writingIn,omitempty"`
}

// dataOwner is what a save knows of this installation's files in a folder.
type dataOwner struct {
	// leftover is the partial file an interrupted attempt was writing there.
	leftover string
	// begin records the partial file about to be written.
	begin func(partial string) error
	// ours recognizes this installation's saves, the only ones it prunes.
	ours func(io.Reader) bool
}

// owner is the dataOwner for writing done, whose track is saved under key.
func (s *Service) owner(ctx context.Context, key string, track, done dataTrack) dataOwner {
	owner := dataOwner{ours: s.DB.IsOwnSave}
	if track.WritingIn == done.Folder {
		owner.leftover = track.Writing
	}
	// A stalled folder can return the attempt before this runs, so it sets
	// only its own fields, never a failure recorded since.
	owner.begin = func(partial string) error {
		_, err := s.DB.ExecContext(ctx, `INSERT INTO settings(key,value_json) VALUES(?,json_object('writing',?,'writingIn',?))
      ON CONFLICT(key) DO UPDATE SET value_json=json_set(value_json,'$.writing',excluded.value_json->>'writing',
        '$.writingIn',excluded.value_json->>'writingIn')`, key, partial, done.Folder)
		return err
	}
	return owner
}

// Failures in another folder don't hold back or alert for this one.
func (s *Service) dataTrack(ctx context.Context, key, folder string) (dataTrack, error) {
	return readDataTrack(ctx, s.DB, key, folder)
}

func readDataTrack(ctx context.Context, q db.RowQueryer, key, folder string) (dataTrack, error) {
	var track dataTrack
	_, err := db.ReadSetting(ctx, q, key, &track)
	if track.FailedIn != folder {
		track.FailedIn, track.Failures, track.FailingSince, track.Problem, track.NextAt, track.Alerted = "", 0, 0, "", 0, false
	}
	return track, err
}

// Move only the deadline. Another failure belongs to the same run and
// must keep its retry count and the alert already sent.
func retryData(ctx context.Context, tx *sql.Tx, settings Settings) (bool, error) {
	result, err := tx.ExecContext(ctx, `UPDATE settings SET value_json=json_set(value_json,'$.nextAt',?1)
    WHERE key IN (?2,?3) AND CASE WHEN json_valid(value_json) THEN
      value_json->>'nextAt'>?1 AND value_json->>'failedIn'=CASE key WHEN ?2 THEN ?4 ELSE ?5 END
    END`, dataNow().UnixMilli(), dataSaveKey, dataCopyKey, settings.Destination, settings.CopyTo)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n > 0, err
}

var errDataSnapshot = fail("BACKUP_DATA_SNAPSHOT", "Ludock couldn’t read its own data to save it. Check free space where Ludock keeps its data.")

// copyFile's messages assume the second folder. A save can fail in the
// backup folder too.
func dataProblem(err error) string {
	switch {
	case apperr.Is(err, "BACKUP_DATA_SNAPSHOT"):
		return errDataSnapshot.Message
	case apperr.Is(err, "BACKUP_COPY_SPACE"), apperr.Is(err, codeDisk):
		return "The backup folder is down to its minimum free space."
	case apperr.Is(err, "BACKUP_COPY_STALLED"):
		return "The backup folder stopped responding."
	case apperr.Is(err, "BACKUP_SOURCE_OVERLAP"):
		return "The backup folder overlaps game data, where game servers could read it."
	case apperr.Is(err, "BACKUP_MOUNT_UNVERIFIED"):
		return "Ludock couldn’t check that the backup folder is a mount separate from game data."
	case apperr.Is(err, "BACKUP_COPY_FOLDER"), apperr.Is(err, "BACKUP_DESTINATION"):
		return "The backup folder is missing, not mounted, or not writable."
	}
	return "The copy couldn’t be written to the backup folder."
}

// copyProblem says why a save's second copy failed, as the copier does.
func copyProblem(err error) string {
	if public, ok := apperr.As(err); ok && strings.HasPrefix(public.Code, "BACKUP_") {
		return public.Message
	}
	return errCopyFailed.Message
}

// dataDue reports whether a save into folder is due at now.
func (s *Service) dataDue(ctx context.Context, track dataTrack, folder string, now time.Time) (bool, error) {
	switch since := now.Sub(time.UnixMilli(track.At)); {
	case now.UnixMilli() < track.NextAt:
		return false, nil
	case track.At == 0:
		// Saving an empty install would leave the first administrator out for ten minutes.
		users, err := s.DB.CountUsers(ctx)
		return users > 0, err
	// A save dated in the future was made while the clock ran ahead.
	case track.Folder != folder || track.Failures > 0 || since >= dataEvery || since < 0:
		return true, nil
	case since < dataSoonest:
		return false, nil
	}
	return s.changedSince(ctx, track.At)
}

// Match server setup changes individually. Starts, stops and other routine
// activity also use the server.* prefix and can wait for the daily save.
func (s *Service) changedSince(ctx context.Context, at int64) (bool, error) {
	var changed bool
	err := s.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM backups WHERE state='complete' AND (created_at>? OR kept_at>?))
    OR EXISTS(SELECT 1 FROM audit_log WHERE created_at>? AND (action LIKE 'user.%' OR action LIKE 'settings.%' OR action LIKE 'schedule.%'
      OR action LIKE 'server.sharing.%' OR action LIKE 'availability.%'
      OR action IN ('server.added','server.removed','server.taken-over','server.change.confirmed','server.recovery.enabled',
        'server.name.changed','server.address.changed','server.note.changed',
        'checklist.dismissed','checklist.restored','notifications.configured','backup.released','backup.deleted',
        'auth.setup.completed','auth.link.used','auth.password.changed','auth.two-factor.enabled','auth.two-factor.disabled')))`,
		at, at, at).Scan(&changed)
	return changed, err
}

// SaveData saves Ludock's own data into the backup folder when a save is
// due. A failure is recorded and retried with backoff; it never affects game
// backups. The caller runs one at a time.
func (s *Service) SaveData(ctx context.Context) error {
	settings, _, err := s.SavedSettings(ctx)
	if err != nil || settings == nil {
		return err
	}
	track, err := s.dataTrack(ctx, dataSaveKey, settings.Destination)
	if err != nil {
		return err
	}
	now := dataNow()
	if due, err := s.dataDue(ctx, track, settings.Destination, now); err != nil || !due {
		return err
	}
	done := dataTrack{At: now.UnixMilli(), Name: dataFileName(now), Folder: settings.Destination}
	err = s.writeData(ctx, *settings, &done, s.owner(ctx, dataSaveKey, track, done))
	if ctx.Err() != nil {
		return nil
	}
	problem := ""
	if err != nil {
		problem = dataProblem(err)
	}
	if err := s.finishData(ctx, dataSaveKey, *settings, done, problem); err != nil {
		return err
	}
	// A second folder can become available while the archive is being written.
	if problem == "" {
		s.WakeCopies()
	}
	return nil
}

// writeData snapshots the data and publishes it as done.Name, setting
// done's size and checksum. The folder is checked like a game backup's,
// and kept apart from game data, whose file helpers could read it.
func (s *Service) writeData(ctx context.Context, settings Settings, done *dataTrack, owner dataOwner) error {
	snapshot, err := s.DB.Snapshot(ctx)
	if err != nil {
		return errDataSnapshot
	}
	defer snapshot.Close()
	done.Size, done.Checksum = snapshot.Size, snapshot.Checksum
	if testHook != nil {
		testHook("saving")
	}
	name, published := done.Name, ""
	err = s.isolate(ctx, settings.Destination, func(ctx context.Context, progress func()) error {
		if _, err := s.Storage.validateFolder(ctx, settings.Destination); err != nil {
			return err
		}
		if err := s.separateFromGames(ctx, settings.Destination, fail("BACKUP_MOUNT_UNVERIFIED", ""), true); err != nil {
			return err
		}
		progress()
		var err error
		published, err = s.Storage.publishData(ctx, snapshot, settings.Destination, name, snapshot.Size, snapshot.Checksum, settings.ReserveBytes, progress, owner)
		return err
	})
	// isolate gives up on a stalled folder while its work still runs, which
	// then owns published.
	if err == nil {
		done.Name = published
	}
	return err
}

func (saved dataTrack) canCopyFrom(folder string) bool {
	return saved.Folder == folder && saved.Name != "" && saved.Checksum != ""
}

// A save from another backup folder can share the name with different bytes.
func (copied dataTrack) matches(saved dataTrack, folder string) bool {
	return copied.Folder == folder && copied.Name == saved.Name && copied.Checksum == saved.Checksum
}

// CopyData puts the newest save in the second folder, if one is chosen and
// it isn't there yet. The copier calls it after game backups' copies, so it
// never starts I/O in a folder where theirs is running.
func (s *Service) CopyData(ctx context.Context) error {
	settings, _, err := s.SavedSettings(ctx)
	if err != nil || settings == nil || settings.CopyTo == "" {
		return err
	}
	saved, err := s.dataTrack(ctx, dataSaveKey, settings.Destination)
	if err != nil || !saved.canCopyFrom(settings.Destination) {
		return err
	}
	track, err := s.dataTrack(ctx, dataCopyKey, settings.CopyTo)
	if err != nil {
		return err
	}
	done := dataTrack{At: dataNow().UnixMilli(), Name: saved.Name, Folder: settings.CopyTo, Size: saved.Size, Checksum: saved.Checksum}
	if track.matches(saved, settings.CopyTo) || done.At < track.NextAt {
		return nil
	}
	owner := s.owner(ctx, dataCopyKey, track, done)
	err = s.isolate(ctx, settings.CopyTo, func(ctx context.Context, progress func()) error {
		if err := s.assertCopyFolder(ctx, settings.CopyTo, settings.Destination); err != nil {
			if apperr.Is(err, "BACKUP_DESTINATION") {
				if _, missing := s.Storage.ApprovedDirectory(settings.CopyTo); missing != nil {
					return errCopyMissing
				}
				return errCopyReadOnly
			}
			return err
		}
		if err := s.separateFromGames(ctx, settings.CopyTo, errCopyFailed, true); err != nil {
			if apperr.Is(err, "BACKUP_SOURCE_OVERLAP") {
				return fail("BACKUP_SOURCE_OVERLAP", "The second folder overlaps game data. Mount a separate folder.")
			}
			return err
		}
		progress()
		// copyFile checks the save against the snapshot it was made from.
		source, err := s.Storage.openNamed(saved.Folder, saved.Name)
		if err != nil {
			return errCopySource
		}
		defer source.Close()
		_, err = s.Storage.publishData(ctx, source, settings.CopyTo, saved.Name, saved.Size, saved.Checksum, settings.ReserveBytes, progress, owner)
		return err
	})
	if ctx.Err() != nil {
		return nil
	}
	problem := ""
	if err != nil {
		problem = copyProblem(err)
	} else {
		// Retry from the start of an attempt, but show when a copy finished.
		done.At = dataNow().UnixMilli()
	}
	return s.finishData(ctx, dataCopyKey, *settings, done, problem)
}

// finishData records an attempt and queues at most one alert for a run of failures.
func (s *Service) finishData(ctx context.Context, key string, settings Settings, done dataTrack, problem string) error {
	if problem == "" {
		return s.DB.SetSetting(ctx, nil, key, done)
	}
	var alert bool
	err := s.DB.Tx(ctx, func(tx *sql.Tx) error {
		// A failure under the old space limit mustn't postpone the retry
		// requested while this write was in flight.
		var current Settings
		if _, err := db.ReadSetting(ctx, tx, settingsKey, &current); err != nil || current != settings {
			return err
		}
		// Include the partial file the attempt recorded for cleanup.
		track, err := readDataTrack(ctx, tx, key, done.Folder)
		if err != nil {
			return err
		}
		if track.Failures == 0 {
			track.FailingSince = done.At
		}
		track.FailedIn = done.Folder
		track.Failures++
		track.Problem = problem
		track.NextAt = time.UnixMilli(done.At).Add(copyRetry[min(track.Failures, len(copyRetry))-1]).UnixMilli()
		alert = track.Failures >= copyAttemptsBeforeAlert && !track.Alerted && s.DataFailed != nil
		track.Alerted = track.Alerted || alert
		if err := s.DB.SetSetting(ctx, tx, key, track); err != nil {
			return err
		}
		if !alert {
			return nil
		}
		message := "Ludock couldn’t save a copy of its own data: " + problem
		if key == dataCopyKey {
			message = "The second copy of Ludock’s own data couldn’t be made: " + problem
		}
		return s.DataFailed(ctx, tx, key+"-failed:"+strconv.FormatInt(track.FailingSince, 10),
			message+" Ludock keeps trying; Settings shows when it last succeeded.")
	})
	if err == nil && alert && s.Alerted != nil {
		s.Alerted()
	}
	return err
}

// DataSaveStatus records the last successful save and copy in the chosen
// folders. The copy can belong to an earlier save while the latest waits.
type DataSaveStatus struct {
	SavedAt, CopiedAt int64
	NeedsCopy         bool
	Problem           string
	RetryAt           int64
}

// Waiting keeps Settings checking while a save, copy or retry is due.
func (d DataSaveStatus) Waiting() bool {
	if d.RetryAt > 0 {
		return d.RetryAt <= dataNow().UnixMilli()
	}
	return d.Problem == "" && (d.SavedAt == 0 || d.NeedsCopy)
}

// DataSavePending skips another storage scan while Settings waits. Show a
// new save as soon as it finishes, even if its copy is still pending.
func (s *Service) DataSavePending(ctx context.Context, shownAt int64) bool {
	settings, _, err := s.SavedSettings(ctx)
	if err != nil || settings == nil {
		return false
	}
	status := s.dataStatus(ctx, *settings)
	return status.SavedAt == shownAt && status.Waiting()
}

func (s *Service) dataStatus(ctx context.Context, settings Settings) DataSaveStatus {
	saved, err := s.dataTrack(ctx, dataSaveKey, settings.Destination)
	if err != nil {
		return DataSaveStatus{Problem: "Ludock couldn’t read when its own data was last saved."}
	}
	var status DataSaveStatus
	if saved.Folder == settings.Destination {
		status.SavedAt = saved.At
	}
	if saved.Failures > 0 {
		status.Problem = "Ludock couldn’t save its own data. " + saved.Problem
		status.RetryAt = saved.NextAt
	}
	// Until the first save here, any copy failure belongs to the old folder.
	if settings.CopyTo == "" || !saved.canCopyFrom(settings.Destination) {
		return status
	}
	copied, err := s.dataTrack(ctx, dataCopyKey, settings.CopyTo)
	if err != nil {
		if status.Problem == "" {
			status.Problem = "Ludock couldn’t read when it last copied its own data."
		}
		return status
	}
	if copied.Folder == settings.CopyTo {
		status.CopiedAt = copied.At
	}
	status.NeedsCopy = !copied.matches(saved, settings.CopyTo)
	if status.NeedsCopy && copied.Failures > 0 && status.Problem == "" {
		status.Problem = "The second copy of Ludock’s own data couldn’t be made. " + copied.Problem
		status.RetryAt = copied.NextAt
	}
	return status
}

// publishData removes the partial files of owner's leftover, writes a save
// into directory through copyFile, then removes the older saves of owner's
// there that dataKeeps doesn't keep, and returns the save's name. A name
// that holds a save with other bytes, another installation's or an earlier
// one of this one's, is left to it and the save takes the next second. A record of the save is
// kept while it is written: copyFile removes its partial file unless Ludock
// stops partway.
func (s *Storage) publishData(ctx context.Context, source io.Reader, directory, name string, size int64, checksum string,
	reserve int64, progress func(), owner dataOwner) (string, error) {
	if err := s.removeDataLeftovers(directory, owner.leftover); err != nil {
		return "", errCopyFailed
	}
	partial := partialName(name)
	if err := owner.begin(partial); err != nil {
		return "", err
	}
	saved, err := s.copyFile(ctx, source, directory, name, size, checksum, reserve, progress, time.Time{},
		&nameClaim{next: nextDataName, partial: partial})
	if err != nil {
		return "", err
	}
	name = saved.name
	names, err := s.dataSaves(directory)
	if err != nil {
		return name, nil
	}
	names = slices.DeleteFunc(names, func(saved string) bool { return saved != name && !s.isOwnSave(directory, saved, owner.ours) })
	keep := dataKeeps(names, time.Local)
	for _, saved := range names {
		// Only saves older than the one just verified make way for it.
		if !keep[saved] && saved < name {
			s.removeFile(directory, saved, nil)
		}
	}
	return name, nil
}

// dataSaves lists the saves in directory, newest first.
func (s *Storage) dataSaves(directory string) ([]string, error) {
	names, err := s.list(directory)
	if err != nil {
		return nil, err
	}
	names = slices.DeleteFunc(names, func(name string) bool { return !dataName.MatchString(name) })
	slices.Sort(names)
	slices.Reverse(names)
	return names, nil
}

func (s *Storage) isOwnSave(directory, name string, ours func(io.Reader) bool) bool {
	file, err := s.openNamed(directory, name)
	if err != nil {
		return false
	}
	defer file.Close()
	return ours(file)
}

// removeDataLeftovers removes the partial file leftover. This
// installation's saves into one folder run one at a time, so it isn't being
// written.
func (s *Storage) removeDataLeftovers(directory, leftover string) error {
	if of, ok := partialOf(leftover); !ok || !dataName.MatchString(of) {
		return nil
	}
	dir, err := s.pin(directory)
	if err != nil {
		return err
	}
	defer dir.close()
	if err := unix.Unlinkat(dir.fd, leftover, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return err
	}
	return nil
}

func (s *Storage) list(directory string) ([]string, error) {
	dir, err := s.pin(directory)
	if err != nil {
		return nil, err
	}
	defer dir.close()
	listing, err := unix.Dup(dir.fd)
	if err != nil {
		return nil, err
	}
	folder := os.NewFile(uintptr(listing), ".")
	defer folder.Close()
	return folder.Readdirnames(-1)
}

// dataKeeps returns the saves to keep among names, newest first: the newest
// dataKeepNewest, and the newest of each of the last dataKeepDays days that
// have one, in zone.
func dataKeeps(names []string, zone *time.Location) map[string]bool {
	keep := map[string]bool{}
	days := map[string]bool{}
	for index, name := range names {
		if index < dataKeepNewest {
			keep[name] = true
		}
		at, err := time.ParseInLocation(dataStamp, strings.TrimSuffix(strings.TrimPrefix(name, "ludock-data-"), ".tar"), time.UTC)
		if err != nil {
			continue
		}
		day := at.In(zone).Format(time.DateOnly)
		if !days[day] && len(days) < dataKeepDays {
			days[day] = true
			keep[name] = true
		}
	}
	return keep
}
