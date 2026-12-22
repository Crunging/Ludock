package helper

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unsafe"

	"github.com/Crunging/Ludock/internal/tarstream"
	"golang.org/x/sys/unix"
)

// ExtractRequest is restore-extract's argument.
type ExtractRequest struct {
	MaxBytes     int64  `json:"maxBytes"`
	ReserveBytes *int64 `json:"reserveBytes"`
	Root         string `json:"root"`
	Stage        string `json:"stage"`
}

// ExtractRecord is the line before each entry restore-extract reads. The
// extractor refuses one with a missing or null number, except mtime. ACL and
// DefaultACL are the entry's ACLs in ACLText's form, if it has them.
type ExtractRecord struct {
	LinkTarget string   `json:"linkTarget,omitempty"`
	ACL        string   `json:"acl,omitempty"`
	DefaultACL string   `json:"defaultAcl,omitempty"`
	GID        *int64   `json:"gid"`
	Mode       *int64   `json:"mode"`
	Mtime      *float64 `json:"mtime"`
	Name       string   `json:"name"`
	Size       *int64   `json:"size"`
	Type       string   `json:"type"`
	UID        *int64   `json:"uid"`
}

// acls returns the record's ACLs in the kernel's form. Only a folder has a
// default ACL.
func (r *ExtractRecord) acls() (entryACLs, bool) {
	var acls entryACLs
	for _, field := range []struct {
		text   string
		target *[]aclEntry
	}{{r.ACL, &acls.access}, {r.DefaultACL, &acls.def}} {
		if field.text == "" {
			continue
		}
		value, err := ParseACLText(field.text)
		if err != nil {
			return acls, false
		}
		*field.target, _ = decodeACL(value)
	}
	return acls, acls.def == nil || r.Type == "directory"
}

type entryACLs struct{ access, def []aclEntry }

// checked validates the entry type and its numeric fields.
func (r *ExtractRecord) checked() (size, uid, gid, mode int64, ok bool) {
	size, okSize := inRange(r.Size, 0, 1<<53-1)
	uid, okUID := inRange(r.UID, 0, 4294967294)
	gid, okGID := inRange(r.GID, 0, 4294967294)
	mode, okMode := inRange(r.Mode, -(1<<53 - 1), 1<<53-1)
	validType := r.Type == "file" || r.Type == "directory"
	if r.Type == "symlink" {
		validType = size == 0 && tarstream.ValidLinkTarget(r.LinkTarget) && r.ACL == "" && r.DefaultACL == ""
	}
	ok = validType && okSize && okUID && okGID && okMode
	return size, uid, gid, mode, ok
}

func inRange(value *int64, low, high int64) (int64, bool) {
	if value == nil || *value < low || *value > high {
		return 0, false
	}
	return *value, true
}

// ExtractFailure is the only error text the extractor prints.
const ExtractFailure = "Restore extraction failed: the archive or destination changed or is unsafe."

func recordParts(name string) ([]string, error) {
	if strings.Contains(name, "\x00") || strings.Contains(name, "\\") || len(name) > 4096 {
		return nil, errUnsafe
	}
	parts := strings.Split(name, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return nil, errUnsafe
		}
	}
	return parts, nil
}

type extractor struct {
	t           tracker
	destination fd
	// aclsLost says the destination refused an ACL an entry had.
	aclsLost bool
	// The last parent stays open: archive entries arrive grouped by
	// directory.
	parentKey string
	parentFD  fd
	// dirty holds directories, by path below the destination, whose entries
	// changed and must be synced before extraction reports success.
	dirty map[string][]string
	// records counts the entries read.
	records int
}

