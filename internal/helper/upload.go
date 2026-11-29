package helper

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func (h *fileHelper) abortUpload(err error) {
	h.mu.Lock()
	h.aborted = true
	if h.abortErr == nil {
		h.abortErr = err
	}
	h.mu.Unlock()
	if closer, ok := h.stdin.(io.Closer); ok {
		closer.Close()
	}
	// Closing a blocking pipe may not interrupt its read. The backend's
	// cleanup request removes the staging file after the helper exits.
	if h.exit != nil {
		time.AfterFunc(5*time.Second, func() { h.exit(1) })
	}
}

func (h *fileHelper) uploadAborted() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.aborted
}

func newUUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	s := hex.EncodeToString(b[:])
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:]
}

// uploadPart reads one file's body and then its trailer from stdin, never
// past them, so the next file of a batch follows in sync.
type uploadPart struct {
	in      io.Reader
	body    int64
	trailer []byte
	// ready: the helper asked for the trailer.
	ready bool
}

var errUploadStream = errors.New("upload did not match its declared size or was interrupted")

// read returns body bytes, consumes the trailer once the body is read, and
// returns io.EOF after both.
func (p *uploadPart) read(buffer []byte) (int, error) {
	want := p.body
	if want == 0 {
		want = int64(len(p.trailer))
	}
	if want == 0 {
		return 0, io.EOF
	}
	n, err := p.in.Read(buffer[:min(int64(len(buffer)), want)])
	if p.body > 0 {
		p.body -= int64(n)
	} else {
		if subtle.ConstantTimeCompare(buffer[:n], p.trailer[:n]) != 1 {
			return 0, errUploadStream
		}
		p.trailer, n = p.trailer[n:], 0
	}
	if err != nil && (err != io.EOF || p.body > 0 || len(p.trailer) > 0) {
		return n, errUploadStream
	}
	return n, nil
}

