package helper

import (
	"sync"

	"golang.org/x/sys/unix"
)

const (
	// parallelReads is how many files are opened ahead at once.
	parallelReads = 16
	// aheadFiles and aheadBytes bound what waits in memory to be archived.
	// The kernel reads on by itself once a file is being streamed.
	aheadFiles = 64
	aheadBytes = 1 << 20
)

// readAhead asks the disk for a folder's next files while earlier ones are
// archived. The game may be stopped meanwhile, and thousands of small files
// would otherwise each wait for the disk in turn.
type readAhead struct {
	directory fd
	names     []string
	next      int
	slots     chan struct{}
	work      sync.WaitGroup
}

func (h *fileHelper) readAhead(directory fd, names []string) *readAhead {
	if h.reads == nil {
		h.reads = make(chan struct{}, parallelReads)
	}
	return &readAhead{directory: directory, names: names, slots: h.reads}
}

// reached starts reading the files that follow the one at index.
func (r *readAhead) reached(index int) {
	for r.next = max(r.next, index+1); r.next < min(len(r.names), index+aheadFiles); r.next++ {
		name := r.names[r.next]
		if Reserved(name) {
			continue
		}
		r.slots <- struct{}{}
		r.work.Go(func() {
			prefetch(r.directory, name)
			<-r.slots
		})
	}
}

// stop waits for reads that still use the folder's descriptor.
func (r *readAhead) stop() { r.work.Wait() }

// prefetch only warms the cache: archiving opens and checks the file itself.
func prefetch(directory fd, name string) {
	file, err := unix.Openat(int(directory), name, fileFlags, 0)
	if err != nil {
		return
	}
	defer unix.Close(file)
	if info, err := fstat(fd(file)); err == nil && isRegular(info) {
		unix.Fadvise(file, 0, aheadBytes, unix.FADV_WILLNEED)
	}
}
