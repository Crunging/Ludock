package helper

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"

	"github.com/Crunging/Ludock/internal/tarstream"
)

// Version goes up when uploads, deletes, backups or restores change in
// ways that an older helper could silently ignore.
const Version = 5

type FileRequest struct {
	Operation   string   `json:"operation"`
	Root        string   `json:"root"`
	Path        string   `json:"path,omitempty"`
	Blocked     []string `json:"blocked,omitempty"`
	Destination string   `json:"destination,omitempty"`
	Size        *int64   `json:"size,omitempty"`
	UploadID    string   `json:"uploadId,omitempty"`
	// Expected makes an upload replace only this exact existing file.
	Expected *FileVersion `json:"expected,omitempty"`
	// List says an upload's prepare or cleanup reads its files from stdin;
	// without it, prepare is for one file in Path and reads nothing.
	List bool `json:"list,omitempty"`
	// Paths are the entries of one folder that a selection acts on.
	Paths []string `json:"paths,omitempty"`
	// DeleteTypes holds the entry types shown when deleting Path or each of Paths.
	DeleteTypes []string `json:"deleteTypes,omitempty"`
	// Mounts are the nested mounts the helper has, which a move can't cross.
	Mounts []string `json:"mounts,omitempty"`
	// Reserve is the free space an unpack leaves.
	Reserve *int64 `json:"reserve,omitempty"`
	// Files are the files of a batch upload's cleanup, all in the folder
	// Path. The upload itself reads them from stdin.
	Files []UploadFile `json:"files,omitempty"`
	// Base is the helper's mount that holds Root. A backup, and the mounts
	// check, refuse any other mount at or below Root or between them.
	Base string `json:"base,omitempty"`
}

// UploadFile is a file of a batch upload. Name is its path below the
// batch's folder, whose missing folders the upload makes. Without Replace, a
// file whose name is taken is refused with FileNameTaken.
type UploadFile struct {
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	UploadID string `json:"uploadId"`
	Replace  bool   `json:"replace,omitempty"`
}

