package helper

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Crunging/Ludock/internal/mountinfo"
	"golang.org/x/sys/unix"
)

type RestoreRequest struct {
	Root      string `json:"root"`
	Stage     string `json:"stage"`
	Operation string `json:"operation"`
	// Item, when set, limits the operation to that path below Root. The
	// replaced copy waits in the stage as old/item.
	Item string `json:"item,omitempty"`
	// Aside names the folder below Root that setAside moves live data into,
	// and rollbackOld any live entry in an original's way.
	Aside string `json:"aside,omitempty"`
	// Base is the helper's mount that holds Root. Moving live data out
	// refuses any other mount on its way or inside it.
	Base string `json:"base,omitempty"`
}

// The restore helper's operations, named by RestoreRequest.Operation.
const (
	RestoreCheck       = "check"
	RestoreSpace       = "space"
	RestoreStageExists = "stageExists"
	RestoreStage       = "stage"
	RestoreCleanup     = "cleanup"
	RestoreMoveOld     = "moveOld"
	RestoreMoveNew     = "moveNew"
	RestoreSetAside    = "setAside"
	RestoreRollbackOld = "rollbackOld"
	// RestoreCheckReturn refuses, before the server stops, what rollbackOld
	// would refuse to set aside, reading only.
	RestoreCheckReturn = "checkReturn"
)

// RestoreFailure is the only error text the restore helper prints.
const RestoreFailure = "Restore data changed, is unsafe, or cannot be accessed. Keep the server stopped and review recovery."

// RestoreMounted is the restore helper's exit code for data that holds, or
// is reached through, another mount. It matches FileMounted, so one refusal
// covers both helpers.
const RestoreMounted = FileMounted

// RestoreHoldsStage is the restore helper's exit code for data that holds
// another restore's stage folder below its top, which a restore never moves
// or removes. It matches FileHoldsRestore.
const RestoreHoldsStage = FileHoldsRestore

// RestoreUnsafeEntry is the exit code for a staged original that returning
// it would refuse to move: a link, a special file, or a file with a second
// name. It is apart from the file helper's codes, which share one table.
const RestoreUnsafeEntry = 20

// RestoreClashUnsafe is checkReturn's exit code for anything else returning
// the originals would refuse: what the check found, not a failure to look.
const RestoreClashUnsafe = 21

var errClashUnsafe = errors.New("an undo would refuse to move an entry")

// RestoreNameTaken is moveNew's exit code for a name in the live data taken
// while it moved the backup's data in: something else wrote there.
const RestoreNameTaken = 22

var errMoveTaken = errors.New("a name the move needed was taken")

var errUnsafeEntry = errors.New("an entry an undo would move can't be moved")

// StagePrefix starts the name of a restore's stage folder, which sits in the
// root it restores; no restored path may start with it.
const StagePrefix = ".ludock-restore-"

// StageName names the stage folder of the restore with that operation ID.
func StageName(id string) string { return StagePrefix + id }

// SetAsidePrefix starts the folder, beside the data it returns, that undoing
// a restore keeps what a server started elsewhere wrote meanwhile in.
const SetAsidePrefix = "ludock-set-aside-"

// SetAsideName names the set-aside folder of the restore with that ID.
func SetAsideName(id string) string { return SetAsidePrefix + id }

func validStage(name string) bool {
	id, ok := strings.CutPrefix(name, StagePrefix)
	return ok && ValidID(id)
}

var idPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[1-5][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// ValidID reports whether id is a lowercase RFC 4122 UUID, as Ludock gives
// operations and backups.
func ValidID(id string) bool { return idPattern.MatchString(id) }

type restoreHelper struct {
	request RestoreRequest
	t       tracker
	removed int
	// mounts is the mount table, or the error reading it, read once per
	// step for its staged originals however many there are.
	mounts     []mountinfo.Mount
	mountsErr  error
	mountsRead bool
}

func (h *restoreHelper) pinRoot() (fd, error) {
	root := h.request.Root
	if !strings.HasPrefix(root, "/") || root == "/" || strings.Contains(root, "\x00") {
		return -1, errUnsafe
	}
	parts := strings.Split(root, "/")[1:]
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return -1, errUnsafe
		}
	}
	return h.t.walk("/", parts)
}

func syncAll(descriptors ...fd) error {
	seen := map[fd]bool{}
	for _, descriptor := range descriptors {
		if seen[descriptor] {
			continue
		}
		seen[descriptor] = true
		if err := fsync(int(descriptor)); err != nil {
			return err
		}
	}
	return nil
}

// fsync lets tests see which folders a step makes durable.
var fsync = unix.Fsync

func (h *restoreHelper) unchanged(parent fd, name string, handle fd) error {
	current, err := lstatAt(parent, name)
	if err != nil {
		return err
	}
	pinned, err := fstat(handle)
	if err != nil {
		return err
	}
	if !isDir(current) || !sameInode(current, pinned) {
		return errUnsafe
	}
	return nil
}

