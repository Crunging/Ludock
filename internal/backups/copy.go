package backups

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/Crunging/Ludock/internal/apperr"
	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/identity"
)

// Second copies: a complete backup recorded while Settings.CopyTo is set
// gets copy_state 'pending'. The copier makes it after the backup's work has
// ended and the server is back as it was, then marks it 'complete'. A
// failing copy is retried with backoff; after copyAttemptsBeforeAlert
// attempts it is 'failed', reported once, and still retried. Each attempt is
// counted before it starts, so an attempt interrupted by a restart waits its
// backoff like a failure. A copy counts only once its row says 'complete':
// it is written under a name of its own attempt, read back and checked, then
// published under its final name.
//
// Every file operation in the second folder, which is often a network share,
// runs on a goroutine of its own (isolate). The copier gives up on one that
// stops making progress and moves on; until it returns, nothing else starts
// in that folder.

const copyAttemptsBeforeAlert = 3

// copyRetry is the wait after each failed attempt; the last repeats.
var copyRetry = []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 6 * time.Hour}

// copyStall ends a copy that makes no progress for this long.
const copyStall = 2 * time.Minute

// measureWait is how long the storage summary waits for a backup folder,
// and saveWait how long saving settings waits to check them.
var (
	measureWait = 5 * time.Second
	saveWait    = 30 * time.Second
)

var (
	errFolderAway    = fail("BACKUP_FOLDER_AWAY", "The folder this backup was saved in can’t be reached.")
	errFolderStalled = fail("BACKUP_FOLDER_STALLED", "The backup folder isn’t responding. Check its disk or network share, then try again.")
	errDockerStalled = fail("BACKUP_DOCKER_STALLED", "Docker isn’t answering, so Ludock can’t check the backup folders. Try again once it does.")
)

var (
	errCopyMissing  = fail("BACKUP_COPY_FOLDER", "The second folder is missing or not mounted.")
	errCopyReadOnly = fail("BACKUP_COPY_FOLDER", "Ludock can’t write to the second folder.")
	errCopySpace    = fail("BACKUP_COPY_SPACE", "The second folder is down to its minimum free space.")
	errCopyStalled  = fail("BACKUP_COPY_STALLED", "The second folder stopped responding.")
	errCopyMismatch = fail("BACKUP_COPY_MISMATCH", "The copy didn’t match the original.")
	errCopyOverlap  = fail("BACKUP_COPY_OVERLAP", "The second folder must be separate from the backup folder.")
	errCopySource   = fail("BACKUP_COPY_SOURCE", "The original archive is missing or changed.")
	errCopyFailed   = fail("BACKUP_COPY_FAILED", "The copy couldn’t be written.")
	// errCopyPending is a removed backup whose second copy the copier
	// removes; its row stays deleting until then.
	errCopyPending = errors.New("second copy not removed yet")
)

