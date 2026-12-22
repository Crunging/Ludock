package fakedocker

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Crunging/Ludock/internal/docker"
)

func (e *Engine) list(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	defer e.mu.Unlock()
	all := r.URL.Query().Get("all") == "true"
	var filters docker.Filters
	if raw := r.URL.Query().Get("filters"); raw != "" && json.Unmarshal([]byte(raw), &filters) != nil {
		fail(w, 400)
		return
	}
	result := []docker.ContainerSummary{}
	for _, id := range e.order {
		c := e.containers[id]
		if (!all && !c.State.Running) || !matchesLabels(c.Config.Labels, filters["label"]) {
			continue
		}
		state, status := c.State.Status, c.status()
		// Like Docker, a container whose tag now points to another image, such
		// as after a pull, is listed by its own image's ID.
		image := c.Config.Image
		if local, ok := e.images[image]; ok && local != c.Image {
			image = c.Image
		}
		created, _ := time.Parse(time.RFC3339Nano, c.Created)
		result = append(result, docker.ContainerSummary{ID: id, Names: []string{c.Name}, Image: image,
			Labels: c.Config.Labels, State: &state, Status: &status, Created: created.Unix(), Mounts: c.Mounts})
	}
	writeJSON(w, 200, result)
}

func matchesLabels(labels map[string]string, filters []string) bool {
	for _, f := range filters {
		key, want, check := strings.Cut(f, "=")
		if got, ok := labels[key]; !ok || check && got != want {
			return false
		}
	}
	return true
}

func (c *Container) status() string {
	age := func(stamp string) string {
		t, _ := time.Parse(time.RFC3339Nano, stamp)
		seconds := int(time.Since(t).Seconds())
		switch {
		case seconds < 1:
			return "Less than a second"
		case seconds == 1:
			return "1 second"
		case seconds < 60:
			return fmt.Sprintf("%d seconds", seconds)
		case seconds < 120:
			return "About a minute"
		case seconds < 3600:
			return fmt.Sprintf("%d minutes", seconds/60)
		case seconds < 7200:
			return "About an hour"
		case seconds < 86400:
			return fmt.Sprintf("%d hours", seconds/3600)
		default:
			return fmt.Sprintf("%d days", seconds/86400)
		}
	}
	switch c.State.Status {
	case "running", "paused":
		status := "Up " + age(c.State.StartedAt)
		if c.State.Paused {
			return status + " (Paused)"
		}
		if h := c.State.Health; h != nil {
			if h.Status == "starting" {
				return status + " (health: starting)"
			}
			return status + " (" + h.Status + ")"
		}
		return status
	case "exited":
		return fmt.Sprintf("Exited (%d) %s ago", c.State.ExitCode, age(c.State.FinishedAt))
	case "restarting":
		return fmt.Sprintf("Restarting (%d) %s ago", c.State.ExitCode, age(c.State.FinishedAt))
	case "created":
		return "Created"
	default:
		return c.State.Status
	}
}

func (e *Engine) create(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body docker.ContainerCreate
	var fields map[string]any
	if json.Unmarshal(raw, &body) != nil || json.Unmarshal(raw, &fields) != nil {
		fail(w, 400)
		return
	}
	name := r.URL.Query().Get("name")
	e.mu.Lock()
	imageID, known := e.images[body.Image]
	platform := e.defaultPlatformLocked(imageID)
	if requested := r.URL.Query().Get("platform"); requested != "" {
		platform = parsePlatform(requested)
	}
	defaults, available := e.configLocked(imageID, platform)
	taken := name != "" && e.find(name) != nil
	e.Creates = append(e.Creates, body)
	if !known || !available {
		e.mu.Unlock()
		fail(w, 404)
		return
	}
	if taken {
		e.mu.Unlock()
		fail(w, 409)
		return
	}
	host, _ := fields["HostConfig"].(map[string]any)
	var networking struct {
		EndpointsConfig map[string]docker.EndpointSettings
	}
	if encoded, err := json.Marshal(fields["NetworkingConfig"]); err == nil {
		json.Unmarshal(encoded, &networking)
	}
	delete(fields, "HostConfig")
	delete(fields, "NetworkingConfig")
	config := mergeDefaults(fields, defaults)
	var labels map[string]string
	var env []string
	remarshal(config["Labels"], &labels)
	remarshal(config["Env"], &env)
	id := e.addLocked(GameOptions{Name: name, Image: body.Image, Labels: labels, Env: env}, imageID)
	c := e.containers[id]
	c.Config.OpenStdin, c.Config.StdinOnce, c.Config.Tty = body.OpenStdin, body.StdinOnce, body.Tty
	remarshal(config["StopTimeout"], &c.Config.StopTimeout)
	c.CreateRequest, c.ExtraConfig, c.HostConfig = body, config, host
	remarshal(host, &c.Host)
	if networking.EndpointsConfig != nil {
		c.Networks = networking.EndpointsConfig
	} else if mode, _ := host["NetworkMode"].(string); mode != "" && mode != "default" {
		c.Networks = map[string]docker.EndpointSettings{mode: {}}
	}
	c.networkConfig = maps.Clone(c.Networks)
	c.Platform = r.URL.Query().Get("platform")
	c.ImageManifestDescriptor = descriptor(imageID, platform)
	c.Mounts, c.anonymous = e.mountsOf(body, config)
	c.State.Status, c.State.StartedAt = "created", "0001-01-01T00:00:00Z"
	hang := e.HangCreates > 0
	if hang {
		e.HangCreates--
	}
	e.mu.Unlock()
	if hang {
		<-r.Context().Done()
		return
	}
	writeJSON(w, 201, map[string]string{"Id": id})
}

