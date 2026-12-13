// Package fakedocker is an in-memory Docker Engine API on a unix socket. It
// implements the endpoints Ludock uses so tests and browser journeys can run
// the real binary without a daemon. Never point it at real game servers.
package fakedocker

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Crunging/Ludock/internal/docker"
)

type Container struct {
	docker.ContainerInspect
	CreateRequest docker.ContainerCreate
	// ExtraConfig holds configuration fields ContainerInspect doesn't model,
	// such as Cmd and Volumes; inspection reports them inside Config.
	ExtraConfig             map[string]any
	HostConfig              map[string]any
	Networks                map[string]docker.EndpointSettings
	ImageManifestDescriptor *docker.ManifestDescriptor
	Platform                string
	// Logs default to stdout. StderrLines identifies lines the process wrote to stderr.
	Logs        []string
	logTimes    []time.Time
	StderrLines map[int]bool
	Stats       docker.ContainerStats
	Stdin       []byte
	// Files are served by /archive: regular files by absolute path, and
	// symbolic links whose value starts with "->", such as "-> /etc".
	Files map[string]string
	// IgnoresStop is a game that never gets the stop signal, as under a
	// shell entrypoint: a stop waits its whole timeout and kills it, unless
	// the game exits on its own first (Exit).
	IgnoresStop  bool
	StopExitCode int
	// Probe runs the configured health command for a simulated process.
	Probe         func(context.Context) int
	cancelProbe   context.CancelFunc
	retry         *time.Timer
	backoff       time.Duration
	stopping      bool
	anonymous     map[string]bool
	networkConfig map[string]docker.EndpointSettings
	runEnded      *processRun
}

type processRun struct {
	done  chan struct{}
	lines int
}

type ExecHandler func(container *Container, cmd []string, stdin *bufio.Reader, stdout, stderr func([]byte)) int

type Engine struct {
	mu         sync.Mutex
	containers map[string]*Container
	order      []string
	volumes    map[string]docker.VolumeInspect
	images     map[string]string
	// imageConfigs are the container defaults of each image ID.
	imageConfigs map[string]map[string]any
	variants     map[string]map[docker.Platform]map[string]any
	digests      map[string]string
	repoDigests  map[string][]string
	// registry is the image ID each published tag points to; registryFail
	// is the status its registry lookups fail with.
	registry     map[string]string
	registryFail map[string]int
	// disks are the helper "space" results of host paths that journeys set,
	// or "" for a failed measurement.
	disks map[string]string
	// startAfter names, by restore helper step, the container to start
	// once that step has run.
	startAfter map[string]string
	execs      map[string]*exec
	events     []chan []byte
	// Exec runs the simulated process. Return CommandNotFound for an unknown executable.
	Exec ExecHandler
	// OnStart runs when a container starts, under no lock, e.g. to fill in
	// the logs a helper process would print; OnStop when one stops.
	OnStart func(c *Container)
	OnStop  func(c *Container)
	// Starts runs a helper container's process when it starts, by its
	// ludock.internal label, under no lock and before OnStart.
	Starts map[string]func(c *Container)
	// OnPull runs, under no lock, before an image pull answers.
	OnPull func(reference string)
	// AddGame adds a fake game server for POST /fake/game, or reports false
	// for a game it doesn't know.
	AddGame func(game, name string) bool
	// Attach runs a container's process on an attached stream, under no
	// lock; nil collects stdin in Container.Stdin.
	Attach     func(c *Container, stdin *bufio.Reader, stdout, stderr func([]byte))
	APIVersion string
	// MinAPIVersion is the oldest API version the engine still serves.
	MinAPIVersion string
	// HangExecStarts makes the next N exec starts accept the request and never
	// answer, as a stalled daemon can. The exec ends when the client hangs up.
	HangExecStarts int
	// FailExecStart reports whether Docker fails to run an exec of cmd once
	// its stream is open, as a daemon whose containerd times out does: Docker
	// ends the exec with code 128 without running it, then writes its error
	// on the stream's stdout.
	FailExecStart func(cmd []string) bool
	// ExitDelay records each exec's exit this long after its stream closes,
	// as Docker sometimes does.
	ExitDelay time.Duration
	// LoseUploads makes the next N file-helper uploads finish without their
	// output and then fail their exec inspection, as a daemon that loses the
	// result can.
	LoseUploads int
	// HangCreates makes the next N container creates make the container and
	// never answer, as a daemon whose response is lost can.
	HangCreates int
	// Hang, when it returns true for a request's "METHOD path", makes the
	// request do nothing and never answer, as a stalled daemon can.
	Hang func(request string) bool
	// Requests records "METHOD path" for each request.
	Requests []string
	// Intercept sees each Engine API request before it is served, under no
	// lock, and fails it with a status other than 0.
	Intercept func(r *http.Request) int
	// Creates records each container create body.
	Creates []docker.ContainerCreate
	// RegistryAuth records the X-Registry-Auth header of each registry lookup.
	RegistryAuth []string
	faults       []*fault
	// net/http leaves upgraded streams to their handlers, so track them
	// until the handler returns or the daemon disconnects.
	conns map[net.Conn]http.ConnState
	done  chan struct{}

	gameSockets     map[io.Closer]struct{}
	rconConnections atomic.Int64

	listener net.Listener
	server   *http.Server
	Socket   string
	ownedDir string
}

