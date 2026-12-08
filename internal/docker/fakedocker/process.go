package fakedocker

import (
	"bufio"
	"context"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/Crunging/Ludock/internal/docker"
	"golang.org/x/sys/unix"
)

func (c *Container) cancelTimers() {
	if c.cancelProbe != nil {
		c.cancelProbe()
		c.cancelProbe = nil
	}
	if c.retry != nil {
		c.retry.Stop()
		c.retry = nil
	}
}

func (c *Container) endRun() {
	if c.runEnded != nil {
		c.runEnded.lines = len(c.Logs)
		close(c.runEnded.done)
		c.runEnded = nil
	}
}

func (c *Container) connectNetwork() {
	for name, ep := range c.Networks {
		if configured, ok := c.networkConfig[name]; ok {
			ep = configured
		}
		if name != "host" && name != "none" {
			if ep.IPAddress == "" {
				address := idCounter.Add(1)
				ep.IPAddress = net.IPv4(172, 17, byte(address/253), byte(address%253+2)).String()
			}
			if ep.IPAMConfig != nil && ep.IPAMConfig.IPv4Address != "" {
				ep.IPAddress = ep.IPAMConfig.IPv4Address
			}
			if ep.MacAddress == "" {
				ep.MacAddress = net.HardwareAddr(append([]byte{2, 66}, net.ParseIP(ep.IPAddress).To4()...)).String()
			}
		}
		c.Networks[name] = ep
	}
	c.NetworkSettings.Ports = map[string][]docker.PortBinding{}
	for port, bindings := range c.Host.PortBindings {
		for _, b := range bindings {
			if b.HostIP == "" {
				b.HostIP = "0.0.0.0"
			}
			if b.HostPort == "" {
				b.HostPort = strconv.Itoa(49152 + int(idCounter.Add(1)%16384))
			}
			c.NetworkSettings.Ports[port] = append(c.NetworkSettings.Ports[port], b)
		}
	}
}

func (e *Engine) startLocked(c *Container, manual bool) func() {
	c.cancelTimers()
	c.endRun()
	c.runEnded = &processRun{done: make(chan struct{})}
	c.stopping = false
	c.State.Status, c.State.Running, c.State.Restarting, c.State.ExitCode = "running", true, false, 0
	c.State.StartedAt = time.Now().UTC().Format(time.RFC3339Nano)
	if manual {
		c.RestartCount = 0
		c.backoff = 0
	}
	c.connectNetwork()
	e.emitLocked("start", c.ID)
	e.startHealthLocked(c)
	var entrypoint, command []string
	remarshal(c.ExtraConfig["Entrypoint"], &entrypoint)
	remarshal(c.ExtraConfig["Cmd"], &command)
	exit := builtinExit(append(entrypoint, command...))
	hook, run := e.OnStart, e.Starts[c.Config.Labels["ludock.internal"]]
	return func() {
		if run != nil {
			run(c)
		}
		if hook != nil {
			hook(c)
		}
		if exit != CommandNotFound {
			e.Exit(c.ID, exit)
		}
	}
}

type exitCause int

const (
	processExit exitCause = iota
	manualStop
	heldRestart
	forceRemove
)

func (e *Engine) exitLocked(c *Container, code int, cause exitCause) func(*Container) {
	restarting := c.State.Restarting
	c.cancelTimers()
	c.endRun()
	c.State.Status, c.State.Running, c.State.Restarting, c.State.ExitCode = "exited", false, false, code
	c.stopping = false
	if !restarting {
		c.State.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
		c.NetworkSettings.Ports = nil
		for name, ep := range c.Networks {
			ep.IPAddress, ep.MacAddress = "", ""
			c.Networks[name] = ep
		}
		for id, ex := range e.execs {
			if ex.container == c.ID {
				delete(e.execs, id)
			}
		}
	}
	if cause == manualStop {
		e.emitLocked("stop", c.ID)
	}
	if !restarting {
		e.emitLocked("die", c.ID, "exitCode", strconv.Itoa(code))
	}
	var policy struct {
		Name              string
		MaximumRetryCount int
	}
	remarshal(c.HostConfig["RestartPolicy"], &policy)
	retry := policy.Name == "always" || policy.Name == "unless-stopped" || policy.Name == "on-failure" && code != 0 && (policy.MaximumRetryCount == 0 || c.RestartCount < policy.MaximumRetryCount)
	if cause == heldRestart || cause == processExit && retry {
		c.State.Status, c.State.Running, c.State.Restarting = "restarting", true, true
		c.RestartCount++
		if cause != heldRestart {
			started, _ := time.Parse(time.RFC3339Nano, c.State.StartedAt)
			if c.backoff == 0 || time.Since(started) >= 10*time.Second {
				c.backoff = 100 * time.Millisecond
			} else {
				c.backoff = min(2*c.backoff, time.Minute)
			}
			run := c.State.FinishedAt
			c.retry = time.AfterFunc(c.backoff, func() {
				e.mu.Lock()
				if e.containers[c.ID] != c || c.retry == nil || !c.State.Restarting || c.State.FinishedAt != run {
					e.mu.Unlock()
					return
				}
				start := e.startLocked(c, false)
				e.mu.Unlock()
				start()
			})
		}
	} else if auto, _ := c.HostConfig["AutoRemove"].(bool); auto && cause != forceRemove {
		e.removeVolumesLocked(c)
	}
	return e.OnStop
}

