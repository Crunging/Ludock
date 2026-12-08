package fakedocker

import (
	"maps"
	"net/url"

	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Crunging/Ludock/internal/docker"
)

type GameOptions struct {
	ID, Name, Image string
	Labels          map[string]string
	Env             []string
	Running         bool
	Mounts          []docker.MountPoint
	Ports           map[string][]docker.PortBinding
	// OpenStdin is stdin_open: true.
	OpenStdin bool
}

func (e *Engine) AddContainer(options GameOptions) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	image := e.images[options.Image]
	if image == "" {
		image = "sha256:" + strings.Repeat("0", 64)
	}
	e.seedImageLocked(options.Image, image)
	return e.addLocked(options, image)
}

func (e *Engine) addLocked(options GameOptions, image string) string {
	id := options.ID
	if id == "" {
		id = newID()
	}
	if options.Name == "" {
		options.Name = "container_" + id[max(0, len(id)-12):]
	}
	status := "exited"
	if options.Running {
		status = "running"
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	labels := options.Labels
	if labels == nil {
		labels = map[string]string{}
	}
	container := &Container{ContainerInspect: docker.ContainerInspect{
		ID: id, Image: image, Name: "/" + options.Name, Created: now,
		Config: docker.ContainerConfig{Image: options.Image, Labels: labels, Env: options.Env, OpenStdin: options.OpenStdin},
		State: docker.ContainerState{Status: status, Running: options.Running, StartedAt: now,
			FinishedAt: "0001-01-01T00:00:00Z"},
		Mounts: options.Mounts, NetworkSettings: docker.NetworkSettings{Ports: options.Ports},
	}}
	container.Host.PortBindings = options.Ports
	container.Networks = map[string]docker.EndpointSettings{"bridge": {}}
	container.ImageManifestDescriptor = descriptor(container.Image, nativePlatform)
	if options.Running {
		container.runEnded = &processRun{done: make(chan struct{})}
		container.connectNetwork()
	} else {
		container.NetworkSettings.Ports = nil
	}
	e.containers[id] = container
	e.order = append(e.order, id)
	e.emitLocked("create", id)
	return id
}

// Update changes a container under the engine lock.
func (e *Engine) Update(id string, change func(*Container)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if container := e.containers[id]; container != nil {
		health := container.State.Health
		image := container.Image
		change(container)
		container.dateLogs()
		if container.State.Running && !container.State.Restarting && container.runEnded == nil {
			container.runEnded = &processRun{done: make(chan struct{})}
		}
		if !container.State.Running || container.State.Restarting {
			container.endRun()
			if container.cancelProbe != nil {
				container.cancelProbe()
				container.cancelProbe = nil
			}
		}
		if image != container.Image {
			e.seedImageLocked(container.Config.Image, container.Image)
		}
		if image != container.Image && container.ImageManifestDescriptor != nil && container.ImageManifestDescriptor.Digest == descriptor(image, nativePlatform).Digest {
			container.ImageManifestDescriptor = descriptor(container.Image, nativePlatform)
		}
		if container.State.Running && !container.State.Restarting && container.State.Health == nil && container.ExtraConfig["Healthcheck"] != nil && container.cancelProbe == nil {
			e.startHealthLocked(container)
			// A container put into its running state was not just started:
			// its check passed long ago.
			if container.State.Health != nil {
				container.State.Health = &docker.HealthState{Status: "healthy",
					Log: []docker.HealthResult{{End: time.Now().UTC().Format(time.RFC3339Nano)}}}
			}
		} else if health != container.State.Health && container.cancelProbe != nil {
			container.cancelProbe()
			container.cancelProbe = nil
		}
	}
}

// Container returns a copy of a container's inspection.
func (e *Engine) Container(reference string) *docker.ContainerInspect {
	e.mu.Lock()
	defer e.mu.Unlock()
	if container := e.find(reference); container != nil {
		copy := container.ContainerInspect
		return &copy
	}
	return nil
}

func (e *Engine) RemoveContainer(id string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.removeLocked(id)
}

// Exit ends a running container's process with code, as a game that quits
// on its own command.
func (e *Engine) Exit(id string, code int) {
	e.mu.Lock()
	c := e.containers[id]
	if c == nil || !c.State.Running || c.State.Restarting {
		e.mu.Unlock()
		return
	}
	cause := processExit
	if c.stopping {
		cause = manualStop
	}
	hook := e.exitLocked(c, code, cause)
	e.mu.Unlock()
	if hook != nil {
		hook(c)
	}
}

// CrashLoop shows a container as Docker does between the restarts of a
// game that keeps exiting under its restart policy, until it is stopped:
// still running to the Engine API, with the last run's start time. run
// shows it during one of the loop's brief runs instead.
func (e *Engine) CrashLoop(id string, run bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if c := e.containers[id]; c != nil {
		if run {
			if c.RestartCount == 0 {
				c.RestartCount++
			}
			e.startLocked(c, false)
			// Hold this run before its first probe, as the control holds the gap between runs.
			c.cancelTimers()
		} else {
			e.exitLocked(c, 1, heldRestart)
		}
	}
}

func (e *Engine) volumeUsedLocked(name string) bool {
	for _, c := range e.containers {
		for _, m := range c.Mounts {
			if m.Type == "volume" && (m.Name == name || c.anonymous[name] && m.Source == e.volumes[name].Mountpoint) {
				return true
			}
		}
	}
	return false
}

func (e *Engine) removeVolumesLocked(c *Container) {
	e.removeLocked(c.ID)
	for name := range c.anonymous {
		if !e.volumeUsedLocked(name) {
			delete(e.volumes, name)
		}
	}
}

func (e *Engine) removeLocked(id string) {
	// The event carries the labels, so it is built before the container goes;
	// subscribers act on it only after the lock is released.
	if c := e.containers[id]; c != nil {
		c.cancelTimers()
		c.endRun()
	}
	e.emitLocked("destroy", id)
	delete(e.containers, id)
	for index, existing := range e.order {
		if existing == id {
			e.order = append(e.order[:index], e.order[index+1:]...)
			break
		}
	}
}

// Recreate applies the /fake/recreate control to a container and returns
// its new ID, or "" when there is no such container.
func (e *Engine) Recreate(reference string, query url.Values) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	c := e.find(reference)
	if c == nil {
		return ""
	}
	replacement := e.recreateLocked(c, query.Get("image"), query["env"], query["label"], query["mount"])
	if name := query.Get("name"); name != "" {
		e.containers[replacement].Name = "/" + name
	}
	if hosts := query["host"]; len(hosts) > 0 {
		recreated := e.containers[replacement]
		if recreated.HostConfig == nil {
			recreated.HostConfig = recreated.inspection()["HostConfig"].(map[string]any)
		}
		recreated.HostConfig = maps.Clone(recreated.HostConfig)
		for _, entry := range hosts {
			if key, value, set := strings.Cut(entry, "="); set {
				recreated.HostConfig[key] = value
			} else {
				delete(recreated.HostConfig, key)
			}
		}
	}
	return replacement
}

