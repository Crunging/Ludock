package fakedocker_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Crunging/Ludock/internal/docker"
	"github.com/Crunging/Ludock/internal/docker/fakedocker"
)

func lifecycle(p *parity) {
	fields := map[string]any{"Labels": map[string]string{"ludock.internal": "console-helper", "ludock.operation": p.suffix}, "StopTimeout": 2,
		"HostConfig":   map[string]any{"Memory": 64 << 20, "PortBindings": map[string]any{"25565/tcp": []map[string]string{{"HostIp": "127.0.0.1", "HostPort": ""}}}},
		"ExposedPorts": map[string]any{"25565/tcp": map[string]any{}}}
	id := p.create("server", fields)
	other := p.create("unnamed", nil)
	p.line("unnamed: generated name present=%t", strings.TrimPrefix(p.inspect(other).Name, "/") != "")
	for _, x := range []struct{ label, name, image string }{{"name taken", p.name("server"), p.base}, {"missing image", p.name("never"), p.name("missing")}} {
		got, err := p.c.CreateContainer(p.ctx, docker.ContainerCreate{Name: x.name, Image: x.image, Labels: map[string]string{runLabel: p.suffix}})
		if got != "" {
			p.own("unexpected", got, err)
		}
		p.line("create %s: %s", x.label, outcome(err))
	}
	p.state("created", id)
	p.start(id)
	p.ready(id)
	p.state("started", id)
	c := p.inspect(id)
	p.line("inspect: same ID=%t name=%t image ID valid=%t image ref=%t labels=%t stdin=%t stdin once=%t TTY=%t timeout=%v",
		c.ID == id, c.Name == "/"+p.name("server"), sha.MatchString(c.Image), c.Config.Image == p.base, c.Config.Labels["ludock.operation"] == p.suffix, c.Config.OpenStdin, c.Config.StdinOnce, c.Config.Tty, optional(c.Config.StopTimeout))
	p.line("host: memory=%d privileged=%t auto remove=%t binds=%d mounts=%d volumes from=%d", c.Host.Memory, c.Host.Privileged, c.Host.AutoRemove, len(c.Host.Binds), len(c.Host.Mounts), len(c.Host.VolumesFrom))
	p.network("running", id)
	p.line("start already running: %s", outcome(p.c.Start(p.ctx, id)))
	for _, x := range []struct {
		name    string
		all     bool
		filters docker.Filters
	}{
		{"running", false, nil}, {"all", true, nil}, {"helper label", true, docker.Filters{"label": {"ludock.internal=console-helper"}}}, {"operation label", true, docker.Filters{"label": {"ludock.operation=" + p.suffix}}}} {
		list, err := p.c.ListContainers(p.ctx, x.all, x.filters)
		p.must(err)
		var rows []string
		for _, item := range list {
			role, own := p.ids[item.ID]
			if !own {
				continue
			}
			status := "missing"
			if item.Status != nil {
				status = summaryTime.ReplaceAllString(*item.Status, "<time>")
			}
			state := "missing"
			if item.State != nil {
				state = *item.State
			}
			rows = append(rows, fmt.Sprintf("%s name=%t image=%t label=%t created=%t state=%s status=%q mounts=%s", role, len(item.Names) == 1 && strings.TrimPrefix(item.Names[0], "/") != "", item.Image == p.base, item.Labels[runLabel] == p.suffix, item.Created > 0, state, status, p.mounts(item.Mounts)))
		}
		slices.Sort(rows)
		p.line("list %s: %s", x.name, strings.Join(rows, " | "))
	}
	one := 1
	p.line("restart running: %s", outcome(p.c.Restart(p.ctx, id, &one)))
	p.ready(id)
	p.state("after restart", id)
	p.line("stop running: %s", outcome(p.c.Stop(p.ctx, id, &one)))
	p.state("stopped", id)
	p.network("stopped", id)
	p.line("stop already stopped: %s", outcome(p.c.Stop(p.ctx, id, &one)))
	p.line("restart stopped: %s", outcome(p.c.Restart(p.ctx, id, &one)))
	p.ready(id)
	p.state("after stopped restart", id)
	p.line("update restart policy: %s", outcome(p.c.SetRestartPolicy(p.ctx, id, json.RawMessage(`{"Name":"on-failure","MaximumRetryCount":3}`))))
	spec, err := p.c.InspectSpec(p.ctx, id)
	p.must(err)
	var policy struct {
		Name              string
		MaximumRetryCount int
	}
	p.must(json.Unmarshal(spec.HostConfig["RestartPolicy"], &policy))
	p.line("restart policy: %s retries=%d", policy.Name, policy.MaximumRetryCount)
	p.line("rename: %s", outcome(p.c.Rename(p.ctx, id, p.name("renamed"))))
	renamed, err := p.c.Inspect(p.ctx, p.name("renamed"))
	p.line("inspect renamed: %s same ID=%t", outcome(err), err == nil && renamed.ID == id)
	p.line("rename to taken: %s", outcome(p.c.Rename(p.ctx, other, p.name("renamed"))))
	p.line("remove running: %s", outcome(p.c.Remove(p.ctx, id, false, false)))
	p.line("remove force: %s", outcome(p.c.Remove(p.ctx, id, true, true)))
	p.line("remove stopped: %s", outcome(p.c.Remove(p.ctx, other, false, true)))
	_, err = p.c.Inspect(p.ctx, id)
	p.line("inspect removed: %s", outcome(err))
	_, err = p.c.InspectSpec(p.ctx, id)
	p.line("inspect spec removed: %s", outcome(err))
	for _, x := range []struct {
		label string
		err   error
	}{{"start", p.c.Start(p.ctx, id)}, {"stop", p.c.Stop(p.ctx, id, &one)}, {"restart", p.c.Restart(p.ctx, id, &one)}, {"rename", p.c.Rename(p.ctx, id, p.name("gone"))}, {"policy", p.c.SetRestartPolicy(p.ctx, id, json.RawMessage(`{"Name":"no"}`))}, {"remove", p.c.Remove(p.ctx, id, true, true)}} {
		p.line("%s removed: %s", x.label, outcome(x.err))
	}
	_, err = p.c.Wait(p.ctx, id)
	p.line("wait removed: %s", outcome(err))
	_, err = p.c.Stats(p.ctx, id)
	p.line("stats removed: %s", outcome(err))
	_, err = p.c.ReadFile(p.ctx, id, "/tmp/ready", 32)
	p.line("read removed: %s", outcome(err))
	_, err = p.c.CreateExec(p.ctx, id, docker.ExecCreate{Cmd: []string{"true"}})
	p.line("exec removed: %s", outcome(err))
	logs, err := p.c.Logs(p.ctx, id, docker.LogsOptions{Stdout: true, Tail: 0})
	if logs != nil {
		logs.Close()
	}
	p.line("logs removed: %s", outcome(err))
	attach, err := p.c.Attach(p.ctx, id, docker.AttachOptions{Stream: true, Stdin: true})
	if attach != nil {
		attach.Close()
	}
	p.line("attach removed: %s", outcome(err))
	_, err = p.c.InspectExec(p.ctx, p.name("missing-exec"))
	p.line("inspect missing exec: %s", outcome(err))
	conn, err := p.c.StartExec(p.ctx, p.name("missing-exec"))
	if conn != nil {
		conn.Close()
	}
	p.line("start missing exec: %s", outcome(err))
}