func (e *Engine) startHealthLocked(c *Container) {
	var check struct {
		Test                           []string
		Interval, Timeout, StartPeriod time.Duration
		Retries                        int
	}
	remarshal(c.ExtraConfig["Healthcheck"], &check)
	if len(check.Test) < 2 || check.Test[0] == "NONE" {
		c.State.Health = nil
		return
	}
	command := check.Test[1:]
	if check.Test[0] == "CMD-SHELL" {
		command = append([]string{"/bin/sh", "-c"}, command...)
	}
	c.State.Health = &docker.HealthState{Status: "starting"}
	ctx, cancel := context.WithCancel(context.Background())
	c.cancelProbe = cancel
	interval := check.Interval
	if interval <= 0 {
		interval = time.Second
	}
	if check.Timeout <= 0 {
		check.Timeout = 30 * time.Second
	}
	if check.Retries <= 0 {
		check.Retries = 3
	}
	started := time.Now()
	go func() {
		failures := 0
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(interval):
			}
			e.mu.Lock()
			if ctx.Err() != nil {
				e.mu.Unlock()
				return
			}
			id := newID()
			e.execEventLocked("exec_create", c.ID, id, command)
			e.execEventLocked("exec_start", c.ID, id, command)
			probe, handler := c.Probe, e.Exec
			e.mu.Unlock()
			code := 0
			if probe != nil {
				timeout, end := context.WithTimeout(ctx, check.Timeout)
				code = probe(timeout)
				end()
			} else {
				discard := func([]byte) {}
				code = runCommand(handler, c, command, bufio.NewReader(strings.NewReader("")), discard, discard)
			}
			e.mu.Lock()
			if ctx.Err() != nil {
				e.mu.Unlock()
				return
			}
			h := c.State.Health
			status := h.Status
			switch {
			case code == 0:
				failures = 0
				status = "healthy"
			case status != "starting" || time.Since(started) >= check.StartPeriod:
				failures++
				if failures >= check.Retries {
					status = "unhealthy"
				}
			}
			if code == CommandNotFound {
				code = 127
			} else {
				e.emitLocked("exec_die", c.ID, "execID", id, "exitCode", strconv.Itoa(code))
			}
			log := append([]docker.HealthResult(nil), h.Log[max(0, len(h.Log)-4):]...)
			c.State.Health = &docker.HealthState{Status: status, Log: append(log, docker.HealthResult{End: time.Now().UTC().Format(time.RFC3339Nano), ExitCode: code})}
			if h.Status != status {
				e.emitLocked("health_status: "+status, c.ID)
			}
			e.mu.Unlock()
		}
	}()
}

func stopSignal(c *Container) string {
	signal, _ := c.ExtraConfig["StopSignal"].(string)
	signal = strings.TrimPrefix(strings.ToUpper(signal), "SIG")
	if number, err := strconv.Atoi(signal); err == nil {
		return strconv.Itoa(number)
	}
	if number := unix.SignalNum("SIG" + signal); number > 0 {
		return strconv.Itoa(int(number))
	}
	return "15"
}

// stopLocked drops the lock while the process handles its signal and returns with it held.
func (e *Engine) stopLocked(c *Container, timeout string) {
	code := c.StopExitCode
	if c.State.Restarting {
		code = c.State.ExitCode
	} else {
		signal := stopSignal(c)
		e.emitLocked("kill", c.ID, "signal", signal)
		c.stopping = true
		if signal == "9" {
			code = 137
		} else if c.IgnoresStop {
			seconds, err := strconv.Atoi(timeout)
			if err != nil {
				seconds = 10
				if c.Config.StopTimeout != nil {
					seconds = *c.Config.StopTimeout
				}
			}
			done := c.runEnded
			e.mu.Unlock()
			if seconds < 0 {
				<-done.done
			} else {
				select {
				case <-done.done:
				case <-time.After(time.Duration(seconds) * time.Second):
				}
			}
			e.mu.Lock()
			if done != c.runEnded || !c.State.Running {
				return
			}
			e.emitLocked("kill", c.ID, "signal", "9")
			code = 137
		}
	}
	hook := e.exitLocked(c, code, manualStop)
	if hook != nil {
		e.mu.Unlock()
		hook(c)
		e.mu.Lock()
	}
}