// FileVersion identifies a file's content by size and SHA-256.
type FileVersion struct {
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// FileSpace is the filesystem under a root. Used and Available leave out
// blocks reserved for root, as df does.
type FileSpace struct {
	Total     int64 `json:"total"`
	Used      int64 `json:"used"`
	Available int64 `json:"available"`
}

type FileEntry struct {
	Name       string  `json:"name"`
	Type       string  `json:"type"`
	Size       int64   `json:"size"`
	ModifiedAt float64 `json:"modifiedAt"`
}

// FileFailure is the only error text the file helper prints. Paths and raw
// filesystem errors can contain private host information.
const FileFailure = "The file change failed: the path changed, is unsafe, or can’t be reached."

// BackupLimit bounds reading one data root for a backup, while the server is
// stopped.
const BackupLimit = 4 * time.Hour

// FileNameTaken is the file helper's exit code when a new name is in use.
const FileNameTaken = 3

// FileChanged is the file helper's exit code when an upload's expected
// version is no longer the file's content.
const FileChanged = 4

// Exit codes for an archive that was not unpacked.
const (
	FileArchiveUnsafe = 5
	FileArchiveLimit  = 6
	FileArchiveFull   = 7
	FileNotArchive    = 8
	// FilePartial is a selection that failed after changing some entries.
	FilePartial = 9
	// FileMounted refuses a change to a folder that is, or holds, a separate
	// mount.
	FileMounted = 10
	// FileHoldsRestore refuses deleting or moving a folder that holds a
	// restore's stage folder.
	FileHoldsRestore = 11
	// FileNoSpace refuses a file of a batch upload that would leave the disk
	// less than UploadSpare.
	FileNoSpace = 12
	// FileUncertain is an upload that failed after its file took its name.
	FileUncertain = 13
	// FileArchiveDeep refuses an unpack whose files would pass MaxPath.
	FileArchiveDeep = 14
	// FileACLNotKept refuses replacing a file whose access ACL can't be kept.
	FileACLNotKept = 15
	// FileNotFolder refuses a file of a batch upload where a file has the
	// name of a folder it needs, and FileIsFolder one whose name is a folder's.
	FileNotFolder = 16
	FileIsFolder  = 17
	// FileFolderInUse is a delete that removed a folder's contents but not
	// the folder, which still holds a file something has open: FUSE and NFS
	// keep such a file under a hidden name until it is closed.
	FileFolderInUse = 24
	FileTypeChanged = 25
	// FileListTooLong refuses listing a folder with over MaxEntries entries.
	FileListTooLong = 26
)

// MaxEntries is the most entries a folder can have to be listed.
const MaxEntries = 10_000

type fileHelper struct {
	request FileRequest
	t       tracker
	out     *bufio.Writer
	stdin   io.Reader
	entries int
	buffer  []byte
	reads   chan struct{}
	// part is the upload part being read, which a refused file of a batch
	// is skipped to the end of.
	part *uploadPart
	// folder is the path, below the root, of the folder an upload writes in,
	// and replace lets a batch's file replace one there.
	folder  string
	replace bool
	// file is the position in its batch of the file being uploaded.
	file int
	// leftover: the last upload's staging file could not be removed.
	leftover bool
	// excluded is what the request's excluded mounts hide, by identity.
	excluded exclusions

	exit     func(int)
	stop     atomic.Bool
	mu       sync.Mutex
	aborted  bool
	abortErr error
}

// Within reports whether the slash-separated path value is root or inside
// it. "/" holds every absolute path.
func Within(value, root string) bool {
	// Discovery calls this for every mount and system path; no concatenation.
	if root == "/" {
		return strings.HasPrefix(value, "/")
	}
	return strings.HasPrefix(value, root) && (len(value) == len(root) || value[len(root)] == '/')
}

func components(value string) ([]string, error) {
	if strings.Contains(value, "\x00") || slices.Contains(strings.Split(value, "/"), "..") {
		return nil, errUnsafe
	}
	var parts []string
	for _, part := range strings.Split(value, "/") {
		if part != "" && part != "." {
			parts = append(parts, part)
		}
	}
	return parts, nil
}

// ownParts splits a request's path below the root, refusing Ludock's own
// names.
func ownParts(value string) ([]string, error) {
	parts, err := components(value)
	if err == nil && slices.ContainsFunc(parts, Reserved) {
		return nil, errUnsafe
	}
	return parts, err
}

func (h *fileHelper) blocked(value string, recursive bool) bool {
	for _, root := range h.request.Blocked {
		if Within(value, root) || (recursive && Within(root, value)) {
			return true
		}
	}
	return false
}

func (h *fileHelper) absolute(relative string) string { return path.Join(h.request.Root, relative) }

func (h *fileHelper) check(relative string, recursive bool) error {
	if h.blocked(h.absolute(relative), recursive) {
		return errExcluded
	}
	return h.checkIdentity(relative, recursive)
}

func (h *fileHelper) pinRoot() (fd, error) {
	if !strings.HasPrefix(h.request.Root, "/") || h.request.Root == "/" {
		return -1, errUnsafe
	}
	parts, err := components(h.request.Root)
	if err != nil {
		return -1, err
	}
	return h.t.walk("/", parts)
}

func (h *fileHelper) pinDirectory(root fd, relative string) (fd, error) {
	parts, err := ownParts(relative)
	if err != nil {
		return -1, err
	}
	current := root
	for _, part := range parts {
		if current, err = h.t.openAt(current, part, directoryFlags, 0); err != nil {
			return -1, err
		}
	}
	return current, nil
}

func (h *fileHelper) parentOf(root fd, relative string) (fd, string, error) {
	parts, err := ownParts(relative)
	if err != nil {
		return -1, "", err
	}
	if len(parts) == 0 {
		return -1, "", errors.New("the root cannot be changed or downloaded")
	}
	parent, err := h.pinDirectory(root, strings.Join(parts[:len(parts)-1], "/"))
	return parent, parts[len(parts)-1], err
}

var uploadIDPattern = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func uploadName(id string) (string, error) {
	if !uploadIDPattern.MatchString(id) {
		return "", errors.New("invalid upload identifier")
	}
	return ".ludock-upload-" + id + ".tmp", nil
}

func uploadTarget(parent fd, name string) (*unix.Stat_t, error) {
	info, err := lstatAt(parent, name)
	if isNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if isDir(info) {
		return nil, errIsFolder
	}
	if !isRegular(info) || info.Nlink != 1 {
		return nil, errors.New("only regular files without hard links are supported")
	}
	return info, nil
}

func (h *fileHelper) json(value any) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = h.out.Write(encoded)
	return err
}

func (h *fileHelper) streamFile(file fd, size int64) error {
	if h.buffer == nil {
		h.buffer = make([]byte, 64*1024)
	}
	buffer := h.buffer
	var position int64
	for remaining := size; remaining > 0; {
		n, err := unix.Pread(int(file), buffer[:min(int64(len(buffer)), remaining)], position)
		if err != nil {
			return err
		}
		if n == 0 {
			return errors.New("the file changed while it was read")
		}
		if _, err := h.out.Write(buffer[:n]); err != nil {
			return err
		}
		position += int64(n)
		remaining -= int64(n)
	}
	return nil
}