func remarshal(value, target any) {
	if encoded, err := json.Marshal(value); err == nil {
		json.Unmarshal(encoded, target)
	}
}

// mergeDefaults applies an image's defaults to a create request as Docker
// does.
func mergeDefaults(config, image map[string]any) map[string]any {
	result := map[string]any{}
	for key, value := range config {
		result[key] = value
	}
	set := func(key string) bool {
		value, ok := result[key]
		if !ok || value == nil || value == "" {
			return false
		}
		if list, isList := value.([]any); isList {
			return len(list) > 0
		}
		return true
	}
	if !set("Entrypoint") && !set("Cmd") {
		result["Cmd"] = image["Cmd"]
	}
	for _, key := range []string{"Entrypoint", "WorkingDir", "User", "StopSignal", "Healthcheck"} {
		if !set(key) && image[key] != nil {
			result[key] = image[key]
		}
	}
	var env, imageEnv []string
	remarshal(result["Env"], &env)
	remarshal(image["Env"], &imageEnv)
	merged := slices.Clone(env)
	for _, entry := range imageEnv {
		key, _, _ := strings.Cut(entry, "=")
		if !slices.ContainsFunc(env, func(own string) bool { return strings.HasPrefix(own, key+"=") || own == key }) {
			merged = append(merged, entry)
		}
	}
	result["Env"] = merged
	for _, key := range []string{"Labels", "Volumes", "ExposedPorts"} {
		union := map[string]any{}
		imageValues, _ := image[key].(map[string]any)
		ownValues, _ := result[key].(map[string]any)
		for name, value := range imageValues {
			union[name] = value
		}
		for name, value := range ownValues {
			union[name] = value
		}
		result[key] = union
	}
	return result
}

func (c *Container) inspection() map[string]any {
	var result map[string]any
	remarshal(c.ContainerInspect, &result)
	config, _ := result["Config"].(map[string]any)
	for key, value := range c.ExtraConfig {
		if _, modeled := config[key]; !modeled {
			config[key] = value
		}
	}
	host := c.HostConfig
	if host == nil {
		// Docker reports the binds that made a container's bind and named
		// volume mounts.
		binds := []string{}
		for _, mount := range c.Mounts {
			source := mount.Source
			if mount.Type == "volume" {
				source = mount.Name
			}
			bind := source + ":" + mount.Destination
			if !mount.RW {
				bind += ":ro"
			}
			binds = append(binds, bind)
		}
		host = map[string]any{"NetworkMode": "bridge", "Binds": binds, "PortBindings": c.Host.PortBindings}
	}
	host = maps.Clone(host)
	if c.Host.Memory > 0 {
		host["Memory"] = c.Host.Memory
	}
	if c.Host.Privileged {
		host["Privileged"] = true
	}
	result["HostConfig"] = host
	if settings, ok := result["NetworkSettings"].(map[string]any); ok {
		settings["Networks"] = c.Networks
	}
	if c.ImageManifestDescriptor != nil {
		result["ImageManifestDescriptor"] = c.ImageManifestDescriptor
	}
	return result
}