// upload writes stdin's next size bytes to name, committing them only
// after the trailer id. Errors other than errUploadStream leave the rest of
// the part unread.
func (h *fileHelper) upload(parent fd, name string, size int64, id string, expected *FileVersion) error {
	if size < 0 || size > 1<<53-1 {
		return errors.New("invalid upload size")
	}
	trailer := []byte(id)
	if id == "" {
		id = newUUID()
	}
	temporary, err := uploadName(id)
	if err != nil {
		return err
	}
	original, err := uploadTarget(parent, name)
	if err != nil {
		return err
	}
	// A batch upload not confirmed to replace refuses a name taken now, or
	// by the time the file would be published, having written nothing to it.
	keep := h.request.Operation == "upload-files" && !h.replace
	if keep && original != nil {
		return errNameTaken
	}
	owner := original
	if owner == nil {
		if owner, err = fstat(parent); err != nil {
			return err
		}
	}
	if h.request.Operation == "upload-files" {
		if err := fits(parent, size); err != nil {
			return err
		}
	}
	file, err := h.t.openAt(parent, temporary, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		h.t.close(file)
		if err := unix.Unlinkat(int(parent), temporary, 0); err != nil && !isNotExist(err) {
			// The backend's cleanup request removes it.
			h.leftover = true
		}
	}()
	idle := time.AfterFunc(60*time.Second, func() { h.abortUpload(errors.New("upload interrupted")) })
	defer idle.Stop()
	part := &uploadPart{in: h.stdin, body: size, trailer: trailer}
	h.part = part
	if h.buffer == nil {
		h.buffer = make([]byte, 64*1024)
	}
	for part.body > 0 {
		n, readErr := part.read(h.buffer)
		if _, err := fdWriter(file).Write(h.buffer[:n]); err != nil {
			return err
		}
		if readErr != nil {
			return readErr
		}
		idle.Reset(60 * time.Second)
	}
	// The staged file stays root's, mode 0600, until its trailer arrives, so
	// nothing else reads it before the backend has authorized it.
	if err := unix.Fsync(int(file)); err != nil {
		return err
	}
	if err := h.readyForTrailer(part); err != nil {
		return err
	}
	// A single upload ends with its input.
	if h.request.Operation == "upload" {
		if n, err := h.stdin.Read(h.buffer[:1]); n > 0 || err != io.EOF {
			return errUploadStream
		}
	}
	if h.uploadAborted() {
		return errUploadStream
	}
	// Checked once the input is complete, so the backend reads the helper's
	// exit code instead of an unfinished upload.
	if expected != nil {
		if err := h.expectVersion(parent, name, original, *expected); err != nil {
			return err
		}
	}
	written, err := fstat(file)
	if err != nil {
		return err
	}
	// The destination must be as it was, the folder, found again from the
	// root by its path, still the one written into, and the staging name,
	// which publishing goes by, still the inode written. Checked before the
	// game may read the file and again right before publishing; a move
	// between the last check and the publish goes unseen. When the root is
	// its own mount, the game can't move a folder out of it through that
	// mount (a rename across it gets EXDEV); only another mount of the same
	// storage can, on the host, in another container, or in the game's own
	// container when one of its mounts exposes a parent of the root, and
	// whoever holds that can already write there. When the root is a folder
	// inside a larger mount, the game can move a folder out of the root within
	// that mount, but only to where the game itself can already write. So
	// this catches a move during a long transfer and reports it; it is not a
	// boundary against any of them. A member's file that lands in a folder
	// moved in that moment lands where whoever moved the folder put it, which
	// the member neither chose nor could arrange.
	unchanged := func() error {
		current, err := uploadTarget(parent, name)
		if err != nil {
			return err
		}
		if keep && original == nil && current != nil {
			return errNameTaken
		}
		if (current == nil) != (original == nil) || (original != nil && (original.Dev != current.Dev || original.Ino != current.Ino ||
			original.Mode != current.Mode || original.Uid != current.Uid || original.Gid != current.Gid ||
			original.Size != current.Size || mtimeMs(original) != mtimeMs(current) || ctimeMs(original) != ctimeMs(current))) {
			return errors.New("the upload target changed")
		}
		if err := h.sameFolder(parent); err != nil {
			return err
		}
		if staged, err := lstatAt(parent, temporary); err != nil || staged.Dev != written.Dev || staged.Ino != written.Ino {
			return errors.New("the staged file changed")
		}
		return nil
	}
	if err := unchanged(); err != nil {
		return err
	}
	// Only now may the game read the staged inode. Once it has its owner the
	// game may also write to it, as it may a moment later once it has its
	// name, so nothing is gained by changing it in between. The owner is set
	// on the staged inode before the publish; whether that inode took the
	// name is checked below. The group comes first, while the mode is still
	// 0600, so the final mode's group bits only ever apply to the target's
	// group. The owner stays the helper until last, so it may still set the
	// mode without FOWNER, which would also let a publish override a sticky
	// folder; the owner bits meanwhile grant root nothing DAC_OVERRIDE
	// doesn't. Until the owner changes, the future owner gets the group or
	// other bits, so when it will change, neither may grant more than the
	// owner bits will: a mode that does, such as 0460, is narrowed to the
	// owner's.
	var mode uint32
	if original != nil {
		mode = original.Mode & 0o777
	} else if mode, err = followMode(parent, 0o666, currentUmask()); err != nil {
		return err
	}
	// A replaced file keeps its access ACL: its group bits are the ACL's
	// mask, which would otherwise become the owning group's own rights. A new
	// one gets what creating it in its folder would have given it, since the
	// staged file's ACL was cut down to 0600. It is read once the input is
	// in, so a refusal is the command's result.
	var acl []byte
	if original != nil {
		if acl, err = h.readAccessACL(parent, name, original); err != nil {
			return err
		}
	} else if acl, err = createdACL(parent, 0o666); err != nil {
		return err
	}
	if int(owner.Uid) != helperUID() {
		owned := mode >> 6 & 7
		mode = mode&0o700 | mode&0o070&(owned<<3) | mode&0o007&owned
		if acl != nil {
			if acl = narrowACL(acl, owner.Uid); acl == nil {
				return errACLNotKept
			}
		}
	}
	if err := fchown(int(file), -1, int(owner.Gid)); err != nil {
		return err
	}
	// Setting an ACL sets the mode bits too, so a file with one never has
	// its mask as group bits on their own. A file that gets none drops any
	// the folder's default ACL gave the staged file, which the mode would
	// otherwise switch on: a replacement whose original had none, or a new
	// file whose folder lost its default ACL meanwhile.
	var aclErr error
	if acl != nil {
		aclErr = fsetxattr(int(file), accessACL, acl, 0)
	} else if err := unix.Fremovexattr(int(file), accessACL); err != nil && !unsupportedXattr(err) {
		aclErr = err
	}
	if aclErr != nil && original != nil {
		return errACLNotKept
	} else if aclErr != nil {
		return aclErr
	}
	if acl == nil {
		if err := fchmod(int(file), mode); err != nil {
			return err
		}
	}
	if err := fchown(int(file), int(owner.Uid), -1); err != nil {
		return err
	}
	if err := unix.Fsync(int(file)); err != nil {
		return err
	}
	if h.uploadAborted() {
		return errors.New("upload interrupted")
	}
	if err := unchanged(); err != nil {
		return err
	}
	// link never replaces an existing name, unlike rename.
	var publishErr error
	if original != nil {
		publishErr = renameat(int(parent), temporary, int(parent), name)
	} else {
		publishErr = linkat(int(parent), temporary, int(parent), name, 0)
	}
	// A publish can take effect and still fail, as on NFS when its reply is
	// lost, and a replayed link then even says the name exists: the file is
	// published if it has the name, and otherwise unknown, since the game
	// could have moved a published file away before the name was read.
	if publishErr != nil {
		if published, err := lstatAt(parent, name); err != nil || published.Dev != written.Dev || published.Ino != written.Ino {
			return errPublished
		}
	}
	if original == nil {
		if err := unix.Unlinkat(int(parent), temporary, 0); err != nil {
			return errPublished
		}
	}
	// What took the name between the check and the publish is unknown.
	if published, err := lstatAt(parent, name); err != nil || published.Dev != written.Dev || published.Ino != written.Ino {
		return errPublished
	}
	if err := unix.Fsync(int(parent)); err != nil {
		return errPublished
	}
	return nil
}

