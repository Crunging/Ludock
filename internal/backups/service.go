package backups

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Crunging/Ludock/internal/apperr"
	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/datasize"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/docker"
	"github.com/Crunging/Ludock/internal/helper"
	"github.com/Crunging/Ludock/internal/identity"
	"github.com/Crunging/Ludock/internal/locks"
	"github.com/Crunging/Ludock/internal/servers"
	"github.com/Crunging/Ludock/internal/textutil"
)

type Backup struct {
	ID       string
	ServerID string
	Roots    []Root
	// GameType is the game the server ran when the backup was taken.
	GameType  string
	Size      int64
	Checksum  string
	CreatedAt int64
	State     string
	// KeptAt is when an administrator kept the backup, 0 if not kept;
	// retention never removes a kept backup.
	KeptAt int64
	Note   string
	// Reason is the work that took the backup for its own protection:
	// "restore" or "update", or empty.
	Reason string
	// CopyState is the second copy's state: "" for none, "pending",
	// "complete", or "failed" (still retried); CopyError says why the last
	// attempt failed.
	CopyState, CopyError string
	// List sets CopyRetryAt while a failed copy waits for its next attempt.
	CopyRetryAt int64
	// FolderAway is set by ArchiveFolder and Locate when the folder the
	// backup was saved in can't be opened or isn't responding.
	FolderAway bool
	// Missing is set by ArchiveFolder when its archive is in none of the
	// folders it could be in, and every one of them could be looked into.
	Missing bool
	// CopyAway is set by ArchiveFolder when the archive is missing or
	// damaged in its own folder and a second copy's folder can't be opened
	// or isn't responding.
	CopyAway bool
	// found is set by ArchiveFolder when it located the archive.
	found bool

	// FromCopy is set by ArchiveFolder when the archive is read from the
	// second copy, and Copying by List while the copy is being made.
	FromCopy, Copying bool
	fingerprint       string
	destination       string
	copyDestination   string
	copyAttempts      int
	copyNextAt        int64
	// copyPrevious holds a verified copy made before the second folder
	// changed, until the new folder has one.
	copyPrevious string
	// A verified copy promoted to the backup folder survives later changes
	// of the second disk. Retention still needs the original destination.
	copyPromoted string
}

type Service struct {
	DB       *db.DB
	Storage  *Storage
	Helpers  *Helpers
	Docker   *docker.Client
	Observer *servers.Observer
	Locks    *locks.Table
	// CopyFailed queues the alert for a second copy that still fails after
	// several attempts, inside the transaction that records it; problem is
	// public text. Alerted runs after that transaction commits.
	CopyFailed func(ctx context.Context, tx *sql.Tx, backupID, serverID, problem string) error
	// DataFailed queues the alert for saving Ludock's own data, or its
	// second copy, failing again and again; message is public text.
	DataFailed func(ctx context.Context, tx *sql.Tx, key, message string) error
	Alerted    func()
	// WakeSave asks the background worker to check for a due save.
	WakeSave func()

	copies copies

	// initMu serializes Initialize: a backup that finds no settings waits
	// for setup already under way instead of failing as unconfigured. It
	// also guards copyRetryAt.
	initMu      sync.Mutex
	copyRetryAt time.Time

	// deletionCursor is where the next FinishDeletions batch starts, so rows
	// that keep failing cannot hold back the ones after them.
	// mountedData holds, by server ID, the binding revision of servers
	// whose data a helper last found holding a mount the host added.
	mountedData sync.Map

	deletionMu     sync.Mutex
	deletionCursor struct {
		created int64
		id      string
	}
}

// deletionBatch is how many deleting rows one FinishDeletions call retries.
var deletionBatch = 100

const settingsKey = "backups"

var (
	errNotFound = fail("BACKUP_NOT_FOUND", "Backup not found.")
	errKept     = fail("BACKUP_KEPT", "This backup is kept. Release it before deleting it.")
	// errSettingsChanged is a save made from a page older than the settings.
	errSettingsChanged = fail("BACKUP_SETTINGS_CHANGED", "Backup settings changed in another window. Reload the page and save again.")
)

const backupColumns = "id,server_id,binding_fingerprint,destination,roots_json,size,checksum,created_at,state,COALESCE(kept_at,0),note,reason," +
	"copy_destination,copy_state,copy_error,copy_attempts,copy_next_at,copy_previous,copy_promoted,game_type"

func scanBackup(s interface{ Scan(...any) error }) (*Backup, error) {
	var backup Backup
	var roots string
	if err := s.Scan(&backup.ID, &backup.ServerID, &backup.fingerprint, &backup.destination, &roots, &backup.Size,
		&backup.Checksum, &backup.CreatedAt, &backup.State, &backup.KeptAt, &backup.Note, &backup.Reason,
		&backup.copyDestination, &backup.CopyState, &backup.CopyError, &backup.copyAttempts, &backup.copyNextAt,
		&backup.copyPrevious, &backup.copyPromoted, &backup.GameType); err != nil {
		return nil, err
	}
	json.Unmarshal([]byte(roots), &backup.Roots)
	return &backup, nil
}

// List lists a server's backups, newest first.
func (s *Service) List(ctx context.Context, serverID string) ([]Backup, error) {
	now := db.Now()
	copying := s.copies.active()
	return db.Collect(ctx, s.DB, func(row db.Scanner) (Backup, error) {
		backup, err := scanBackup(row)
		if err != nil {
			return Backup{}, err
		}
		backup.Copying = backup.ID == copying
		if !backup.Copying && backup.CopyError != "" && backup.copyNextAt > now {
			backup.CopyRetryAt = backup.copyNextAt
		}
		return *backup, nil
	}, "SELECT "+backupColumns+" FROM backups WHERE server_id=? ORDER BY created_at DESC,id", serverID)
}

// Get returns a complete backup of a server.
func (s *Service) Get(ctx context.Context, serverID, id string) (*Backup, error) {
	backup, err := scanBackup(s.DB.QueryRowContext(ctx, "SELECT "+backupColumns+" FROM backups WHERE server_id=? AND id=?", serverID, id))
	if errors.Is(err, sql.ErrNoRows) || (err == nil && backup.State != "complete") {
		return nil, errNotFound
	}
	return backup, err
}

// ReadFolder never falls back to the original for a second-copy request.
// On a backup already marked FolderAway, copyFolder can return the original's folder.
func (s *Service) ReadFolder(backup *Backup, copyOnly bool) (string, error) {
	if !copyOnly {
		return s.ArchiveFolder(backup)
	}
	folder, err := s.copyFolder(backup)
	if errors.Is(err, errArchiveMissing) || (err == nil && folder == backup.destination) {
		return "", fail("INVALID_BACKUP", "The second copy is unavailable. Check the backup again.")
	}
	return folder, err
}