// header writes the archive header of file. Ownership, ACLs, and folders'
// setgid and sticky bits, are kept only for backups.
func (h *fileHelper) header(name string, file fd, stat *unix.Stat_t, directory bool) error {
	if len(name) > 4096 {
		return errors.New("an archive path is too long")
	}
	backup := h.request.Operation == "backup"
	entry := tarstream.Header{Name: name, Type: "file", Size: stat.Size, MtimeSeconds: float64(max(0, stat.Mtim.Sec)), PAX: map[string]string{}}
	mode := stat.Mode & 0o777
	if directory {
		entry.Type, entry.Size = "directory", 0
		if backup {
			mode = stat.Mode & 0o3777
		}
	}
	access, err := readACL(file, accessACL)
	if err != nil {
		return err
	}
	if access != nil {
		mode = fallbackMode(mode, access)
	}
	if backup {
		entry.UID, entry.GID = int64(stat.Uid), int64(stat.Gid)
		var def []aclEntry
		if directory {
			if def, err = readACL(file, defaultACL); err != nil {
				return err
			}
		}
		// bsdtar restores a folder with a default ACL but no access ACL as
		// mode 0000, so it is given the access ACL its mode is, as GNU tar
		// does.
		if def != nil && access == nil {
			access = []aclEntry{{aclUserObj, uint16(mode >> 6 & 7), aclNoID}, {aclGroupObj, uint16(mode >> 3 & 7), aclNoID},
				{aclOther, uint16(mode & 7), aclNoID}}
		}
		if _, masked := aclPerm(access, aclMask); masked || def != nil {
			entry.PAX[ACLAccessRecord] = aclText(access)
		}
		if def != nil {
			entry.PAX[ACLDefaultRecord] = aclText(def)
		}
		if len(access) > MaxACLEntries || len(def) > MaxACLEntries {
			return errors.New("an ACL has too many entries to back up")
		}
	}
	entry.Mode = int64(mode)
	header, err := tarstream.EncodeHeader(entry)
	if err != nil {
		return err
	}
	_, err = h.out.Write(header)
	return err
}

