package console

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/Crunging/Ludock/internal/apperr"
	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/docker"
	"github.com/Crunging/Ludock/internal/games"
	"github.com/Crunging/Ludock/internal/identity"
	"github.com/Crunging/Ludock/internal/locks"
	"github.com/Crunging/Ludock/internal/logging"
	"github.com/Crunging/Ludock/internal/servers"
)

// Channel carries a live log or command session.
type Channel interface {
	// Send delivers an output, status or completion frame.
	Send(kind, data string)
	ServerState(state, health string, exit *servers.Exit)
	Close(code int, reason string)
	Open() bool
}

const (
	ClosePolicy   = 1008
	CloseInternal = 1011
	// CloseTryLater ends a session Docker can't confirm right now; the browser
	// reconnects, unlike after ClosePolicy.
	CloseTryLater = 1013
)

type Sessions struct {
	DB       *db.DB
	Authz    *authz.Service
	Identity *identity.Store
	Servers  *servers.Service
	Locks    *locks.Table
	Runtime  *Runtime
	// IdleCheck is how often an idle stream inspects its container.
	IdleCheck time.Duration
	// Commanded, when set, is told after a game command succeeds, since it
	// may have changed who is online. It must not block.
	Commanded func(serverID string)
}

// Access keeps a stream attached to the exact binding used when it opened.
// Local revocation is checked before every output frame, and the container
// is inspected while idle so external recreation also closes a silent
// connection.
type Access struct {
	sessions   *Sessions
	channel    Channel
	validate   func(ctx context.Context) *db.SessionUser
	ServerID   string
	capability authz.Capability
	Context    *servers.Context
	revision   int64
	mu         sync.Mutex
	user       *db.SessionUser
	// container is the server's container as last inspected.
	container servers.Container
	stop      context.CancelFunc
	// allowedAt is when Allowed last confirmed each capability.
	allowedAt map[authz.Capability]time.Time
}

// allowedReuse is how long Allowed trusts its last confirmation of log
// reading. Log output checks it per line, and a check is several database
// reads; the idle watcher revalidates on its own, uncached. Command output is
// always checked afresh.
const allowedReuse = time.Second

// Authorize resolves the server for capability, or reports why not and
// closes the channel. validate returns the current principal.
func (s *Sessions) Authorize(ctx context.Context, channel Channel, validate func(context.Context) *db.SessionUser,
	serverID string, capability authz.Capability, unavailable string) *Access {
	fail := func() *Access {
		channel.Send("error", unavailable)
		channel.Close(ClosePolicy, "Server access unavailable")
		return nil
	}
	retry := func() *Access {
		channel.Send("error", "Ludock can’t reach Docker right now.")
		channel.Close(CloseTryLater, "Docker unavailable")
		return nil
	}
	user := validate(ctx)
	if user == nil || !identity.ValidID(serverID) {
		return fail()
	}
	// Its own container is enough for a server that is as last seen. Any other,
	// such as one just recreated, has to be found again.
	serverContext, err := s.Servers.VerifyAuthorized(ctx, user, serverID, capability, -1)
	if err != nil {
		serverContext, err = s.Servers.ResolveAuthorized(ctx, user, serverID, capability, -1)
	}
	if docker.Unavailable(err) {
		return retry()
	}
	if err != nil {
		return fail()
	}
	access := &Access{sessions: s, channel: channel, validate: validate, ServerID: serverID, capability: capability,
		Context: serverContext, revision: serverContext.Logical.BindingRevision, user: user, container: serverContext.Container}
	if !access.Allowed(capability) {
		return nil
	}
	watch, stop := context.WithCancel(ctx)
	access.stop = stop
	go func() {
		ticker := time.NewTicker(s.idleCheck())
		defer ticker.Stop()
		for {
			select {
			case <-watch.Done():
				return
			case <-ticker.C:
				// The idle check inspects only this container; commands
				// rediscover the fleet before they run.
				if current, err := access.revalidate(watch, false); err == nil {
					c := current.Container
					channel.ServerState(c.State, c.Health, c.Exit)
				}
			}
		}
	}()
	return access
}

