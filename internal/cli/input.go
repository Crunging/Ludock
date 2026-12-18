package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

func terminal(file *os.File) bool {
	_, err := unix.IoctlGetTermios(int(file.Fd()), unix.TCGETS)
	return err == nil
}

// Stdin can stay blocked after Ctrl+C or a timeout. Cancellation ends this
// invocation, so the process can leave the outstanding read behind.
func readInput(ctx context.Context, read func() ([]byte, error)) ([]byte, error) {
	done := make(chan struct{})
	var data []byte
	var err error
	go func() {
		data, err = read()
		close(done)
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-done:
		return data, err
	}
}

func (c *command) line() (string, error) {
	data, err := readInput(c.ctx, func() ([]byte, error) { return c.in.ReadBytes('\n') })
	if err == io.EOF && len(data) > 0 {
		err = nil
	}
	return strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r"), err
}

func (c *command) secret(flag, prompt string) (string, error) {
	if c.flags.Has(flag) {
		line, err := c.line()
		if err == io.EOF {
			return "", fmt.Errorf("expected %s on standard input", prompt)
		}
		return line, err
	}
	fd := int(os.Stdin.Fd())
	before, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		return "", usage("use --" + flag + " to read " + prompt + " from standard input")
	}
	// Restore echo in the caller even if the read never returns.
	hidden := *before
	hidden.Lflag &^= unix.ECHO
	hidden.Lflag |= unix.ICANON | unix.ISIG
	hidden.Iflag |= unix.ICRNL
	if err := unix.IoctlSetTermios(fd, unix.TCSETS, &hidden); err != nil {
		return "", errors.New("cannot hide terminal input")
	}
	defer unix.IoctlSetTermios(fd, unix.TCSETS, before)
	fmt.Fprint(os.Stderr, prompt, ": ")
	value, err := c.line()
	fmt.Fprintln(os.Stderr)
	return value, err
}