func (e *Engine) containerRequest(w http.ResponseWriter, r *http.Request, reference, action string) {
	e.mu.Lock()
	c := e.find(reference)
	if c == nil {
		e.mu.Unlock()
		fail(w, 404)
		return
	}
	id := c.ID

	switch {
	case action == "/json" && r.Method == "GET":
		writeJSON(w, 200, c.inspection())
		e.mu.Unlock()
	case action == "/update" && r.Method == "POST":
		if c.State.Status == "dead" {
			e.mu.Unlock()
			fail(w, 409)
			return
		}
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		if c.HostConfig == nil {
			c.HostConfig = c.inspection()["HostConfig"].(map[string]any)
		}
		if policy, ok := body["RestartPolicy"]; ok {
			c.HostConfig["RestartPolicy"] = policy
		}
		e.emitLocked("update", id)
		e.mu.Unlock()
		writeJSON(w, 200, map[string]any{"Warnings": []string{}})
	case action == "/rename" && r.Method == "POST":
		name := r.URL.Query().Get("name")
		if other := e.find(name); other != nil && other != c {
			e.mu.Unlock()
			fail(w, 409)
			return
		}
		c.Name = "/" + name
		e.emitLocked("rename", id)
		e.mu.Unlock()
		w.WriteHeader(204)
	case action == "/start" && r.Method == "POST":
		if c.State.Running {
			e.mu.Unlock()
			w.WriteHeader(304)
			return
		}
		start := e.startLocked(c, true)
		e.mu.Unlock()
		start()
		w.WriteHeader(204)
	case action == "/stop" && r.Method == "POST":
		if !c.State.Running {
			e.mu.Unlock()
			w.WriteHeader(304)
			return
		}
		e.stopLocked(c, r.URL.Query().Get("t"))
		e.mu.Unlock()
		w.WriteHeader(204)
	case action == "/restart" && r.Method == "POST":
		if c.State.Running {
			e.stopLocked(c, r.URL.Query().Get("t"))
		}
		if e.containers[id] != c {
			e.mu.Unlock()
			fail(w, 404)
			return
		}
		start := e.startLocked(c, true)
		e.emitLocked("restart", id)
		e.mu.Unlock()
		start()
		w.WriteHeader(204)
	case action == "/wait" && r.Method == "POST":
		e.mu.Unlock()
		for {
			e.mu.Lock()
			done := e.containers[id] != c || !c.State.Running
			code := c.State.ExitCode
			e.mu.Unlock()
			if done {
				writeJSON(w, 200, map[string]int{"StatusCode": code})
				return
			}
			select {
			case <-r.Context().Done():
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	case action == "/stats":
		stats := c.stats()
		e.mu.Unlock()
		writeJSON(w, 200, stats)
	case action == "/logs":
		e.logsLocked(w, r, c)
	case action == "/exec" && r.Method == "POST":
		if !c.State.Running || c.State.Paused || c.State.Restarting {
			e.mu.Unlock()
			fail(w, 409)
			return
		}
		var options docker.ExecCreate
		json.NewDecoder(r.Body).Decode(&options)
		if len(options.Cmd) == 0 {
			e.mu.Unlock()
			fail(w, 400)
			return
		}
		execID := newID()
		e.execEventLocked("exec_create", id, execID, options.Cmd)
		e.execs[execID] = &exec{container: id, options: options}
		e.mu.Unlock()
		writeJSON(w, 201, map[string]string{"Id": execID})
	case action == "/archive" && r.Method == "GET":
		e.archiveLocked(w, r, c)
	case action == "/attach" && r.Method == "POST":
		e.emitLocked("attach", id)
		tty := c.Config.Tty
		attach := e.Attach
		e.mu.Unlock()
		if attach != nil {
			e.hijack(w, r, func(conn net.Conn, reader *bufio.Reader) {
				q := r.URL.Query()
				write := func(channel byte) func([]byte) {
					return func(data []byte) {
						if selectedStream(tty, channel, q.Get("stdout") == "true", q.Get("stderr") == "true") {
							conn.Write(streamBytes(tty, tty, channel, data))
						}
					}
				}
				attach(c, reader, write(1), write(2))
				// A helper's process has ended; a game outlives whoever attached.
				e.mu.Lock()
				var hook func(*Container)
				if c.Host.AutoRemove && c.State.Running && e.containers[id] == c {
					hook = e.exitLocked(c, 0, processExit)
				}
				e.mu.Unlock()
				if hook != nil {
					hook(c)
				}
			})
			return
		}
		e.hijack(w, r, func(conn net.Conn, reader *bufio.Reader) {
			data, _ := io.ReadAll(reader)
			e.mu.Lock()
			if current := e.containers[id]; current != nil {
				current.Stdin = append(current.Stdin, data...)
			}
			e.mu.Unlock()
		})
	case action == "" && r.Method == "DELETE":
		if c.State.Running && r.URL.Query().Get("force") != "true" {
			e.mu.Unlock()
			fail(w, 409)
			return
		}
		var hook func(*Container)
		if c.State.Running {
			code := c.State.ExitCode
			if !c.State.Restarting {
				e.emitLocked("kill", id, "signal", "9")
				code = 137
			}
			hook = e.exitLocked(c, code, forceRemove)
		}
		if r.URL.Query().Get("v") == "true" || c.Host.AutoRemove {
			e.removeVolumesLocked(c)
		} else {
			e.removeLocked(id)
		}
		e.mu.Unlock()
		if hook != nil {
			hook(c)
		}
		w.WriteHeader(204)
	default:
		e.mu.Unlock()
		fail(w, 404)
	}
}

// mountsOf lists the mounts Docker would report for a created container:
// its mounts and binds, and an anonymous volume for each other declared
// volume.
func (e *Engine) mountsOf(body docker.ContainerCreate, config map[string]any) ([]docker.MountPoint, map[string]bool) {
	anonymous := map[string]bool{}
	var mounts []docker.MountPoint
	mounted := map[string]bool{}
	if body.HostConfig != nil {
		for _, mount := range body.HostConfig.Mounts {
			m := docker.MountPoint{Type: mount.Type, Source: mount.Source, Destination: mount.Target, RW: !mount.ReadOnly}
			if m.Type == "volume" {
				name := m.Source
				if name == "" {
					name = newID()
					anonymous[name] = true
				}
				v := e.addVolumeLocked(name)
				m.Name, m.Source = v.Name, v.Mountpoint
			}
			mounts = append(mounts, m)
			mounted[mount.Target] = true
		}
		for _, bind := range body.HostConfig.Binds {
			parts := strings.Split(bind, ":")
			if len(parts) < 2 {
				// Docker omits the volume name for a destination-only bind.
				info := e.addVolumeLocked(newID())
				anonymous[info.Name] = true
				mounts = append(mounts, docker.MountPoint{Type: "volume", Source: info.Mountpoint, Destination: parts[0], RW: true})
				mounted[parts[0]] = true
				continue
			}
			mount := docker.MountPoint{Type: "bind", Source: parts[0], Destination: parts[1], RW: !slices.Contains(parts[2:], "ro")}
			if !strings.HasPrefix(parts[0], "/") {
				mount.Type, mount.Name, mount.Source = "volume", parts[0], e.addVolumeLocked(parts[0]).Mountpoint
			}
			mounts = append(mounts, mount)
			mounted[parts[1]] = true
		}
	}
	volumes, _ := config["Volumes"].(map[string]any)
	destinations := slices.Sorted(maps.Keys(volumes))
	for _, destination := range destinations {
		if mounted[destination] {
			continue
		}
		info := e.addVolumeLocked(newID())
		anonymous[info.Name] = true
		mounts = append(mounts, docker.MountPoint{Type: "volume", Source: info.Mountpoint, Destination: destination, RW: true, Name: info.Name})
	}
	return mounts, anonymous
}

// HelperLogging maps each kind of helper created (its ludock.internal
// label) to the logging driver it asked for, "" for Docker's default.
func (e *Engine) HelperLogging() map[string]string {
	e.mu.Lock()
	defer e.mu.Unlock()
	kinds := map[string]string{}
	for _, body := range e.Creates {
		if kind := body.Labels["ludock.internal"]; kind != "" {
			driver := ""
			if body.HostConfig != nil && body.HostConfig.LogConfig != nil {
				driver = body.HostConfig.LogConfig.Type
			}
			kinds[kind] = driver
		}
	}
	return kinds
}

func (e *Engine) addVolume(name string) docker.VolumeInspect {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.addVolumeLocked(name)
}

func (e *Engine) addVolumeLocked(name string) docker.VolumeInspect {
	if name == "" {
		name = newID()
	}
	if info, ok := e.volumes[name]; ok {
		return info
	}
	info := docker.VolumeInspect{Name: name, Driver: "local", Mountpoint: "/var/lib/docker/volumes/" + name + "/_data"}
	e.volumes[name] = info
	return info
}

func (c *Container) stats() docker.ContainerStats {
	stats := c.Stats
	if !c.State.Running || c.State.Restarting {
		return docker.ContainerStats{}
	}
	if stats.CPUStats.OnlineCPUs == 0 {
		started, _ := time.Parse(time.RFC3339Nano, c.State.StartedAt)
		elapsed := max(1, float64(time.Since(started)))
		stats.PreCPUStats.CPUUsage.TotalUsage, stats.PreCPUStats.SystemCPUUsage = elapsed/8, elapsed*2
		stats.CPUStats.CPUUsage.TotalUsage, stats.CPUStats.SystemCPUUsage, stats.CPUStats.OnlineCPUs = (elapsed+1e9)/8, (elapsed+1e9)*2, 2
	}
	if stats.MemoryStats.Limit == 0 {
		stats.MemoryStats.Limit = float64(c.Host.Memory)
		if stats.MemoryStats.Limit == 0 {
			stats.MemoryStats.Limit = 4 << 30
		}
		stats.MemoryStats.Usage = min(16<<20, stats.MemoryStats.Limit/2)
		stats.MemoryStats.Stats = map[string]float64{"inactive_file": stats.MemoryStats.Usage / 8}
	}
	return stats
}