// moveContents moves entries one at a time. rename never follows its final
// component: a racing symlink can be moved, but cannot turn this into a
// write through that symlink to outside data.
func (h *restoreHelper) moveContents(source, destination fd, rename func(from fd, name string, to fd, target string) error, omitted ...string) error {
	children, err := names(source)
	if err != nil {
		return err
	}
	if len(children) > 1000000 {
		return errUnsafe
	}
	for _, name := range children {
		// Ludock's own names, such as another restore's stage, stay put.
		if slices.Contains(omitted, name) || Reserved(name) {
			continue
		}
		if err := moveEntry(source, destination, name, rename); err != nil {
			return err
		}
	}
	return nil
}

// moveEntry moves one entry of moveContents.
func moveEntry(source, destination fd, name string, rename func(from fd, name string, to fd, target string) error) error {
	sourceInfo, err := lstatAt(source, name)
	if err != nil {
		return err
	}
	if !isDir(sourceInfo) && (!isRegular(sourceInfo) || sourceInfo.Nlink != 1) {
		return errUnsafe
	}
	if _, err := lstatAt(destination, name); err == nil {
		return errMoveTaken
	} else if !isNotExist(err) {
		return err
	}
	if err := rename(source, name, destination, name); errors.Is(err, unix.EEXIST) {
		return errMoveTaken
	} else if err != nil {
		return err
	}
	moved, err := lstatAt(destination, name)
	if err != nil {
		return err
	}
	if !sameInode(sourceInfo, moved) {
		return errUnsafe
	}
	return syncAll(source, destination)
}

// renameChecked renames, for a restore or an undo, to a name the caller
// found free. A game started meanwhile may make it after that check, which
// RENAME_NOREPLACE refuses. A filesystem without it, such as NFS, gets the
// plain rename: a file the game makes there between the check and the
// rename is replaced. The kernel finds a name taken before it asks the
// filesystem about the flag, so "unsupported" never hides one it can see.
// Refusing instead would leave the data in the stage on every such
// filesystem, and moving by link and unlink can lose an original.
func renameChecked(from fd, name string, to fd, target string) error {
	err := renameat2(int(from), name, int(to), target, unix.RENAME_NOREPLACE)
	if !unsupported(err) {
		return err
	}
	// A seccomp refusal comes before the kernel looks at the name, so it is
	// checked again just before the plain rename.
	if _, err := lstatAt(to, target); err == nil {
		return unix.EEXIST
	} else if !isNotExist(err) {
		return err
	}
	return renameat(int(from), name, int(to), target)
}

func (h *restoreHelper) removeEntry(parent fd, name string, depth int) error {
	h.removed++
	if depth > 64 || h.removed > 1000000 {
		return errUnsafe
	}
	// Only another restore's stage has this name here: this one's is never
	// passed in, and its old copy can't hold one.
	if validStage(name) {
		return errHoldsRestore
	}
	before, err := lstatAt(parent, name)
	if err != nil {
		return err
	}
	if isDir(before) {
		directory, err := h.t.openAt(parent, name, directoryFlags, 0)
		if err != nil {
			return err
		}
		pinned, err := fstat(directory)
		if err != nil {
			return err
		}
		if !sameInode(before, pinned) {
			return errUnsafe
		}
		// A mount inside the data, such as one the host added under a bind
		// source, is never emptied.
		if same, err := sameMount(parent, directory); err != nil || !same {
			return errUnsafe
		}
		children, err := names(directory)
		if err != nil {
			return err
		}
		for _, child := range children {
			if err := h.removeEntry(directory, child, depth+1); err != nil {
				return err
			}
		}
		if err := syncAll(directory); err != nil {
			return err
		}
		// Refuse to unlink a substituted directory after emptying the pinned one.
		if err := h.unchanged(parent, name, directory); err != nil {
			return err
		}
		if err := unix.Unlinkat(int(parent), name, unix.AT_REMOVEDIR); err != nil {
			return err
		}
		h.t.close(directory)
	} else {
		// Unlink removes a link itself, never its target. Special files are
		// rejected so cleanup never operates on devices or sockets.
		if !isRegular(before) && !isSymlink(before) {
			return errUnsafe
		}
		if err := unix.Unlinkat(int(parent), name, 0); err != nil {
			return err
		}
	}
	// Each directory is synced once, after its entries are removed, and the
	// top-level caller syncs the parent it removed from: a sync per entry made
	// cleaning up a large world outlast its time limit.
	return nil
}

func (h *restoreHelper) pinStage(root fd, optional bool) (fd, error) {
	stage, err := h.t.openAt(root, h.request.Stage, directoryFlags, 0)
	if optional && isNotExist(err) {
		return -1, nil
	}
	return stage, err
}