func (s *Sessions) idleCheck() time.Duration {
	if s.IdleCheck > 0 {
		return s.IdleCheck
	}
	return 2 * time.Second
}

func (a *Access) Stop() {
	if a.stop != nil {
		a.stop()
	}
}

// User is the latest validated principal.
func (a *Access) User() *db.SessionUser {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.user
}

// Allowed rechecks the principal, both capabilities, and the binding, and
// that the channel is still open. A failure closes the channel.
func (a *Access) Allowed(required authz.Capability) bool {
	if !a.channel.Open() {
		return false
	}
	if required != authz.LogsRead {
		return a.permitted(required)
	}
	a.mu.Lock()
	fresh := time.Since(a.allowedAt[required]) < allowedReuse
	a.mu.Unlock()
	if fresh {
		return true
	}
	if !a.permitted(required) {
		return false
	}
	a.mu.Lock()
	if a.allowedAt == nil {
		a.allowedAt = map[authz.Capability]time.Time{}
	}
	a.allowedAt[required] = time.Now()
	a.mu.Unlock()
	return true
}

// permitted is Allowed for a command the browser already sent, which runs
// even if the browser has since left.
func (a *Access) permitted(required authz.Capability) bool {
	ctx := context.Background()
	user := a.validate(ctx)
	var capabilities []authz.Capability
	var binding *identity.Server
	if user != nil {
		// One query reads the grant and binding together.
		capabilities, binding, _ = a.sessions.Authz.Access(ctx, user, a.ServerID)
	}
	if user == nil || !slices.Contains(capabilities, a.capability) || !slices.Contains(capabilities, required) ||
		binding == nil || binding.BindingRevision != a.revision || binding.ContainerID != a.Context.Logical.ContainerID {
		a.channel.Close(ClosePolicy, "Server access changed")
		return false
	}
	a.mu.Lock()
	a.user = user
	a.mu.Unlock()
	return true
}

func (a *Access) revalidate(ctx context.Context, discover bool) (*servers.Context, error) {
	if !a.permitted(a.capability) {
		return nil, errCancelled
	}
	resolve := a.sessions.Servers.VerifyAuthorized
	if discover {
		resolve = a.sessions.Servers.ResolveAuthorized
	}
	refreshed, err := resolve(ctx, a.User(), a.ServerID, a.capability, a.revision)
	if docker.Unavailable(err) && a.permitted(a.capability) {
		a.channel.Close(CloseTryLater, "Docker unavailable")
		return nil, errCancelled
	}
	if err != nil || !a.permitted(a.capability) {
		a.channel.Close(ClosePolicy, "Server access changed")
		return nil, errCancelled
	}
	a.mu.Lock()
	a.container = refreshed.Container
	a.mu.Unlock()
	return refreshed, nil
}

// Refresh rediscovers the fleet and confirms the binding again.
func (a *Access) Refresh(ctx context.Context) (*servers.Context, error) {
	return a.revalidate(ctx, true)
}

// audit records a console event. Sessions and commands start only once
// their entry is saved; later entries are logged if they cannot be.
func (s *Sessions) audit(user *db.SessionUser, action, serverID string, details map[string]any, ip string) error {
	err := s.DB.WriteAudit(context.Background(), nil, db.AuditEntry{UserID: user.ID, Action: action, TargetType: "server",
		TargetID: serverID, Details: details, IPAddress: ip})
	if err != nil {
		log.Error("Could not write an audit entry", logging.F("action", action))
	}
	return err
}

// finish sets a command's started entry to its outcome.
func (s *Sessions) finish(user *db.SessionUser, started int64, action, serverID string) {
	if err := s.DB.FinishAudit(context.Background(), started, db.AuditEntry{UserID: user.ID, Action: action,
		TargetType: "server", TargetID: serverID}); err != nil {
		log.Error("Could not write an audit entry", logging.F("action", action))
	}
}

// unrecorded ends a connection whose opening could not be audited.
func unrecorded(channel Channel) {
	channel.Send("error", "Ludock could not record this connection, so it was not opened. Try again.")
	channel.Close(CloseInternal, "Audit unavailable")
}