func (h *fileHelper) archiveEntry(parent fd, name, relative string, depth int) error {
	h.entries++
	if depth > 64 || h.entries > 100000 {
		return errors.New("the archive has too many entries or directories")
	}
	file, err := h.t.openAt(parent, name, fileFlags, 0)
	// A link in a folder is kept as a link, never followed.
	link := errors.Is(err, unix.ELOOP) && (depth > 0 || h.request.Operation == "backup")
	if link {
		file, err = h.t.openAt(parent, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	}
	// A running game can remove an entry after its folder was read, or once it
	// is open, which leaves it no links. A backup runs with the game stopped,
	// so there it stays an error.
	skipRemoved := depth > 0 && h.request.Operation != "backup"
	if skipRemoved && isNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	info, err := fstat(file)
	if err != nil {
		return err
	}
	if skipRemoved && isRegular(info) && info.Nlink == 0 {
		h.t.close(file)
		return nil
	}
	// Checked as the walk goes, not only before it, in case a mount appeared
	// since.
	if h.request.Operation == "backup" {
		if same, err := sameMount(parent, file); err != nil {
			return err
		} else if !same {
			return errMounted
		}
	}
	if link {
		defer h.t.close(file)
		return h.archiveLink(file, relative, info)
	}
	if isDir(info) {
		if err := h.header(relative+"/", file, info, true); err != nil {
			return err
		}
		children, err := names(file)
		// Reading an open folder that was since removed finds nothing.
		if err != nil && !(skipRemoved && isNotExist(err)) {
			return err
		}
		ahead := h.readAhead(file, children)
		defer ahead.stop()
		for index, child := range children {
			ahead.reached(index)
			if Reserved(child) {
				continue
			}
			if err := h.archiveEntry(file, child, relative+"/"+child, depth+1); err != nil {
				return err
			}
		}
		ahead.stop()
	} else {
		if !isRegular(info) || info.Nlink != 1 {
			return errors.New("archive cannot include hard links or special files")
		}
		if err := h.header(relative, file, info, false); err != nil {
			return err
		}
		if err := h.streamFile(file, info.Size); err != nil {
			return err
		}
		if _, err := h.out.Write(tarstream.Padding(info.Size)); err != nil {
			return err
		}
	}
	h.t.close(file)
	return nil
}

// An empty readlinkat path reads the pinned link even if its name changes.
func (h *fileHelper) archiveLink(file fd, relative string, info *unix.Stat_t) error {
	if !isSymlink(info) {
		return errUnsafe
	}
	var target [tarstream.MaxLinkTarget + 1]byte
	n, err := unix.Readlinkat(int(file), "", target[:])
	if err != nil || n == len(target) || !tarstream.ValidLinkTarget(string(target[:n])) {
		return errUnsafe
	}
	entry := tarstream.Header{Name: relative, Type: "symlink", Linkname: string(target[:n]),
		Mode: int64(info.Mode & 0o777), MtimeSeconds: float64(max(0, info.Mtim.Sec))}
	if h.request.Operation == "backup" {
		entry.UID, entry.GID = int64(info.Uid), int64(info.Gid)
	}
	header, err := tarstream.EncodeHeader(entry)
	if err != nil {
		return err
	}
	_, err = h.out.Write(header)
	return err
}

func entryType(info *unix.Stat_t) string {
	switch {
	case isDir(info):
		return "directory"
	case isSymlink(info):
		return "symlink"
	case isRegular(info):
		return "file"
	}
	return ""
}

// Check the type before deleting any of the selection, and again before
// descending into an entry that may have become a folder in the meantime.
func (h *fileHelper) entryForChange(parent fd, name string, depth int) (*unix.Stat_t, error) {
	info, err := lstatAt(parent, name)
	if err != nil || depth != 0 {
		return info, err
	}
	index, count := 0, 1
	if h.request.Operation == "delete-paths" {
		index, count = slices.Index(h.request.Paths, name), len(h.request.Paths)
	} else if h.request.Operation != "delete" {
		return info, nil
	}
	kinds := h.request.DeleteTypes
	if len(kinds) != count || index < 0 || kinds[index] == "" || kinds[index] != entryType(info) {
		return nil, errTypeChanged
	}
	return info, nil
}

func (h *fileHelper) removeEntry(parent fd, name string, depth int) error {
	if depth > 64 {
		return errors.New("the directory is too deeply nested")
	}
	info, err := h.entryForChange(parent, name, depth)
	if err != nil {
		return err
	}
	if h.excludedIn(parent, info) {
		return errExcluded
	}
	if !isDir(info) {
		return unlinkFile(int(parent), name, 0)
	}
	directory, err := h.t.openAt(parent, name, directoryFlags, 0)
	if err != nil {
		return err
	}
	// Checked again here, not only before the change, in case a mount
	// appeared since.
	if same, err := sameMount(parent, directory); err != nil {
		return err
	} else if !same {
		return errMounted
	}
	children, err := names(directory)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(children, validStage) {
		return errHoldsRestore
	}
	// A folder held by a file in use is left, with the rest still removed,
	// and keeps its own folder from going too.
	for _, child := range children {
		if err := h.removeEntry(directory, child, depth+1); err != nil && !errors.Is(err, errFolderInUse) {
			return err
		}
	}
	h.t.close(directory)
	err = unix.Unlinkat(int(parent), name, unix.AT_REMOVEDIR)
	if errors.Is(err, unix.ENOTEMPTY) {
		return errFolderInUse
	}
	return err
}

// unmounted refuses an entry that is, or holds, a separate mount, whether
// the request declared it or only the file system shows it, or that holds a
// restore's stage folder, which can be the only copy of the previous data,
// before a change that would delete or move what is inside it. A stage is
// below the top of a data folder when another server's, or a wider
// ludock.files, shows the folder that holds it.
// unmounted checks the tree at name from depth, which a staging folder
// starts a level up.
func (h *fileHelper) unmounted(parent fd, name, relative string, depth int) error {
	absolute := h.absolute(relative)
	if slices.ContainsFunc(h.request.Mounts, func(mount string) bool { return Within(mount, absolute) }) {
		return errMounted
	}
	count := 0
	return h.oneMount(parent, name, depth, &count)
}

// oneMount checks files too: unlinking a mounted file fails only after
// what was removed before it is gone.
func (h *fileHelper) oneMount(parent fd, name string, depth int, count *int) error {
	if *count++; depth > 64 || *count > 1000000 {
		return errors.New("the folder has too many entries to check")
	}
	info, err := h.entryForChange(parent, name, depth)
	if err != nil {
		return err
	}
	flags := directoryFlags
	if !isDir(info) {
		flags = unix.O_PATH | unix.O_NOFOLLOW | unix.O_CLOEXEC
	}
	entry, err := h.t.openAt(parent, name, flags, 0)
	if err != nil {
		return err
	}
	defer h.t.close(entry)
	if same, err := sameMount(parent, entry); err != nil {
		return err
	} else if !same {
		return errMounted
	}
	if !isDir(info) {
		return nil
	}
	children, err := names(entry)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(children, validStage) {
		return errHoldsRestore
	}
	for _, child := range children {
		if err := h.oneMount(entry, child, depth+1, count); err != nil {
			return err
		}
	}
	return nil
}

// stages lists, by path from the root, up to three restore stage folders
// below the root's top at or below relative, which a backup leaves out and
// a restore must not move. Other names Ludock reserves are skipped, as
// backups skip them: none can hold a stage, and those at the top stay put. A path that is missing or not a folder
// holds none; past the walk's limits, which no backup reaches, it refuses.
func (h *fileHelper) stages(root fd, relative string) ([]string, error) {
	directory := root
	if relative != "" {
		var err error
		if directory, err = h.pinDirectory(root, relative); err != nil {
			if isNotExist(err) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) {
				return []string{}, nil
			}
			return nil, err
		}
	}
	found, count := []string{}, 0
	var walk func(directory fd, relative string, depth int) error
	walk = func(directory fd, relative string, depth int) error {
		children, err := names(directory)
		if err != nil {
			return err
		}
		// The root's children are at depth 1 here and 0 in a restore's walk.
		if count += len(children); depth > 65 || count > 1000000 {
			return errors.New("the folder has too many entries to check")
		}
		for _, child := range children {
			if len(found) == 3 {
				return nil
			}
			// Each entry is checked with lstat: some network file systems
			// list every entry's type as unknown.
			info, err := lstatAt(directory, child)
			if isNotExist(err) {
				continue
			}
			if err != nil {
				return err
			}
			if !isDir(info) {
				continue
			}
			name := path.Join(relative, child)
			if relative != "" && validStage(child) {
				found = append(found, name)
			}
			if Reserved(child) {
				continue
			}
			opened, err := h.t.openAt(directory, child, directoryFlags, 0)
			if err != nil {
				return err
			}
			err = walk(opened, name, depth+1)
			h.t.close(opened)
			if err != nil {
				return err
			}
		}
		return nil
	}
	return found, walk(directory, relative, 0)
}

