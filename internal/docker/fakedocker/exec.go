package fakedocker

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Crunging/Ludock/internal/docker"
)

// CommandNotFound lets an exec handler defer an unrecognized executable to the engine.
const CommandNotFound = -1

func runCommand(handler ExecHandler, c *Container, cmd []string, input *bufio.Reader, stdout, stderr func([]byte)) int {
	if handler != nil {
		if code := handler(c, cmd, input, stdout, stderr); code != CommandNotFound {
			return code
		}
	}
	return builtinExit(cmd)
}

func builtinExit(cmd []string) int {
	if len(cmd) == 0 {
		return CommandNotFound
	}
	program := cmd[0]
	if (program == "sh" || program == "/bin/sh") && len(cmd) >= 3 && cmd[1] == "-c" {
		program = strings.TrimSpace(cmd[2])
		if n, ok := strings.CutPrefix(program, "exit "); ok {
			if code, err := strconv.Atoi(n); err == nil {
				return code & 255
			}
		}
	}
	switch program {
	case "true", "/bin/true", ":":
		return 0
	case "false", "/bin/false":
		return 1
	default:
		return CommandNotFound
	}
}

func (e *Engine) execEventLocked(action, container, id string, cmd []string) {
	e.emitLocked(action+": "+cmd[0]+" "+strings.Join(cmd[1:], " "), container, "execID", id)
}

type exec struct {
	container string
	options   docker.ExecCreate
	running   bool
	exitCode  *int
	lost      bool
}

func (e *Engine) hijack(w http.ResponseWriter, r *http.Request, run func(net.Conn, *bufio.Reader)) {
	// The request body precedes the raw stream.
	io.Copy(io.Discard, r.Body)
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		fail(w, 500)
		return
	}
	conn, buffered, err := hijacker.Hijack()
	if err != nil {
		return
	}
	e.mu.Lock()
	if e.streams == nil {
		e.streams = map[net.Conn]bool{}
	}
	e.streams[conn] = true
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		delete(e.streams, conn)
		e.mu.Unlock()
		conn.Close()
	}()
	buffered.WriteString("HTTP/1.1 101 UPGRADED\r\nContent-Type: application/vnd.docker.raw-stream\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
	buffered.Flush()
	run(conn, buffered.Reader)
}

func (e *Engine) execRequest(w http.ResponseWriter, r *http.Request, id, action string) {
	e.mu.Lock()
	instance := e.execs[id]
	var c *Container
	if instance != nil {
		c = e.containers[instance.container]
	}
	if instance == nil {
		e.mu.Unlock()
		fail(w, 404)
		return
	}
	if action == "json" {
		info := docker.ExecInspect{Running: instance.running, ExitCode: instance.exitCode}
		lost := instance.lost
		e.mu.Unlock()
		if lost {
			fail(w, 500)
			return
		}
		writeJSON(w, 200, info)
		return
	}
	if c == nil || !c.State.Running {
		e.mu.Unlock()
		fail(w, 404)
		return
	}
	if instance.running || instance.exitCode != nil {
		e.mu.Unlock()
		fail(w, 409)
		return
	}
	var start struct{ Tty bool }
	json.NewDecoder(r.Body).Decode(&start)
	e.execEventLocked("exec_start", c.ID, id, instance.options.Cmd)
	instance.running = true
	handler := e.Exec
	failStart := e.FailExecStart != nil && e.FailExecStart(instance.options.Cmd)
	hang := e.HangExecStarts > 0
	if hang {
		e.HangExecStarts--
	}
	e.mu.Unlock()
	if hang {
		io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
		killed := 137
		e.mu.Lock()
		instance.running, instance.exitCode = false, &killed
		e.mu.Unlock()
		return
	}
	e.hijack(w, r, func(conn net.Conn, reader *bufio.Reader) {
		if failStart {
			unknown := 128
			e.mu.Lock()
			instance.running, instance.exitCode = false, &unknown
			e.mu.Unlock()
			conn.Write(Frame(1, []byte("DeadlineExceeded: failed to start io pipe copy\r\n")))
			return
		}
		e.mu.Lock()
		lose := e.LoseUploads > 0 && slices.ContainsFunc(instance.options.Cmd, func(arg string) bool {
			return strings.Contains(arg, `"operation":"upload"`) || strings.Contains(arg, `"operation":"upload-files"`)
		})
		if lose {
			e.LoseUploads--
		}
		e.mu.Unlock()
		var mu sync.Mutex
		write := func(channel byte) func([]byte) {
			return func(data []byte) {
				mu.Lock()
				defer mu.Unlock()
				// A lost result loses the helper's answers too, but not a batch
				// upload's requests to go on: for a file's body or trailer, or to
				// make a folder.
				if !lose || channel != 1 || bytes.Contains(data, []byte(`"ready":true`)) || bytes.Contains(data, []byte(`"folder":"`)) ||
					bytes.Contains(data, []byte(`"body":true`)) {
					if selectedStream(instance.options.Tty, channel, instance.options.AttachStdout, instance.options.AttachStderr) {
						conn.Write(streamBytes(instance.options.Tty, start.Tty, channel, data))
					}
				}
			}
		}
		code := runCommand(handler, c, instance.options.Cmd, reader, write(1), write(2))
		if code == CommandNotFound {
			message := fmt.Sprintf("OCI runtime exec failed: exec failed: unable to start container process: exec: %q: executable file not found in $PATH\r\n", instance.options.Cmd[0])
			conn.Write(streamBytes(false, start.Tty, 1, []byte(message)))
		}
		if code == 0 {
			e.startAfterStep(instance.options.Cmd)
		}
		e.mu.Lock()
		delay := e.ExitDelay
		e.mu.Unlock()
		if delay > 0 {
			conn.Close()
			time.Sleep(delay)
		}
		e.mu.Lock()
		if code == CommandNotFound {
			code = 127
		} else if e.execs[id] == instance {
			e.emitLocked("exec_die", c.ID, "execID", id, "exitCode", strconv.Itoa(code))
		}
		instance.running = false
		instance.exitCode = &code
		instance.lost = lose
		e.mu.Unlock()
	})
}

// startAfterStep starts the container a journey named with
// /fake/start-after, as another manager would, once the restore helper step
// it named has run.
func (e *Engine) startAfterStep(cmd []string) {
	e.mu.Lock()
	var c *Container
	for step, name := range e.startAfter {
		if slices.ContainsFunc(cmd, func(arg string) bool { return strings.Contains(arg, `"operation":"`+step+`"`) }) {
			delete(e.startAfter, step)
			c = e.find(name)
			break
		}
	}
	if c == nil || c.State.Running {
		e.mu.Unlock()
		return
	}
	start := e.startLocked(c, true)
	e.mu.Unlock()
	start()
}