// StreamOptions lets scripts request a finite log and distinguish the end
// of a command from another line of console output.
type StreamOptions struct {
	IP   string
	Tail int
	// Since leaves out what a reconnecting page already shows.
	Since            time.Time
	Snapshot         bool
	CommandsOnly     bool
	ReportCompletion bool
}

// Logs reads a snapshot or follows the log until access or the connection ends.
func (s *Sessions) Logs(ctx context.Context, channel Channel, validate func(context.Context) *db.SessionUser, serverID string, options StreamOptions) {
	access := s.Authorize(ctx, channel, validate, serverID, authz.LogsRead, "Server logs are unavailable or access was denied")
	if access == nil {
		return
	}
	defer access.Stop()
	containerID := access.Context.Logical.ContainerID
	if err := s.audit(access.User(), "server.logs.opened", serverID, map[string]any{"containerId": containerID,
		"bindingRevision": access.Context.Logical.BindingRevision}, options.IP); err != nil {
		unrecorded(channel)
		return
	}
	log.Info("Docker log connection opened", logging.F("container", short(containerID)), logging.F("role", string(access.User().Role)))
	send := func(kind, data string) {
		if access.Allowed(authz.LogsRead) {
			channel.Send(kind, data)
		}
	}
	opts := FollowOptions{Tail: options.Tail, Since: options.Since, Timestamps: true, Secrets: access.Context.Observation.Secrets,
		Allowed: func() bool { return access.Allowed(authz.LogsRead) }, Send: send}
	if opts.Tail == 0 {
		opts.Tail = 500
	}
	var err error
	if options.Snapshot {
		err = followRun(ctx, s.Runtime.Docker, containerID, docker.LogsOptions{Stdout: true, Stderr: true, Tail: opts.Tail, Timestamps: true}, opts)
		if err == nil {
			send("complete", "succeeded")
		}
	} else {
		send("system", "Following the server’s logs")
		opts.EndedMessage = "The log ended (the server may have stopped)"
		err = Follow(ctx, s.Runtime.Docker, containerID, opts)
	}
	if err != nil {
		// Nothing else uses this stream; closing lets the browser reconnect.
		channel.Close(CloseInternal, "Docker logs unavailable")
	}
}

type Mode string

const (
	GameMode  Mode = "game"
	ShellMode Mode = "shell"
)

func (m Mode) MaxCommandLength() int {
	if m == ShellMode {
		return 4096
	}
	return 1024
}

const maxPending = 10

// Prepare is the message that says someone is about to send a command.
const Prepare = `{"type":"prepare"}`

// commandPause is how long after a command its players are read, unless
// another follows.
const commandPause = time.Second

// commandLimit bounds one command, including a shell command's 60 seconds
// and the wait for the server lock and a console helper.
const commandLimit = 90 * time.Second