// sameFolder confirms that folder, walked again from the root without
// following links, is still the directory parent holds.
func (h *fileHelper) sameFolder(parent fd) error {
	opened := len(h.t.open)
	defer h.t.closeFrom(opened)
	root, err := h.pinRoot()
	if err != nil {
		return err
	}
	folder, err := h.pinDirectory(root, h.folder)
	if err != nil {
		return err
	}
	now, err := fstat(folder)
	if err != nil {
		return err
	}
	held, err := fstat(parent)
	if err != nil {
		return err
	}
	if now.Dev != held.Dev || now.Ino != held.Ino {
		return errors.New("the folder moved")
	}
	return nil
}

// stagingAge is how long ago a staging file must last have been written
// for a sweep to remove it. An upload command ends within 30 minutes and
// writes its file as it goes, so one untouched for an hour belongs to no
// upload still running, here or through another path to the same storage,
// with room for the clocks of hosts that share it.
const stagingAge = time.Hour

// sweepChunk is how many names a sweep reads at a time, and sweepEntries
// and sweepTime its budget; tests shrink them and watch readNames.
var (
	sweepChunk   = 1024
	sweepEntries = 10000
	sweepTime    = 2 * time.Second
	readNames    = (*os.File).Readdirnames
)

// sweepBudget is what the sweeps of one upload's folders have spent: the
// names they looked at and the time since they started.
type sweepBudget struct {
	started time.Time
	seen    int
}