// parent creates (0700) and pins the directories above an entry. The
// descriptor stays owned by the extractor.
func (x *extractor) parent(names []string) (fd, error) {
	if len(names) == 0 {
		return x.destination, nil
	}
	key := strings.Join(names, "/")
	if x.parentFD > 0 && key == x.parentKey {
		return x.parentFD, nil
	}
	current := x.destination
	for index, name := range names {
		if err := unix.Mkdirat(int(current), name, 0o700); err == nil {
			x.changed(names[:index])
		} else if !errors.Is(err, unix.EEXIST) {
			return -1, err
		}
		next, err := x.t.openAt(current, name, directoryFlags, 0)
		if current != x.destination {
			x.t.close(current)
		}
		if err != nil {
			return -1, err
		}
		current = next
	}
	if x.parentFD > 0 {
		x.t.close(x.parentFD)
	}
	x.parentKey, x.parentFD = key, current
	return current, nil
}

func (x *extractor) changed(names []string) {
	if x.dirty == nil {
		x.dirty = map[string][]string{}
	}
	x.dirty[strings.Join(names, "/")] = names
}

// metadata gives an extracted entry its owner, then its ACLs and mode, since
// chown can clear setgid.
func (x *extractor) metadata(descriptor fd, uid, gid, mode int64, mtime *float64, directory bool, acls entryACLs) error {
	if err := unix.Fchown(int(descriptor), int(uid), int(gid)); err != nil {
		return err
	}
	// The only place an archive's mode is applied. The restore runs as root
	// and gives entries the archive's owners, so honoring setuid, or setgid
	// on a file, would let whoever can write to the backup folder plant a
	// privileged program in a game's data. Folders keep setgid and sticky.
	permissions := uint32(mode & 0o777)
	if directory {
		permissions = uint32(mode & 0o3777)
	}
	// An entry gets exactly the ACLs its archive records. Ludock records every
	// ACL a file or folder has, and refuses older archives, so one without a
	// record had none, and whatever it inherited from the stage's folders is
	// removed before the mode could switch it on. An ACL the destination
	// refuses leaves the archive's mode, which gives no one more than the
	// ACL did. The mode is set after the ACL, whose own bits it then
	// matches, since setting an ACL can clear a folder's setgid.
	for _, acl := range []struct {
		attribute string
		entries   []aclEntry
	}{{accessACL, acls.access}, {defaultACL, acls.def}} {
		if acl.entries == nil {
			if acl.attribute == accessACL || directory {
				if err := unix.Fremovexattr(int(descriptor), acl.attribute); err != nil && !unsupportedXattr(err) {
					return err
				}
			}
			continue
		}
		err := fsetxattr(int(descriptor), acl.attribute, encodeACL(acl.entries), 0)
		if err == nil {
			if acl.attribute == accessACL {
				permissions = permissions&^0o777 | aclMode(acl.entries)
			}
			continue
		}
		if !refusedACL(err) {
			return err
		}
		x.aclsLost = true
		if err := unix.Fremovexattr(int(descriptor), acl.attribute); err != nil && !unsupportedXattr(err) {
			return err
		}
	}
	if err := unix.Fchmod(int(descriptor), permissions); err != nil {
		return err
	}
	if mtime != nil && !math.IsInf(*mtime, 0) && !math.IsNaN(*mtime) {
		seconds := math.Floor(*mtime)
		nanos := int64((*mtime - seconds) * 1e9)
		times := [2]unix.Timespec{{Sec: int64(seconds), Nsec: nanos}, {Sec: int64(seconds), Nsec: nanos}}
		// Storage that can't set times at all keeps none to restore, as one
		// without ACLs keeps no ACLs; one refusing them still fails.
		if err := setTimes(int(descriptor), &times); err != nil && !errors.Is(err, unix.ENOSYS) && !errors.Is(err, unix.EOPNOTSUPP) {
			return err
		}
	}
	return nil
}

// refusedACL is an ACL the destination's filesystem can't hold: one without
// ACLs, or one that can't store its IDs or its size.
func refusedACL(err error) bool {
	return errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EINVAL) ||
		errors.Is(err, unix.E2BIG) || errors.Is(err, unix.EOVERFLOW)
}

