package fakedocker_test

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/Crunging/Ludock/internal/docker"
	"github.com/Crunging/Ludock/internal/docker/fakedocker"
)

func wire(data []byte, timestamps bool) string {
	var stdout, stderr bytes.Buffer
	mode := "raw"
	if len(data) > 0 && data[0] <= 2 {
		mode = "framed"
		if err := docker.Demux(bytes.NewReader(data), &stdout, &stderr); err != nil {
			return fmt.Sprintf("invalid frames %q", data)
		}
	} else {
		stdout.Write(data)
	}
	render := func(s string) string {
		if !timestamps {
			return fmt.Sprintf("%q", s)
		}
		var lines []string
		var prev time.Time
		for line := range strings.SplitAfterSeq(s, "\n") {
			if line == "" {
				continue
			}
			stamp, text, ok := strings.Cut(line, " ")
			ts, err := time.Parse(time.RFC3339Nano, stamp)
			if !ok || err != nil {
				return fmt.Sprintf("invalid timestamp %q", line)
			}
			if ts.Before(prev) {
				return "unordered timestamps"
			}
			prev = ts
			lines = append(lines, "<time> "+text)
		}
		return fmt.Sprintf("%q", strings.Join(lines, ""))
	}
	if mode == "raw" {
		return mode + " " + render(stdout.String())
	}
	return mode + " stdout=" + render(stdout.String()) + " stderr=" + render(stderr.String())
}

func (p *parity) throughDone(r *bufio.Reader) []byte {
	var b []byte
	for !bytes.HasSuffix(b, []byte("done\n")) && !bytes.HasSuffix(b, []byte("done\r\n")) {
		line, err := r.ReadBytes('\n')
		b = append(b, line...)
		if err == io.EOF {
			break
		}
		p.must(err)
	}
	return b
}

func (p *parity) readLogs(id string, opts docker.LogsOptions) []byte {
	p.t.Helper()
	r, err := p.c.Logs(p.ctx, id, opts)
	p.must(err)
	defer r.Close()
	b, err := io.ReadAll(r)
	p.must(err)
	return b
}

func (p *parity) logs(tty bool) {
	script := "if [ -t 0 ]; then stty -echo; fi; echo first; echo second >&2; touch /tmp/ready; read -r line; echo reply=$line; echo done; exit 7"
	id := p.create("console", map[string]any{"Cmd": []string{"sh", "-c", script}, "OpenStdin": true, "Tty": tty})
	if p.fake != nil {
		p.fake.Update(id, func(c *fakedocker.Container) {
			c.Files = map[string]string{"/tmp/ready": ""}
			c.Logs = []string{"first", "second"}
			c.StderrLines = map[int]bool{1: true}
		})
		p.fake.Attach = func(c *fakedocker.Container, r *bufio.Reader, out func([]byte)) {
			line, _ := r.ReadString('\n')
			reply := "reply=" + strings.TrimRight(line, "\r\n")
			p.fake.Update(c.ID, func(c *fakedocker.Container) { c.Logs = append(c.Logs, reply, "done") })
			out([]byte(reply + "\ndone\n"))
			p.fake.Exit(c.ID, 7)
		}
	}
	p.start(id)
	p.ready(id)
	config := p.inspect(id).Config
	p.line("config: open stdin=%t stdin once=%t TTY=%t", config.OpenStdin, config.StdinOnce, config.Tty)
	both := docker.LogsOptions{Stdout: true, Stderr: true, Tail: -1}
	if !until(p.ctx, 3*time.Second, func() bool {
		b := p.readLogs(id, both)
		return bytes.Contains(b, []byte("first")) && bytes.Contains(b, []byte("second"))
	}) {
		p.t.Fatal("initial log output missing")
	}
	// Fast independent stdout/stderr writes can reach the logger in either order.
	p.line("initial: %s", wire(p.readLogs(id, both), false))
	for _, single := range []docker.LogsOptions{{Stdout: true, Tail: -1}, {Stderr: true, Tail: -1}} {
		p.line("stdout=%t stderr=%t: %s", single.Stdout, single.Stderr, wire(p.readLogs(id, single), false))
	}
	both.Follow = true
	both.Tail = 0
	stream, err := p.c.Logs(p.ctx, id, both)
	p.must(err)
	defer stream.Close()
	conn, err := p.c.Attach(p.ctx, id, docker.AttachOptions{Stream: true, Stdin: true, Stdout: true, Stderr: true})
	p.must(err)
	defer conn.Close()
	end := context.AfterFunc(p.ctx, func() { conn.Close() })
	defer end()
	_, err = io.WriteString(conn, "hello\n")
	p.must(err)
	attached := bufio.NewReader(conn)
	data := p.throughDone(attached)
	conn.CloseWrite()
	rest, err := io.ReadAll(attached)
	p.must(err)
	p.line("attach after stdin: %s", wire(append(data, rest...), false))
	reader := bufio.NewReader(stream)
	p.line("follow after open: %s", wire(p.throughDone(reader), false))
	exit, err := p.c.Wait(p.ctx, id)
	p.line("after stdin: %s exit=%d", outcome(err), exit)
	closed := make(chan error, 1)
	go func() { _, err := reader.ReadByte(); closed <- err }()
	select {
	case err := <-closed:
		p.line("follow after stop: %s", outcome(err))
	case <-time.After(time.Second):
		stream.Close()
		<-closed
		p.line("follow after stop: still open")
	}
	both.Follow = false
	both.Tail = 1
	p.line("stopped tail 1: %s", wire(p.readLogs(id, both), false))
	both.Tail = -1
	both.Timestamps = true
	p.line("stopped timestamps: %s", wire(p.readLogs(id, both), true))
}