// sweepStaging removes the staging files that uploads cut off earlier left
// in folder, h.folder below the root, reading it a chunk at a time. It
// returns how many it could not remove; those are left, and free space still
// decides each upload. It is housekeeping and never holds up the write: the
// sweeps of one upload stop once they have looked at sweepEntries names or
// run for sweepTime, so a folder too large to sweep within that keeps its
// stale staging files until it shrinks.
func (h *fileHelper) sweepStaging(folder fd, budget *sweepBudget) (int, error) {
	started := budget.started
	// A folder that can't be read is left unswept; only a moved one is an
	// error.
	duplicate, err := unix.Dup(int(folder))
	if err != nil {
		return 0, nil
	}
	directory := os.NewFile(uintptr(duplicate), "directory")
	defer directory.Close()
	if _, err := directory.Seek(0, 0); err != nil {
		return 0, nil
	}
	spent := func() bool { return budget.seen >= sweepEntries || time.Since(started) >= sweepTime }
	stuck := 0
	for {
		if spent() {
			return stuck, nil
		}
		children, readErr := readNames(directory, min(sweepChunk, sweepEntries-budget.seen))
		budget.seen += len(children)
		for _, name := range children {
			// Checked before each candidate's calls, which can each be slow on
			// network storage.
			if time.Since(started) >= sweepTime {
				return stuck, nil
			}
			id, found := strings.CutPrefix(name, ".ludock-upload-")
			id, staged := strings.CutSuffix(id, ".tmp")
			// What an excluded mount hides from the game is never touched.
			if !found || !staged || !uploadIDPattern.MatchString(id) || h.blocked(h.absolute(path.Join(h.folder, name)), false) {
				continue
			}
			info, err := lstatAt(folder, name)
			if err != nil || !isRegular(info) || h.excludedIn(folder, info) || time.Since(time.Unix(info.Mtim.Unix())) < stagingAge {
				continue
			}
			// The folder must still be the approved one, in case it moved.
			if time.Since(started) >= sweepTime {
				return stuck, nil
			}
			if err := h.sameFolder(folder); err != nil {
				return stuck, err
			}
			if time.Since(started) >= sweepTime {
				return stuck, nil
			}
			if err := unix.Unlinkat(int(folder), name, 0); err != nil && !isNotExist(err) {
				stuck++
			}
		}
		if readErr != nil {
			return stuck, nil
		}
	}
}

// removeStaging removes the staging file of the upload id in folder, at
// relative below the root, unless an excluded mount hides it from the game.
func (h *fileHelper) removeStaging(folder fd, relative, id string) error {
	temporary, err := uploadName(id)
	if err != nil {
		return err
	}
	if info, err := lstatAt(folder, temporary); h.blocked(h.absolute(path.Join(relative, temporary)), false) || (err == nil && h.excludedIn(folder, info)) {
		return errExcluded
	}
	if err := unix.Unlinkat(int(folder), temporary, 0); err != nil && !isNotExist(err) {
		return err
	}
	return nil
}