func (h *fileHelper) run() error {
	h.resolveExclusions()
	root, err := h.pinRoot()
	if err != nil {
		return err
	}
	parts, err := ownParts(h.request.Path)
	if err != nil {
		return err
	}
	relative := strings.Join(parts, "/")
	operation := h.request.Operation
	check := h.check
	if folderOperations[operation] {
		check = h.checkFolder
	}
	if err := check(relative, operation == "download" || operation == "delete" || operation == "rename"); err != nil {
		return err
	}
	switch operation {
	case "check":
		return h.json(map[string]bool{"safe": true})
	case "version":
		return h.json(map[string]int{"version": Version})
	case "space":
		// A folder below the root can be on another disk, such as a nested
		// mount.
		directory := root
		if relative != "" {
			if directory, err = h.pinDirectory(root, relative); err != nil {
				return err
			}
		}
		var stat unix.Statfs_t
		if err := unix.Fstatfs(int(directory), &stat); err != nil {
			return err
		}
		return h.json(Space(&stat))
	case "mounts":
		if err := ownMount(h.request.Base, h.absolute(relative)); err != nil {
			return err
		}
		stages, err := h.stages(root, relative)
		if err != nil {
			return err
		}
		return h.json(map[string]any{"safe": true, "stages": stages})
	case "backup":
		if err := h.check(relative, true); err != nil {
			return err
		}
		if err := ownMount(h.request.Base, h.request.Root); err != nil {
			return err
		}
		info, err := fstat(root)
		if err != nil {
			return err
		}
		if err := h.header("source/", root, info, true); err != nil {
			return err
		}
		children, err := names(root)
		if err != nil {
			return err
		}
		for _, name := range children {
			if Reserved(name) {
				continue
			}
			if err := h.archiveEntry(root, name, "source/"+name, 0); err != nil {
				return err
			}
		}
		_, err = h.out.Write(tarstream.End())
		return err
	case "list":
		directory, err := h.pinDirectory(root, relative)
		if err != nil {
			return err
		}
		children, err := names(directory)
		if err != nil {
			return err
		}
		if len(children) > MaxEntries {
			return errListTooLong
		}
		entries := []FileEntry{}
		for _, name := range children {
			if Reserved(name) || h.blocked(h.absolute(path.Join(relative, name)), false) {
				continue
			}
			info, err := lstatAt(directory, name)
			// A running game removes files between the two reads.
			if isNotExist(err) {
				continue
			}
			if err != nil {
				return err
			}
			if h.excludedIn(directory, info) {
				continue
			}
			entry := FileEntry{Name: name, ModifiedAt: mtimeMs(info), Type: entryType(info)}
			if entry.Type == "" {
				continue
			}
			if entry.Type == "file" {
				entry.Size = info.Size
			}
			entries = append(entries, entry)
		}
		return h.json(entries)
	}
	switch operation {
	case "delete-paths", "move", "download-paths":
		return h.selection(root, operation)
	case "upload-files":
		return h.uploadFiles(relative)
	case "upload-prepare":
		if !h.request.List {
			h.request.Files = nil
		} else if err := h.readList(relative, false); err != nil {
			return err
		}
		folder, err := h.pinDirectory(root, relative)
		if err != nil {
			return err
		}
		// The staging files cut-off uploads left go from each folder the
		// batch writes into that exists, starting at a different one each
		// time, within one sweep's budget; with no files listed, from the
		// batch's folder. Only that folder's own sweep can fail the batch:
		// what can't be swept below it is left, and each file's own write
		// reports a folder that is wrong.
		destinations := uploadDestinations(h.request.Files)
		sweep := &sweepBudget{started: time.Now()}
		first := int(time.Now().UnixNano() % int64(len(destinations)))
		stuck := 0
		for offset := range destinations {
			if sweep.seen >= sweepEntries || time.Since(sweep.started) >= sweepTime {
				break
			}
			inside := destinations[(first+offset)%len(destinations)]
			opened := len(h.t.open)
			h.folder = path.Join(relative, inside)
			below, err := folder, error(nil)
			if inside != "" {
				below, err = h.pinDirectory(folder, inside)
			}
			var left int
			if err == nil {
				left, err = h.sweepStaging(below, sweep)
				stuck += left
			}
			h.t.closeFrom(opened)
			if err != nil && inside == "" {
				return err
			}
		}
		// A space that can't be measured is reported as none, which the backend
		// refuses, so the sweep's count still reaches it.
		var stat unix.Statfs_t
		if err := unix.Fstatfs(int(folder), &stat); err != nil {
			return h.json(UploadPrepared{Stuck: stuck})
		}
		return h.json(UploadPrepared{FileSpace: Space(&stat), Stuck: stuck})
	case "upload-files-cleanup":
		if !h.request.List {
			return errUnsafe
		}
		if err := h.readList(relative, true); err != nil {
			return err
		}
		folder, err := h.pinDirectory(root, relative)
		if err != nil {
			return err
		}
		var refused error
		for _, file := range h.request.Files {
			opened := len(h.t.open)
			inside, below, err := path.Dir(file.Name), folder, error(nil)
			if inside == "." {
				inside = ""
			} else {
				below, err = h.pinDirectory(folder, inside)
			}
			// A folder that is gone took its staging files with it.
			if err == nil {
				err = h.removeStaging(below, path.Join(relative, inside), file.UploadID)
			} else if isNotExist(err) {
				err = nil
			}
			h.t.closeFrom(opened)
			if err != nil {
				refused = err
			}
		}
		if refused != nil {
			return refused
		}
		return h.json(map[string]bool{"ok": true})
	}
	parent, name, err := h.parentOf(root, relative)
	// A folder that is gone took its staging folder with it.
	if operation == "unpack-cleanup" && isNotExist(err) {
		return h.json(map[string]bool{"ok": true})
	}
	if err != nil {
		return err
	}
	switch operation {
	case "unpack":
		return h.unpack(parent, name)
	case "unpack-cleanup":
		stage, err := unpackName(h.request.UploadID)
		if err != nil {
			return err
		}
		if err := h.removeStage(parent, stage); err != nil {
			return err
		}
		return h.json(map[string]bool{"ok": true})
	case "mkdir":
		owner, err := fstat(parent)
		if err != nil {
			return err
		}
		if _, err := h.makeFolder(parent, parent, name, owner); err != nil {
			return nameTaken(err)
		}
		return h.json(map[string]bool{"ok": true})
	case "delete":
		if err := h.unmounted(parent, name, relative, 0); err != nil {
			return err
		}
		if err := h.removeEntry(parent, name, 0); err != nil {
			return err
		}
		return h.json(map[string]bool{"ok": true})
	case "rename":
		destinationParts, err := ownParts(h.request.Destination)
		if err != nil {
			return err
		}
		destination := strings.Join(destinationParts, "/")
		if err := h.check(destination, true); err != nil {
			return err
		}
		targetParent, targetName, err := h.parentOf(root, destination)
		if err != nil {
			return err
		}
		info, err := lstatAt(parent, name)
		if err != nil {
			return err
		}
		if isSymlink(info) {
			return errors.New("symbolic links cannot be renamed")
		}
		if err := h.unmounted(parent, name, relative, 0); err != nil {
			return err
		}
		if _, err := lstatAt(targetParent, targetName); err == nil {
			return errNameTaken
		} else if !isNotExist(err) {
			return err
		}
		if err := renameNoReplace(parent, name, targetParent, targetName, info); err != nil {
			return nameTaken(err)
		}
		return h.json(map[string]bool{"ok": true})
	case "upload":
		if h.request.Size == nil {
			return errors.New("invalid upload size")
		}
		h.folder = path.Dir(relative)
		if err := h.upload(parent, name, *h.request.Size, h.request.UploadID, h.request.Expected); err != nil {
			return err
		}
		return h.json(map[string]bool{"ok": true})
	case "upload-cleanup":
		if err := h.removeStaging(parent, path.Dir(relative), h.request.UploadID); err != nil {
			return err
		}
		return h.json(map[string]bool{"ok": true})
	}
	file, err := h.t.openAt(parent, name, fileFlags, 0)
	if err != nil {
		return err
	}
	info, err := fstat(file)
	if err != nil {
		return err
	}
	if !isDir(info) && (!isRegular(info) || info.Nlink != 1) {
		return errors.New("only regular files and directories can be downloaded")
	}
	switch operation {
	case "stat":
		kind, size := "file", info.Size
		if isDir(info) {
			kind, size = "directory", 0
		}
		return h.json(map[string]any{"type": kind, "size": size})
	case "download":
		// The type and size of the file being sent lead the stream, so they
		// describe exactly what follows even if the path changes meanwhile.
		kind, size := "file", info.Size
		if isDir(info) {
			kind, size = "directory", 0
		}
		if err := h.json(map[string]any{"type": kind, "size": size}); err != nil {
			return err
		}
		if _, err := h.out.Write([]byte{'\n'}); err != nil {
			return err
		}
		if isDir(info) {
			h.t.close(file)
			if err := h.archiveEntry(parent, name, name, 0); err != nil {
				return err
			}
			_, err := h.out.Write(tarstream.End())
			return err
		}
		return h.streamFile(file, info.Size)
	}
	return errors.New("unknown file operation")
}

