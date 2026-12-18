package console

import (
	"bufio"
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/db/dbtest"
	"github.com/Crunging/Ludock/internal/docker"
	"github.com/Crunging/Ludock/internal/docker/fakedocker"
	"github.com/Crunging/Ludock/internal/identity"
	"github.com/Crunging/Ludock/internal/locks"
	"github.com/Crunging/Ludock/internal/self"
	"github.com/Crunging/Ludock/internal/servers"
)

type fakeChannel struct {
	mu       sync.Mutex
	messages []string
	closed   int
}

func (c *fakeChannel) ServerState(string, string, *servers.Exit) {}

func (c *fakeChannel) Send(kind, data string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed == 0 {
		c.messages = append(c.messages, kind+":"+data)
	}
}
func (c *fakeChannel) Close(code int, _ string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed == 0 {
		c.closed = code
	}
}
func (c *fakeChannel) Open() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.closed == 0 }
func (c *fakeChannel) text() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.messages, "\n")
}

type sessionFixture struct {
	engine      *fakedocker.Engine
	containerID string
	sessions    *Sessions
	serverID    string
	friend      *db.SessionUser
	admin       *db.SessionUser
	// adminSession is the admin's token hash.
	adminSession string
	authz        *authz.Service
	// respond answers the server's RCON commands.
	respond func(command string) string
}

func sessionSetup(t *testing.T, configure ...func(*fakedocker.GameOptions)) *sessionFixture {
	t.Helper()
	engine, err := fakedocker.Start(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { engine.Close() })
	f := &sessionFixture{respond: func(string) string { return "" }}
	port, err := engine.ServeRCON("hunter2-secret", func(command string) string { return f.respond(command) })
	if err != nil {
		t.Fatal(err)
	}
	// The console connects directly, without a helper container.
	options := fakedocker.GameOptions{Name: "mc", Image: "itzg/minecraft-server", Running: true,
		Labels: map[string]string{"ludock.console.host": "127.0.0.1", "ludock.console.port": fmt.Sprint(port)},
		Env:    []string{"RCON_PASSWORD=hunter2-secret"}}
	for _, change := range configure {
		change(&options)
	}
	id := engine.AddContainer(options)
	engine.Update(id, func(c *fakedocker.Container) { c.Logs = []string{"joined", "rcon password hunter2-secret ok"} })
	d := dbtest.Open(t)
	admin := &db.SessionUser{ID: "admin", Username: "admin", Role: db.RoleAdmin}
	friend := &db.SessionUser{ID: "friend", Username: "friend", Role: db.RoleMember}
	for _, user := range []*db.SessionUser{admin, friend} {
		d.CreateUser(ctx, db.UserRecord{User: db.User{ID: user.ID, Username: user.Username, Role: user.Role, CreatedAt: 1}, PasswordHash: "x"})
	}
	adminSession := dbtest.Session(t, d, admin.ID)
	client := docker.New(engine.Socket)
	store := &identity.Store{DB: d}
	authorization := &authz.Service{DB: d, Servers: store}
	service := &servers.Service{DB: d, Identity: store, Authz: authorization, Observer: &servers.Observer{Docker: client, Own: self.New(nil, "")}}
	views, err := service.List(ctx, admin)
	if err != nil || len(views) != 1 {
		t.Fatal(views, err)
	}
	authorization.Share(ctx, admin, adminSession, friend.ID, views[0].ID, []authz.Capability{authz.ServerView, authz.LogsRead, authz.ConsoleExecute})
	f.containerID = id
	f.engine, f.serverID, f.friend, f.admin, f.adminSession, f.authz = engine, views[0].ID, friend, admin, adminSession, authorization
	f.sessions = &Sessions{DB: d, Authz: authorization, Identity: store, Servers: service, Locks: locks.New(),
		Runtime: &Runtime{Docker: client, pollInterval: time.Millisecond}, IdleCheck: 20 * time.Millisecond}
	return f
}

func (f *sessionFixture) validate(user *db.SessionUser) func(context.Context) *db.SessionUser {
	return func(context.Context) *db.SessionUser { return user }
}