func (e *Engine) recreateLocked(c *Container, image string, env, labels, mounts []string) string {
	replacement := *c
	replacement.ID = newID()
	replacement.Mounts = slices.Clone(c.Mounts)
	for _, entry := range mounts {
		destination, source, _ := strings.Cut(entry, "=")
		for index := range replacement.Mounts {
			if mount := &replacement.Mounts[index]; mount.Type == "bind" && mount.Destination == destination {
				mount.Source = source
			}
		}
	}
	if image != "" {
		replacement.Config.Image = image
		e.seedImageLocked(image, replacement.Image)
	}
	replacement.Config.Env = slices.Clone(c.Config.Env)
	for _, entry := range env {
		key, _, set := strings.Cut(entry, "=")
		replacement.Config.Env = slices.DeleteFunc(replacement.Config.Env, func(existing string) bool { return strings.HasPrefix(existing, key+"=") })
		if set {
			replacement.Config.Env = append(replacement.Config.Env, entry)
		}
	}
	replacement.Config.Labels = maps.Clone(c.Config.Labels)
	for _, entry := range labels {
		if key, value, set := strings.Cut(entry, "="); set {
			replacement.Config.Labels[key] = value
		} else {
			delete(replacement.Config.Labels, key)
		}
	}
	index := slices.Index(e.order, c.ID)
	e.removeLocked(c.ID)
	replacement.retry, replacement.cancelProbe, replacement.runEnded = nil, nil, nil
	if replacement.State.Running {
		replacement.runEnded = &processRun{done: make(chan struct{})}
	}
	e.containers[replacement.ID] = &replacement
	if c.State.Running && !c.State.Restarting && replacement.ExtraConfig["Healthcheck"] != nil {
		e.startHealthLocked(&replacement)
	}
	e.order = slices.Insert(e.order, index, replacement.ID)
	e.emitLocked("create", replacement.ID)
	return replacement.ID
}

func (e *Engine) find(reference string) *Container {
	if c := e.containers[reference]; c != nil {
		return c
	}
	for id, c := range e.containers {
		if strings.HasPrefix(id, reference) || strings.TrimPrefix(c.Name, "/") == reference {
			return c
		}
	}
	return nil
}

func (e *Engine) SortedIDs() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	ids := append([]string(nil), e.order...)
	sort.Strings(ids)
	return ids
}
