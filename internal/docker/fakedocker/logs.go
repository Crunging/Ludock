package fakedocker

import (
	"bytes"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

func selectedStream(terminal bool, channel byte, stdout, stderr bool) bool {
	if terminal || channel == 1 {
		return stdout
	}
	return stderr
}

func streamBytes(terminal, raw bool, channel byte, data []byte) []byte {
	if terminal {
		channel = 1
		data = bytes.ReplaceAll(data, []byte("\n"), []byte("\r\n"))
	}
	if raw {
		return data
	}
	return Frame(channel, data)
}

func (c *Container) dateLogs() {
	c.logTimes = c.logTimes[:min(len(c.logTimes), len(c.Logs))]
	now := time.Now().UTC()
	for len(c.logTimes) < len(c.Logs) {
		c.logTimes = append(c.logTimes, now)
	}
}

func (e *Engine) logsLocked(w http.ResponseWriter, r *http.Request, c *Container) {
	q := r.URL.Query()
	tty := c.Config.Tty
	if tty {
		w.Header().Set("Content-Type", "application/vnd.docker.raw-stream")
	} else {
		w.Header().Set("Content-Type", "application/vnd.docker.multiplexed-stream")
	}
	at := 0
	if tail, err := strconv.Atoi(q.Get("tail")); err == nil && tail >= 0 {
		at = max(0, len(c.Logs)-tail)
	}
	c.dateLogs()
	if seconds, nanos, ok := strings.Cut(q.Get("since"), "."); ok {
		sec, _ := strconv.ParseInt(seconds, 10, 64)
		ns, _ := strconv.ParseInt(nanos, 10, 64)
		since := time.Unix(sec, ns)
		for at < len(c.logTimes) && c.logTimes[at].Before(since) {
			at++
		}
	}
	run := c.runEnded
	for {
		end := len(c.Logs)
		if run != nil && run != c.runEnded {
			end = min(end, run.lines)
		}
		at = min(at, end)
		c.dateLogs()
		stamps := slices.Clone(c.logTimes[at:end])
		lines, stderr := slices.Clone(c.Logs[at:end]), maps.Clone(c.StderrLines)
		follow := q.Get("follow") == "true" && c.State.Running && !c.State.Restarting && run != nil && run == c.runEnded
		e.mu.Unlock()
		for i, line := range lines {
			channel := byte(1)
			if !tty && stderr[at+i] {
				channel = 2
			}
			if !selectedStream(tty, channel, q.Get("stdout") == "true", q.Get("stderr") == "true") {
				continue
			}
			if q.Get("timestamps") == "true" {
				line = stamps[i].Format(time.RFC3339Nano) + " " + line
			}
			if _, err := w.Write(streamBytes(tty, tty, channel, []byte(line+"\n"))); err != nil {
				return
			}
		}
		w.(http.Flusher).Flush()
		if !follow {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-run.done:
		case <-time.After(20 * time.Millisecond):
		}
		e.mu.Lock()
		at = end
	}
}