func TestLogsAreRedactedAndStopOnRevocation(t *testing.T) {
	t.Parallel()
	f := sessionSetup(t)
	channel := &fakeChannel{}
	streamCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		f.sessions.Logs(streamCtx, channel, f.validate(f.friend), f.serverID, StreamOptions{})
		close(done)
	}()
	eventually(func() bool { return strings.Contains(channel.text(), "ok") })
	text := channel.text()
	if !strings.Contains(text, "joined") || strings.Contains(text, "hunter2-secret") || !strings.Contains(text, "[redacted]") {
		t.Fatal(text)
	}
	if err := f.sessions.Runtime.Docker.Restart(ctx, f.containerID, nil); err != nil {
		t.Fatal(err)
	}
	f.engine.Update(f.containerID, func(c *fakedocker.Container) { c.Logs = append(c.Logs, "new run hunter2-secret ok") })
	if !eventually(func() bool { return strings.Contains(channel.text(), "new run [redacted] ok") }) || strings.Count(channel.text(), "joined") != 1 {
		t.Fatal(channel.text())
	}
	f.authz.Share(ctx, f.admin, f.adminSession, f.friend.ID, f.serverID, nil)
	if !eventually(func() bool { return !channel.Open() }) {
		t.Fatal("stream stayed open after revocation")
	}
	cancel()
	<-done
}

// A busy log stream confirms access about once a second, not for every line.
func TestLogAccessChecksAreBounded(t *testing.T) {
	f := sessionSetup(t)
	lines := make([]string, 2000)
	for index := range lines {
		lines[index] = fmt.Sprint("line ", index)
	}
	f.engine.Update(f.containerID, func(c *fakedocker.Container) { c.Logs = lines })
	var checks atomic.Int64
	validate := func(context.Context) *db.SessionUser { checks.Add(1); return f.friend }
	channel := &fakeChannel{}
	streamCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { f.sessions.Logs(streamCtx, channel, validate, f.serverID, StreamOptions{}); close(done) }()
	eventually(func() bool { return strings.Contains(channel.text(), "line 1999") })
	cancel()
	<-done
	if !strings.Contains(channel.text(), "line 1999") || checks.Load() > 200 {
		t.Fatal(checks.Load())
	}
}

// Console runs commands and rejects without access.
func TestConsoleAccess(t *testing.T) {
	t.Parallel()
	f := sessionSetup(t)
	f.respond = func(string) string { return "There are 0 players (password hunter2-secret)" }
	channel := &fakeChannel{}
	input := make(chan string, 2)
	input <- `{"type":"input","data":"list"}`
	input <- `not json`
	close(input)
	f.sessions.Console(ctx, channel, f.validate(f.friend), f.serverID, GameMode, input, StreamOptions{})
	text := channel.text()
	// The reply has no trailing newline, so Ludock ends its line.
	if !strings.Contains(text, "system:Connected to the game console") || !strings.Contains(text, "stdout:There are 0 players (password [redacted])\nstdout:\r\n") || strings.Contains(text, "hunter2") ||
		!strings.Contains(text, "error:Invalid message format") {
		t.Fatal(text)
	}
	shell := &fakeChannel{}
	f.sessions.Console(ctx, shell, f.validate(f.friend), f.serverID, ShellMode, make(chan string), StreamOptions{})
	if shell.closed != ClosePolicy || !strings.Contains(shell.text(), "unavailable or access was denied") {
		t.Fatal(shell.text())
	}
	// The command's started entry became its outcome.
	var audits []string
	rows, _ := f.sessions.DB.Query("SELECT action FROM audit_log WHERE action LIKE 'server.game-command.%'")
	for rows.Next() {
		var action string
		rows.Scan(&action)
		audits = append(audits, action)
	}
	rows.Close()
	if len(audits) != 1 || audits[0] != "server.game-command.succeeded" {
		t.Fatal(audits)
	}
}

func TestCommandsRunOnlyOnceAudited(t *testing.T) {
	f := sessionSetup(t)
	ran := false
	f.respond = func(string) string {
		ran = true
		return ""
	}
	if _, err := f.sessions.DB.Exec(`CREATE TRIGGER no_command_audit BEFORE INSERT ON audit_log
		WHEN NEW.action = 'server.game-command.started' BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`); err != nil {
		t.Fatal(err)
	}
	channel := &fakeChannel{}
	input := make(chan string, 1)
	input <- `{"type":"input","data":"stop"}`
	close(input)
	f.sessions.Console(ctx, channel, f.validate(f.friend), f.serverID, GameMode, input, StreamOptions{})
	if ran || !strings.Contains(channel.text(), "could not record this command") {
		t.Fatal(ran, channel.text())
	}
	// A connection that cannot be audited is not opened.
	f.sessions.DB.Exec(`CREATE TRIGGER no_open_audit BEFORE INSERT ON audit_log
		WHEN NEW.action = 'server.game-console.opened' BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`)
	closed := &fakeChannel{}
	f.sessions.Console(ctx, closed, f.validate(f.friend), f.serverID, GameMode, make(chan string), StreamOptions{})
	if closed.closed != CloseInternal || strings.Contains(closed.text(), "Connected to") {
		t.Fatal(closed.closed, closed.text())
	}
}