var summaryTime = regexp.MustCompile(`\d{4}-\d\d-\d\dT\S+|(?i:(?:less than |about )?(?:\d+|a few|an?) (?:milliseconds?|seconds?|minutes?|hours?|days?)(?: ago)?)`)

func optional(n *int) string {
	if n == nil {
		return "absent"
	}
	return fmt.Sprint(*n)
}

func (p *parity) network(label, id string) {
	c := p.inspect(id)
	spec, err := p.c.InspectSpec(p.ctx, id)
	p.must(err)
	var ports, networks []string
	for port, bindings := range c.NetworkSettings.Ports {
		for _, b := range bindings {
			ports = append(ports, fmt.Sprintf("%s address=%t port=%t", port, b.HostIP != "", b.HostPort != ""))
		}
	}
	for name, n := range spec.NetworkSettings.Networks {
		networks = append(networks, fmt.Sprintf("%s IP=%t MAC=%t static=%t links=%d aliases=%d options=%d gateway priority=%d", name, n.IPAddress != "", n.MacAddress != "", n.IPAMConfig != nil, len(n.Links), len(n.Aliases), len(n.DriverOpts), n.GwPriority))
	}
	slices.Sort(ports)
	slices.Sort(networks)
	descriptor := "absent"
	if d := spec.ImageManifestDescriptor; d != nil {
		descriptor = fmt.Sprintf("valid=%t platform=%t", sha.MatchString(d.Digest), d.Platform != nil)
	}
	p.line("%s network: %v ports=%v configured=%d manifest=%s", label, networks, ports, len(c.Host.PortBindings["25565/tcp"]), descriptor)
}

