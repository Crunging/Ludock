// Package helper implements the `ludock helper` subcommands that run inside
// disposable helper containers, speaking JSON request and output
// protocols with the backend. Every path is walked one
// component at a time through pinned directory descriptors that never follow
// symbolic links, and failures never print paths or raw filesystem errors.
package helper

import (
	"errors"
	"os"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

var errUnsafe = errors.New("unsafe path")

// ReservedPrefix starts, in any letter case, every name Ludock gives its own
// folders and files inside a server's data. Files never shows or changes
// them, backups leave them out, and restores leave them where they are.
const ReservedPrefix = ".ludock-"

// Reserved reports whether a file or folder name is one of Ludock's own.
func Reserved(name string) bool {
	return len(name) >= len(ReservedPrefix) && strings.EqualFold(name[:len(ReservedPrefix)], ReservedPrefix)
}

const (
	directoryFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	fileFlags      = unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC
)

type fd int

// tracker closes every descriptor still open when a helper exits. refuse,
// when set, refuses to open an entry it reports in parent.
type tracker struct {
	open   []fd
	refuse func(parent fd, entry *unix.Stat_t) bool
}

func (t *tracker) add(descriptor fd) fd {
	t.open = append(t.open, descriptor)
	return descriptor
}

func (t *tracker) close(descriptor fd) {
	t.release(descriptor)
	unix.Close(int(descriptor))
}

// release leaves closing the descriptor to the caller.
func (t *tracker) release(descriptor fd) {
	if index := slices.Index(t.open, descriptor); index >= 0 {
		t.open = slices.Delete(t.open, index, index+1)
	}
}

// closeFrom closes the descriptors opened since the first count.
func (t *tracker) closeFrom(count int) {
	for _, descriptor := range t.open[count:] {
		unix.Close(int(descriptor))
	}
	t.open = t.open[:count]
}

func (t *tracker) closeAll() {
	for _, descriptor := range t.open {
		unix.Close(int(descriptor))
	}
	t.open = nil
}

func (t *tracker) openAt(parent fd, name string, flags int, mode uint32) (fd, error) {
	if name == "" || strings.Contains(name, "/") {
		return -1, errUnsafe
	}
	descriptor, err := unix.Openat(int(parent), name, flags, mode)
	if err != nil {
		return -1, err
	}
	if t.refuse != nil {
		var info unix.Stat_t
		if err := unix.Fstat(descriptor, &info); err != nil || t.refuse(parent, &info) {
			unix.Close(descriptor)
			if err == nil {
				err = errExcluded
			}
			return -1, err
		}
	}
	return t.add(fd(descriptor)), nil
}

func (t *tracker) openPath(path string, flags int) (fd, error) {
	descriptor, err := unix.Open(path, flags, 0)
	if err != nil {
		return -1, err
	}
	return t.add(fd(descriptor)), nil
}

// walk pins each directory of an absolute path from start, without
// following symbolic links.
func (t *tracker) walk(start string, parts []string) (fd, error) {
	current, err := t.openPath(start, directoryFlags)
	if err != nil {
		return -1, err
	}
	for _, part := range parts {
		next, err := t.openAt(current, part, directoryFlags, 0)
		t.close(current)
		if err != nil {
			return -1, err
		}
		current = next
	}
	return current, nil
}

func fstat(descriptor fd) (*unix.Stat_t, error) {
	var info unix.Stat_t
	return &info, unix.Fstat(int(descriptor), &info)
}

// lstatAt is swapped in tests to make metadata lookups slow.
var lstatAt = func(parent fd, name string) (*unix.Stat_t, error) {
	var info unix.Stat_t
	return &info, unix.Fstatat(int(parent), name, &info, unix.AT_SYMLINK_NOFOLLOW)
}

func isDir(info *unix.Stat_t) bool     { return info.Mode&unix.S_IFMT == unix.S_IFDIR }
func isRegular(info *unix.Stat_t) bool { return info.Mode&unix.S_IFMT == unix.S_IFREG }
func isSymlink(info *unix.Stat_t) bool { return info.Mode&unix.S_IFMT == unix.S_IFLNK }

func sameInode(a, b *unix.Stat_t) bool { return a.Dev == b.Dev && a.Ino == b.Ino }

// names lists a pinned directory without consuming its offset.
func names(directory fd) ([]string, error) {
	duplicate, err := unix.Dup(int(directory))
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(duplicate), "directory")
	defer file.Close()
	if _, err := file.Seek(0, 0); err != nil {
		return nil, err
	}
	return file.Readdirnames(-1)
}

func mtimeMs(info *unix.Stat_t) float64 {
	return float64(info.Mtim.Sec)*1000 + float64(info.Mtim.Nsec)/1e6
}

func ctimeMs(info *unix.Stat_t) float64 {
	return float64(info.Ctim.Sec)*1000 + float64(info.Ctim.Nsec)/1e6
}

func isNotExist(err error) bool { return errors.Is(err, unix.ENOENT) }

// FreeBytes is the space an unprivileged writer may still use. Bavail counts
// fundamental blocks (Frsize), which can be smaller than Bsize, as on SSHFS
// mounts of FreeBSD storage. The result is capped at 2^62.
func FreeBytes(stat *unix.Statfs_t) int64 { return blockBytes(stat, stat.Bavail) }

// Space reads a filesystem's size, capped like FreeBytes.
func Space(stat *unix.Statfs_t) FileSpace {
	used := uint64(0)
	if stat.Blocks > stat.Bfree {
		used = stat.Blocks - stat.Bfree
	}
	return FileSpace{Total: blockBytes(stat, stat.Blocks), Used: blockBytes(stat, used), Available: FreeBytes(stat)}
}

// blockBytes is count fundamental blocks in bytes, capped at 2^62.
func blockBytes(stat *unix.Statfs_t, count uint64) int64 {
	unit := stat.Frsize
	if unit <= 0 {
		unit = stat.Bsize
	}
	if unit <= 0 {
		return 0
	}
	if count > uint64(1<<62/unit) {
		return 1 << 62
	}
	return int64(count) * unit
}

// leavesReserve reports whether folder's filesystem keeps reserve bytes
// free after an entry of size bytes, counted in whole filesystem blocks plus
// one for its inode and directory entry.
func leavesReserve(folder fd, size, reserve int64) (bool, error) {
	var stat unix.Statfs_t
	if err := statfs(int(folder), &stat); err != nil {
		return false, err
	}
	block := max(stat.Bsize, stat.Frsize, 1)
	return FreeBytes(&stat) >= (size+block-1)/block*block+block+reserve, nil
}