func (s *Service) Open(ctx context.Context, serverID, id string, copyOnly bool) (io.ReadCloser, error) {
	backup, err := s.Get(ctx, serverID, id)
	if err != nil {
		return nil, err
	}
	folder, err := s.ReadFolder(backup, copyOnly)
	if err != nil {
		return nil, err
	}
	return s.Storage.Open(folder, backup.ID)
}

// errDeleteAway refuses a deletion that would leave its archive behind
// without the person saying so.
var errDeleteAway = fail("BACKUP_FOLDER_AWAY", "The folder this backup was saved in can’t be reached. Reload the page to remove the backup from Ludock anyway.")

// Delete removes a backup under the server and storage locks. It also
// finishes an interrupted deletion. With forget, a backup whose folder can't
// be reached is removed from Ludock with its second copies, leaving its
// archive wherever it is; left reports that. assertAccess checks the
// requester through the transaction that marks the backup deleting.
func (s *Service) Delete(ctx context.Context, serverID, id string, forget bool, assertAccess func(*sql.Tx) error) (left bool, err error) {
	backup, err := scanBackup(s.DB.QueryRowContext(ctx, "SELECT "+backupColumns+" FROM backups WHERE server_id=? AND id=? AND state IN ('complete','deleting')",
		serverID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return false, errNotFound
	}
	if err != nil {
		return false, err
	}
	release, err := s.Locks.AcquirePreempting(ctx, []string{locks.ServerKey(serverID), locks.StorageKey}, nil)
	if err != nil {
		return false, err
	}
	defer release()
	// Retention may have removed it while this waited for the locks.
	if exists, err := s.Exists(ctx, id, false); err != nil || !exists {
		return false, cmp.Or(err, error(errNotFound))
	}
	if assertAccess != nil {
		if err := s.DB.Tx(ctx, assertAccess); err != nil {
			return false, err
		}
	}
	err = s.remove(ctx, backup, assertAccess, false)
	if errors.Is(err, errFolderAway) || errors.Is(err, errFolderStalled) {
		if !forget {
			if errors.Is(err, errFolderAway) {
				err = errDeleteAway
			}
			return false, err
		}
		left, err = true, s.remove(ctx, backup, assertAccess, true)
	}
	// The archive is gone; its copy goes once the second folder is back.
	if errors.Is(err, errCopyPending) {
		err = nil
	}
	return left && err == nil, err
}

// remove marks a backup deleting before unlinking its archive, so an
// interrupted removal leaves a row that is never offered and is retried by
// Delete or Prune. If assertAccess refuses in the marking transaction, the
// backup is left as it was. A folder that can't be reached leaves it as it
// was too, unless forget, which removes the row without touching the folder.
func (s *Service) remove(ctx context.Context, backup *Backup, assertAccess func(*sql.Tx) error, forget bool) error {
	if !forget {
		if err := s.reach(backup.destination, errFolderStalled, measureWait, func(func()) error {
			return s.Storage.reachable(backup.destination)
		}); err != nil {
			return err
		}
	}
	marked := false
	mark := func() error {
		err := s.DB.Tx(ctx, func(tx *sql.Tx) error {
			if assertAccess != nil {
				if err := assertAccess(tx); err != nil {
					return err
				}
			}
			// Kept between listing and marking, the backup stays.
			result, err := tx.ExecContext(ctx, "UPDATE backups SET state='deleting' WHERE id=? AND (state='deleting' OR kept_at IS NULL)", backup.ID)
			if err != nil {
				return err
			}
			if changed, err := result.RowsAffected(); err != nil || changed == 0 {
				return errKept
			}
			return nil
		})
		marked = err == nil
		return err
	}
	check := mark
	if assertAccess == nil || forget {
		if err := mark(); err != nil {
			return err
		}
		check = nil
	}
	if !forget {
		// The folder can stop responding after the look above. A removal
		// given up on must not mark the backup once this has returned and
		// its locks are released; one already marked is an interrupted
		// removal, finished by Delete or Prune.
		if err := s.Storage.folders.run(context.Background(), backup.destination, lookOptions(errFolderStalled, copyStall),
			func(c *folderCall) error {
				guarded := check
				if check != nil {
					guarded = func() error { return c.unlessGivenUp(check, errFolderStalled) }
				}
				return s.Storage.Remove(backup.destination, backup.ID, guarded)
			}); err != nil {
			return err
		}
		// Remove checks only when the archive exists.
		if !marked {
			if err := mark(); err != nil {
				return err
			}
		}
		// A backup that failed before it was recorded may have left a partial file.
		if err := s.reach(backup.destination, errFolderStalled, copyStall, func(func()) error {
			return s.Storage.RemovePartial(backup.destination, backup.ID)
		}); err != nil {
			return err
		}
	}
	if handed, err := s.markCopyRemoval(ctx, backup.ID); err != nil || handed {
		return cmp.Or(err, errCopyPending)
	}
	_, err := s.DB.ExecContext(ctx, "DELETE FROM backups WHERE id=?", backup.ID)
	return err
}

// SavedSettings returns the saved settings, whether any value (even null)
// was saved, and whether it validates.
func (s *Service) SavedSettings(ctx context.Context) (*Settings, bool, error) {
	var raw json.RawMessage
	found, err := s.DB.Setting(ctx, settingsKey, &raw)
	if err != nil || !found {
		return nil, found, err
	}
	var settings Settings
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if string(raw) == "null" || decoder.Decode(&settings) != nil || !settings.valid() {
		return nil, true, nil
	}
	return &settings, true, nil
}

// SaveSettings validates and stores settings while admin is still an
// administrator signed in with tokenHash.
func (s *Service) SaveSettings(ctx context.Context, settings Settings, admin *db.SessionUser, tokenHash string) (Settings, error) {
	if !settings.valid() {
		return s.Storage.ValidateSettings(ctx, settings)
	}
	var destination string
	err := s.checkFolder(ctx, settings.Destination, saveWait, func(ctx context.Context) error {
		var err error
		destination, err = s.Storage.validateFolder(ctx, settings.Destination)
		return err
	})
	if err != nil {
		return settings, err
	}
	settings.Destination = destination
	// A second folder that is away doesn't block other changes; the copier
	// checks it before every copy.
	saved, _, err := s.SavedSettings(ctx)
	unchanged := err == nil && saved != nil && saved.CopyTo == settings.CopyTo && saved.Destination == settings.Destination
	if !unchanged && settings.CopyTo != "" {
		err := s.checkFolder(ctx, settings.CopyTo, saveWait, func(ctx context.Context) error { return s.ValidateCopyFolder(ctx, settings) })
		if errors.Is(err, errFolderStalled) {
			err = errCopyStalled
		}
		if err != nil {
			return settings, err
		}
	}
	// Validation can wait on Docker; the admin's session is checked again
	// in the transaction that saves.
	err = s.DB.AdminMutation(ctx, admin.ID, tokenHash, db.Now(), func(tx *sql.Tx) error {
		// Skipped validation holds only if the folders weren't changed since.
		if unchanged {
			var current Settings
			if found, err := db.ReadSetting(ctx, tx, settingsKey, &current); err != nil || !found ||
				current.CopyTo != settings.CopyTo || current.Destination != settings.Destination {
				return errSettingsChanged
			}
		}
		if err := s.DB.SetSetting(ctx, tx, settingsKey, settings); err != nil {
			return err
		}
		if err := retarget(ctx, tx, settings.CopyTo); err != nil {
			return err
		}
		_, err := retryData(ctx, tx, settings)
		return err
	})
	if err == nil {
		s.wakeStorage(settings)
	}
	return settings, authz.AdminMutationError(err)
}

// RetryData brings failed saves and copies forward without submitting any
// edits the administrator has open in Advanced.
func (s *Service) RetryData(ctx context.Context, admin *db.SessionUser, tokenHash string) (bool, error) {
	var settings Settings
	var queued bool
	err := s.DB.AdminMutation(ctx, admin.ID, tokenHash, db.Now(), func(tx *sql.Tx) error {
		found, err := db.ReadSetting(ctx, tx, settingsKey, &settings)
		if err != nil || !found {
			return err
		}
		queued, err = retryData(ctx, tx, settings)
		return err
	})
	if err == nil && queued {
		s.wakeStorage(settings)
	}
	return queued, authz.AdminMutationError(err)
}

func (s *Service) wakeStorage(settings Settings) {
	if s.WakeSave != nil {
		s.WakeSave()
	}
	if settings.CopyTo != "" {
		s.WakeCopies()
	}
}

// Initialize enables the first approved root with the default reserve, unless
// an administrator has ever saved backup settings, then starts second copies
// to a found copy folder.
func (s *Service) Initialize(ctx context.Context) error {
	s.initMu.Lock()
	defer s.initMu.Unlock()
	saved, found, err := s.SavedSettings(ctx)
	if err != nil {
		return err
	}
	// Any saved value, including null, is an administrator decision.
	if !found {
		if err := s.enable(ctx); err != nil {
			return err
		}
		if saved, _, err = s.SavedSettings(ctx); err != nil {
			return err
		}
	}
	if saved == nil {
		return nil
	}
	if !found && s.WakeSave != nil {
		s.WakeSave()
	}
	return s.startCopies(ctx, *saved)
}

func (s *Service) enable(ctx context.Context) error {
	if testHook != nil {
		testHook("initializing")
	}
	roots := s.Storage.Roots
	if len(roots) == 0 {
		return nil
	}
	settings := Settings{Destination: roots[0], ReserveBytes: DefaultReserve}
	if _, err := s.Storage.ValidateSettings(ctx, settings); err != nil {
		return nil
	}
	observed, err := s.Observer.List(ctx)
	if err != nil {
		return nil
	}
	for _, entry := range observed {
		if s.AssertSeparateDestination(ctx, entry.Observation, settings) != nil {
			return nil
		}
	}
	encoded, _ := json.Marshal(settings)
	return s.DB.Tx(ctx, func(tx *sql.Tx) error {
		// A decision saved while validation awaited I/O wins.
		result, err := tx.ExecContext(ctx, "INSERT INTO settings(key,value_json) VALUES('backups',?) ON CONFLICT(key) DO NOTHING", string(encoded))
		if err != nil {
			return err
		}
		if changed, _ := result.RowsAffected(); changed > 0 {
			return s.DB.WriteAudit(ctx, tx, db.AuditEntry{Action: "settings.backups.auto_enabled", TargetType: "settings"})
		}
		return nil
	})
}

// foundCopyRetry spaces out checks of a found copy folder that failed one,
// and foundCopyWait bounds one check, which also asks Docker.
const (
	foundCopyRetry = time.Minute
	foundCopyWait  = 30 * time.Second
)

// errMeasuring refuses a check while an earlier one waits on the folder.
var errMeasuring = errors.New("copy folder still being checked")

// startCopies copies every backup to the found copy folder, unless an
// administrator chose a second folder or none. Mounting it says the owner
// wants the copy.
func (s *Service) startCopies(ctx context.Context, saved Settings) error {
	found := s.Storage.FoundCopy()
	if saved.CopyChosen || saved.CopyTo != "" || found == "" || found == saved.Destination || time.Now().Before(s.copyRetryAt) {
		return nil
	}
	settings := saved
	settings.CopyTo = found
	// A share that stops responding mustn't hold up the storage work after
	// this, and each folder has one check waiting on it at most.
	err := s.Storage.folders.run(context.Background(), found, guardOptions{lane: laneMeasure, claim: true, limit: foundCopyWait,
		stalled: errCopyStalled, busy: errMeasuring}, func(*folderCall) error { return s.ValidateCopyFolder(ctx, settings) })
	if errors.Is(err, errMeasuring) {
		return nil
	}
	if err != nil {
		s.copyRetryAt = time.Now().Add(foundCopyRetry)
		return nil
	}
	started := false
	err = s.DB.Tx(ctx, func(tx *sql.Tx) error {
		// A choice saved while the folder was checked wins.
		raw, found, err := db.RawSetting(ctx, tx, settingsKey)
		if err != nil || !found {
			return err
		}
		var current Settings
		if json.Unmarshal([]byte(raw), &current) != nil || current != saved {
			return nil
		}
		if err := s.DB.SetSetting(ctx, tx, settingsKey, settings); err != nil {
			return err
		}
		if err := retarget(ctx, tx, settings.CopyTo); err != nil {
			return err
		}
		started = true
		return s.DB.WriteAudit(ctx, tx, db.AuditEntry{Action: "settings.backups.copy_auto_enabled", TargetType: "settings"})
	})
	if err == nil && started {
		s.WakeCopies()
	}
	return err
}

// ForBackup returns validated settings, initializing them if needed: a
// backup due at startup can run before the first background tick.
func (s *Service) ForBackup(ctx context.Context) (Settings, error) {
	settings, _, err := s.SavedSettings(ctx)
	if err != nil {
		return Settings{}, err
	}
	if settings == nil {
		if err := s.Initialize(ctx); err != nil {
			return Settings{}, err
		}
		if settings, _, err = s.SavedSettings(ctx); err != nil {
			return Settings{}, err
		}
	}
	if settings == nil {
		return Settings{}, fail("BACKUPS_NOT_CONFIGURED", "Backups are off until a backup folder is chosen in Settings.")
	}
	return s.Storage.ValidateSettings(ctx, *settings)
}

// ArchiveBytes is the size of complete backups, and of the kept ones among
// them. An unreadable total is an error, never zero: zero would let backups
// grow past the total limit.
func (s *Service) ArchiveBytes(ctx context.Context) (total, kept int64, err error) {
	err = s.DB.QueryRowContext(ctx, `SELECT COALESCE(SUM(size),0), COALESCE(SUM(CASE WHEN kept_at IS NULL THEN 0 ELSE size END),0)
    FROM backups WHERE state='complete'`).Scan(&total, &kept)
	return total, kept, err
}

// FoundBytes is ArchiveBytes without the backups whose archives are gone
// from their folder and from any second copy, or the wrong size there, as
// the total limit counts them. It lists each folder once; a folder that
// can't be listed counts all its backups.
func (s *Service) FoundBytes(ctx context.Context) (total, kept int64, err error) {
	total, kept, _, err = s.foundBytes(ctx, 0, nil)
	return total, kept, err
}

// foundBytes is FoundBytes, and whether a folder couldn't be listed. With a
// budget above 0, no folder is looked into once it is spent, and those
// folders count as not listed. Each look keeps its full wait: one given up
// early would hold a healthy folder as not responding.
func (s *Service) foundBytes(ctx context.Context, budget time.Duration, latest map[string]ArchiveStatus) (total, kept int64, unlisted bool, err error) {
	start := time.Now()
	list, err := db.Collect(ctx, s.DB, scanBackup, "SELECT "+backupColumns+`
    FROM backups WHERE state='complete' ORDER BY server_id,created_at DESC,id`)
	if err != nil {
		return 0, 0, false, err
	}
	// A nil listing is a folder that couldn't be listed.
	listings := map[string]map[string]int64{}
	listing := func(folder string) map[string]int64 {
		sizes, seen := listings[folder]
		if !seen {
			var listed map[string]int64
			if (budget == 0 || time.Since(start) < budget) && s.reach(folder, errFolderStalled, measureWait, func(func()) error {
				var err error
				listed, err = s.Storage.archives(folder)
				return err
			}) == nil {
				sizes = listed
			}
			listings[folder] = sizes
		}
		return sizes
	}
	for _, backup := range list {
		_, seen := latest[backup.ServerID]
		newest := latest != nil && !seen
		var found, unchecked, fromCopy bool
		for i, folder := range backup.archiveFolders() {
			if folder == "" {
				continue
			}
			sizes := listing(folder)
			if sizes == nil {
				unlisted, unchecked = true, true
				// The limit already counts this archive. Only coverage needs to look further.
				if !newest {
					break
				}
				continue
			}
			if size, ok := sizes[backup.ID+".tar"]; ok && size == backup.Size {
				found, fromCopy = true, i > 0
				break
			}
		}
		missing := !found && !unchecked
		if newest {
			latest[backup.ServerID] = ArchiveStatus{ID: backup.ID, CreatedAt: backup.CreatedAt, Reason: backup.Reason,
				Missing: missing, Unchecked: !found && unchecked, FromCopy: fromCopy}
		}
		if missing {
			continue
		}
		total += backup.Size
		if backup.KeptAt != 0 {
			kept += backup.Size
		}
	}
	return total, kept, unlisted, nil
}

// unlimited stands in for "no total limit"; it fits JSON's exact integers.
const unlimited = maxSetting

// Remaining is the archive budget left under the total limit, if one is set.
func Remaining(settings Settings, used, kept int64) (int64, error) {
	if settings.MaxBytes == 0 {
		return unlimited, nil
	}
	if available := settings.MaxBytes - used; available > 0 {
		return available, nil
	}
	return 0, CapacityError(codeLimit, kept)
}

// The problems behind a backup that can't fit, as error codes: the disk is
// at its reserve, backups have reached the total limit, or this backup
// doesn't fit under it.
const (
	codeDisk  = "BACKUP_CAPACITY"
	codeLimit = "BACKUP_LIMIT"
	codeOver  = "BACKUP_OVER_LIMIT"
)

// CapacityError reports a backup that can't fit, saying how much kept
// backups hold when they are part of the reason.
func CapacityError(code string, kept int64) error {
	problem := "The backup disk is down to its minimum free space."
	advice := " Delete backups you no longer need, or free space on the backup disk."
	switch code {
	case codeLimit:
		problem = "Backups have reached their total size limit."
	case codeOver:
		problem = "The backup doesn’t fit under the total size limit."
	}
	if code != codeDisk {
		advice = " Delete backups you no longer need, or raise the limit in Settings."
	}
	if kept > 0 {
		advice += " Kept backups use " + datasize.Format(kept) + "; release ones you no longer need so they can be deleted."
	}
	return fail(code, problem+advice)
}

// ExplainCapacity rewords a lack of room to say how much kept backups hold.
func ExplainCapacity(err error, kept int64) error {
	for _, code := range []string{codeDisk, codeLimit, codeOver} {
		if apperr.Is(err, code) {
			return CapacityError(code, kept)
		}
	}
	return err
}

// Issue is a public readiness problem.
type Issue struct{ Code, Message string }

// readinessIssue keeps Docker and filesystem errors, which can contain host
// paths or credentials, out of the result.
func readinessIssue(err error, fallback Issue) Issue {
	if public, ok := apperr.As(err); ok {
		return Issue{Code: public.Code, Message: public.Message}
	}
	return fallback
}

// ArchiveStatus comes from the storage listing. A matching file size is
// evidence of presence only. Restore still checks the contents.
type ArchiveStatus struct {
	ID                           string
	CreatedAt                    int64
	Reason                       string
	Missing, Unchecked, FromCopy bool
}

// StorageStatus is the storage readiness shown to administrators.
type StorageStatus struct {
	Configured  bool
	Destination string
	// ArchiveBytes and KeptBytes count the archives found; while a folder
	// can't be listed (Unlisted), its backups count as recorded.
	ArchiveBytes   int64
	KeptBytes      int64
	Unlisted       bool
	MaxBytes       int64 // 0 when there is no total limit
	ReserveBytes   int64
	AvailableBytes int64 // -1 when unknown
	Issues         []Issue
	// CopyTo is the second copy's folder, if any. Its problem never stops
	// backups, so it isn't among Issues.
	CopyTo string
	// CopyFound: Ludock chose CopyTo because it found the folder mounted.
	CopyFound          bool
	CopyAvailableBytes int64 // -1 when unknown
	CopyIssue          string
	Data               DataSaveStatus
	// Removed are the servers removed from Ludock that still have backups,
	// which no server list shows.
	Removed []RemovedServer
	Latest  map[string]ArchiveStatus
}

type RemovedServer struct {
	ID, Name string
	Backups  int
}

// inspect checks storage; for a server, room its backups' retention may free
// before a backup counts as room. measure counts the archives found, within
// one wait, for both the usage shown and the limit.
func (s *Service) inspect(ctx context.Context, serverID string, measure bool) (StorageStatus, *Settings) {
	settings, found, _ := s.SavedSettings(ctx)
	used, kept, err := s.ArchiveBytes(ctx)
	status := StorageStatus{Configured: found, ArchiveBytes: used, KeptBytes: kept, AvailableBytes: -1, CopyAvailableBytes: -1}
	if err != nil {
		status.Issues = append(status.Issues, Issue{"BACKUP_RECORDS_UNAVAILABLE", "Ludock could not read its backup records. Try again."})
		return status, nil
	}
	measured := false
	if measure {
		latest := map[string]ArchiveStatus{}
		if used, kept, unlisted, err := s.foundBytes(ctx, measureWait, latest); err == nil {
			status.Latest = latest
			status.ArchiveBytes, status.KeptBytes, status.Unlisted, measured = used, kept, unlisted, true
		}
	}
	if settings == nil {
		code := "BACKUP_SETTINGS_INVALID"
		if !found {
			code = "BACKUPS_NOT_CONFIGURED"
		}
		status.Issues = append(status.Issues, Issue{code, "No usable backup folder is chosen in Settings."})
		return status, nil
	}
	status.Destination, status.MaxBytes, status.ReserveBytes = settings.Destination, settings.MaxBytes, settings.ReserveBytes
	status.Data = s.dataStatus(ctx, *settings)
	status.CopyFound = settings.CopyTo != "" && !settings.CopyChosen
	if status.CopyTo = settings.CopyTo; status.CopyTo != "" {
		// A share that stops responding mustn't hold up the page, and each
		// folder has one reading waiting on it at most.
		var available int64
		err := s.Storage.folders.run(context.Background(), settings.CopyTo, guardOptions{lane: laneMeasure, claim: true,
			limit: measureWait, stalled: errCopyStalled, hook: "measuring"}, func(*folderCall) error {
			var err error
			if available, err = s.Storage.AvailableBytes(settings.CopyTo); err != nil {
				available = -1
			}
			return nil
		})
		if err != nil {
			status.CopyIssue = errCopyStalled.Message
		} else if status.CopyAvailableBytes = available; available < 0 {
			status.CopyIssue = errCopyMissing.Message
		}
	}
	freed := int64(-1)
	removable := func() int64 {
		if freed < 0 {
			freed = 0
			if serverID != "" {
				freed = s.removable(ctx, serverID, *settings)
			}
		}
		return freed
	}
	_, err = Remaining(*settings, status.ArchiveBytes, status.KeptBytes)
	if err != nil && !measured {
		// Only then are archives looked for: lost ones don't hold up a backup.
		if found, foundKept, failed := s.FoundBytes(ctx); failed == nil {
			_, err = Remaining(*settings, found-removable(), foundKept)
		}
	}
	if err != nil {
		status.Issues = append(status.Issues, readinessIssue(err, Issue{"BACKUP_CAPACITY", "The backup size limit could not be checked."}))
	}
	// A share or Docker that stops responding mustn't hold up the page.
	err = s.checkFolder(ctx, settings.Destination, measureWait, func(ctx context.Context) error {
		_, err := s.Storage.ValidateSettings(ctx, *settings)
		return err
	})
	if err != nil {
		status.Issues = append(status.Issues, readinessIssue(err, Issue{"BACKUP_DESTINATION",
			"The backup folder is missing or can’t be reached. Check its mount and LUDOCK_BACKUP_ROOTS."}))
		return status, nil
	}
	var available int64
	err = s.reach(settings.Destination, errFolderStalled, measureWait, func(func()) error {
		var err error
		available, err = s.Storage.AvailableBytes(settings.Destination)
		return err
	})
	if err != nil {
		status.Issues = append(status.Issues, readinessIssue(err, Issue{"BACKUP_DISK_UNAVAILABLE",
			"Free space on the backup disk couldn’t be checked. Check that the backup folder can be reached and written."}))
	} else {
		status.AvailableBytes = available
		if available <= settings.ReserveBytes && available+removable() <= settings.ReserveBytes {
			status.Issues = append(status.Issues, readinessIssue(CapacityError(codeDisk, status.KeptBytes), Issue{}))
		}
	}
	return status, settings
}

func (s *Service) Status(ctx context.Context) StorageStatus {
	status, _ := s.inspect(ctx, "", true)
	status.Removed = s.removedServers(ctx)
	return status
}

func (s *Service) removedServers(ctx context.Context) []RemovedServer {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, panel_name, (SELECT COUNT(*) FROM backups WHERE server_id = logical_servers.id
    AND state = 'complete') AS complete FROM logical_servers WHERE `+identity.RemovedServer+` AND complete > 0
    ORDER BY panel_name COLLATE NOCASE, id`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var removed []RemovedServer
	for rows.Next() {
		var server RemovedServer
		if rows.Scan(&server.ID, &server.Name, &server.Backups) != nil {
			return nil
		}
		removed = append(removed, server)
	}
	return removed
}

// Preflight is advisory only: no helpers, locks, stops, archive writes, or
// data scans. Execution repeats its checks after acquiring locks.
type Preflight struct {
	Ready     bool
	CheckedAt int64
	Issues    []Issue
}

func (s *Service) Preflight(ctx context.Context, server *servers.Context) Preflight {
	status, settings := s.inspect(ctx, server.Logical.ID, false)
	issues := slices.Clone(status.Issues)
	check := func(err error, fallback Issue) {
		if err != nil {
			issues = append(issues, readinessIssue(err, fallback))
		}
	}
	_, err := s.planRoots(ctx, server)
	check(err, Issue{"BACKUP_ROOT_UNAVAILABLE", "The server’s data folders couldn’t be checked. Review the folders mounted into it."})
	if issue := s.hostMountIssue(server); issue != nil && err == nil {
		issues = append(issues, *issue)
	}
	if settings != nil {
		check(s.AssertSeparateDestination(ctx, server.Observation, *settings), Issue{"BACKUP_MOUNT_UNVERIFIED",
			"Ludock couldn’t confirm that the backup folder is separate from game data. Check the backup mount."})
	}
	info, err := s.Docker.Inspect(ctx, server.Container.ID)
	if err == nil {
		err = AssertDataOperationState(info.State.Status)
	}
	check(err, Issue{"SERVER_STATE_UNAVAILABLE", "The server's current state could not be checked. Check its Docker connection and try again."})
	check(s.AssertNoOtherWriters(ctx, server, ""), Issue{"BACKUP_WRITERS_UNVERIFIED",
		"Ludock could not check for other containers writing to this server's data. Check its Docker connection and try again."})
	return Preflight{Ready: len(issues) == 0, CheckedAt: time.Now().UnixMilli(), Issues: issues}
}

// planRoots plans a backup's read-only helper.
func (s *Service) planRoots(ctx context.Context, server *servers.Context) (*Plan, error) {
	own, err := s.Storage.Own.Read(ctx)
	if err != nil {
		return nil, err
	}
	if server.Container.FolderProblem != nil {
		return nil, server.Container.FolderProblem
	}
	return PlanRoots(server, own, true)
}

// AssertReady runs the checks that need no stop, so a backup that cannot
// succeed never takes the server offline.
// protected backups, such as a restore's source, aren't counted as room.
func (s *Service) AssertReady(ctx context.Context, server *servers.Context, protected ...string) error {
	plan, err := s.planRoots(ctx, server)
	if err != nil {
		return err
	}
	settings, err := s.ForBackup(ctx)
	if err != nil {
		return err
	}
	if err := s.AssertSeparateDestination(ctx, server.Observation, settings); err != nil {
		return err
	}
	smallest := smallestArchive(plan.Roots)
	// MakeRoom applies retention before the stop, so what it may remove
	// counts as room here.
	err = s.assertRoom(ctx, settings, smallest, 0)
	if capacity(err) {
		err = s.assertRoom(ctx, settings, smallest, s.removable(ctx, server.Logical.ID, settings, protected...))
	}
	if err != nil {
		return err
	}
	return s.AssertNoOtherWriters(ctx, server, "")
}

// MakeRoom applies retention to a server's backups right before a backup
// stops it, as Prune does after one, then refuses a backup that can't fit
// even empty data folders. A removal that fails leaves the backup to try.
// No new backup exists yet to justify a removal, so allowedIn is asked in
// the transaction that marks each one deleting, and losing access ends the
// work, which assertAccess confirms after. The caller holds the server and
// storage locks.
func (s *Service) MakeRoom(ctx context.Context, server *servers.Context, assertAccess func() error, allowedIn func(*sql.Tx) error,
	protected ...string) error {
	plan, err := s.planRoots(ctx, server)
	if err != nil {
		return err
	}
	settings, err := s.ForBackup(ctx)
	if err != nil {
		return err
	}
	// The first refusal ends every removal after it, in any folder, and is
	// the answer.
	var refused error
	_ = s.prune(ctx, server.Logical.ID, settings, func(tx *sql.Tx) error {
		if refused == nil {
			refused = allowedIn(tx)
		}
		return refused
	}, protected...)
	if refused != nil {
		return refused
	}
	if err := assertAccess(); err != nil {
		return err
	}
	return s.assertRoom(ctx, settings, smallestArchive(plan.Roots), 0)
}

// assertRoom refuses a backup whose smallest archive wouldn't fit once freed
// bytes of backups in the current folder are removed. A total that can't be
// read is left to the backup's own check.
func (s *Service) assertRoom(ctx context.Context, settings Settings, smallest, freed int64) error {
	if err := s.Storage.AssertSpace(settings.Destination, settings.ReserveBytes, smallest-freed); err != nil {
		return err
	}
	if settings.MaxBytes > 0 {
		if used, kept, err := s.FoundBytes(ctx); err == nil {
			if remaining, err := Remaining(settings, used-freed, kept); err != nil {
				return err
			} else if remaining < smallest {
				return CapacityError(codeOver, kept)
			}
		}
	}
	return nil
}

func capacity(err error) bool {
	return apperr.Is(err, codeDisk) || apperr.Is(err, codeLimit) || apperr.Is(err, codeOver)
}

func overlaps(left, right string) bool {
	return helper.Within(left, right) || helper.Within(right, left)
}

// MountsOverlap reports two mounts that can reach the same data.
func MountsOverlap(left, right identity.Mount) bool {
	if left.Type == "volume" && right.Type == "volume" && left.Name != "" && right.Name != "" {
		return left.Name == right.Name
	}
	return left.Source != "" && right.Source != "" && overlaps(path.Clean("/"+left.Source), path.Clean("/"+right.Source))
}

// AssertNoOtherWriters refuses when another running container can write to
// the server's data. Docker's container list carries each container's state
// and mounts, so one request checks them all; it runs every second while a
// backup copies.
func (s *Service) AssertNoOtherWriters(ctx context.Context, server *servers.Context, helperID string) error {
	containers, err := s.Docker.ListContainers(ctx, true, nil)
	if err != nil {
		return err
	}
	var sources []identity.Mount
	for _, mount := range server.Observation.Mounts {
		if mount.Writable {
			sources = append(sources, mount)
		}
	}
	for _, candidate := range containers {
		state := ""
		if candidate.State != nil {
			state = *candidate.State
		}
		if candidate.ID == server.Container.ID || candidate.ID == helperID || !slices.Contains([]string{"running", "restarting", "paused"}, state) {
			continue
		}
		var inspected []identity.Mount
		for _, mount := range candidate.Mounts {
			if !mount.RW {
				continue
			}
			other := identity.Mount{Type: mount.Type, Source: mount.Source, Destination: mount.Destination, Writable: true, Name: mount.Name}
			for _, source := range sources {
				if !MountsOverlap(source, other) || s.otherSubfolder(ctx, candidate.ID, source, other, &inspected) {
					continue
				}
				return fail("SHARED_DATA_WRITER", "Another running container can write to this server’s data. Stop that container before backing up or restoring.")
			}
		}
	}
	return nil
}

// otherSubfolder reports whether a container's mount of the volume that
// holds source is a folder of it apart from source's subpath. The container
// list doesn't report subpaths, so the container is inspected, once, into
// inspected. A subpath that can't be established counts as the whole volume.
func (s *Service) otherSubfolder(ctx context.Context, containerID string, source, other identity.Mount, inspected *[]identity.Mount) bool {
	if source.Type != "volume" || other.Type != "volume" || source.Name == "" || source.Name != other.Name || source.Subpath == "" || source.Unresolved {
		return false
	}
	if *inspected == nil {
		info, err := s.Docker.Inspect(ctx, containerID)
		if err != nil {
			return false
		}
		*inspected = identity.DockerMounts(info)
	}
	for _, mount := range *inspected {
		if mount.Name == other.Name && path.Clean(mount.Destination) == path.Clean(other.Destination) {
			return mount.Subpath != "" && !mount.Unresolved && !overlaps(path.Clean("/"+source.Subpath), path.Clean("/"+mount.Subpath))
		}
	}
	return false
}

// AssertSeparateDestination proves the destination is mounted into Ludock
// and does not overlap the server's data.
func (s *Service) AssertSeparateDestination(ctx context.Context, observation identity.Observation, settings Settings) error {
	destination, err := s.Storage.ApprovedDirectory(settings.Destination)
	if err != nil {
		return err
	}
	mounts, err := s.hostMounts(ctx, destination)
	if err != nil {
		return err
	}
	targets := append([]identity.Mount{{Type: "bind", Source: destination, Destination: destination, Writable: true}}, mounts...)
	if len(mounts) == 0 {
		return fail("BACKUP_MOUNT_UNVERIFIED", "Ludock couldn’t confirm the backup folder is mounted into its own container. If Ludock’s container has a custom hostname, set LUDOCK_SELF_CONTAINER to its container name.")
	}
	for _, source := range observation.Mounts {
		if !source.Writable {
			continue
		}
		for _, target := range targets {
			if MountsOverlap(source, target) {
				return fail("BACKUP_SOURCE_OVERLAP", "The backup folder is inside the server’s game data, or holds it. Mount a separate folder for backups.")
			}
		}
	}
	return nil
}

// hostMounts is how a resolved folder reaches the Docker host through
// Ludock's own mounts; none when that can't be shown.
func (s *Service) hostMounts(ctx context.Context, folder string) ([]identity.Mount, error) {
	if !docker.ContainerIDPattern.MatchString(s.Storage.Own.Name()) {
		return nil, nil
	}
	own, err := s.Storage.Own.Read(ctx)
	if err != nil {
		return nil, err
	}
	var mounts []identity.Mount
	for _, mount := range own.Mounts {
		if helper.Within(folder, mount.Destination) {
			mounts = append(mounts, identity.Mount{Type: mount.Type, Name: mount.Name,
				Source: mount.Source + folder[len(mount.Destination):], Destination: folder, Writable: true})
		}
	}
	return mounts, nil
}

// AssertDataOperationState refuses servers in transitional states. A
// restarting server is one whose game keeps exiting, which a stop ends.
func AssertDataOperationState(state string) error {
	if slices.Contains([]string{"paused", "removing", "dead"}, state) {
		return fail("SERVER_STATE", "Unpause or repair this server first.")
	}
	return nil
}

// Record saves a complete backup written to destination. Its second copy
// follows the setting saved now, not when the backup started, since saving
// settings retargets only recorded backups.
func (s *Service) Record(ctx context.Context, backup Backup, fingerprint, destination string) error {
	roots, _ := json.Marshal(backup.Roots)
	_, err := s.DB.ExecContext(ctx, `WITH setting(folder) AS (
      SELECT COALESCE((SELECT json_extract(value_json,'$.copyTo') FROM settings WHERE key='backups'),''))
    INSERT INTO backups(id,server_id,binding_fingerprint,destination,roots_json,size,checksum,created_at,state,reason,copy_destination,copy_state,game_type)
    SELECT ?,?,?,?,?,?,?,?,'complete',?, CASE WHEN folder=? THEN '' ELSE folder END, CASE WHEN folder IN ('',?) THEN '' ELSE 'pending' END, ?
    FROM setting`, backup.ID, backup.ServerID, fingerprint, destination, string(roots), backup.Size, backup.Checksum,
		backup.CreatedAt, backup.Reason, destination, destination, backup.GameType)
	return err
}

// FinishDeletions retries every interrupted or failed removal under its server
// and storage locks; a busy one waits for the next call.
func (s *Service) FinishDeletions(ctx context.Context) error {
	s.deletionMu.Lock()
	defer s.deletionMu.Unlock()
	cursor := s.deletionCursor
	pending, err := db.Collect(ctx, s.DB, scanBackup, "SELECT "+backupColumns+` FROM backups
    WHERE state='deleting' AND copy_state<>'removing' AND (created_at,id) > (?,?)
    ORDER BY created_at,id LIMIT ?`, cursor.created, cursor.id, deletionBatch)
	if err != nil {
		return err
	}
	// The next call continues after this batch, and a short batch means
	// the end was reached, so it starts over.
	if len(pending) < deletionBatch {
		s.deletionCursor.created, s.deletionCursor.id = 0, ""
	} else {
		last := pending[len(pending)-1]
		s.deletionCursor.created, s.deletionCursor.id = last.CreatedAt, last.ID
	}
	if testHook != nil {
		testHook("pending")
	}
	var failed error
	for _, backup := range pending {
		release, err := s.Locks.Acquire([]string{locks.ServerKey(backup.ServerID), locks.StorageKey}, nil)
		if err != nil {
			continue
		}
		// A folder that is away keeps its deletions until it is back.
		if err := s.finishDeletion(ctx, backup.ID); err != nil && !errors.Is(err, errCopyPending) && !errors.Is(err, errFolderAway) && failed == nil {
			failed = err
		}
		release()
	}
	return failed
}

// finishDeletion removes a backup only if it is still deleting under the
// held locks: a Delete refused before its unlink restores the row to
// complete after it was listed, and that backup must be kept.
func (s *Service) finishDeletion(ctx context.Context, id string) error {
	backup, err := scanBackup(s.DB.QueryRowContext(ctx, "SELECT "+backupColumns+" FROM backups WHERE id=? AND state='deleting'", id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.remove(ctx, backup, nil, false)
}

// testHook, set only by tests, runs at named points so a test can force an
// interleaving.
var testHook func(point string)

// RecordDeleting records an archive whose removal failed as a deleting backup,
// so FinishDeletions, Prune, and Delete retry it and it never uses storage
// unseen.
func (s *Service) RecordDeleting(ctx context.Context, id, serverID, fingerprint, destination string) error {
	_, err := s.DB.ExecContext(ctx, `INSERT OR IGNORE INTO backups(id,server_id,binding_fingerprint,destination,roots_json,size,checksum,created_at,state,game_type)
    VALUES(?,?,?,?,'[]',0,'',?,'deleting','')`, id, serverID, fingerprint, destination, time.Now().UnixMilli())
	return err
}

// Exists reports whether a backup row exists (any state when complete is
// false). A failed lookup is an error, not an absent row.
func (s *Service) Exists(ctx context.Context, id string, complete bool) (bool, error) {
	query := "SELECT id FROM backups WHERE id=?"
	if complete {
		query += " AND state='complete'"
	}
	var found string
	err := s.DB.QueryRowContext(ctx, query, id).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// Prune applies the retention rule to a server's backups and finishes its
// interrupted deletions. protected backups (the one just taken, a restore's
// source) stay, and so does any archive open for reading. The caller holds
// the server and storage locks.
func (s *Service) Prune(ctx context.Context, serverID string, settings Settings, protected ...string) error {
	return s.prune(ctx, serverID, settings, nil, protected...)
}

func (s *Service) prune(ctx context.Context, serverID string, settings Settings, allowedIn func(*sql.Tx) error, protected ...string) error {
	list, err := s.List(ctx, serverID)
	if err != nil {
		return err
	}
	// Archives outside the current folder, and second copies, may be on a
	// disk that is gone; failing to remove them never fails a new backup.
	failed := func(backup Backup, err error) bool {
		return err != nil && !errors.Is(err, errCopyPending) && backup.destination == settings.Destination
	}
	for _, backup := range list {
		if backup.State == "deleting" && backup.CopyState != "removing" {
			if err := s.remove(ctx, &backup, nil, false); failed(backup, err) {
				return err
			}
		}
	}
	expired, spare, unconfirmed := s.retention(list, protected)
	for _, backup := range expired {
		if err := s.removeIdle(ctx, backup, allowedIn); failed(backup, err) {
			return err
		}
	}
	// Space is measured again after each removal, and only archives in the
	// current folder free room on its disk.
	scanned := false
	for _, backup := range spare {
		if backup.destination != settings.Destination {
			continue
		}
		room, need := s.room(ctx, list, settings, unconfirmed)
		// Other servers' archives are looked for only when they could decide
		// whether a spare goes.
		if room < need && !scanned && settings.MaxBytes > 0 {
			scanned = true
			others, err := s.unconfirmedBytes(ctx, serverID)
			if err != nil {
				return err
			}
			unconfirmed += others
			room, need = s.room(ctx, list, settings, unconfirmed)
		}
		if room >= need {
			break
		}
		if err := s.removeIdle(ctx, backup, allowedIn); failed(backup, err) {
			return err
		}
	}
	return nil
}

// retention plans the removal of a server's listed backups, and sums the
// sizes of those that can't be read. Only backups that can be read count
// toward what the rule keeps: rows whose archives are gone, or can't be
// looked for now, would otherwise take the places of ones that can be
// restored. They aren't removed, and their sizes, any server's, don't make
// the total limit remove others.
func (s *Service) retention(list []Backup, protected []string) (expired, spare []Backup, unconfirmed int64) {
	readable := map[string]bool{}
	for index := range list {
		if backup := &list[index]; backup.State == "complete" {
			if readable[backup.ID] = s.readable(backup); !readable[backup.ID] {
				unconfirmed += backup.Size
			}
		}
	}
	expired, spare = planRetention(list, time.Local, func(id string) bool {
		return slices.Contains(protected, id) || s.Storage.Reading(id)
	}, func(id string) bool { return readable[id] })
	return expired, spare, unconfirmed
}

// removable is the size of a server's archives in the current folder that
// Prune may remove, at most, to make room for its next backup. One read
// from a second copy frees nothing: removeIdle leaves it.
func (s *Service) removable(ctx context.Context, serverID string, settings Settings, protected ...string) int64 {
	list, err := s.List(ctx, serverID)
	if err != nil {
		return 0
	}
	expired, spare, _ := s.retention(list, protected)
	var total int64
	for _, backup := range append(expired, spare...) {
		if backup.destination == settings.Destination && !backup.FromCopy {
			total += backup.Size
		}
	}
	return total
}

// removeIdle removes a backup for retention unless it is being read or was
// kept since it was listed. One whose archive isn't in its folder stays: an
// unmounted disk can leave its folder empty, and the second copy may then be
// the only one.
func (s *Service) removeIdle(ctx context.Context, backup Backup, allowedIn func(*sql.Tx) error) error {
	release, idle := s.Storage.claimIdle(backup.ID)
	if !idle {
		return nil
	}
	defer release()
	if found, err := s.look(backup.destination, &backup, errFolderStalled); err != nil || !found {
		return err
	}
	if err := s.remove(ctx, &backup, allowedIn, false); !errors.Is(err, errKept) {
		return err
	}
	return nil
}

// unconfirmedBytes is the size of other servers' complete backups whose
// archives can't be found.
func (s *Service) unconfirmedBytes(ctx context.Context, serverID string) (int64, error) {
	others, err := db.Collect(ctx, s.DB, scanBackup, "SELECT "+backupColumns+" FROM backups WHERE state='complete' AND server_id<>?", serverID)
	if err != nil {
		return 0, err
	}
	var total int64
	for _, backup := range others {
		if !s.readable(backup) {
			total += backup.Size
		}
	}
	return total, nil
}

// room is the space left for the server's next backup and the space it
// should need: its newest backup's size plus a margin. unconfirmed is the
// size of backups whose archives weren't found, which the total limit
// doesn't count. When either is unknown, need is zero, so space alone
// removes nothing.
func (s *Service) room(ctx context.Context, list []Backup, settings Settings, unconfirmed int64) (room, need int64) {
	index := slices.IndexFunc(list, func(backup Backup) bool { return backup.State == "complete" })
	if index < 0 {
		return 0, 0
	}
	available, err := s.Storage.AvailableBytes(settings.Destination)
	if err != nil {
		return 0, 0
	}
	room = available - settings.ReserveBytes
	if settings.MaxBytes > 0 {
		used, _, err := s.ArchiveBytes(ctx)
		if err != nil {
			return 0, 0
		}
		room = min(room, settings.MaxBytes-used+unconfirmed)
	}
	size := list[index].Size
	return room, size + size*spaceMargin/100
}

// Keep marks a complete backup kept, with an optional note, while admin is
// still an administrator signed in with tokenHash.
func (s *Service) Keep(ctx context.Context, serverID, id, note string, admin *db.SessionUser, tokenHash string) error {
	note = strings.Join(strings.Fields(note), " ")
	if textutil.Length(note) > noteLimit {
		return apperr.New("INVALID_REQUEST", 400, "Keep the note to 100 characters or fewer.")
	}
	now := db.Now()
	return s.setKept(ctx, serverID, id, admin, tokenHash, nil, &now, note)
}

// Release lets retention remove a kept backup again.
func (s *Service) Release(ctx context.Context, serverID, id string, keptAt int64, admin *db.SessionUser, tokenHash string) error {
	return s.setKept(ctx, serverID, id, admin, tokenHash, &keptAt, nil, "")
}

// A late Keep must not overwrite a note. Release checks kept_at so it
// can't undo a later decision to keep the same backup.
func (s *Service) setKept(ctx context.Context, serverID, id string, admin *db.SessionUser, tokenHash string, shown, next *int64, note string) error {
	err := s.DB.AdminMutation(ctx, admin.ID, tokenHash, db.Now(), func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `UPDATE backups SET kept_at=?, note=?
    WHERE server_id=? AND id=? AND state='complete' AND kept_at IS ?`, next, note, serverID, id, shown)
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err == nil && changed == 0 {
			return fail("BACKUP_KEEP_CHANGED", "This backup changed or was removed. Check the backup list before trying again.")
		}
		return err
	})
	return authz.AdminMutationError(err)
}