func RunFile(argument string, stdin io.Reader, stdout, stderr io.Writer) int {
	var request FileRequest
	if err := json.Unmarshal([]byte(argument), &request); err != nil {
		io.WriteString(stderr, FileFailure)
		return 1
	}
	h := &fileHelper{request: request, out: bufio.NewWriterSize(stdout, 64*1024), stdin: stdin}
	if stdin == os.Stdin {
		h.exit = os.Exit
	}
	// The deadline belongs to the command as well as its Docker connection:
	// losing the connection must not leave a writer running.
	limit := 55 * time.Second
	switch request.Operation {
	case "download", "upload", "upload-files", "download-paths":
		limit = 30 * time.Minute
	case "unpack":
		limit = UnpackDuration
	case "backup":
		// The backend's deadline, started just after this one, ends the read
		// and reports the timeout; this one only stops a helper it lost.
		limit = BackupLimit + time.Minute
	}
	deadline := time.AfterFunc(limit, func() {
		if request.Operation == "upload" || request.Operation == "upload-files" {
			h.abortUpload(errors.New("upload deadline"))
			return
		}
		// An unpack stops itself, so it removes its staging folder.
		if request.Operation == "unpack" {
			h.stop.Store(true)
			if h.exit != nil {
				time.AfterFunc(time.Minute, func() { h.exit(1) })
			}
			return
		}
		// A selection may have changed some entries already.
		if request.Operation == "delete-paths" || request.Operation == "move" {
			os.Exit(FilePartial)
		}
		os.Exit(1)
	})
	defer deadline.Stop()
	defer h.t.closeAll()
	err := h.run()
	if flushErr := h.out.Flush(); err == nil {
		err = flushErr
	}
	if err != nil {
		io.WriteString(stderr, FileFailure)
		return fileExit(err)
	}
	return 0
}