// pinAside makes, or reopens after an interrupted attempt, the set-aside
// folder: a real directory on the root's mount, owned like the root once
// undone. It is owned before anything moves in, so a retry fixes one that
// an interruption left as the helper made it.
func (h *restoreHelper) pinAside(root, stage fd) (fd, error) {
	if err := unix.Mkdirat(int(root), h.request.Aside, 0o700); err != nil && !errors.Is(err, unix.EEXIST) {
		return -1, err
	}
	// The folder is durable before anything moves into it, also when an
	// attempt cut before syncing made it.
	if err := syncAll(root); err != nil {
		return -1, err
	}
	aside, err := h.t.openAt(root, h.request.Aside, directoryFlags, 0)
	if err != nil {
		return -1, err
	}
	if same, err := sameMount(root, aside); err != nil || !same {
		return -1, errUnsafe
	}
	previous, err := rootBefore(root, stage)
	if err != nil {
		return -1, err
	}
	if err := ownRoot(aside, previous); err != nil {
		return -1, err
	}
	return aside, nil
}

// asideFor checks that a live entry in parent, at rel below the root and in
// the way of an original, can move, and pins the set-aside folder once one
// must: a server started since the restore stopped may have made a newer
// copy by that name.
func (h *restoreHelper) asideFor(root, stage, parent, aside fd, rel, name string, info *unix.Stat_t) (fd, error) {
	if h.request.Aside == "" {
		return -1, errUnsafe
	}
	if err := h.clashMovable(parent, rel, name, info); err != nil {
		return -1, err
	}
	if aside >= 0 {
		return aside, nil
	}
	return h.pinAside(root, stage)
}

// clashMovable holds a live entry in an original's way to moveOld's
// standard for moving live data: no other mount on or inside it, no special
// file, and no other restore's stage. movable already found it a folder or
// a file with one name on the root's device.
func (h *restoreHelper) clashMovable(parent fd, rel, name string, info *unix.Stat_t) error {
	if err := ownMount(h.request.Base, h.request.Root+"/"+rel); err != nil {
		return err
	}
	if isDir(info) {
		return h.safeToMove(parent, name, 0, true)
	}
	return nil
}

// checkReturn runs rollbackOld's checks of the live entries in the
// originals' way without moving anything.
func (h *restoreHelper) checkReturn(root, stage fd) error {
	old, err := h.t.openAt(stage, "old", directoryFlags, 0)
	if err != nil {
		return err
	}
	rootInfo, err := fstat(root)
	if err != nil {
		return err
	}
	children, err := names(old)
	if err != nil {
		return err
	}
	// Every original first, so one the undo can't return is refused before
	// the stop whatever is in another's way.
	var deferred error
	for _, name := range children {
		// A second name, refused only once stopped, mustn't hide a link
		// refused before the stop.
		if _, err := h.stagedEntry(old, name); errors.Is(err, errUnsafeEntry) {
			return err
		} else if err != nil && deferred == nil {
			deferred = err
		}
	}
	if deferred != nil {
		return deferred
	}
	for _, name := range children {
		if Reserved(name) {
			continue
		}
		if _, _, err := h.checkEntry(old, root, rootInfo.Dev, name); err != nil {
			return err
		}
	}
	return nil
}

// stagedEntry checks, and returns, one staged original that moveContents
// would return: also that no mount is on or inside it, since renaming it
// back would fail after what is in its way moved. Only Ludock writes the
// stage, so a link or special file there is told apart, to refuse before
// the stop. A second name for a staged file can be the game's, which it may
// drop as it stops, so that is refused only once the server is stopped.
func (h *restoreHelper) stagedEntry(old fd, name string) (*unix.Stat_t, error) {
	if Reserved(name) {
		return nil, nil
	}
	info, err := lstatAt(old, name)
	if err != nil {
		return nil, err
	}
	if !isDir(info) && !isRegular(info) {
		return nil, errUnsafeEntry
	}
	if isRegular(info) && info.Nlink != 1 {
		return nil, errUnsafe
	}
	return info, mountFree(h.mountTable, h.request.Base, h.request.Root+"/"+h.request.Stage+"/old/"+name)
}

func (h *restoreHelper) mountTable() ([]mountinfo.Mount, error) {
	if !h.mountsRead {
		h.mounts, h.mountsErr = mountinfo.Read()
		h.mountsRead = true
	}
	return h.mounts, h.mountsErr
}

// checkEntry checks one staged original and, if something is in its way,
// that it can be set aside, and returns what is in the way.
func (h *restoreHelper) checkEntry(old, root fd, device uint64, name string) (source, live *unix.Stat_t, err error) {
	if source, err = h.stagedEntry(old, name); err != nil {
		return nil, nil, err
	}
	if _, err := lstatAt(root, name); isNotExist(err) {
		return source, nil, nil
	} else if err != nil {
		return nil, nil, err
	}
	// A mount on the entry itself is reported as one, not by movable.
	if err := ownMount(h.request.Base, h.request.Root+"/"+name); err != nil {
		return nil, nil, err
	}
	live, err = movable(root, name, device)
	if err != nil || live == nil {
		return source, nil, err
	}
	return source, live, h.clashMovable(root, name, name, live)
}