func helpers(p *parity) {
	options := docker.ContainerCreate{Name: p.name("helper"), Image: p.base, Labels: map[string]string{runLabel: p.suffix, "ludock.internal": "mount-validator"}, Cmd: []string{"sh", "-c", idle}}
	created, err := p.c.CreateHelper(p.ctx, options)
	id := p.own("helper", created, err)
	spec, err := p.c.InspectSpec(p.ctx, id)
	p.must(err)
	var check docker.Healthcheck
	p.must(json.Unmarshal(spec.Config["Healthcheck"], &check))
	p.line("helper health check: %v", check.Test)
	p.start(id)
	p.line("remove helper: %s", outcome(p.c.RemoveHelper(p.ctx, id)))
	_, err = p.c.Inspect(p.ctx, id)
	p.line("inspect removed helper: %s", outcome(err))
	p.line("remove missing helper: %s", outcome(p.c.RemoveHelper(p.ctx, id)))
	options.Name = p.name("operation")
	created, err = p.c.CreateHelper(p.ctx, options)
	id = p.own("operation", created, err)
	removed := make(chan struct{})
	go func() { p.c.RemoveOperationHelper(id); close(removed) }()
	select {
	case <-removed:
	case <-p.ctx.Done():
		p.t.Fatal("operation helper cleanup exceeded deadline")
	}
	_, err = p.c.Inspect(p.ctx, id)
	p.line("inspect removed operation helper: %s", outcome(err))
	auto := p.create("auto-remove", map[string]any{"Cmd": []string{"sh", "-c", "exit 12"}, "HostConfig": map[string]any{"AutoRemove": true}, "Volumes": map[string]any{"/auto": map[string]any{}}})
	c := p.inspect(auto)
	p.line("automatic removal configured=%t", c.Host.AutoRemove)
	p.start(auto)
	until(p.ctx, 4*time.Second, func() bool { _, err = p.c.Inspect(p.ctx, auto); return docker.IsNotFound(err) })
	p.line("inspect after process exits: %s", outcome(err))
	for _, m := range c.Mounts {
		if m.Type == "volume" && m.Destination == "/auto" && m.Name != "" {
			_, err = p.c.InspectVolume(p.ctx, m.Name)
			p.line("inspect anonymous after automatic removal: %s", outcome(err))
			if err == nil {
				cleanup(p.t, func(ctx context.Context) error { return p.c.RemoveVolume(ctx, m.Name) })
			}
		}
	}
}