// readyForTrailer reads a part's trailer. In a batch the backend sends it
// only after this line, so it checks access and the game right before each
// file can be published rather than when the trailer was queued.
func (h *fileHelper) readyForTrailer(part *uploadPart) error {
	if h.request.Operation == "upload-files" {
		if _, err := h.out.WriteString(fmt.Sprintf(`{"file":%d,"ready":true}`, h.file) + "\n"); err != nil {
			return err
		}
		if err := h.out.Flush(); err != nil {
			return err
		}
	}
	part.ready = true
	for {
		_, err := part.read(h.buffer)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// UploadSpare is the free space an upload leaves on the server's disk: 1 GiB,
// or a twentieth of a smaller disk, so the game can still save.
func UploadSpare(total int64) int64 { return min(1<<30, total/20) }

type noSpaceError struct{ space FileSpace }

func (e *noSpaceError) Error() string { return "not enough free space" }

// MaxPath bounds the path below a root that a file change uses: Linux's
// PATH_MAX. The files package explains it.
const MaxPath = 4096

// A batch upload holds at most UploadBatchFiles files, and several files
// at most UploadBatchBytes in all; a larger file is uploaded alone.
const (
	UploadBatchFiles = 100
	UploadBatchBytes = 16 << 20
)

// A file of a batch upload sits at most UploadDepth folders below the
// batch's folder, and a batch's files are in at most UploadBatchFolders
// folders below it, counting each folder on the way once. Mod packs and
// resource packs go about 10 deep, and a batch of 100 files rarely spans
// more than 150 folders; the page splits a batch before it passes them.
const (
	UploadDepth        = 32
	UploadBatchFolders = 256
)

// Version is the protocol this helper speaks, for uploads and for archives
// and restores, which the version operation reports, so Ludock never drives
// an older helper. It goes up whenever either changes.
const Version = 4

// UploadPrepared is the free space a batch upload starts with, after its
// folder's sweep, and how many staging files the sweep could not remove.
type UploadPrepared struct {
	FileSpace
	Stuck int `json:"stuck,omitempty"`
}

// UploadResult is the file helper's line for each file of a batch upload.
type UploadResult struct {
	OK bool `json:"ok,omitempty"`
	// Code is the exit code a single upload would have ended with.
	Code int `json:"code,omitempty"`
	// Space is the disk's when Code is FileNoSpace.
	Space *FileSpace `json:"space,omitempty"`
	// File is the position in the batch of the file a line is about, which
	// the backend holds each request and result to.
	File int `json:"file"`
	// Ready asks for the file's trailer, ahead of its result.
	Ready bool `json:"ready,omitempty"`
	// Folder asks to make the missing folder at this path below the batch's
	// folder, one the file goes in; the backend answers with FolderGo once
	// access is confirmed. Body asks for the file's body, once its folders
	// are made.
	Folder string `json:"folder,omitempty"`
	Body   bool   `json:"body,omitempty"`
	// Leftover: the file's staging file could not be removed.
	Leftover bool `json:"leftover,omitempty"`
}

// uploadFiles writes a batch into one folder: each file's body and trailer
// follow the previous one's. A file that fails is skipped in step and
// reported; only a broken stream ends the batch, and each line is flushed
// once its file is committed or refused.
func (h *fileHelper) uploadFiles(relative string) error {
	if err := h.readFiles(); err != nil {
		return err
	}
	if err := checkUploadList(relative, h.request.Files, true); err != nil {
		return err
	}
	// The folders the backend approved, so no file asks for one again, and
	// those whose making failed by identity, so no spelling reaches one.
	asked, unset := map[string]error{}, map[[2]uint64]error{}
	h.buffer = make([]byte, 64*1024)
	for index, file := range h.request.Files {
		h.part, h.leftover, h.file = nil, false, index
		opened := len(h.t.open)
		parts, _ := ownParts(file.Name)
		// The root and folders are found again for each file, as for a single
		// upload, in case any was moved or replaced meanwhile. The file is
		// checked against exclusions once its folders are there, right before
		// it is written, since making them waits on the backend.
		folder, err := h.uploadPin(relative, parts[:len(parts)-1], file.Size, asked, unset)
		if err == nil {
			err = h.check(path.Join(relative, file.Name), false)
		}
		if errors.Is(err, errUploadStream) {
			return err
		}
		if lineErr := h.line(fmt.Sprintf(`{"file":%d,"body":true}`, index)); lineErr != nil {
			return lineErr
		}
		if err == nil {
			h.folder, h.replace = path.Join(append([]string{relative}, parts[:len(parts)-1]...)...), file.Replace
			err = h.upload(folder, parts[len(parts)-1], file.Size, file.UploadID, nil)
		}
		h.t.closeFrom(opened)
		if errors.Is(err, errUploadStream) || h.uploadAborted() {
			return errUploadStream
		}
		result := UploadResult{File: index, OK: err == nil, Leftover: h.leftover}
		var full *noSpaceError
		switch {
		case err == nil:
		case errors.As(err, &full) || errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.EDQUOT):
			result.Code = FileNoSpace
			if full != nil {
				result.Space = &full.space
			}
		default:
			result.Code = fileExit(err)
		}
		if err != nil {
			part := h.part
			if part == nil {
				part = &uploadPart{in: h.stdin, body: file.Size, trailer: []byte(file.UploadID)}
			}
			// Reading past a refused file costs at most a batch; a larger one
			// is reported and ends the command instead.
			if part.body > UploadBatchBytes {
				if err := h.result(result); err != nil {
					return err
				}
				return errUploadStream
			}
			idle := time.AfterFunc(60*time.Second, func() { h.abortUpload(errors.New("upload interrupted")) })
			for part.body > 0 {
				if _, readErr := part.read(h.buffer); readErr != nil {
					idle.Stop()
					return errUploadStream
				}
				idle.Reset(60 * time.Second)
			}
			if !part.ready && h.readyForTrailer(part) != nil {
				idle.Stop()
				return errUploadStream
			}
			idle.Stop()
		}
		if err := h.result(result); err != nil {
			return err
		}
	}
	if n, err := h.stdin.Read(h.buffer[:1]); n > 0 || err != io.EOF {
		return errUploadStream
	}
	return nil
}

// uploadDestinations lists the folders below a batch's folder that its files
// go in, each once, "" for the folder itself, which is all of them for no
// files.
func uploadDestinations(files []UploadFile) []string {
	var folders []string
	for _, file := range files {
		folder := path.Dir(file.Name)
		if folder == "." {
			folder = ""
		}
		if !slices.Contains(folders, folder) {
			folders = append(folders, folder)
		}
	}
	if len(folders) == 0 {
		folders = []string{""}
	}
	return folders
}

// FolderGo is the backend’s answer to a Folder request once access is
// confirmed.
const FolderGo = 'y'

// confirmFolder asks the backend to confirm access before the missing
// folder at folder, below the batch's folder, is made for the current file.
func (h *fileHelper) confirmFolder(folder string) error {
	request, _ := json.Marshal(UploadResult{File: h.file, Folder: folder})
	if err := h.line(string(request)); err != nil {
		return err
	}
	var answer [1]byte
	if _, err := io.ReadFull(h.stdin, answer[:]); err != nil || answer[0] != FolderGo {
		return errUploadStream
	}
	return nil
}

// line writes a line of a batch's output, flushed so the backend can answer.
func (h *fileHelper) line(text string) error {
	if _, err := h.out.WriteString(text + "\n"); err != nil {
		return err
	}
	return h.out.Flush()
}

// readFiles reads the request's files from stdin, ahead of anything else
// there, since a long list could pass an argument's size limit: its length,
// then its JSON.
func (h *fileHelper) readFiles() error {
	var length [8]byte
	if _, err := io.ReadFull(h.stdin, length[:]); err != nil {
		return errUploadStream
	}
	size := binary.BigEndian.Uint64(length[:])
	if size > 4<<20 {
		return errUploadStream
	}
	list := make([]byte, size)
	if _, err := io.ReadFull(h.stdin, list); err != nil || json.Unmarshal(list, &h.request.Files) != nil {
		return errUploadStream
	}
	return nil
}

// readList reads a list sent alone, to its end, so the command never acts
// on part of one or exits before the backend has sent all of it, and checks
// it before anything is done with it.
func (h *fileHelper) readList(relative string, ids bool) error {
	if err := h.readFiles(); err != nil {
		return err
	}
	var rest [1]byte
	if n, err := h.stdin.Read(rest[:]); n > 0 || err != io.EOF {
		return errUploadStream
	}
	// A batch has a file, and no more than it can; a cleanup removes only
	// staging names it can make from every one of its upload IDs.
	if len(h.request.Files) == 0 || len(h.request.Files) > UploadBatchFiles {
		return errUploadStream
	}
	for _, file := range h.request.Files {
		if _, err := uploadName(file.UploadID); ids && err != nil {
			return err
		}
	}
	return checkUploadList(relative, h.request.Files, false)
}

// uploadPin opens the folder a file of size bytes goes in, dirs below the
// batch's folder at relative, without following links. Missing folders are
// made only if the file fits on the disk they would be made on, each as New
// folder makes it: after the backend confirms access again, in its parent
// found again from the root, and checked against exclusions. asked holds
// each folder the backend approved and how making it went; none is asked
// for twice, so one made and then removed refuses the file. unset holds,
// by identity, the folders made whose setup failed, which are never used.
func (h *fileHelper) uploadPin(relative string, dirs []string, size int64, asked map[string]error, unset map[[2]uint64]error) (fd, error) {
	pin := func(depth int) (fd, error) {
		folder, err := h.pinRoot()
		if err == nil && relative != "" {
			folder, err = h.pinDirectory(folder, relative)
		}
		if err == nil {
			folder, err = h.openFolders(folder, dirs[:depth])
		}
		return folder, err
	}
	opened := len(h.t.open)
	folder, err := pin(0)
	for depth := 0; err == nil && depth < len(dirs); depth++ {
		at := path.Join(append([]string{relative}, dirs[:depth+1]...)...)
		// One that failed after approval, even once made, isn't used.
		failed, approved := asked[at]
		if failed != nil {
			return -1, failed
		}
		next, openErr := h.openFolders(folder, dirs[depth:depth+1])
		if openErr == nil {
			if info, statErr := fstat(next); statErr != nil {
				openErr = statErr
			} else if failed := unset[[2]uint64{info.Dev, info.Ino}]; failed != nil {
				openErr = failed
			}
		}
		if openErr == nil || !isNotExist(openErr) {
			folder, err = next, openErr
			continue
		}
		if approved {
			return -1, errUnsafe
		}
		// Every missing folder is on the disk of the deepest that exists; one
		// that doesn't fit the file isn't asked for.
		if err = fits(folder, size); err != nil {
			break
		}
		h.t.closeFrom(opened)
		if err = h.confirmFolder(path.Join(dirs[:depth+1]...)); err != nil {
			break
		}
		// The answer can take a while, and the parent and its disk can change
		// meanwhile.
		if folder, err = pin(depth); err == nil {
			err = h.check(at, false)
		}
		if err == nil {
			err = fits(folder, size)
		}
		var owner *unix.Stat_t
		if err == nil {
			owner, err = fstat(folder)
		}
		if err == nil {
			// Another file or the game may have made it meanwhile.
			if next, err = h.makeFolder(folder, folder, dirs[depth], owner); errors.Is(err, unix.EEXIST) {
				next, err = h.openFolders(folder, dirs[depth:depth+1])
			}
		}
		var made *unsetFolder
		if errors.As(err, &made) {
			unset[[2]uint64{made.dev, made.ino}] = err
		}
		switch full := (*noSpaceError)(nil); {
		case errors.As(err, &full):
			// Its measure was this file's; a later one is told only the disk is short.
			asked[at] = unix.ENOSPC
		case !errors.Is(err, errUploadStream):
			asked[at] = err
		}
		folder = next
	}
	return folder, err
}

// openFolders opens the folders parts below folder without following links.
func (h *fileHelper) openFolders(folder fd, parts []string) (fd, error) {
	for _, part := range parts {
		next, err := h.t.openAt(folder, part, directoryFlags, 0)
		// O_NOFOLLOW with O_DIRECTORY refuses a link as not a folder too.
		if errors.Is(err, unix.ENOTDIR) {
			if info, statErr := lstatAt(folder, part); statErr == nil && !isSymlink(info) {
				return -1, errNotFolder
			}
		}
		if err != nil {
			return -1, err
		}
		folder = next
	}
	return folder, nil
}

// fits refuses a file of size bytes that would leave the disk under folder
// less than UploadSpare.
func fits(folder fd, size int64) error {
	var stat unix.Statfs_t
	if err := unix.Fstatfs(int(folder), &stat); err != nil {
		return err
	}
	if space := Space(&stat); size > space.Available-UploadSpare(space.Total) {
		return &noSpaceError{space}
	}
	return nil
}

// checkUploadList refuses a whole list unless every file's path below the
// batch's folder at relative is its own, within MaxPath and UploadDepth,
// and the files are in at most UploadBatchFolders folders; with sizes, a
// batch also within UploadBatchFiles and UploadBatchBytes.
func checkUploadList(relative string, files []UploadFile, sizes bool) error {
	var total int64
	folders := map[string]bool{}
	for _, file := range files {
		parts, err := ownParts(file.Name)
		if err != nil || len(parts) == 0 || len(parts)-1 > UploadDepth || strings.Join(parts, "/") != file.Name ||
			len(path.Join(relative, file.Name)) > MaxPath {
			return errUnsafe
		}
		for depth := 1; depth < len(parts); depth++ {
			folders[strings.Join(parts[:depth], "/")] = true
		}
		if sizes && (file.Size < 0 || file.Size > 1<<53-1) {
			return errors.New("invalid upload size")
		}
		total += file.Size
	}
	if len(folders) > UploadBatchFolders || (sizes && (len(files) > UploadBatchFiles || (len(files) > 1 && total > UploadBatchBytes))) {
		return errors.New("the batch is too large")
	}
	return nil
}

// result writes a batch file's line, flushed so the backend has it even if
// the command then fails.
func (h *fileHelper) result(result UploadResult) error {
	if err := h.json(result); err != nil {
		return err
	}
	if _, err := h.out.Write([]byte{'\n'}); err != nil {
		return err
	}
	return h.out.Flush()
}

// expectVersion confirms the target still holds the expected content. The
// stat taken before hashing is the one the commit compares against, so a
// write after the hash is caught there.
func (h *fileHelper) expectVersion(parent fd, name string, original *unix.Stat_t, expected FileVersion) error {
	if original == nil || original.Size != expected.Size {
		return errFileChanged
	}
	file, err := h.t.openAt(parent, name, fileFlags, 0)
	if err != nil {
		return err
	}
	defer h.t.close(file)
	opened, err := fstat(file)
	if err != nil {
		return err
	}
	if opened.Dev != original.Dev || opened.Ino != original.Ino {
		return errFileChanged
	}
	hash := sha256.New()
	buffer := make([]byte, 64*1024)
	for position := int64(0); position < expected.Size; {
		n, err := unix.Pread(int(file), buffer[:min(int64(len(buffer)), expected.Size-position)], position)
		if err != nil {
			return err
		}
		if n == 0 {
			return errFileChanged
		}
		hash.Write(buffer[:n])
		position += int64(n)
	}
	if hex.EncodeToString(hash.Sum(nil)) != strings.ToLower(expected.SHA256) {
		return errFileChanged
	}
	return nil
}

// followMode is the mode a create with mode gets, without a default ACL, in
// folder like. A folder its owning group may write to is the evidence of a
// game whose umask leaves group write, such as 0002, so the entry gets group
// write and no more for group and others than the folder gives; any other
// folder keeps the helper's umask. With an access ACL the mode's group bits
// are its mask, so the owning group's entry, as the mask limits it, stands in
// for them.
func followMode(like fd, mode uint32, umask int) (uint32, error) {
	info, err := fstat(like)
	if err != nil {
		return 0, err
	}
	entries, err := readACL(like, accessACL)
	if err != nil {
		return 0, err
	}
	folder := info.Mode
	if group, ok := aclPerm(entries, aclGroupObj); ok {
		if mask, masked := aclPerm(entries, aclMask); masked {
			group &= mask
		}
		folder = folder&^0o070 | group<<3
	}
	created := mode &^ uint32(umask)
	if folder&0o020 == 0 {
		return created, nil
	}
	return (created | mode&0o020) & (0o700 | folder&0o077), nil
}

// makeFolder creates name in folder, owned by owner's user and group, as a
// new folder there would be made: with folder's default ACL if it has one,
// and otherwise with followMode of like. Where the kernel passes on folder's
// setgid bit and group, the mode is set at creation, since a chmod by a
// helper outside that group drops the bit; elsewhere group and other access
// wait until the group is set, since until then the future group's members
// hold the other bits.
func (h *fileHelper) makeFolder(folder, like fd, name string, owner *unix.Stat_t) (fd, error) {
	inherited, err := readACL(folder, defaultACL)
	if err != nil {
		return -1, err
	}
	mode, final := uint32(0o777), uint32(0)
	if inherited == nil {
		info, err := fstat(folder)
		if err != nil {
			return -1, err
		}
		if final, err = followMode(like, 0o777, currentUmask()); err != nil {
			return -1, err
		}
		if mode = final; info.Mode&unix.S_ISGID == 0 {
			mode &^= 0o077
		}
	}
	// The helper does one operation at a time, so nothing else creates an
	// entry while the umask is cleared; with a default ACL it doesn't apply.
	umask := syscall.Umask(0)
	err = unix.Mkdirat(int(folder), name, mode)
	syscall.Umask(umask)
	if err != nil {
		return -1, err
	}
	directory, err := h.t.openAt(folder, name, directoryFlags, 0)
	if err != nil {
		return -1, err
	}
	if inherited == nil && mode != final {
		if err = fchown(int(directory), -1, int(owner.Gid)); err == nil {
			err = fchmod(int(directory), final)
		}
	}
	if err == nil {
		err = fchown(int(directory), int(owner.Uid), int(owner.Gid))
	}
	if err != nil {
		if info, statErr := fstat(directory); statErr == nil {
			err = &unsetFolder{dev: uint64(info.Dev), ino: info.Ino, err: err}
		}
		return -1, err
	}
	return directory, nil
}

// unsetFolder is a folder makeFolder made but couldn't finish setting up.
type unsetFolder struct {
	dev, ino uint64
	err      error
}

func (e *unsetFolder) Error() string { return e.err.Error() }
func (e *unsetFolder) Unwrap() error { return e.err }

func currentUmask() int {
	old := syscall.Umask(0)
	syscall.Umask(old)
	return old
}