// setAsideEntry moves a live entry into the set-aside folder under a name
// the folder doesn't hold yet, since an earlier attempt may have set a copy
// aside by that name. Only Ludock's locked helper writes that folder.
func setAsideEntry(parent fd, name string, aside fd, info *unix.Stat_t) error {
	if info == nil {
		return syncAll(parent, aside)
	}
	target := name
	for count := 2; ; count++ {
		if _, err := lstatAt(aside, target); isNotExist(err) {
			break
		} else if err != nil {
			return err
		} else if count > 1000 {
			return errUnsafe
		}
		// The numbered name still fits the filesystem's 255-byte limit.
		suffix, base := " ("+strconv.Itoa(count)+")", name
		for len(base)+len(suffix) > 255 {
			base = base[:len(base)-1]
		}
		for utf8.ValidString(name) && !utf8.ValidString(base) {
			base = base[:len(base)-1]
		}
		target = base + suffix
	}
	if err := renameChecked(parent, name, aside, target); err != nil {
		return err
	}
	moved, err := lstatAt(aside, target)
	if err != nil {
		return err
	}
	if !sameInode(info, moved) {
		return errUnsafe
	}
	return syncAll(parent, aside)
}

func (h *restoreHelper) run() (any, error) {
	result, err := h.step()
	if h.request.Operation == RestoreCheckReturn && errors.Is(err, errUnsafe) && !errors.Is(err, errUnsafeEntry) {
		err = errClashUnsafe
	}
	// A name taken in the live data means another writer only on the move in.
	if h.request.Operation == RestoreMoveNew && errors.Is(err, unix.EEXIST) {
		err = errMoveTaken
	} else if errors.Is(err, errMoveTaken) && h.request.Operation != RestoreMoveNew {
		err = errUnsafe
	}
	return result, err
}

func (h *restoreHelper) step() (any, error) {
	if !validStage(h.request.Stage) {
		return nil, errUnsafe
	}
	if h.request.Aside != "" {
		id, ok := strings.CutPrefix(h.request.Aside, SetAsidePrefix)
		if !ok || !ValidID(id) || (h.request.Operation != RestoreSetAside && h.request.Operation != RestoreRollbackOld) {
			return nil, errUnsafe
		}
	} else if h.request.Operation == RestoreSetAside {
		return nil, errUnsafe
	}
	root, err := h.pinRoot()
	if err != nil {
		return nil, err
	}
	ok := map[string]bool{"ok": true}
	var item []string
	if h.request.Item != "" {
		if item, err = itemParts(h.request.Item); err != nil {
			return nil, err
		}
		if h.request.Operation == RestoreCheck {
			return h.checkItem(root, item)
		}
	}
	switch h.request.Operation {
	case RestoreSpace:
		return h.space(root)
	case RestoreStageExists:
		stage, err := h.pinStage(root, true)
		return map[string]bool{"exists": stage >= 0}, err
	case RestoreStage:
		return ok, h.makeStage(root)
	}
	stage, err := h.pinStage(root, h.request.Operation == RestoreCleanup)
	if err != nil {
		return nil, err
	}
	if stage < 0 {
		// An earlier cleanup may have removed the stage and failed to sync.
		return ok, syncAll(root)
	}
	if item != nil && h.request.Operation != RestoreCleanup {
		if err := h.runItem(root, stage, item); err != nil {
			return nil, err
		}
		return h.done(root)
	}
	switch h.request.Operation {
	case RestoreCleanup:
		return ok, h.cleanup(root, stage)
	case RestoreMoveOld:
		err = h.moveOld(root, stage)
	case RestoreMoveNew:
		err = h.moveNew(root, stage)
	case RestoreSetAside:
		if err := h.setAside(root, stage); err != nil {
			return nil, err
		}
		return h.done(root)
	case RestoreRollbackOld:
		err = h.rollbackOld(root, stage)
	case RestoreCheckReturn:
		return map[string]bool{"ok": true}, h.checkReturn(root, stage)
	default:
		return nil, errUnsafe
	}
	if err != nil {
		return nil, err
	}
	if err := syncAll(stage, root); err != nil {
		return nil, err
	}
	return h.done(root)
}

// done answers a step that ran. A step given the set-aside folder syncs it
// whenever it exists: an attempt cut before its sync may have moved
// something into it.
func (h *restoreHelper) done(root fd) (any, error) {
	if h.request.Aside == "" {
		return map[string]bool{"ok": true}, nil
	}
	aside, err := h.t.openAt(root, h.request.Aside, directoryFlags, 0)
	// Something else at its name, or a mount there, holds nothing Ludock
	// moved.
	if err == nil {
		if same, mountErr := sameMount(root, aside); mountErr != nil || same {
			err = errors.Join(mountErr, syncAll(aside))
		}
	} else if isNotExist(err) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) {
		err = nil
	}
	if err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, nil
}

func (h *restoreHelper) space(root fd) (any, error) {
	var stat unix.Statfs_t
	if err := unix.Fstatfs(int(root), &stat); err != nil {
		return nil, err
	}
	bytes := FreeBytes(&stat)
	if bytes > 1<<53-1 {
		return nil, errUnsafe
	}
	// The device identifies roots that share a filesystem and its space.
	var info unix.Stat_t
	if err := unix.Fstat(int(root), &info); err != nil {
		return nil, err
	}
	return map[string]any{"availableBytes": bytes, "device": strconv.FormatUint(uint64(info.Dev), 10)}, nil
}