// Commands the browser sent run even if it leaves while an earlier one is
// still running, as when someone sends a command and opens another page.
// They still need the sender's access when they run.
func TestCommandsFinishAfterTheBrowserLeaves(t *testing.T) {
	t.Parallel()
	for _, revoked := range []bool{false, true} {
		f := sessionSetup(t)
		channel := &fakeChannel{}
		// Like the socket's, the session's context ends when the browser leaves.
		session, leave := context.WithCancel(ctx)
		var mu sync.Mutex
		var ran []string
		f.respond = func(command string) string {
			mu.Lock()
			ran = append(ran, command)
			first := len(ran) == 1
			mu.Unlock()
			if first {
				channel.Close(1001, "")
				leave()
				if revoked {
					f.authz.Share(ctx, f.admin, f.adminSession, f.friend.ID, f.serverID, nil)
				}
			}
			return ""
		}
		input := make(chan string, 2)
		input <- `{"type":"input","data":"save-all"}`
		input <- `{"type":"input","data":"stop"}`
		close(input)
		f.sessions.Console(session, channel, f.validate(f.friend), f.serverID, GameMode, input, StreamOptions{})
		want := "save-all,stop"
		if revoked {
			want = "save-all"
		}
		if got := strings.Join(ran, ","); got != want {
			t.Fatalf("revoked %v: ran %q, want %q", revoked, got, want)
		}
	}
}

// A command that outlives the browser still stops when its sender loses
// access, even if it prints nothing, as when their session is revoked.
func TestCommandStopsWhenAccessEndsAfterTheBrowserLeaves(t *testing.T) {
	f := sessionSetup(t)
	started, cancelled := make(chan struct{}), make(chan struct{})
	var start, cancel sync.Once
	var finished atomic.Bool
	f.engine.Exec = func(_ *fakedocker.Container, cmd []string, _ *bufio.Reader, _, _ func([]byte)) int {
		if len(cmd) > 3 && cmd[3] == "ludock-console-cancel" {
			cancel.Do(func() { close(cancelled) })
			return 0
		}
		start.Do(func() { close(started) })
		select {
		case <-cancelled:
			return 125
		case <-time.After(5 * time.Second):
			finished.Store(true)
			return 0
		}
	}
	var revoked atomic.Bool
	validate := func(context.Context) *db.SessionUser {
		if revoked.Load() {
			return nil
		}
		return f.admin
	}
	channel := &fakeChannel{}
	session, leave := context.WithCancel(ctx)
	input := make(chan string, 1)
	input <- `{"type":"input","data":"sleep 20; touch /data/marker"}`
	close(input)
	go func() {
		<-started
		channel.Close(1001, "")
		leave()
		revoked.Store(true)
	}()
	f.sessions.Console(session, channel, validate, f.serverID, ShellMode, input, StreamOptions{})
	if finished.Load() {
		t.Fatal("the command ran to the end after its sender lost access")
	}
	select {
	case <-cancelled:
	default:
		t.Fatal("the command was never cancelled")
	}
}

// A console its owner set up wrong says what to fix, instead of the generic
// failure.
func TestConsoleShowsSetupGuidance(t *testing.T) {
	f := sessionSetup(t, func(options *fakedocker.GameOptions) { options.Labels["ludock.console.port"] = "0" })
	channel := &fakeChannel{}
	input := make(chan string, 1)
	input <- `{"type":"input","data":"list"}`
	close(input)
	f.sessions.Console(ctx, channel, f.validate(f.admin), f.serverID, GameMode, input, StreamOptions{})
	if !strings.Contains(channel.text(), "error:Set ludock.console.port to the container's console port") {
		t.Fatal(channel.text())
	}
}
