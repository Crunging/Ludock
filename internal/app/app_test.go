package app

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Crunging/Ludock/internal/config"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/db/dbtest"
	"github.com/Crunging/Ludock/internal/docker"
	"github.com/Crunging/Ludock/internal/docker/fakedocker"
	"github.com/Crunging/Ludock/internal/events"
	"github.com/Crunging/Ludock/internal/locks"
	"github.com/Crunging/Ludock/internal/logging"
)

func testApp(t *testing.T) (*App, *fakedocker.Engine) {
	t.Helper()
	engine, err := fakedocker.Start(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { engine.Close() })
	return New(config.Config{DockerSocket: engine.Socket}, dbtest.Open(t), nil), engine
}

// Monitoring and schedules need a new discovery even if a page just opened.
func TestTickDiscoversAfterARecentRead(t *testing.T) {
	t.Parallel()
	a, engine := testApp(t)
	engine.AddContainer(fakedocker.GameOptions{Name: "mc", Image: "itzg/minecraft-server", Running: true})
	listings := func() int {
		n := 0
		for _, request := range engine.Requests {
			if strings.Contains(request, "/containers/json") {
				n++
			}
		}
		return n
	}
	if _, err := a.Servers.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	before := listings()
	a.Tick(context.Background())
	a.background.Wait()
	if listings() == before {
		t.Fatal("the tick reused a page read's discovery")
	}
}

// With the status query off, the only way to count players is to ask the console.
func addConsoleGame(t *testing.T, engine *fakedocker.Engine, name string, onList func()) string {
	t.Helper()
	port, err := fakedocker.ServeRCON("secret", func(string) string {
		onList()
		return "There are 0 of a max of 10 players online:"
	})
	if err != nil {
		t.Fatal(err)
	}
	return engine.AddContainer(fakedocker.GameOptions{Name: name, Image: "itzg/minecraft-server", Running: true,
		Labels: map[string]string{"ludock.console.host": "127.0.0.1", "ludock.query": "disabled"},
		Env:    []string{"RCON_PORT=" + strconv.Itoa(port), "RCON_PASSWORD=secret"}})
}

func TestTickReadsPlayersOnlyWhileWatched(t *testing.T) {
	t.Parallel()
	a, engine := testApp(t)
	var readings atomic.Int32
	addConsoleGame(t, engine, "mc", func() { readings.Add(1) })
	a.Tick(context.Background())
	a.background.Wait()
	if readings.Load() != 0 {
		t.Fatal("read players with nobody watching")
	}
	unsubscribe := a.Events.Subscribe(&events.Subscriber{Validate: func(context.Context) *db.SessionUser { return nil },
		Send: func(events.Event) {}, Close: func(string) {}})
	defer unsubscribe()
	a.Tick(context.Background())
	a.background.Wait()
	if n := readings.Load(); n != 1 {
		t.Fatal("did not read players for a watched page", n)
	}
	a.Events.Stop()
}

func TestFirstViewerReadsPlayers(t *testing.T) {
	t.Parallel()
	a, engine := testApp(t)
	read := make(chan struct{}, 8)
	id := addConsoleGame(t, engine, "mc", func() { read <- struct{}{} })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.Start(ctx)
	defer a.Stop(time.Now().Add(time.Minute))
	// Let the startup tick, with nobody watching, pass.
	time.Sleep(500 * time.Millisecond)
	select {
	case <-read:
		t.Fatal("read players before anyone watched")
	default:
	}
	// Docker can report readiness between rendering the page and opening its event stream.
	engine.Update(id, func(c *fakedocker.Container) { c.State.Health = &docker.HealthState{Status: "starting"} })
	if _, err := a.Servers.RefreshNow(ctx); err != nil {
		t.Fatal(err)
	}
	engine.Update(id, func(c *fakedocker.Container) { c.State.Health.Status = "healthy" })
	unsubscribe := a.Events.Subscribe(&events.Subscriber{Validate: func(context.Context) *db.SessionUser { return nil },
		Send: func(events.Event) {}, Close: func(string) {}})
	defer unsubscribe()
	select {
	case <-read:
	case <-time.After(5 * time.Second):
		t.Fatal("waited for the next tick to read players")
	}
}