// fileExit is the exit code that reports err.
func fileExit(err error) int {
	switch {
	case errors.Is(err, errNameTaken):
		return FileNameTaken
	case errors.Is(err, errTypeChanged):
		return FileTypeChanged
	case errors.Is(err, errFileChanged):
		return FileChanged
	case errors.Is(err, errArchiveUnsafe):
		return FileArchiveUnsafe
	case errors.Is(err, errArchiveLimit):
		return FileArchiveLimit
	case errors.Is(err, errArchiveFull), errors.Is(err, unix.ENOSPC), errors.Is(err, unix.EDQUOT):
		return FileArchiveFull
	case errors.Is(err, errNotArchive):
		return FileNotArchive
	case errors.Is(err, errPartial):
		return FilePartial
	case errors.Is(err, errMounted):
		return FileMounted
	case errors.Is(err, errHoldsRestore):
		return FileHoldsRestore
	case errors.Is(err, errPublished):
		return FileUncertain
	case errors.Is(err, errArchiveDeep):
		return FileArchiveDeep
	case errors.Is(err, errACLNotKept):
		return FileACLNotKept
	case errors.Is(err, errNotFolder):
		return FileNotFolder
	case errors.Is(err, errIsFolder):
		return FileIsFolder
	case errors.Is(err, errFolderInUse):
		return FileFolderInUse
	case errors.Is(err, errListTooLong):
		return FileListTooLong
	}
	return 1
}