// Console runs a game console or administrator shell. input carries raw
// client messages, {"type":"input","data":"..."}; it closes with the
// connection.
func (s *Sessions) Console(ctx context.Context, channel Channel, validate func(context.Context) *db.SessionUser, serverID string,
	mode Mode, input <-chan string, options StreamOptions) {
	capability := authz.ConsoleExecute
	if mode == ShellMode {
		capability = authz.ConsoleShell
	}
	access := s.Authorize(ctx, channel, validate, serverID, capability, "Server console is unavailable or access was denied")
	if access == nil {
		return
	}
	defer access.Stop()
	adapter := games.ResolveAdapter(access.Context.Container.GameType, access.Context.Container.Labels)
	if mode == GameMode && adapter == nil {
		channel.Send("error", "This server doesn’t have a game console Ludock can connect to.")
		channel.Close(ClosePolicy, "Console unavailable")
		return
	}
	containerID := access.Context.Logical.ContainerID
	secrets := access.Context.Observation.Secrets
	send := func(kind, data string) {
		if access.Allowed(capability) {
			channel.Send(kind, data)
		}
	}
	opened := "server.game-console.opened"
	prefix := "server.game-command"
	if mode == ShellMode {
		opened, prefix = "server.shell.opened", "server.shell"
	}
	if err := s.audit(access.User(), opened, serverID, map[string]any{"containerId": containerID,
		"bindingRevision": access.Context.Logical.BindingRevision}, options.IP); err != nil {
		unrecorded(channel)
		return
	}
	if mode == GameMode {
		send("system", "Connected to the game console")
	} else {
		send("system", "Administrator shell. Each command runs for at most 60 seconds and needs the server’s timeout utility.")
	}

	standby := &Standby{runtime: s.Runtime}
	defer standby.Close()
	// A game reached through a helper gets it started before the command.
	prepare := func() {
		access.mu.Lock()
		container := access.container
		access.mu.Unlock()
		if mode == GameMode && container.State == "running" && adapter.Transport != games.TransportContainerStdin &&
			container.Labels[games.LabelConsoleHost] == "" {
			standby.Prepare(container.ID, container.StateSince)
		}
	}
	var typing atomic.Bool
	commands := make(chan string, maxPending)
	go func() {
		defer close(commands)
		for raw := range input {
			if !access.permitted(capability) {
				continue
			}
			if raw == Prepare {
				typing.Store(true)
				prepare()
				continue
			}
			select {
			case commands <- raw:
			default:
				send("error", "Too many commands queued")
			}
		}
	}()
	// A console grant never grants general log reading, including the
	// initial history usually shown in game consoles.
	if ok, _ := s.Authz.Has(ctx, access.User(), serverID, authz.LogsRead); ok && !options.CommandsOnly {
		logs, stopLogs := context.WithCancel(ctx)
		defer stopLogs()
		go Follow(logs, s.Runtime.Docker, containerID, FollowOptions{Tail: 200, Secrets: secrets,
			Allowed: func() bool { return access.Allowed(authz.LogsRead) },
			Send: func(kind, data string) {
				if kind == "stdout" || kind == "stderr" {
					if access.Allowed(authz.LogsRead) {
						channel.Send(kind, data)
					}
				} else if access.Allowed(capability) {
					channel.Send(kind, data)
				}
			}, EndedMessage: "The log ended"})
	}
	// A command the browser sent runs to the end even if the browser leaves,
	// as when someone sends one and opens another page.
	commandCtx := context.WithoutCancel(ctx)
	// Reading players holds the server, so it waits for a pause in commands.
	var changed *time.Timer
	if mode == GameMode && s.Commanded != nil {
		changed = time.AfterFunc(time.Hour, func() { s.Commanded(serverID) })
		defer func() {
			if changed.Stop() {
				changed.Reset(0)
			}
		}()
		changed.Stop()
	}
	for raw := range commands {
		if !access.permitted(capability) {
			continue
		}
		unread := changed != nil && changed.Stop()
		run, cancel := context.WithTimeout(commandCtx, commandLimit)
		// Leaving no longer ends a command, so its access is rechecked on its
		// own: a silent shell command otherwise checks only as it prints.
		go func() {
			ticker := time.NewTicker(s.idleCheck())
			defer ticker.Stop()
			for {
				select {
				case <-run.Done():
					return
				case <-ticker.C:
					if !access.permitted(capability) {
						cancel()
						return
					}
				}
			}
		}()
		succeeded := s.execute(run, access, standby, mode, raw, secrets, send, prefix, options.IP)
		cancel()
		if options.ReportCompletion {
			outcome := "failed"
			if succeeded {
				outcome = "succeeded"
			}
			send("complete", outcome)
		}
		// The command's lock is released by now, so a reading can take it.
		if changed != nil && (succeeded || unread) {
			changed.Reset(commandPause)
		}
		if typing.Load() {
			prepare()
		}
	}
}