// ExtractFull is printed, with exit status ExtractFullStatus, when an entry
// would take the destination's free space below the reserve.
const (
	ExtractFull       = "Restore extraction stopped: the disk reached the configured reserve."
	ExtractFullStatus = 3
)

var errFull = errors.New("restore reserve reached")

// ExtractStorage is printed, with exit status ExtractStorageStatus, when the
// destination's storage refuses a write, apart from a full disk or an
// unsafe or changed folder.
const (
	ExtractStorage       = "Restore extraction stopped: the storage refused a write."
	ExtractStorageStatus = 24
)

// ExtractCut is printed, with exit status ExtractCutStatus, when the input
// ends partway through a record or a file's bytes, as when the stream to the
// helper is cut; nothing in it was refused.
const (
	ExtractCut       = "Restore extraction stopped: its input ended early."
	ExtractCutStatus = 4
)

var errCut = errors.New("restore input ended early")

// room fails unless the destination keeps reserve bytes free after an entry
// of size bytes, counted in whole filesystem blocks plus one for its inode
// and directory entry: the staging estimate cannot bound allocation.
func (x *extractor) room(size, reserve int64) error {
	if ok, err := leavesReserve(x.destination, size, reserve); err != nil || !ok {
		return cmp.Or(err, errFull)
	}
	return nil
}

// statfs is replaced in tests.
var statfs = unix.Fstatfs

// setTimes sets a descriptor's own access and modification times; tests
// replace it.
var setTimes = futimens

func futimens(descriptor int, times *[2]unix.Timespec) error {
	// utimensat with a NULL path changes the descriptor's own file.
	if _, _, errno := unix.Syscall6(unix.SYS_UTIMENSAT, uintptr(descriptor), 0, uintptr(unsafe.Pointer(&times[0])), 0, 0, 0); errno != 0 {
		return errno
	}
	return nil
}

// copyChunk bounds how much a file can write between space checks, so other
// writers to the same filesystem cannot push it far into the reserve.
const copyChunk = 1 << 20

// parallelSyncs is how many small files are synced at once. The game is
// stopped meanwhile, and a filesystem commits syncs that overlap together,
// so thousands of small files don't each wait for the disk in turn.
const parallelSyncs = 16

// fileSyncs syncs and closes extracted files while later ones are written.
type fileSyncs struct {
	files chan fd
	work  sync.WaitGroup
	mu    sync.Mutex
	err   error
}

func newFileSyncs() *fileSyncs {
	s := &fileSyncs{files: make(chan fd)}
	for range parallelSyncs {
		s.work.Go(func() {
			for file := range s.files {
				err := fsync(int(file))
				unix.Close(int(file))
				if err != nil {
					s.mu.Lock()
					s.err = cmp.Or(s.err, err)
					s.mu.Unlock()
				}
			}
		})
	}
	return s
}

// failed is the first sync that failed so far.
func (s *fileSyncs) failed() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// finish waits for every file given to files; none may follow.
func (s *fileSyncs) finish() error {
	close(s.files)
	s.work.Wait()
	return s.err
}

// ExtractACLsLost follows the count restore-extract prints when the
// destination refused an entry's ACLs.
const ExtractACLsLost = "acls-lost"

// maxRecordLine bounds a record line: a name escaped to its longest and two
// ACLs of MaxACLEntries entries fit.
const maxRecordLine = 1 << 17

// RunRestoreExtract writes a staged restore from stdin: each entry is one
// JSON record line followed by exactly its file bytes. Directories get their
// metadata last so file writes cannot change their times or modes.
func RunRestoreExtract(argument string, stdin io.Reader, stdout, stderr io.Writer) int {
	x := &extractor{}
	defer x.t.closeAll()
	if err := x.run(argument, stdin); err != nil {
		status, message := extractExit(err)
		io.WriteString(stderr, message)
		return status
	}
	// The count lets the sender tell a complete stream from one that ended
	// between records.
	report := "ok " + strconv.Itoa(x.records)
	if x.aclsLost {
		report += " " + ExtractACLsLost
	}
	io.WriteString(stdout, report)
	return 0
}