func (h *restoreHelper) makeStage(root fd) error {
	if err := unix.Mkdirat(int(root), h.request.Stage, 0o700); err != nil {
		return err
	}
	stage, err := h.pinStage(root, false)
	if err != nil {
		return err
	}
	for _, name := range []string{"new", "old"} {
		if err := unix.Mkdirat(int(stage), name, 0o700); err != nil {
			return err
		}
	}
	next, err := h.t.openAt(stage, "new", directoryFlags, 0)
	if err != nil {
		return err
	}
	old, err := h.t.openAt(stage, "old", directoryFlags, 0)
	if err != nil {
		return err
	}
	return syncAll(next, old, stage, root)
}

func (h *restoreHelper) cleanup(root, stage fd) error {
	if err := h.unchanged(root, h.request.Stage, stage); err != nil {
		return err
	}
	if same, err := sameMount(root, stage); err != nil || !same {
		return errUnsafe
	}
	children, err := names(stage)
	if err != nil {
		return err
	}
	for _, name := range children {
		if err := h.removeEntry(stage, name, 0); err != nil {
			return err
		}
	}
	if err := syncAll(stage); err != nil {
		return err
	}
	if err := h.unchanged(root, h.request.Stage, stage); err != nil {
		return err
	}
	if err := unix.Unlinkat(int(root), h.request.Stage, unix.AT_REMOVEDIR); err != nil {
		return err
	}
	return syncAll(root)
}

func (h *restoreHelper) moveOld(root, stage fd) error {
	old, err := h.t.openAt(stage, "old", directoryFlags, 0)
	if err != nil {
		return err
	}
	// Cleanup could never remove a mount that moved into the stage, which
	// would leave the old data there with the live paths changed.
	if err := ownMount(h.request.Base, h.request.Root); err != nil {
		return err
	}
	if err := h.ownTree(root, true); err != nil {
		return err
	}
	if err := h.recordRoot(root, stage); err != nil {
		return err
	}
	return h.moveContents(root, old, renameChecked, h.request.Stage)
}

func (h *restoreHelper) moveNew(root, stage fd) error {
	next, err := h.t.openAt(stage, "new", directoryFlags, 0)
	if err != nil {
		return err
	}
	if err := h.moveContents(next, root, renameChecked); err != nil {
		return err
	}
	// The extractor gave new the archived root's owner, mode, and ACL. The
	// root keeps its own ACL; one without takes the archived ACL's fallback
	// mode, not its mask as the group's rights.
	archived, err := fstat(next)
	if err != nil {
		return err
	}
	restored, err := getxattr(next, accessACL)
	if err != nil {
		return err
	}
	if restored != nil {
		live, err := getxattr(root, accessACL)
		if err != nil {
			return err
		}
		if live == nil {
			entries, err := decodeACL(restored)
			if err != nil {
				return err
			}
			archived.Mode = fallbackMode(archived.Mode, entries)
		}
	}
	return ownRoot(root, archived)
}

func (h *restoreHelper) setAside(root, stage fd) error {
	// What is live is kept, never removed: another program may have written
	// there.
	if _, err := h.t.openAt(stage, "old", directoryFlags, 0); err != nil {
		return err
	}
	// A mount anywhere in the data would move with what holds it.
	if err := ownMount(h.request.Base, h.request.Root); err != nil {
		return err
	}
	if err := h.ownTree(root, false); err != nil {
		return err
	}
	rootInfo, err := fstat(root)
	if err != nil {
		return err
	}
	children, err := names(root)
	if err != nil {
		return err
	}
	if len(children) > 1000000 {
		return errUnsafe
	}
	// The folder is made only for something to keep.
	var aside fd = -1
	for _, name := range children {
		if name == h.request.Stage || name == h.request.Aside || Reserved(name) {
			continue
		}
		// A rename moves a link, a file with a second name, or a special file
		// as it is.
		info, err := lstatAt(root, name)
		if isNotExist(err) {
			continue
		} else if err != nil {
			return err
		}
		if info.Dev != rootInfo.Dev {
			return errUnsafe
		}
		if aside < 0 {
			if aside, err = h.pinAside(root, stage); err != nil {
				return err
			}
		}
		if err := setAsideEntry(root, name, aside, info); err != nil {
			return err
		}
	}
	if aside < 0 {
		return syncAll(stage, root)
	}
	return syncAll(aside, stage, root)
}