func execs(p *parity) {
	id := p.create("exec", nil)
	p.start(id)
	const script = "if [ -t 0 ]; then stty -echo; fi; echo ready; read -r line; echo out=$line; echo error >&2; exit 19"
	if p.fake != nil {
		p.fake.Exec = func(_ *fakedocker.Container, cmd []string, input *bufio.Reader, stdout, stderr func([]byte)) int {
			if !slices.Contains(cmd, script) {
				return 0
			}
			stdout([]byte("ready\n"))
			line, _ := input.ReadString('\n')
			stdout([]byte("out=" + line))
			stderr([]byte("error\n"))
			return 19
		}
	}
	for _, tty := range []bool{false, true} {
		ex, err := p.c.CreateExec(p.ctx, id, docker.ExecCreate{Cmd: []string{"sh", "-c", script}, AttachStdin: true, AttachStdout: true, AttachStderr: true, Tty: tty})
		p.must(err)
		inspect := func(label string) {
			s, err := p.c.InspectExec(p.ctx, ex)
			p.must(err)
			p.line("TTY=%t %s: running=%t exit=%s", tty, label, s.Running, optional(s.ExitCode))
		}
		inspect("created")
		conn, err := p.c.StartExec(p.ctx, ex)
		p.must(err)
		end := context.AfterFunc(p.ctx, func() { conn.Close() })
		func() {
			defer conn.Close()
			defer end()
			r := bufio.NewReader(conn)
			prefix, err := r.ReadBytes('\n')
			p.must(err)
			inspect("started")
			_, err = io.WriteString(conn, "input\n")
			p.must(err)
			until(p.ctx, 3*time.Second, func() bool { s, err := p.c.InspectExec(p.ctx, ex); p.must(err); return !s.Running })
			conn.CloseWrite()
			data, err := io.ReadAll(r)
			p.must(err)
			p.line("output: %s", wire(append(prefix, data...), false))
		}()
		inspect("finished")
	}
	ex, err := p.c.CreateExec(p.ctx, id, docker.ExecCreate{Cmd: []string{"ludock-parity-missing-command"}, AttachStdout: true, AttachStderr: true})
	p.must(err)
	conn, err := p.c.StartExec(p.ctx, ex)
	p.line("missing command start: %s", outcome(err))
	if err == nil {
		defer conn.Close()
		end := context.AfterFunc(p.ctx, func() { conn.Close() })
		defer end()
		data, err := io.ReadAll(conn)
		p.must(err)
		p.line("missing command output: %s", transientID.ReplaceAllString(wire(data, false), "<id>"))
	}
	var result *docker.ExecInspect
	until(p.ctx, 3*time.Second, func() bool { result, err = p.c.InspectExec(p.ctx, ex); p.must(err); return !result.Running })
	p.line("missing command finished: running=%t exit=%s", result.Running, optional(result.ExitCode))
	pending, err := p.c.CreateExec(p.ctx, id, docker.ExecCreate{Cmd: []string{"true"}, AttachStdout: true})
	p.must(err)
	one := 1
	p.must(p.c.Stop(p.ctx, id, &one))
	stoppedExec, err := p.c.StartExec(p.ctx, pending)
	p.line("start created exec after container stops: %s", outcome(err))
	if stoppedExec != nil {
		stoppedExec.Close()
	}
	ex, err = p.c.CreateExec(p.ctx, id, docker.ExecCreate{Cmd: []string{"true"}, AttachStdout: true})
	p.line("exec stopped container: %s ID present=%t", outcome(err), ex != "")
}

func archiveStats(p *parity) {
	script := "mkdir /tmp/folder; printf content > /tmp/folder/file; ln -s /tmp/folder/file /tmp/link; " + idle
	id := p.create("files", map[string]any{"Cmd": []string{"sh", "-c", script}, "HostConfig": map[string]any{"Memory": 64 << 20}})
	p.programFiles(id, map[string]string{"/tmp/folder/file": "content", "/tmp/link": "-> /tmp/folder/file", "/tmp/ready": ""})
	p.start(id)
	p.ready(id)
	for _, x := range []struct {
		name  string
		limit int64
	}{{"folder/file", 30}, {"missing", 30}, {"link", 30}, {"folder", 30}, {"folder/file", 3}} {
		data, err := p.c.ReadFile(p.ctx, id, "/tmp/"+x.name, x.limit)
		p.line("read %s limit=%d: %s bytes=%q", x.name, x.limit, outcome(err), data)
	}
	stats, err := p.c.Stats(p.ctx, id)
	p.must(err)
	p.line("CPU usage=%s system=%s online CPUs=%s previous CPU=%s previous system=%s", count(stats.CPUStats.CPUUsage.TotalUsage), count(stats.CPUStats.SystemCPUUsage), count(stats.CPUStats.OnlineCPUs), count(stats.PreCPUStats.CPUUsage.TotalUsage), count(stats.PreCPUStats.SystemCPUUsage))
	p.line("memory usage=%s limit=%d", count(stats.MemoryStats.Usage), int64(stats.MemoryStats.Limit))
	for _, key := range []string{"inactive_file", "total_inactive_file", "cache"} {
		_, present := stats.MemoryStats.Stats[key]
		p.line("memory stat %s present=%t", key, present)
	}
}