func (s *Sessions) execute(ctx context.Context, access *Access, standby *Standby, mode Mode, raw string, secrets []string, send func(string, string), prefix, ip string) bool {
	var message struct {
		Type string  `json:"type"`
		Data *string `json:"data"`
	}
	if json.Unmarshal([]byte(raw), &message) != nil {
		send("error", "Invalid message format (expected JSON)")
		return false
	}
	if message.Type != "input" || message.Data == nil {
		send("error", `Expected { type: "input", data: "..." }`)
		return false
	}
	command := strings.TrimSpace(*message.Data)
	if command == "" {
		return false
	}
	limit := mode.MaxCommandLength()
	if utf8.RuneCountInString(command) > limit {
		send("error", "Command exceeds the "+strconv.Itoa(limit)+" character limit")
		return false
	}
	failed := func(err error) {
		var exit *ExitError
		if mode == ShellMode && errors.As(err, &exit) {
			// sh exits 127 for a command it can't find, timeout(1) included.
			if exit.Code == 127 {
				send("error", "Command not found. Shell commands also need timeout in the image.")
			} else {
				send("system", "Exited with code "+strconv.Itoa(exit.Code)+".")
			}
			return
		}
		log.Warn("Console command could not complete", logging.F("serverId", access.ServerID), logging.F("mode", string(mode)))
		if public, ok := apperr.As(err); ok {
			send("error", public.Message)
		} else if mode == GameMode {
			send("error", "The game didn’t take the command. Its console may be off or have a different password, or other work on the server may be running.")
		} else {
			send("error", "Shell command failed. Ensure timeout is installed; commands are limited to 60 seconds.")
		}
	}
	release, err := s.Locks.AcquirePreempting(ctx, access.Context.LockKeys, nil)
	if err != nil {
		failed(err)
		return false
	}
	defer release()
	current, err := access.Refresh(ctx)
	if err != nil {
		failed(err)
		return false
	}
	capability := authz.ConsoleExecute
	if mode == ShellMode {
		capability = authz.ConsoleShell
	}
	assertAccess := func() error {
		if !access.permitted(capability) {
			return errCancelled
		}
		return nil
	}
	adapter := games.ResolveAdapter(current.Container.GameType, current.Container.Labels)
	if mode == GameMode && adapter == nil {
		failed(nil)
		return false
	}
	// A reply ends its line, so the next prompt starts on its own: RCON
	// replies have no trailing newline.
	var lineMu sync.Mutex
	midLine := false
	emit := func(kind string) func(string) {
		return func(value string) {
			lineMu.Lock()
			midLine = !strings.HasSuffix(value, "\n")
			lineMu.Unlock()
			send(kind, value)
		}
	}
	stdout := NewRedactor(secrets, emit("stdout"))
	stderr := NewRedactor(secrets, emit("stderr"))
	output := Output{Stdout: stdout.Push, Stderr: stderr.Push, Complete: func() {
		stdout.End()
		stderr.End()
		lineMu.Lock()
		defer lineMu.Unlock()
		if midLine {
			midLine = false
			send("stdout", "\r\n")
		}
	},
		System: func(value string) {
			redactor := NewRedactor(secrets, func(safe string) { send("system", safe) })
			redactor.Push(value)
			redactor.End()
		}}
	user := access.User()
	// A command runs only once its audit entry is saved.
	started, err := s.DB.WriteAuditStart(context.Background(), db.AuditEntry{UserID: user.ID, Action: prefix + ".started",
		TargetType: "server", TargetID: access.ServerID, IPAddress: ip,
		Details: map[string]any{"containerId": current.Logical.ContainerID, "bindingRevision": current.Logical.BindingRevision}})
	if err != nil {
		log.Error("Could not write an audit entry", logging.F("action", prefix+".started"))
		send("error", "Ludock could not record this command, so it was not sent. Try again.")
		return false
	}
	if mode == GameMode {
		err = s.Runtime.GameCommand(ctx, Target{ContainerID: current.Logical.ContainerID, Labels: current.Container.Labels,
			State: current.Container.State, Run: current.Container.StateSince, Standby: standby}, adapter, command, output, assertAccess)
	} else {
		err = s.Runtime.Shell(ctx, current.Logical.ContainerID, command, output, assertAccess)
	}
	if err != nil {
		s.finish(user, started, prefix+".failed", access.ServerID)
		failed(err)
		return false
	}
	s.finish(user, started, prefix+".succeeded", access.ServerID)
	return true
}