// rollbackOld returns the originals. A live entry holding an original's
// name moves aside first; every move is one rename, so a retry after any
// interruption finds both copies and goes on from there.
func (h *restoreHelper) rollbackOld(root, stage fd) error {
	old, err := h.t.openAt(stage, "old", directoryFlags, 0)
	if err != nil {
		return err
	}
	rootInfo, err := fstat(root)
	if err != nil {
		return err
	}
	children, err := names(old)
	if err != nil {
		return err
	}
	if len(children) > 1000000 {
		return errUnsafe
	}
	// Each original is checked, with what is in its way, and returned in
	// turn, so a run cut short keeps what it returned and a live copy moves
	// aside only once its own original is known to be returnable. The server
	// is stopped, and watched while this runs.
	var aside fd = -1
	for _, name := range children {
		if Reserved(name) {
			continue
		}
		source, info, err := h.checkEntry(old, root, rootInfo.Dev, name)
		if err != nil {
			return err
		}
		if info != nil {
			if aside, err = h.asideFor(root, stage, root, aside, name, name, info); err != nil {
				return err
			}
			if err := setAsideEntry(root, name, aside, info); err != nil {
				return err
			}
			// It may have gained a second name while that moved; it is
			// still the entry checked before.
			checked := source
			if source, err = h.stagedEntry(old, name); err != nil {
				return err
			}
			if !sameInode(checked, source) {
				return errUnsafe
			}
		}
		// The checks above looked the original and its name up; the rename
		// itself refuses a name taken since where it can.
		if err := renameChecked(old, name, root, name); err != nil {
			return err
		}
		moved, err := lstatAt(root, name)
		if err != nil {
			return err
		}
		if !sameInode(source, moved) {
			return errUnsafe
		}
		if err := syncAll(old, root); err != nil {
			return err
		}
	}
	previous, err := rootBefore(root, stage)
	if err != nil {
		return err
	}
	return ownRoot(root, previous)
}

// unsupported is a flagged rename's answer from a filesystem or kernel
// without RENAME_NOREPLACE (ENOSYS, EINVAL, EOPNOTSUPP), or a seccomp profile
// that refuses renameat2 (EPERM). Any other answer stops the step, to be
// tried again.
func unsupported(err error) bool {
	for _, errno := range []unix.Errno{unix.ENOSYS, unix.EINVAL, unix.EOPNOTSUPP, unix.ENOTSUP, unix.EPERM} {
		if errors.Is(err, errno) {
			return true
		}
	}
	return false
}

// rootBefore returns the root's owner and mode from before the restore.
// Without a record, moveOld never ran, so the root's own never changed.
func rootBefore(root, stage fd) (*unix.Stat_t, error) {
	previous, err := lstatAt(stage, rootRecord)
	if err == nil && isRegular(previous) {
		return previous, nil
	}
	if err != nil && !isNotExist(err) {
		return nil, err
	}
	return fstat(root)
}

// rootRecord is the file in a stage whose owner and mode are the root's
// own from before the restore, which undoing it puts back.
const rootRecord = "root"

// recordRoot saves the root's owner and mode in the stage once, before
// anything moves: a repeated moveOld finds the root still as it was.
func (h *restoreHelper) recordRoot(root, stage fd) error {
	if _, err := lstatAt(stage, rootRecord); err == nil || !isNotExist(err) {
		return err
	}
	info, err := fstat(root)
	if err != nil {
		return err
	}
	temporary := rootRecord + ".new"
	if err := unix.Unlinkat(int(stage), temporary, 0); err != nil && !isNotExist(err) {
		return err
	}
	file, err := h.t.openAt(stage, temporary, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	if err := unix.Fchown(int(file), int(info.Uid), int(info.Gid)); err != nil {
		return err
	}
	if err := unix.Fchmod(int(file), info.Mode&0o7777); err != nil {
		return err
	}
	if err := unix.Fsync(int(file)); err != nil {
		return err
	}
	if err := unix.Renameat(int(stage), temporary, int(stage), rootRecord); err != nil {
		return err
	}
	return syncAll(stage)
}

// ownRoot gives a folder the owner and mode of from, changing only what
// differs, so a filesystem that refuses ownership changes refuses only real
// ones.
func ownRoot(root fd, from *unix.Stat_t) error {
	current, err := fstat(root)
	if err != nil {
		return err
	}
	if current.Uid != from.Uid || current.Gid != from.Gid {
		if err := unix.Fchown(int(root), int(from.Uid), int(from.Gid)); err != nil {
			return err
		}
		// chown can clear setgid, so the mode is compared after it.
		if current, err = fstat(root); err != nil {
			return err
		}
	}
	if current.Mode&0o7777 != from.Mode&0o7777 {
		return unix.Fchmod(int(root), from.Mode&0o7777)
	}
	return nil
}

// sameMount reports whether two open directories are on one mount, which
// also tells apart bind mounts of one filesystem.
func sameMount(left, right fd) (bool, error) {
	a, err := mountOf(left)
	if err != nil {
		return false, err
	}
	b, err := mountOf(right)
	return err == nil && a == b, err
}

// mountOf is mountID; tests replace it, since they can't mount.
var mountOf = mountID

// removable refuses a folder that cleanup could not empty after it moved
// into the restore folder: one with another mount or a special file anywhere
// inside it, or another restore's stage.
func (h *restoreHelper) removable(parent fd, name string, depth int) error {
	return h.safeToMove(parent, name, depth, true)
}

// safeToMove refuses a folder holding another restore's stage at any depth,
// which may be the only copy of that server's previous data, and with whole,
// one that removable refuses.
func (h *restoreHelper) safeToMove(parent fd, name string, depth int, whole bool) error {
	h.removed++
	if depth > 64 || h.removed > 1000000 {
		return errUnsafe
	}
	directory, err := h.t.openAt(parent, name, directoryFlags, 0)
	if err != nil {
		return err
	}
	defer h.t.close(directory)
	if same, err := sameMount(parent, directory); err != nil {
		return err
	} else if !same && whole {
		return errMounted
	}
	children, err := names(directory)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(children, validStage) {
		return errHoldsRestore
	}
	for _, child := range children {
		info, err := lstatAt(directory, child)
		if err != nil {
			return err
		}
		if isDir(info) {
			if err := h.safeToMove(directory, child, depth+1, whole); err != nil {
				return err
			}
		} else if whole && !isRegular(info) && !isSymlink(info) {
			return errUnsafe
		}
	}
	return nil
}

// ownTree refuses, before anything moves, live data holding another
// restore's stage below the top and, with whole, live data that cleanup
// could not remove once moved: an entry on another mount, or a folder holding
// one or a special file.
func (h *restoreHelper) ownTree(root fd, whole bool) error {
	children, err := names(root)
	if err != nil {
		return err
	}
	for _, name := range children {
		if Reserved(name) || name == h.request.Aside {
			continue
		}
		info, err := lstatAt(root, name)
		if err != nil {
			return err
		}
		if isDir(info) {
			if err := h.safeToMove(root, name, 0, whole); err != nil {
				return err
			}
			continue
		}
		if !whole {
			continue
		}
		entry, err := h.t.openAt(root, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return err
		}
		same, err := sameMount(root, entry)
		h.t.close(entry)
		if err != nil {
			return err
		}
		if !same {
			return errMounted
		}
	}
	return nil
}

// mountID reads a descriptor's mount ID from statx, or from fdinfo on
// kernels before 5.8. It fails when neither knows it.
func mountID(descriptor fd) (uint64, error) {
	var info unix.Statx_t
	if err := unix.Statx(int(descriptor), "", unix.AT_EMPTY_PATH, unix.STATX_MNT_ID, &info); err == nil && info.Mask&unix.STATX_MNT_ID != 0 {
		return info.Mnt_id, nil
	}
	data, err := os.ReadFile("/proc/self/fdinfo/" + strconv.Itoa(int(descriptor)))
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if value, ok := strings.CutPrefix(line, "mnt_id:"); ok {
			return strconv.ParseUint(strings.TrimSpace(value), 10, 64)
		}
	}
	return 0, errUnsafe
}