func Start(dir string) (*Engine, error) {
	socket := filepath.Join(dir, "docker.sock")
	ownedDir := ""
	// Linux unix socket paths max out at 108 bytes; fall back to /tmp when
	// TMPDIR produces a longer path so tests work in deep directories.
	if len(socket) > 100 {
		shortDir, err := os.MkdirTemp("/tmp", "ldk-")
		if err != nil {
			return nil, err
		}
		ownedDir = shortDir
		socket = filepath.Join(shortDir, "d.sock")
	}
	os.Remove(socket)
	engine, err := StartSocket(socket)
	if err != nil {
		if ownedDir != "" {
			os.RemoveAll(ownedDir)
		}
		return nil, err
	}
	engine.ownedDir = ownedDir
	return engine, nil
}

// StartSocket serves on the unix socket at path, which must not exist.
func StartSocket(socket string) (*Engine, error) {
	engine := &Engine{
		Socket: socket, APIVersion: "1.47", MinAPIVersion: "1.24",
		containers: map[string]*Container{}, volumes: map[string]docker.VolumeInspect{},
		images: map[string]string{}, imageConfigs: map[string]map[string]any{},
		variants: map[string]map[docker.Platform]map[string]any{}, digests: map[string]string{}, repoDigests: map[string][]string{},
		registry: map[string]string{}, registryFail: map[string]int{},
		disks: map[string]string{}, execs: map[string]*exec{},
		conns: map[net.Conn]http.ConnState{}, done: make(chan struct{}),
		gameSockets: map[io.Closer]struct{}{},
	}
	if err := engine.listen(); err != nil {
		return nil, err
	}
	return engine, nil
}

func (e *Engine) closed() bool {
	select {
	case <-e.done:
		return true
	default:
		return false
	}
}

func (e *Engine) listen() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed() {
		return net.ErrClosed
	}
	listener, err := net.Listen("unix", e.Socket)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: http.HandlerFunc(e.serve), ConnState: func(conn net.Conn, state http.ConnState) {
		e.mu.Lock()
		defer e.mu.Unlock()
		if state == http.StateClosed {
			delete(e.conns, conn)
			return
		}
		e.conns[conn] = state
	}}
	e.listener, e.server = listener, server
	go server.Serve(listener)
	return nil
}

func (e *Engine) stopDaemon() error {
	e.mu.Lock()
	for _, events := range e.events {
		close(events)
	}
	e.events = nil
	listener, server := e.listener, e.server
	e.mu.Unlock()

	// Refuse new requests before cutting streams. Serve may not have
	// registered the listener yet when a test closes a fresh engine.
	err := server.Close()
	listener.Close()
	e.mu.Lock()
	for conn := range e.conns {
		conn.Close()
	}
	e.mu.Unlock()
	if errors.Is(err, net.ErrClosed) { // Refuse already closed the listener.
		return nil
	}
	return err
}

func (e *Engine) Close() error {
	e.mu.Lock()
	if e.closed() {
		e.mu.Unlock()
		return nil
	}
	close(e.done)
	for _, c := range e.containers {
		c.cancelTimers()
	}
	sockets := e.gameSockets
	e.gameSockets = nil
	e.mu.Unlock()
	err := e.stopDaemon()
	for socket := range sockets {
		socket.Close()
	}
	if e.ownedDir != "" {
		os.RemoveAll(e.ownedDir)
	}
	return err
}

var idCounter atomic.Int64

func newID() string {
	return fmt.Sprintf("%064x", time.Now().UnixNano()+idCounter.Add(1))
}