func volumes(p *parity) {
	name := p.name("data")
	_, err := p.c.InspectVolume(p.ctx, name)
	if !docker.IsNotFound(err) {
		p.t.Fatalf("new volume already used or unavailable: %v", err)
	}
	p.line("inspect missing: %s", outcome(err))
	v, err := p.c.CreateVolume(p.ctx, name)
	p.must(err)
	cleanup(p.t, func(ctx context.Context) error { return p.c.RemoveVolume(ctx, name) })
	show := func(label string, v *docker.VolumeInspect, err error) {
		p.line("%s: %s same name=%t driver=%s options=%v mountpoint=%t", label, outcome(err), v.Name == name, v.Driver, v.Options, v.Mountpoint != "")
	}
	show("create", v, nil)
	v, err = p.c.CreateVolume(p.ctx, name)
	show("create again", v, err)
	v, err = p.c.InspectVolume(p.ctx, name)
	show("inspect", v, err)
	all, err := p.c.ListVolumes(p.ctx)
	p.must(err)
	p.line("list contains volume=%t", slices.ContainsFunc(all, func(v docker.VolumeInspect) bool { return v.Name == name }))
	id := p.create("mounted", map[string]any{"Volumes": map[string]any{"/anon": map[string]any{}}, "HostConfig": map[string]any{"Mounts": []docker.MountSettings{{Source: name, Target: "/named", Type: "volume", ReadOnly: true}}}})
	c := p.inspect(id)
	p.line("mounted: %s configured=%d", p.mounts(c.Mounts), len(c.Host.Mounts))
	var anon string
	for _, m := range c.Mounts {
		if m.Destination == "/anon" && m.Type == "volume" {
			anon = m.Name
		}
	}
	p.line("anonymous name present=%t", anon != "")
	p.line("remove named in use: %s", outcome(p.c.RemoveVolume(p.ctx, name)))
	p.line("remove container with volumes: %s", outcome(p.c.Remove(p.ctx, id, false, true)))
	if anon != "" {
		_, err = p.c.InspectVolume(p.ctx, anon)
		p.line("inspect anonymous after remove: %s", outcome(err))
		cleanup(p.t, func(ctx context.Context) error { return p.c.RemoveVolume(ctx, anon) })
	}
	p.line("remove named: %s", outcome(p.c.RemoveVolume(p.ctx, name)))
	p.line("remove missing: %s", outcome(p.c.RemoveVolume(p.ctx, name)))
}

func signals(p *parity) {
	for _, x := range []struct {
		name, trap string
		exit       int
	}{{"ignores", "", 137}, {"handles", "exit 42", 42}} {
		id := p.create(x.name, map[string]any{"Cmd": []string{"sh", "-c", "trap '" + x.trap + "' TERM; echo ready; while :; do sleep 60 & wait; done"}})
		if p.fake != nil {
			p.fake.Update(id, func(c *fakedocker.Container) {
				c.IgnoresStop = x.name == "ignores"
				c.StopExitCode = x.exit
			})
		}
		p.start(id)
		p.ready(id)
		one := 1
		type waitResult struct {
			exit int
			err  error
		}
		wait := make(chan waitResult, 1)
		go func() { exit, err := p.c.Wait(p.ctx, id); wait <- waitResult{exit, err} }()
		p.line("%s TERM: stop=%s", x.name, outcome(p.c.Stop(p.ctx, id, &one)))
		result := <-wait
		p.line("wait: %s exit=%d", outcome(result.err), result.exit)
		p.state("after stop", id)
	}
}

// An external gate lets the test start the same process successfully after manually stopping its crash loop.
func (p *parity) crash(policy string) {
	dir := p.t.TempDir()
	p.must(os.Chmod(dir, 0755))
	path := filepath.Join(dir, "armed")
	p.must(os.WriteFile(path, nil, 0644))
	id := p.create("crasher", map[string]any{"Cmd": []string{"sh", "-c", "if [ -e /gate/armed ]; then exit 23; fi; " + idle},
		"HostConfig": map[string]any{"Binds": []string{dir + ":/gate:ro"}, "RestartPolicy": map[string]any{"Name": policy}}})
	if p.fake != nil {
		idleStart := p.fake.OnStart
		p.fake.OnStart = func(c *fakedocker.Container) {
			if c.ID == id {
				if _, err := os.Stat(path); err == nil {
					p.fake.Exit(c.ID, 23)
					return
				}
			}
			idleStart(c)
		}
		defer func() { p.fake.OnStart = idleStart }()
	}
	p.start(id)
	var seen *docker.ContainerInspect
	until(p.ctx, 6*time.Second, func() bool {
		c := p.inspect(id)
		seen = c
		return !c.State.Running || c.State.Restarting && c.RestartCount >= 4
	})
	p.showState("after spontaneous exit", seen)
	zero := 0
	p.line("stop: %s", outcome(p.c.Stop(p.ctx, id, &zero)))
	p.state("manually stopped", id)
	exit, err := p.c.Wait(p.ctx, id)
	p.line("wait: %s exit=%d", outcome(err), exit)
	p.must(os.Remove(path))
	p.start(id)
	p.ready(id)
	p.state("manual start", id)
}