func itemParts(item string) ([]string, error) {
	parts, err := recordParts(item)
	if err != nil || len(parts) > 62 {
		return nil, errUnsafe
	}
	if slices.ContainsFunc(parts, Reserved) {
		return nil, errUnsafe
	}
	return parts, nil
}

// itemParent pins the folder holding an item below base. Every folder on
// the way is a real directory on base's mount, so neither a link nor a
// nested mount can redirect the item.
func (h *restoreHelper) itemParent(base fd, parts []string) (fd, error) {
	current := base
	for _, name := range parts[:len(parts)-1] {
		next, err := h.t.openAt(current, name, directoryFlags, 0)
		if err != nil {
			return -1, err
		}
		if same, err := sameMount(base, next); err != nil || !same {
			return -1, errUnsafe
		}
		current = next
	}
	return current, nil
}

// movable returns an item's metadata, or nil when it is absent. Only folders
// and singly linked regular files on the root's filesystem move.
func movable(parent fd, name string, device uint64) (*unix.Stat_t, error) {
	info, err := lstatAt(parent, name)
	if isNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if info.Dev != device || (!isDir(info) && (!isRegular(info) || info.Nlink != 1)) {
		return nil, errUnsafe
	}
	return info, nil
}

// move renames an item to an absent destination and proves the same inode
// arrived. An absent item may have moved in an interrupted earlier attempt,
// so both folders are synced either way. On a filesystem without
// RENAME_NOREPLACE the name checked free here gets a plain rename.
func move(from fd, name string, to fd, target string, info *unix.Stat_t) error {
	if info == nil {
		return syncAll(from, to)
	}
	if _, err := lstatAt(to, target); err == nil {
		return unix.EEXIST
	} else if !isNotExist(err) {
		return err
	}
	if err := renameChecked(from, name, to, target); err != nil {
		return err
	}
	moved, err := lstatAt(to, target)
	if err != nil {
		return err
	}
	if !sameInode(info, moved) {
		return errUnsafe
	}
	return syncAll(from, to)
}

// checkItem reports, before the server stops, whether the item's folder
// exists, and refuses an item that cannot be replaced.
func (h *restoreHelper) checkItem(root fd, parts []string) (any, error) {
	if err := ownMount(h.request.Base, h.request.Root+"/"+strings.Join(parts, "/")); err != nil {
		return nil, err
	}
	parent, err := h.itemParent(root, parts)
	if isNotExist(err) {
		return map[string]bool{"parent": false}, nil
	}
	if err != nil {
		return nil, err
	}
	rootInfo, err := fstat(root)
	if err != nil {
		return nil, err
	}
	info, err := movable(parent, parts[len(parts)-1], rootInfo.Dev)
	if err != nil {
		return nil, err
	}
	if info != nil && isDir(info) {
		if err := h.removable(parent, parts[len(parts)-1], 0); err != nil {
			return nil, err
		}
	}
	return map[string]bool{"parent": true}, nil
}