// A server page opened while a pass is still reading another server's
// players is read once that pass ends, not at the next tick.
func TestViewerDuringAPassReadsPlayers(t *testing.T) {
	t.Parallel()
	a, engine := testApp(t)
	release := make(chan struct{})
	reads := map[string]chan struct{}{"first": make(chan struct{}, 8), "second": make(chan struct{}, 8)}
	for _, name := range []string{"first", "second"} {
		addConsoleGame(t, engine, name, func() {
			reads[name] <- struct{}{}
			if name == "first" {
				<-release
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.Start(ctx)
	defer a.Stop(time.Now().Add(time.Minute))
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	if _, err := a.Servers.RefreshNow(ctx); err != nil {
		t.Fatal(err)
	}
	logical, _ := a.Identity.List(ctx, "")
	ids := map[string]string{}
	for _, server := range logical {
		ids[server.DisplayName] = server.ID
	}
	follow := func(name string) func() {
		id := ids[name]
		return a.Events.Subscribe(&events.Subscriber{Validate: func(context.Context) *db.SessionUser { return nil },
			Send: func(events.Event) {}, Close: func(string) {}, Follows: func(server string) bool { return server == id }})
	}
	defer follow("first")()
	select {
	case <-reads["first"]:
	case <-time.After(5 * time.Second):
		t.Fatal("the first page wasn't read")
	}
	defer follow("second")()
	unblock()
	select {
	case <-reads["second"]:
	case <-time.After(5 * time.Second):
		t.Fatal("the second page waited for the pass reading the first")
	}
}

func lockAfterRecovery(t *testing.T, a *App) func() {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		// Subscribe first to catch a fence lifted just after Acquire.
		released := a.Locks.NextRelease()
		release, err := a.Locks.Acquire([]string{locks.ServerKey("x")}, nil)
		if err == nil {
			return release
		}
		if err != locks.ErrRecovering {
			t.Fatal(err)
		}
		select {
		case <-released:
		case <-timeout:
			t.Fatal("startup recovery never finished")
		}
	}
}

// A leftover helper may still be sending a command when Docker refuses to remove it.
func TestStartRemovesLeftoverConsoleHelpers(t *testing.T) {
	t.Parallel()
	a, engine := testApp(t)
	leftover := engine.AddContainer(fakedocker.GameOptions{Name: "ludock-console-1", Image: "ludock", Running: true,
		Labels: map[string]string{"ludock.enable": "false", "ludock.internal": "console-helper"}})
	engine.AddFault(`^DELETE .*/containers/[^/]+$`, 500, false, 2)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.Start(ctx)
	defer a.Stop(time.Now().Add(time.Minute))
	if release, err := a.Locks.Acquire([]string{locks.ServerKey("x")}, nil); err == nil {
		release()
		t.Fatal("work took a server before the leftover helper was removed")
	} else if err != locks.ErrRecovering {
		t.Fatal(err)
	}
	release := lockAfterRecovery(t, a)
	release()
	if engine.Container(leftover) != nil {
		t.Fatal("left the console helper")
	}
}

func TestStartupRetrySaysDockerIsUnreachable(t *testing.T) {
	// Keep this test sequential because it redirects process-wide logging.
	logged := make(recoveryLog, 1)
	out := io.MultiWriter(logged, t.Output())
	logging.SetOutput(out, out)
	defer logging.SetOutput(os.Stdout, os.Stderr)
	socket := filepath.Join(t.TempDir(), "docker.sock")
	if len(socket) > 100 {
		dir, err := os.MkdirTemp("/tmp", "ldk-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		socket = filepath.Join(dir, "docker.sock")
	}
	a := New(config.Config{DockerSocket: socket}, dbtest.Open(t), nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.Start(ctx)
	defer a.Stop(time.Now().Add(time.Minute))
	select {
	case line := <-logged:
		if !strings.Contains(line, `"docker":"unreachable"`) {
			t.Fatal(line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("startup recovery never retried")
	}
	engine, err := fakedocker.StartSocket(socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { engine.Close() })
	release := lockAfterRecovery(t, a)
	release()
}

type recoveryLog chan string

func (l recoveryLog) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("Could not recover interrupted operations")) {
		select {
		case l <- string(p):
		default:
		}
	}
	return len(p), nil
}

// Docker kills a container ten seconds after asking it to stop. Ludock must
// leave unfinished work for startup recovery before that deadline.
func TestStopIsBounded(t *testing.T) {
	t.Parallel()
	a, _ := testApp(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.Start(ctx)
	t.Cleanup(lockAfterRecovery(t, a))
	cancel()
	started := time.Now()
	if a.Stop(started.Add(300 * time.Millisecond)) {
		t.Fatal("reported a clean stop while work still held a server")
	}
	if waited := time.Since(started); waited > 2*time.Second {
		t.Fatal("stopping waited", waited)
	}
}