// extractExit reports a full disk, whether found by a space check or by a
// write or sync that another writer beat to the space, apart from failures.
func extractExit(err error) (int, string) {
	if errors.Is(err, errFull) || errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.EDQUOT) {
		return ExtractFullStatus, ExtractFull
	}
	if errors.Is(err, errCut) {
		return ExtractCutStatus, ExtractCut
	}
	for _, errno := range []unix.Errno{unix.EIO, unix.EROFS, unix.EPERM, unix.EACCES, unix.ENOSYS, unix.EOPNOTSUPP, unix.EFBIG, unix.ENAMETOOLONG} {
		if errors.Is(err, errno) {
			return ExtractStorageStatus, ExtractStorage
		}
	}
	return 1, ExtractFailure
}

func (x *extractor) run(argument string, stdin io.Reader) error {
	var request ExtractRequest
	if json.Unmarshal([]byte(argument), &request) != nil || !strings.HasPrefix(request.Root, "/") || !validStage(request.Stage) {
		return errUnsafe
	}
	reserve, ok := inRange(request.ReserveBytes, 0, 1<<53-1)
	if !ok {
		return errUnsafe
	}
	rootParts, err := recordParts(request.Root[1:])
	if err != nil {
		return err
	}
	root, err := x.t.walk("/", rootParts)
	if err != nil {
		return err
	}
	stage, err := x.t.openAt(root, request.Stage, directoryFlags, 0)
	if err != nil {
		return err
	}
	if x.destination, err = x.t.openAt(stage, "new", directoryFlags, 0); err != nil {
		return err
	}
	type directoryRecord struct {
		names          []string
		uid, gid, mode int64
		mtime          *float64
		acls           entryACLs
	}
	var directories []directoryRecord
	var rootMeta *directoryRecord
	syncs := newFileSyncs()
	finishSyncs := sync.OnceValue(syncs.finish)
	defer finishSyncs()
	reader := bufio.NewReaderSize(stdin, maxRecordLine)
	chunk := make([]byte, copyChunk)
	count := 0
	var total float64
	for {
		line, err := reader.ReadSlice('\n')
		if err == bufio.ErrBufferFull || len(line) > maxRecordLine {
			return errUnsafe
		}
		if err == io.EOF {
			if len(line) > 0 {
				return errCut
			}
			break
		}
		if err != nil {
			return errCut
		}
		var record ExtractRecord
		if json.Unmarshal(bytes.TrimSuffix(line, []byte("\n")), &record) != nil {
			return errUnsafe
		}
		count++
		x.records = count
		size, uid, gid, mode, ok := record.checked()
		acls, aclsOK := record.acls()
		if count > 100000 || !ok || !aclsOK {
			return errUnsafe
		}
		// Kept in float64: past 2^53 its rounding refuses streams an exact
		// sum would take.
		total += float64(size)
		if total > float64(request.MaxBytes) {
			return errUnsafe
		}
		// The root's own record, first if sent, is the stage's new folder.
		if record.Name == "" {
			if count != 1 || record.Type != "directory" || size != 0 {
				return errUnsafe
			}
			rootMeta = &directoryRecord{nil, uid, gid, mode, nil, acls}
			continue
		}
		names, err := recordParts(record.Name)
		if err != nil || len(names) > 64 {
			return errUnsafe
		}
		if err := x.room(size, reserve); err != nil {
			return err
		}
		if slices.ContainsFunc(names, Reserved) {
			return errUnsafe
		}
		owner, err := x.parent(names[:len(names)-1])
		if err != nil {
			return err
		}
		name := names[len(names)-1]
		if record.Type == "directory" {
			if size != 0 {
				return errUnsafe
			}
			if err := unix.Mkdirat(int(owner), name, 0o700); err != nil && !errors.Is(err, unix.EEXIST) {
				return err
			}
			directory, err := x.t.openAt(owner, name, directoryFlags, 0)
			if err != nil {
				return err
			}
			x.t.close(directory)
			directories = append(directories, directoryRecord{names, uid, gid, mode, record.Mtime, acls})
		} else if record.Type == "symlink" {
			if err := unix.Symlinkat(record.LinkTarget, int(owner), name); err != nil {
				return err
			}
			if err := unix.Fchownat(int(owner), name, int(uid), int(gid), unix.AT_SYMLINK_NOFOLLOW); err != nil {
				return err
			}
			if record.Mtime != nil {
				sec := math.Floor(*record.Mtime)
				ts := unix.Timespec{Sec: int64(sec), Nsec: int64((*record.Mtime - sec) * 1e9)}
				err := unix.UtimesNanoAt(int(owner), name, []unix.Timespec{ts, ts}, unix.AT_SYMLINK_NOFOLLOW)
				if err != nil && !errors.Is(err, unix.ENOSYS) && !errors.Is(err, unix.EOPNOTSUPP) {
					return err
				}
			}
		} else {
			file, err := x.t.openAt(owner, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
			if err != nil {
				return err
			}
			for remaining := size; remaining > 0; {
				n := min(remaining, int64(len(chunk)))
				if _, err := io.ReadFull(reader, chunk[:n]); err != nil {
					return errCut
				}
				if err := x.room(remaining, reserve); err != nil {
					return err
				}
				if _, err := fdWriter(file).Write(chunk[:n]); err != nil {
					return err
				}
				remaining -= n
			}
			if err := x.metadata(file, uid, gid, mode, record.Mtime, false, acls); err != nil {
				return err
			}
			if err := syncs.failed(); err != nil {
				return err
			}
			// A larger file is synced before the next space check, which
			// some filesystems answer without data not yet written out.
			if size > copyChunk {
				if err := fsync(int(file)); err != nil {
					return err
				}
				x.t.close(file)
			} else {
				x.t.release(file)
				syncs.files <- file
			}
		}
		x.changed(names[:len(names)-1])
	}
	if err := finishSyncs(); err != nil {
		return err
	}
	// Files are synced by now; their directories are synced once here,
	// before success is reported, rather than after every entry.
	for index := len(directories) - 1; index >= 0; index-- {
		record := directories[index]
		owner, err := x.parent(record.names[:len(record.names)-1])
		if err != nil {
			return err
		}
		directory, err := x.t.openAt(owner, record.names[len(record.names)-1], directoryFlags, 0)
		if err != nil {
			return err
		}
		if err := x.metadata(directory, record.uid, record.gid, record.mode, record.mtime, true, record.acls); err != nil {
			return err
		}
		if err := fsync(int(directory)); err != nil {
			return err
		}
		x.t.close(directory)
		delete(x.dirty, strings.Join(record.names, "/"))
	}
	if rootMeta != nil {
		if err := x.metadata(x.destination, rootMeta.uid, rootMeta.gid, rootMeta.mode, nil, true, rootMeta.acls); err != nil {
			return err
		}
	}
	for key, names := range x.dirty {
		if key == "" {
			continue
		}
		directory, err := x.parent(names)
		if err != nil {
			return err
		}
		if err := fsync(int(directory)); err != nil {
			return err
		}
	}
	return fsync(int(x.destination))
}

type fdWriter fd

func (w fdWriter) Write(p []byte) (int, error) {
	written := 0
	for written < len(p) {
		n, err := unix.Write(int(w), p[written:])
		if err != nil {
			return written, err
		}
		if n == 0 {
			return written, errors.New("write made no progress")
		}
		written += n
	}
	return written, nil
}