// fileName is a plain file name inside a backup folder.
var fileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,199}$`)

type publishedCopy struct {
	name    string
	created bool
}

// A claim protects an existing file. The zero value refuses a collision,
// while Ludock's own saves can try another name.
type nameClaim struct {
	next func(name string) string
	// partial is the copy's partial file, recorded before it is written: a
	// same-second writer's partial shares its prefix, so none is removed.
	partial string
}

// copyFile checks the source as it writes and verifies the partial file
// from disk before publishing it. A claim lets Ludock's own saves take
// another name when a different file already holds the requested one.
func (s *Storage) copyFile(ctx context.Context, source io.Reader, directory, name string, size int64, checksum string,
	reserve int64, progress func(), modified time.Time, claim *nameClaim) (publishedCopy, error) {
	if !copyName(name) {
		return publishedCopy{}, fail("INVALID_REQUEST", "Invalid file name.")
	}
	dir, err := s.pin(directory)
	if err != nil {
		return publishedCopy{}, errCopyMissing
	}
	defer dir.close()
	if unix.Faccessat(dir.fd, ".", unix.W_OK|unix.X_OK, 0) != nil {
		return publishedCopy{}, errCopyReadOnly
	}
	// Partial files of interrupted attempts don't count against the space
	// this one needs. No earlier attempt is still writing: isolate starts no
	// I/O in a folder where one hasn't returned.
	partial := partialName(name)
	if claim != nil && claim.partial != "" {
		partial = claim.partial
	} else if err := removePartials(dir, name); err != nil {
		return publishedCopy{}, errCopyFailed
	}
	if _, err := budget(dir, reserve, size); err != nil {
		return publishedCopy{}, errCopySpace
	}
	fd, err := unix.Openat(dir.fd, partial, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		if errors.Is(err, unix.EROFS) || errors.Is(err, unix.EACCES) {
			return publishedCopy{}, errCopyReadOnly
		}
		return publishedCopy{}, errCopyFailed
	}
	file := os.NewFile(uintptr(fd), partial)
	published := false
	defer func() {
		file.Close()
		if !published {
			unix.Unlinkat(dir.fd, partial, 0)
		}
	}()
	if testHook != nil {
		testHook("writing")
	}
	written, sum, err := copyChecked(ctx, file, source, func(written int64) error {
		if _, err := budget(dir, reserve, 0); err != nil {
			return errCopySpace
		}
		if progress != nil {
			progress()
		}
		return nil
	})
	if err != nil {
		return publishedCopy{}, err
	}
	if written != size || sum != checksum {
		return publishedCopy{}, errCopySource
	}
	// A copy keeps its backup's time, so the newest file in either folder is
	// the newest backup. Best effort: some network folders refuse it.
	if !modified.IsZero() {
		stamp := unix.NsecToTimeval(modified.UnixNano())
		unix.Futimes(fd, []unix.Timeval{stamp, stamp})
	}
	if file.Sync() != nil {
		return publishedCopy{}, errCopyFailed
	}
	// Dropping the cached pages makes the check below read the disk.
	unix.Fadvise(fd, 0, 0, unix.FADV_DONTNEED)
	if err := verifyFile(ctx, dir, partial, size, checksum); err != nil {
		return publishedCopy{}, err
	}
	if ctx.Err() != nil {
		return publishedCopy{}, errCopyStalled
	}
	result, err := publish(ctx, dir, partial, name, size, checksum, claim)
	if err != nil {
		return publishedCopy{}, err
	}
	published = true
	if unix.Fsync(dir.fd) != nil {
		return publishedCopy{}, errCopyFailed
	}
	return result, nil
}

// publish gives a verified partial file its final name and returns it. A
// valid file already there is kept, so an attempt that wakes after a newer
// one never replaces its file; an invalid one is replaced, unless there is a
// claim.
func publish(ctx context.Context, dir pinned, partial, name string, size int64, checksum string, claim *nameClaim) (publishedCopy, error) {
	for attempt := 0; ; attempt++ {
		err := unix.Renameat2(dir.fd, partial, dir.fd, name, unix.RENAME_NOREPLACE)
		if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) {
			// Network filesystems often lack RENAME_NOREPLACE; a hard link never
			// replaces either.
			if err = unix.Linkat(dir.fd, partial, dir.fd, name, 0); err == nil {
				unix.Unlinkat(dir.fd, partial, 0)
			}
		}
		if claim != nil && err != nil && !errors.Is(err, unix.EEXIST) && !errors.Is(err, unix.ENOENT) {
			// Without either, an exclusive create claims the name, so another
			// writer's file is never renamed over.
			var placeholder int
			if placeholder, err = unix.Openat(dir.fd, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600); err == nil {
				unix.Close(placeholder)
				err = unix.Renameat(dir.fd, partial, dir.fd, name)
			}
		}
		if errors.Is(err, unix.EEXIST) {
			if verifyFile(ctx, dir, name, size, checksum) == nil {
				unix.Unlinkat(dir.fd, partial, 0)
				return publishedCopy{name: name}, nil
			}
			if ctx.Err() != nil {
				return publishedCopy{}, errCopyStalled
			}
			if claim != nil {
				if claim.next == nil {
					return publishedCopy{}, fail("BACKUP_COPY_CONFLICT", "A different file has the archive’s name in the second folder. Move it aside and retry.")
				}
				if attempt == 60 {
					return publishedCopy{}, errCopyFailed
				}
				name = claim.next(name)
				continue
			}
			err = unix.Renameat(dir.fd, partial, dir.fd, name)
		} else if err != nil && !errors.Is(err, unix.ENOENT) && claim == nil {
			// No exclusive way to publish here: rename only onto nothing.
			var stat unix.Stat_t
			if unix.Fstatat(dir.fd, name, &stat, unix.AT_SYMLINK_NOFOLLOW) != nil && ctx.Err() == nil {
				err = unix.Renameat(dir.fd, partial, dir.fd, name)
			}
		}
		if err != nil {
			return publishedCopy{}, errCopyFailed
		}
		return publishedCopy{name: name, created: true}, nil
	}
}

// A copy is written as <name>.<tag>.partial, tag being 8 lowercase hex
// digits, so concurrent attempts don't share a file. The format is fixed
// from 1.0: leftovers written by any release must stay recognizable.
const partialTag = 8

func partialName(name string) string {
	return name + "." + identity.NewUUID()[:partialTag] + ".partial"
}

// partialOf returns the name a partial file was written for.
func partialOf(entry string) (string, bool) {
	base, ok := strings.CutSuffix(entry, ".partial")
	cut := len(base) - partialTag - 1
	if !ok || cut < 1 || base[cut] != '.' {
		return "", false
	}
	for _, c := range base[cut+1:] {
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return "", false
		}
	}
	return base[:cut], true
}

func copyName(name string) bool {
	return fileName.MatchString(name) && !strings.HasSuffix(name, ".partial")
}

// removePartials removes the partial files of name's earlier attempts.
func removePartials(dir pinned, name string) error {
	listing, err := unix.Dup(dir.fd)
	if err != nil {
		return err
	}
	folder := os.NewFile(uintptr(listing), ".")
	defer folder.Close()
	names, err := folder.Readdirnames(-1)
	if err != nil {
		return err
	}
	for _, entry := range names {
		if of, ok := partialOf(entry); ok && of == name {
			if err := unix.Unlinkat(dir.fd, entry, 0); err != nil && !errors.Is(err, unix.ENOENT) {
				return err
			}
		}
	}
	return nil
}

// RemoveCopy removes a copy named name from directory, with the partial
// files of its attempts. Only a regular file is removed.
func (s *Storage) RemoveCopy(directory, name string) error {
	if !copyName(name) {
		return fail("INVALID_REQUEST", "Invalid file name.")
	}
	if err := s.removeFile(directory, name, nil); err != nil {
		return err
	}
	dir, err := s.pin(directory)
	if err != nil {
		return err
	}
	defer dir.close()
	return removePartials(dir, name)
}

// HasCopy reports whether name in directory is already a complete copy:
// one published by an attempt interrupted before it was recorded.
func (s *Storage) HasCopy(ctx context.Context, directory, name string, size int64, checksum string) bool {
	if !fileName.MatchString(name) {
		return false
	}
	dir, err := s.pin(directory)
	if err != nil {
		return false
	}
	defer dir.close()
	// The rename that published it may not have reached the disk yet.
	return verifyFile(ctx, dir, name, size, checksum) == nil && unix.Fsync(dir.fd) == nil
}

// sameDirectory reports whether two folders are one directory, as when two
// host paths are aliases of it.
func (s *Storage) sameDirectory(left, right string) bool {
	identity := func(folder string) (unix.Stat_t, bool) {
		var stat unix.Stat_t
		dir, err := s.pin(folder)
		if err != nil {
			return stat, false
		}
		defer dir.close()
		return stat, unix.Fstat(dir.fd, &stat) == nil
	}
	a, okA := identity(left)
	b, okB := identity(right)
	return okA && okB && a.Dev == b.Dev && a.Ino == b.Ino
}

// copyChecked copies source to file, hashing what it reads. checkpoint runs
// at least every 16 MiB written.
func copyChecked(ctx context.Context, file *os.File, source io.Reader, checkpoint func(written int64) error) (int64, string, error) {
	digest := sha256.New()
	buffer := make([]byte, 1<<20)
	var written, checked int64
	for {
		if ctx.Err() != nil {
			return 0, "", errCopyStalled
		}
		n, readErr := source.Read(buffer)
		if n > 0 {
			digest.Write(buffer[:n])
			if _, err := file.Write(buffer[:n]); err != nil {
				if errors.Is(err, unix.ENOSPC) {
					return 0, "", errCopySpace
				}
				return 0, "", errCopyFailed
			}
			written += int64(n)
			if written-checked >= 16<<20 || readErr == io.EOF {
				checked = written
				if err := checkpoint(written); err != nil {
					return 0, "", err
				}
			}
		}
		if readErr == io.EOF {
			return written, hex.EncodeToString(digest.Sum(nil)), nil
		}
		if readErr != nil {
			return 0, "", errCopySource
		}
	}
}

// verifyFile reads a written copy back and checks its size and checksum.
func verifyFile(ctx context.Context, dir pinned, name string, size int64, checksum string) error {
	fd, err := unix.Openat(dir.fd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return errCopyFailed
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		return errCopyMismatch
	}
	digest := sha256.New()
	read, err := io.Copy(digestWriter{ctx, digest}, file)
	if err != nil {
		if ctx.Err() != nil {
			return errCopyStalled
		}
		return errCopyMismatch
	}
	if read != size || hex.EncodeToString(digest.Sum(nil)) != checksum {
		return errCopyMismatch
	}
	return nil
}

type digestWriter struct {
	ctx    context.Context
	digest hash.Hash
}

func (w digestWriter) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	if testHook != nil {
		testHook("verifying")
	}
	// Reading a large copy back can take longer than copyStall; only a
	// read that stops making progress is a stall.
	if progress, ok := w.ctx.Value(progressKey{}).(func()); ok {
		progress()
	}
	return w.digest.Write(p)
}

// progressKey carries the folder guard's progress callback to I/O that has no other
// way to report it.
type progressKey struct{}

// assertCopyFolder checks a second copy's folder the way the backup folder
// is checked, and that it is separate from main and from game data.
func (s *Service) assertCopyFolder(ctx context.Context, folder, main string) error {
	resolved, err := s.Storage.validateFolder(ctx, folder)
	if err != nil {
		return err
	}
	if overlaps(resolved, filepath.Clean(main)) {
		return errCopyOverlap
	}
	// Two container paths can be the same host folder.
	if mainResolved, err := s.Storage.ApprovedDirectory(main); err == nil {
		if s.Storage.sameDirectory(resolved, mainResolved) {
			return errCopyOverlap
		}
		copyMounts, err := s.hostMounts(ctx, resolved)
		if err != nil {
			return err
		}
		mainMounts, err := s.hostMounts(ctx, mainResolved)
		if err != nil {
			return err
		}
		for _, left := range copyMounts {
			for _, right := range mainMounts {
				if MountsOverlap(left, right) {
					return errCopyOverlap
				}
			}
		}
	}
	err = s.separateFromGames(ctx, folder, fail("BACKUP_MOUNT_UNVERIFIED",
		"Ludock could not check that the second folder is separate from game data. Check its Docker connection and try again."), false)
	if apperr.Is(err, "BACKUP_SOURCE_OVERLAP") {
		return fail("BACKUP_SOURCE_OVERLAP", "The second folder overlaps game data. Mount a separate folder.")
	}
	return err
}

// separateFromGames checks folder against every game server's data;
// unlisted is the error when the servers can't be listed. With readable,
// read-only game mounts count too, for files games must not read.
func (s *Service) separateFromGames(ctx context.Context, folder string, unlisted error, readable bool) error {
	if s.Observer == nil {
		return nil
	}
	observed, err := s.Observer.List(ctx)
	if err != nil {
		return unlisted
	}
	for _, entry := range observed {
		observation := entry.Observation
		if readable {
			observation.Mounts = slices.Clone(observation.Mounts)
			for index := range observation.Mounts {
				observation.Mounts[index].Writable = true
			}
		}
		if err := s.AssertSeparateDestination(ctx, observation, Settings{Destination: folder}); err != nil {
			return err
		}
	}
	return nil
}

// ValidateCopyFolder checks settings' second copy folder, if any.
func (s *Service) ValidateCopyFolder(ctx context.Context, settings Settings) error {
	if settings.CopyTo == "" {
		return nil
	}
	return s.assertCopyFolder(ctx, settings.CopyTo, settings.Destination)
}

// copies is the copier's in-memory state: the backup being copied and a
// request to look for due copies now.
type copies struct {
	mu      sync.Mutex
	current string
	wake    chan struct{}
}

func (c *copies) channel() chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.wake == nil {
		c.wake = make(chan struct{}, 1)
	}
	return c.wake
}

func (c *copies) set(id string) {
	c.mu.Lock()
	c.current = id
	c.mu.Unlock()
}

func (c *copies) active() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.current
}

// isolate runs fn, file work in folder, through the folder guard. It gives
// fn up when ctx ends or when fn makes no progress for copyStall
// (errCopyStalled). The folder stays claimed until fn returns, so later
// calls there fail at once with errCopyStalled.
func (s *Service) isolate(ctx context.Context, folder string, fn func(ctx context.Context, progress func()) error) error {
	return s.Storage.folders.run(ctx, folder, guardOptions{lane: laneWork, claim: true, limit: copyStall, check: copyStall / 4,
		stalled: errCopyStalled}, func(c *folderCall) error { return fn(c.ctx, c.progress) })
}

// WakeCopies asks the copier to look for due copies now.
func (s *Service) WakeCopies() {
	select {
	case s.copies.channel() <- struct{}{}:
	default:
	}
}

// CopyWake receives after WakeCopies.
func (s *Service) CopyWake() <-chan struct{} { return s.copies.channel() }

// RetryCopy brings forward only the attempt the administrator saw. A second
// click must not shorten the delay after a later failure or reset its alert.
func (s *Service) RetryCopy(ctx context.Context, serverID, id string, retryAt int64, admin *db.SessionUser, tokenHash string) (bool, error) {
	var queued bool
	err := s.DB.AdminMutation(ctx, admin.ID, tokenHash, db.Now(), func(tx *sql.Tx) error {
		if s.copies.active() == id {
			return nil
		}
		result, err := tx.ExecContext(ctx, `UPDATE backups SET copy_next_at=0
    WHERE server_id=? AND id=? AND state='complete' AND copy_state IN ('pending','failed')
      AND copy_error<>'' AND copy_next_at=? AND copy_next_at>?`, serverID, id, retryAt, db.Now())
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		queued = n > 0
		return err
	})
	if err == nil && queued {
		s.WakeCopies()
	}
	return queued, authz.AdminMutationError(err)
}

// copyLimit is how many due copies one query looks at.
const copyLimit = 50

// CopyDue makes due second copies one at a time, skipping servers that have
// work running so a copy never reads while a backup or restore holds them.
// A pass looks at each due copy once, in order, so busy servers' copies
// don't hold back the rest, and the next pass starts again from the first.
func (s *Service) CopyDue(ctx context.Context) error {
	after := copyCursor{due: time.Now().UnixMilli()}
	for {
		if err := s.finishCopyRemovals(ctx); err != nil {
			return err
		}
		more, err := s.copyBatch(ctx, &after)
		if err != nil || !more {
			return err
		}
	}
}

// copyCursor is the last due copy a pass looked at.
type copyCursor struct {
	// due is when the pass started: copies retried during it wait for the next.
	due             int64
	nextAt, created int64
	id              string
}

// copyBatch attempts the due copies after cursor, moves cursor past them,
// and reports whether more may follow.
func (s *Service) copyBatch(ctx context.Context, after *copyCursor) (bool, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT "+backupColumns+` FROM backups
    WHERE state='complete' AND copy_state IN ('pending','failed') AND copy_next_at<=? AND (copy_next_at,created_at,id)>(?,?,?)
    ORDER BY copy_next_at,created_at,id LIMIT ?`, after.due, after.nextAt, after.created, after.id, copyLimit)
	if err != nil {
		return false, err
	}
	var due []*Backup
	for rows.Next() {
		backup, err := scanBackup(rows)
		if err != nil {
			rows.Close()
			return false, err
		}
		due = append(due, backup)
		after.nextAt, after.created, after.id = backup.copyNextAt, backup.CreatedAt, backup.ID
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, err
	}
	for _, backup := range due {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if s.Locks != nil && s.Locks.ServerBusy(backup.ServerID) {
			continue
		}
		if err := s.copyOne(ctx, backup); err != nil {
			return false, err
		}
	}
	return len(due) == copyLimit, nil
}

// copyOne makes one attempt at a backup's second copy. Only a database
// error is returned; a failed copy is recorded on the backup.
func (s *Service) copyOne(ctx context.Context, backup *Backup) error {
	// The provisional deadline below is for an interrupted copy. It must
	// not offer a manual retry while the attempt is running.
	s.copies.set(backup.ID)
	defer s.copies.set("")
	attempt := backup.copyAttempts + 1
	wait := copyRetry[min(attempt, len(copyRetry))-1]
	result, err := s.DB.ExecContext(ctx, `UPDATE backups SET copy_attempts=?, copy_next_at=?
    WHERE id=? AND state='complete' AND copy_state IN ('pending','failed') AND copy_destination=? AND copy_attempts=?`,
		attempt, time.Now().Add(wait).UnixMilli(), backup.ID, backup.copyDestination, backup.copyAttempts)
	if err != nil {
		return err
	}
	if changed, err := result.RowsAffected(); err != nil || changed == 0 {
		return err
	}
	created, err := s.makeCopy(ctx, backup)
	if err == nil {
		saved, err := s.recordCopy(ctx, backup)
		// A change of folders can race verification. Keep files we found
		// there and repairs to a previous copy that's still tracked.
		if err != nil || saved || !created {
			return err
		}
		if sameFolder(backup.copyDestination, backup.destination) {
			// A late rebuild is still the original. Keep it unless
			// the backup itself was removed.
			if exists, err := s.Exists(ctx, backup.ID, true); err != nil || exists {
				return err
			}
		} else if backup.priorCopyIn(backup.copyDestination) != "" {
			return nil
		}
		s.isolate(ctx, backup.copyDestination, func(context.Context, func()) error {
			return s.Storage.RemoveCopy(backup.copyDestination, backup.ID+".tar")
		})
		return nil
	}
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		// Shutdown, or the backup was removed or sent elsewhere; nothing
		// failed.
		return nil
	}
	problem := errCopyFailed
	if public, ok := apperr.As(err); ok && strings.HasPrefix(public.Code, "BACKUP_") {
		problem = public
	}
	state := "pending"
	if attempt >= copyAttemptsBeforeAlert {
		state = "failed"
	}
	// The wait starts at failure unless saving settings already cleared
	// the provisional deadline to request an immediate retry.
	alerted := false
	err = s.DB.Tx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `UPDATE backups SET copy_error=?, copy_next_at=?, copy_state=?
      WHERE id=? AND state='complete' AND copy_state=? AND copy_destination=? AND copy_attempts=? AND copy_next_at<>0`,
			problem.Message, time.Now().Add(wait).UnixMilli(), state, backup.ID, backup.CopyState, backup.copyDestination, attempt)
		if err != nil {
			return err
		}
		if changed, err := result.RowsAffected(); err != nil || changed == 0 || state != "failed" || backup.CopyState == "failed" ||
			s.CopyFailed == nil {
			return err
		}
		alerted = true
		return s.CopyFailed(ctx, tx, backup.ID, backup.ServerID, problem.Message)
	})
	if err == nil && alerted && s.Alerted != nil {
		s.Alerted()
	}
	return err
}

// Compare paths without changing the spelling saved with older archives.
func sameFolder(a, b string) bool {
	return a != "" && filepath.Clean(a) == filepath.Clean(b)
}

func (b *Backup) priorCopyIn(folder string) string {
	for _, previous := range []string{b.copyPrevious, b.copyPromoted} {
		if sameFolder(previous, folder) {
			return previous
		}
	}
	return ""
}

// The owner can switch folders while a copy runs. Keep an older verified
// copy if its folder is the backup folder when the new copy is recorded.
func (s *Service) recordCopy(ctx context.Context, backup *Backup) (bool, error) {
	var saved bool
	err := s.DB.Tx(ctx, func(tx *sql.Tx) error {
		var settings Settings
		if backup.copyPrevious != "" || backup.copyPromoted != "" {
			if _, err := db.ReadSetting(ctx, tx, settingsKey, &settings); err != nil {
				return err
			}
		}
		result, err := tx.ExecContext(ctx, `UPDATE backups SET copy_state='complete', copy_error='', copy_promoted=?, copy_previous=''
      WHERE id=? AND state='complete' AND copy_destination=?`, backup.priorCopyIn(settings.Destination), backup.ID, backup.copyDestination)
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		saved = changed != 0
		return err
	})
	return saved, err
}

func (s *Service) makeCopy(ctx context.Context, backup *Backup) (bool, error) {
	// A removal marks the row deleting before the copier next looks, so a
	// copy starting after that sees it here.
	var state, destination string
	err := s.DB.QueryRowContext(ctx, "SELECT state,copy_destination FROM backups WHERE id=?", backup.ID).Scan(&state, &destination)
	if err != nil || state != "complete" || destination != backup.copyDestination {
		return false, context.Canceled
	}
	// Earlier copies in this batch can take hours.
	reserve := int64(DefaultReserve)
	settings, _, _ := s.SavedSettings(ctx)
	if settings != nil {
		reserve = settings.ReserveBytes
	}
	// The owner can put a new disk at the old path and choose it for
	// second copies. Only a verified copy on the surviving disk can
	// rebuild the original, and the old disk might come back mid-write.
	rebuilding := sameFolder(backup.copyDestination, backup.destination)
	main := backup.destination
	var claim *nameClaim
	if rebuilding {
		if settings == nil {
			return false, errCopySource
		}
		main = backup.priorCopyIn(settings.Destination)
		if main == "" {
			return false, errCopySource
		}
		claim = &nameClaim{}
	}
	if testHook != nil {
		testHook("copying")
	}
	var result publishedCopy
	err = s.isolate(ctx, backup.copyDestination, func(ctx context.Context, progress func()) error {
		if err := s.assertCopyFolder(ctx, backup.copyDestination, main); err != nil {
			if apperr.Is(err, "BACKUP_DESTINATION") {
				if _, missing := s.Storage.ApprovedDirectory(backup.copyDestination); missing != nil {
					return errCopyMissing
				}
				return errCopyReadOnly
			}
			return err
		}
		progress()
		if s.Storage.HasCopy(ctx, backup.copyDestination, backup.ID+".tar", backup.Size, backup.Checksum) {
			if rebuilding && !s.Storage.HasCopy(ctx, main, backup.ID+".tar", backup.Size, backup.Checksum) {
				return errCopySource
			}
			return nil
		}
		// A previous copy can stand in for a missing archive. copyFile
		// checks it against the original's checksum.
		folder := main
		if !rebuilding {
			var err error
			folder, err = s.ArchiveFolder(backup)
			if errors.Is(err, errArchiveMissing) {
				return errCopySource
			}
			if err != nil {
				return err
			}
		}
		source, err := s.Storage.Open(folder, backup.ID)
		if err != nil {
			return errCopySource
		}
		defer source.Close()
		result, err = s.Storage.copyFile(ctx, source, backup.copyDestination, backup.ID+".tar", backup.Size, backup.Checksum, reserve, progress,
			time.UnixMilli(backup.CreatedAt), claim)
		return err
	})
	// An abandoned call may still be writing its result.
	return err == nil && result.created, err
}

// markCopyRemoval hands a removed backup's second copies to the copier,
// which removes them without holding up the removal; false means it has
// none. A copy never attempted wrote nothing, and one starting now finds no
// row.
func (s *Service) markCopyRemoval(ctx context.Context, id string) (bool, error) {
	result, err := s.DB.ExecContext(ctx, `UPDATE backups SET copy_state='removing',
    copy_destination=CASE WHEN copy_state='pending' AND copy_attempts=0 THEN '' ELSE copy_destination END
    WHERE id=? AND (copy_state='removing' OR copy_previous<>'' OR copy_promoted<>''
      OR (copy_destination<>'' AND (copy_attempts>0 OR copy_state='complete')))`, id)
	if err != nil {
		return false, err
	}
	changed, err := result.RowsAffected()
	if changed > 0 {
		s.WakeCopies()
	}
	return changed > 0, err
}

// finishCopyRemovals removes the second copies of removed backups, then
// their rows. A folder that is away or stuck is tried again on the next pass.
func (s *Service) finishCopyRemovals(ctx context.Context) error {
	// All of them each pass: removals stuck on a folder that is away must not
	// hold back the rest.
	type removal struct{ id, original, folder, previous, promoted string }
	pending, err := db.Collect(ctx, s.DB, func(row db.Scanner) (r removal, err error) {
		err = row.Scan(&r.id, &r.original, &r.folder, &r.previous, &r.promoted)
		return r, err
	}, `SELECT id,destination,copy_destination,copy_previous,copy_promoted FROM backups WHERE state='deleting' AND copy_state='removing'
    ORDER BY created_at,id`)
	if err != nil {
		return err
	}
	for _, r := range pending {
		removed := true
		for _, folder := range []string{r.folder, r.previous, r.promoted} {
			// Delete already removed the original or promised to leave it behind.
			if folder == "" || sameFolder(folder, r.original) {
				continue
			}
			if err := s.isolate(ctx, folder, func(context.Context, func()) error {
				return s.Storage.RemoveCopy(folder, r.id+".tar")
			}); err != nil {
				removed = false
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !removed {
			continue
		}
		if _, err := s.DB.ExecContext(ctx, "DELETE FROM backups WHERE id=? AND state='deleting' AND copy_state='removing'", r.id); err != nil {
			return err
		}
	}
	return nil
}

// reach runs fn, a look into folder, through the folder guard. It gives fn
// up with stalled after limit without progress. A look can't be cancelled,
// so until one given up on returns, later looks into that folder fail at
// once instead of piling up on it.
func (s *Service) reach(folder string, stalled error, limit time.Duration, fn func(progress func()) error) error {
	return s.Storage.folders.run(context.Background(), folder, lookOptions(stalled, limit), func(c *folderCall) error {
		return fn(c.progress)
	})
}

// checkFolder runs check, which looks into folder and asks Docker, through
// the folder guard, giving up after limit. Docker calls end a little sooner,
// with errDockerStalled, so a folder that stops answering is what reaches
// the limit.
func (s *Service) checkFolder(ctx context.Context, folder string, limit time.Duration, check func(ctx context.Context) error) error {
	return s.Storage.folders.run(ctx, folder, lookOptions(errFolderStalled, limit), func(c *folderCall) error {
		asking, cancel := context.WithTimeout(c.ctx, limit*3/4)
		defer cancel()
		err := check(asking)
		if err != nil && c.ctx.Err() == nil && errors.Is(asking.Err(), context.DeadlineExceeded) {
			return errDockerStalled
		}
		return err
	})
}

func lookOptions(stalled error, limit time.Duration) guardOptions {
	return guardOptions{lane: laneLook, limit: limit, check: min(limit/4, time.Second), stalled: stalled, hook: "reaching"}
}

// look reports whether a backup's archive is intact in folder, within
// measureWait.
func (s *Service) look(folder string, backup *Backup, stalled error) (bool, error) {
	var found bool
	err := s.reach(folder, stalled, measureWait, func(func()) error {
		var err error
		found, err = s.Storage.present(folder, backup.ID, backup.Size)
		return err
	})
	return err == nil && found, err
}

// errArchiveMissing is a backup whose archive is missing or the wrong size
// in its folder, with no intact second copy found.
var errArchiveMissing = fail("INVALID_BACKUP", "This backup’s archive is missing or damaged, so it can’t be read or restored.")

// ArchiveFolder is where a backup's archive is read from: its own folder,
// or a second copy when the archive is missing or the wrong size there,
// preferring the one in the chosen folder. It sets FromCopy, FolderAway
// (also when that folder isn't responding), Missing, and CopyAway, and
// fails when a folder it must look into isn't, or with errArchiveMissing
// when its own folder was looked into and nothing intact was found.
func (s *Service) ArchiveFolder(backup *Backup) (string, error) {
	backup.FromCopy, backup.Missing, backup.CopyAway, backup.found = false, false, false, false
	found, err := s.look(backup.destination, backup, errFolderStalled)
	backup.FolderAway = err != nil
	if errors.Is(err, errFolderStalled) {
		return "", err
	}
	if found {
		backup.found = true
		return backup.destination, nil
	}
	return s.copyFolder(backup)
}

// archiveFolders lists the original and only copies that passed verification.
func (b *Backup) archiveFolders() [4]string {
	current := ""
	if b.CopyState == "complete" {
		current = b.copyDestination
	}
	folders := [4]string{b.destination, current, b.copyPrevious, b.copyPromoted}
	for i := 1; i < len(folders); i++ {
		if sameFolder(folders[i], b.destination) {
			folders[i] = ""
		}
	}
	return folders
}

func (s *Service) copyFolder(backup *Backup) (string, error) {
	looked := !backup.FolderAway
	var stalled error
	folders := backup.archiveFolders()
	for _, folder := range folders[1:] {
		if folder == "" {
			continue
		}
		found, err := s.look(folder, backup, errCopyStalled)
		if errors.Is(err, errCopyStalled) {
			stalled = err
		}
		if found {
			backup.FromCopy, backup.found = true, true
			return folder, nil
		}
		looked = looked && err == nil
	}
	if stalled != nil {
		backup.CopyAway = !backup.FolderAway
		return "", stalled
	}
	backup.Missing = looked
	if !backup.FolderAway {
		backup.CopyAway = !looked
		return "", errArchiveMissing
	}
	return backup.destination, nil
}

// readable reports whether a backup's archive was found, in its folder or
// as a verified second copy. One that is missing, or that Ludock can't
// look for, is not.
func (s *Service) readable(backup *Backup) bool {
	_, err := s.ArchiveFolder(backup)
	return err == nil && backup.found
}

// Locate sets FromCopy and FolderAway on backups and returns the first
// folder that isn't responding.
func (s *Service) Locate(list []Backup) error {
	var stalled error
	for index := range list {
		backup := &list[index]
		switch backup.State {
		case "complete":
			if _, err := s.ArchiveFolder(backup); err != nil && !errors.Is(err, errArchiveMissing) && stalled == nil {
				stalled = err
			}
		case "deleting":
			err := s.reach(backup.destination, errFolderStalled, measureWait, func(func()) error {
				return s.Storage.reachable(backup.destination)
			})
			backup.FolderAway = err != nil
			if errors.Is(err, errFolderStalled) && stalled == nil {
				stalled = err
			}
		}
	}
	return stalled
}

func archiveDamaged(err error) bool {
	switch _, code := apperr.Public(err); code {
	case "BACKUP_CHECKSUM", "INVALID_BACKUP", "UNSAFE_ARCHIVE", "BACKUP_ROOT_NOT_DIRECTORY":
		return true
	}
	return false
}

// CanTryCopy reports whether a failed read of the original can be retried
// from a completed copy, including one kept when the second folder changed.
func (b *Backup) CanTryCopy(err error) bool {
	return !b.FromCopy && !b.FolderAway && (b.CopyState == "complete" || b.copyPrevious != "" || b.copyPromoted != "") && archiveDamaged(err)
}

// ValidateRestore returns the folder that passed validation and the space
// needed to stage it. An archive can be damaged even at its recorded size.
func (s *Service) ValidateRestore(backup *Backup, rootID, item string, assertAccess func() error) (string, map[string]int64, error) {
	folder, err := s.ArchiveFolder(backup)
	if err != nil {
		return "", nil, err
	}
	staged, err := s.validateIn(backup, folder, rootID, item)
	if err == nil || backup.FromCopy || backup.FolderAway {
		return folder, staged, err
	}
	if !archiveDamaged(err) {
		return "", nil, err
	}
	backup.found = false
	folder, copyErr := s.copyFolder(backup)
	if errors.Is(copyErr, errArchiveMissing) {
		return "", nil, err
	}
	if copyErr != nil {
		return "", nil, copyErr
	}
	if err := assertAccess(); err != nil {
		return "", nil, err
	}
	staged, err = s.validateIn(backup, folder, rootID, item)
	return folder, staged, err
}

func (s *Service) validateIn(backup *Backup, folder, rootID, item string) (map[string]int64, error) {
	stalled := errFolderStalled
	if backup.FromCopy {
		stalled = errCopyStalled
	}
	var staged map[string]int64
	err := s.reach(folder, stalled, copyStall, func(progress func()) error {
		if item == "" {
			var err error
			staged, err = s.Storage.Validate(folder, backup.ID, backup.Roots, backup.Size, backup.Checksum, progress)
			return err
		}
		bytes, err := s.Storage.ValidateItem(folder, backup.ID, backup.Roots, backup.Size, backup.Checksum, rootID, item, progress)
		staged = map[string]int64{rootID: bytes}
		return err
	})
	if err != nil {
		return nil, err
	}
	return staged, nil
}

// retarget points every copy not in the newly saved folder at it. A copy
// made in another folder stays tracked as the previous copy, for reading and
// for removal with its backup, until the new folder has one; then it is left
// where it is, untracked. With no folder saved, previous copies stay tracked.
func retarget(ctx context.Context, tx *sql.Tx, settings Settings) error {
	copyTo := settings.CopyTo
	if _, err := tx.ExecContext(ctx, `UPDATE backups SET copy_previous=copy_destination, copy_destination='', copy_state='', copy_attempts=0,
    copy_next_at=0, copy_error='' WHERE state='complete' AND copy_state='complete' AND copy_destination<>?`, copyTo); err != nil {
		return err
	}
	// Only rebuild the original from a verified copy in the new backup
	// folder. Older backup rows may spell either path differently.
	skip := []string{}
	if copyTo != "" {
		rows, err := tx.QueryContext(ctx, `SELECT id, destination, copy_previous, copy_promoted FROM backups
      WHERE state='complete' AND copy_state IN ('','pending','failed')`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var b Backup
			if err := rows.Scan(&b.ID, &b.destination, &b.copyPrevious, &b.copyPromoted); err != nil {
				rows.Close()
				return err
			}
			if sameFolder(b.destination, copyTo) && b.priorCopyIn(settings.Destination) == "" {
				skip = append(skip, b.ID)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	excluded, _ := json.Marshal(skip)
	if _, err := tx.ExecContext(ctx, `UPDATE backups SET copy_destination='', copy_state='', copy_attempts=0, copy_next_at=0, copy_error=''
    WHERE state='complete' AND copy_state IN ('pending','failed') AND (copy_destination<>? OR id IN (SELECT value FROM json_each(?)))`, copyTo, string(excluded)); err != nil {
		return err
	}
	if copyTo == "" {
		return nil
	}
	// Saving again retries failed copies now.
	_, err := tx.ExecContext(ctx, `UPDATE backups SET copy_destination=?, copy_state=CASE copy_state WHEN 'failed' THEN 'failed' ELSE 'pending' END,
    copy_next_at=0 WHERE state='complete' AND copy_state IN ('','pending','failed') AND id NOT IN (SELECT value FROM json_each(?))`, copyTo, string(excluded))
	return err
}