func health(p *parity) {
	dir := p.t.TempDir()
	p.must(os.Chmod(dir, 0755))
	id := p.create("health", map[string]any{"HostConfig": map[string]any{"Binds": []string{dir + ":/gate:ro"}},
		"Healthcheck": map[string]any{"Test": []string{"CMD-SHELL", "while [ ! -e /gate/check ]; do sleep 0.1; done; test -e /gate/pass"}, "Interval": int64(time.Second), "Timeout": int64(10 * time.Second), "Retries": 1}})
	if p.fake != nil {
		p.fake.Update(id, func(c *fakedocker.Container) {
			c.Probe = func(ctx context.Context) int {
				if !until(ctx, 10*time.Second, func() bool { _, err := os.Stat(filepath.Join(dir, "check")); return err == nil }) {
					return 1
				}
				if _, err := os.Stat(filepath.Join(dir, "pass")); err != nil {
					return 1
				}
				return 0
			}
		})
	}
	p.start(id)
	observe := func(label, want string) {
		c := p.inspect(id)
		if want != "" {
			until(p.ctx, 4*time.Second, func() bool { c = p.inspect(id); return c.State.Health != nil && c.State.Health.Status == want })
		}
		h := c.State.Health
		if h == nil {
			p.line("%s: absent", label)
			return
		}
		last := "none"
		ordered := true
		prev, _ := time.Parse(time.RFC3339Nano, c.State.StartedAt)
		for _, log := range h.Log {
			at, err := time.Parse(time.RFC3339Nano, log.End)
			ordered = ordered && err == nil && !at.Before(prev)
			prev = at
			last = fmt.Sprintf("exit=%d end=%s", log.ExitCode, stamp(log.End))
		}
		p.line("%s: %s latest=%s ordered=%t", label, h.Status, last, ordered)
	}
	observe("before first probe", "")
	p.must(os.WriteFile(filepath.Join(dir, "pass"), nil, 0644))
	p.must(os.WriteFile(filepath.Join(dir, "check"), nil, 0644))
	observe("passing probe", "healthy")
	p.must(os.Remove(filepath.Join(dir, "pass")))
	observe("failing probe", "unhealthy")
}

type event struct {
	Type, Action string
	ID           *string `json:"id"`
	Time         int64
	Actor        struct {
		ID         string
		Attributes map[string]string
	}
}

