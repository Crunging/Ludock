package helper

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestReadAheadStaysBounded(t *testing.T) {
	dir := t.TempDir()
	var files []string
	for index := range 3 * aheadFiles {
		files = append(files, fmt.Sprintf("%03d", index))
		if err := os.WriteFile(filepath.Join(dir, files[index]), []byte("chunk"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A game can remove a file, or leave a pipe that nobody writes to.
	if err := os.Remove(filepath.Join(dir, files[1])); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(dir, files[1]+"-pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	files[2] = files[1] + "-pipe"
	folder, err := unix.Open(dir, directoryFlags, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(folder)
	ahead := new(fileHelper).readAhead(fd(folder), files)
	for _, step := range []struct{ index, next int }{{0, aheadFiles}, {1, aheadFiles + 1}, {len(files) - 1, len(files)}} {
		if ahead.reached(step.index); ahead.next != step.next {
			t.Fatal(step.index, ahead.next)
		}
	}
	ahead.stop()
	if len(ahead.slots) != 0 {
		t.Fatal("reads still running after stop", len(ahead.slots))
	}
}