func (h *restoreHelper) runItem(root, stage fd, parts []string) error {
	rootInfo, err := fstat(root)
	if err != nil {
		return err
	}
	name := parts[len(parts)-1]
	switch h.request.Operation {
	case RestoreMoveOld:
		old, err := h.t.openAt(stage, "old", directoryFlags, 0)
		if err != nil {
			return err
		}
		if err := ownMount(h.request.Base, h.request.Root+"/"+strings.Join(parts, "/")); err != nil {
			return err
		}
		parent, err := h.itemParent(root, parts)
		if err != nil {
			return err
		}
		info, err := movable(parent, name, rootInfo.Dev)
		if err != nil {
			return err
		}
		if info != nil && isDir(info) {
			if err := h.removable(parent, name, 0); err != nil {
				return err
			}
		}
		return move(parent, name, old, "item", info)
	case RestoreMoveNew:
		next, err := h.t.openAt(stage, "new", directoryFlags, 0)
		if err != nil {
			return err
		}
		staged, err := h.itemParent(next, parts)
		if err != nil {
			return err
		}
		info, err := movable(staged, name, rootInfo.Dev)
		if err != nil {
			return err
		}
		if info == nil {
			return errUnsafe
		}
		parent, err := h.itemParent(root, parts)
		if err != nil {
			return err
		}
		return move(staged, name, parent, name, info)
	case RestoreSetAside:
		old, err := h.t.openAt(stage, "old", directoryFlags, 0)
		if err != nil {
			return err
		}
		// The original's return would fail with a mount on it.
		if _, err := h.stagedEntry(old, "item"); err != nil && !isNotExist(err) {
			return err
		}
		parent, err := h.itemParent(root, parts)
		if err != nil {
			return err
		}
		info, err := movable(parent, name, rootInfo.Dev)
		if err != nil || info == nil {
			return err
		}
		if isDir(info) {
			if err := h.safeToMove(parent, name, 0, false); err != nil {
				return err
			}
		}
		aside, err := h.pinAside(root, stage)
		if err != nil {
			return err
		}
		if err := setAsideEntry(parent, name, aside, info); err != nil {
			return err
		}
		return nil
	case RestoreRollbackOld:
		old, err := h.t.openAt(stage, "old", directoryFlags, 0)
		if err != nil {
			return err
		}
		info, err := movable(old, "item", rootInfo.Dev)
		if err != nil {
			return err
		}
		parent, err := h.itemParent(root, parts)
		if err != nil {
			return err
		}
		if info != nil {
			if _, err := h.stagedEntry(old, "item"); err != nil {
				return err
			}
			live, err := movable(parent, name, rootInfo.Dev)
			if err != nil {
				return err
			}
			if live != nil {
				aside, err := h.asideFor(root, stage, parent, -1, strings.Join(parts, "/"), name, live)
				if err != nil {
					return err
				}
				if err := setAsideEntry(parent, name, aside, live); err != nil {
					return err
				}
				// It may have gained a second name while that moved; it
				// is still the entry checked before.
				checked := info
				if info, err = h.stagedEntry(old, "item"); err != nil {
					return err
				}
				if !sameInode(checked, info) {
					return errUnsafe
				}
			}
		}
		return move(old, "item", parent, name, info)
	case RestoreCheckReturn:
		old, err := h.t.openAt(stage, "old", directoryFlags, 0)
		if err != nil {
			return err
		}
		if info, err := movable(old, "item", rootInfo.Dev); err != nil || info == nil {
			return err
		}
		if _, err := h.stagedEntry(old, "item"); err != nil {
			return err
		}
		// A mount on the item or a folder on its way is reported as one.
		if err := ownMount(h.request.Base, h.request.Root+"/"+strings.Join(parts, "/")); err != nil {
			return err
		}
		parent, err := h.itemParent(root, parts)
		if err != nil {
			return err
		}
		live, err := movable(parent, name, rootInfo.Dev)
		if err != nil || live == nil {
			return err
		}
		return h.clashMovable(parent, strings.Join(parts, "/"), name, live)
	}
	return errUnsafe
}

func RunRestore(argument string, stdout, stderr io.Writer) int {
	h := &restoreHelper{}
	defer h.t.closeAll()
	var result any
	err := json.Unmarshal([]byte(argument), &h.request)
	if err == nil {
		result, err = h.run()
	}
	if err != nil {
		io.WriteString(stderr, RestoreFailure)
		switch {
		case errors.Is(err, errMounted):
			return RestoreMounted
		case errors.Is(err, errHoldsRestore):
			return RestoreHoldsStage
		case errors.Is(err, errUnsafeEntry):
			return RestoreUnsafeEntry
		case errors.Is(err, errClashUnsafe):
			return RestoreClashUnsafe
		case errors.Is(err, errMoveTaken):
			return RestoreNameTaken
		}
		return 1
	}
	encoded, _ := json.Marshal(result)
	stdout.Write(encoded)
	return 0
}