var (
	errNameTaken    = errors.New("the name is in use")
	errFileChanged  = errors.New("the file changed")
	errTypeChanged  = errors.New("the entry type changed")
	errPartial      = errors.New("part of the selection changed")
	errMounted      = errors.New("the folder is or holds a separate mount")
	errHoldsRestore = errors.New("the folder holds a restore's stage folder")
	errFolderInUse  = errors.New("a folder still holds a file in use")
	errPublished    = errors.New("the upload failed after it took its name")
	errNotFolder    = errors.New("a file has the name of a folder the upload needs")
	errIsFolder     = errors.New("a folder has the upload's name")
	errListTooLong  = errors.New("the folder has too many entries to list")
)

func nameTaken(err error) error {
	if errors.Is(err, unix.EEXIST) {
		return errNameTaken
	}
	return err
}

// renameat2 is swapped in tests to act like a kernel without
// RENAME_NOREPLACE, and renameat and linkat to fail after taking effect.
var (
	renameat2 = unix.Renameat2
	renameat  = unix.Renameat
	linkat    = unix.Linkat
	// fchown and fchmod let tests see the order an upload hands over in,
	// helperUID stand in for a helper that isn't the files' owner, and
	// fsetxattr fail to keep an ACL.
	// unlinkFile lets tests act like storage that keeps a deleted open file.
	unlinkFile = unix.Unlinkat
	fchown     = unix.Fchown
	fchmod     = unix.Fchmod
	helperUID  = os.Geteuid
	fsetxattr  = unix.Fsetxattr
)

// renameNoReplace moves an entry without replacing anything with content at
// the destination: game servers write these trees while files are managed.
// A folder renames as a restore does, where the filesystem lacks
// RENAME_NOREPLACE by a plain rename to a name just checked free, which can
// only ever replace an empty folder; the trailing slash keeps the source a
// folder through the rename. What appears at the name meanwhile makes the
// name taken.
func renameNoReplace(parent fd, name string, targetParent fd, targetName string, info *unix.Stat_t) error {
	if isDir(info) {
		err := renameChecked(parent, name+"/", targetParent, targetName)
		if errors.Is(err, unix.ENOTEMPTY) || errors.Is(err, unix.ENOTDIR) {
			if _, statErr := lstatAt(targetParent, targetName); statErr == nil {
				return unix.EEXIST
			}
		}
		return err
	}
	err := renameat2(int(parent), name, int(targetParent), targetName, unix.RENAME_NOREPLACE)
	if err == nil || (!errors.Is(err, unix.ENOSYS) && !errors.Is(err, unix.EINVAL)) {
		return err
	}
	// A plain rename would replace one made at the destination since it was
	// checked, with its content. A file moves by link and unlink instead,
	// since linking fails if the destination exists; nothing else moves.
	if !isRegular(info) {
		return errors.New("this filesystem cannot rename this entry without risking an overwrite")
	}
	if err := unix.Linkat(int(parent), name, int(targetParent), targetName, 0); err != nil {
		return err
	}
	if err := unix.Unlinkat(int(parent), name, 0); err != nil {
		return errPartial
	}
	return nil
}