func (p *parity) events(stream <-chan event) {
	// The marker's create is a stream barrier, including when a scenario emits no events.
	marker := p.create("event-barrier", nil)

	actions := map[string][]string{}
	last := map[string]int64{}
	for {
		var e event
		select {
		case next, ok := <-stream:
			if !ok {
				p.t.Fatal("event stream ended before marker")
			}
			e = next
		case <-p.ctx.Done():
			p.t.Fatal("event marker missing before deadline")
		}
		id := e.Actor.ID
		if id == "" && e.ID != nil {
			id = *e.ID
		}
		if id == marker && e.Action == "create" {
			break
		}
		if e.Type != "container" && (strings.Contains(id, p.suffix) || strings.Contains(e.Actor.Attributes["name"], p.suffix)) {
			p.line("event outside type=container: %s %s", e.Type, e.Action)
		}
		role, own := p.ids[id]
		if !own {
			continue
		}
		a := e.Actor.Attributes
		action := strings.ReplaceAll(e.Action, p.suffix, "<run>")
		if code := a["exitCode"]; code != "" {
			action += "(" + code + ")"
		}
		if sig := a["signal"]; sig != "" {
			action += "(signal " + sig + ")"
		}
		if a[runLabel] != p.suffix {
			action += "!run-label"
		}
		if a["ludock.internal"] != "" {
			action += "{" + a["ludock.internal"] + "}"
		}
		if e.Actor.ID != id {
			action += "!actor-id"
		}
		if e.ID != nil {
			*p.legacyID = true
			if *e.ID != id {
				action += "!legacy-id"
			}
		}
		if e.Time <= 0 || e.Time < last[role] {
			action += "!timestamp"
		}
		last[role] = e.Time
		if e.Type != "container" {
			action += "!type=" + e.Type
		}
		if role == "unnamed" && a["name"] == "" || role != "unnamed" && !strings.HasPrefix(a["name"], p.name("")) {
			action += "!name"
		}
		actions[role] = append(actions[role], action)
	}
	var roles []string
	for _, role := range p.ids {
		if role != "event-barrier" {
			roles = append(roles, role)
		}
	}
	slices.Sort(roles)
	if len(roles) == 0 {
		p.line("container events: none")
	}
	for _, role := range roles {
		seq := actions[role]
		if role == "crasher" {
			seq = foldRestarts(seq)
		}
		if role == "health" {
			seq = probeTransitions(seq)
		}
		if p.fake == nil {
			switch role {
			case "exec":
				orderCleanStops(seq, "")
			case "server":
				orderCleanStops(seq, "{console-helper}")
			}
		}
		p.line("events %s: %s", role, strings.Join(seq, " > "))
	}
}

// Docker can report a clean exit just before the stop event, including
// during a restart. Match the complete pair so any bad attributes still fail.
func orderCleanStops(seq []string, label string) {
	for i := 1; i < len(seq); i++ {
		if seq[i-1] == "die(0)"+label && seq[i] == "stop"+label {
			seq[i-1], seq[i] = seq[i], seq[i-1]
		}
	}
}

func foldRestarts(seq []string) []string {
	var result []string
	for len(seq) > 0 {
		if len(seq) >= 4 && strings.HasPrefix(seq[0], "start") && strings.HasPrefix(seq[1], "die") && slices.Equal(seq[:2], seq[2:4]) {
			cycle := seq[:2]
			for len(seq) >= 2 && slices.Equal(cycle, seq[:2]) {
				seq = seq[2:]
			}
			result = append(result, cycle[0], cycle[1]+" [repeated]")
			continue
		}
		result = append(result, seq[0])
		seq = seq[1:]
	}
	return result
}

// Keep the probe that caused each transition. Identical probes may finish again
// before inspect observes healthy, or start again after it observes unhealthy.
func probeTransitions(seq []string) []string {
	healthy := slices.Index(seq, "health_status: healthy")
	if healthy < 3 || !isProbe(seq[healthy-3:healthy], "0") {
		return seq
	}
	probe := seq[healthy-3 : healthy]
	rest := seq[healthy+1:]
	for len(rest) >= 3 && slices.Equal(rest[:3], probe) {
		rest = rest[3:]
	}
	result := append(slices.Clone(seq[:healthy+1]), rest...)
	unhealthy := slices.Index(result, "health_status: unhealthy")
	if unhealthy < 3 || !isProbe(result[unhealthy-3:unhealthy], "1") {
		return result
	}
	probe = result[unhealthy-3 : unhealthy]
	rest = result[unhealthy+1:]
	for len(rest) >= 3 && slices.Equal(rest[:3], probe) {
		rest = rest[3:]
	}
	if len(rest) < 3 && slices.Equal(rest, probe[:len(rest)]) {
		return result[:unhealthy+1]
	}
	return result
}

func isProbe(seq []string, code string) bool {
	cmd, ok := strings.CutPrefix(seq[0], "exec_create: ")
	return ok && seq[1] == "exec_start: "+cmd && seq[2] == "exec_die("+code+")"
}
