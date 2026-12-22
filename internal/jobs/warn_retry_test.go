package jobs

import (
	"fmt"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Crunging/Ludock/internal/docker/fakedocker"
	"github.com/Crunging/Ludock/internal/ops"
)

type warningConsole struct {
	drop           int32
	connect, reply func()
	attempts       atomic.Int32

	mu       sync.Mutex
	commands []string
}

func (c *warningConsole) received() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.commands)
}

func (f *fixture) warnedRestart(t *testing.T, c *warningConsole) *ops.Job {
	t.Helper()
	f.withPlayers(1)
	handle := f.engine.RCONHandler("rcon-secret", func(command string) string {
		c.mu.Lock()
		c.commands = append(c.commands, command)
		c.mu.Unlock()
		if c.reply != nil {
			c.reply()
		}
		return ""
	}, false)
	port, err := f.engine.ServeGameTCP(func(conn net.Conn) {
		if c.attempts.Add(1) <= c.drop {
			return
		}
		if c.connect != nil {
			c.connect()
		}
		handle(conn)
	})
	if err != nil {
		t.Fatal(err)
	}
	f.engine.Update(f.game, func(game *fakedocker.Container) {
		game.Config.Labels["ludock.console.host"], game.Config.Labels["ludock.console.port"] = "127.0.0.1", fmt.Sprint(port)
		game.Config.Env = append(game.Config.Env, "RCON_PASSWORD=rcon-secret")
	})
	if _, err := f.jobs.Servers.RefreshNow(ctx); err != nil {
		t.Fatal(err)
	}
	server, err := f.jobs.Identity.ResolveBinding(ctx, f.serverID, -1)
	if err != nil {
		t.Fatal(err)
	}
	job, err := f.runner.Enqueue(ctx, nil, ops.EnqueueOptions{ServerID: f.serverID, ActorID: "admin", Kind: ops.KindRestart,
		BindingRevision: server.BindingRevision, Input: map[string]any{WarnInput: true}})
	if err != nil {
		t.Fatal(err)
	}
	return job
}

func TestWarningIsRetriedUntilSent(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.jobs.WarningLead = 1500 * time.Millisecond
	var heardAt atomic.Int64
	c := &warningConsole{drop: 3, reply: func() { heardAt.CompareAndSwap(0, time.Now().UnixMilli()) }}
	done := finished(t, f.runner, f.warnedRestart(t, c).ID)
	commands := c.received()
	if done.Status != ops.Succeeded || !done.Recovery.WarnSent || done.Recovery.WarnFailed || done.Result.WarnFailedNote != "" ||
		c.attempts.Load() < 4 || len(commands) == 0 || commands[0] != "say Server restart in 1 minute." {
		t.Fatalf("%+v, %d attempts, commands %q", done, c.attempts.Load(), commands)
	}
	// The full countdown starts when players hear the warning, even after retries.
	if until := done.Recovery.WarnUntil; heardAt.Load() == 0 || until < heardAt.Load()+f.jobs.WarningLead.Milliseconds() || done.UpdatedAt < until {
		t.Fatalf("heard at %d, due at %d, finished at %d", heardAt.Load(), until, done.UpdatedAt)
	}
}

func TestWarningThatNeverSendsSaysSo(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.jobs.WarningLead = 500 * time.Millisecond
	c := &warningConsole{drop: 1 << 30}
	done := finished(t, f.runner, f.warnedRestart(t, c).ID)
	if done.Status != ops.Succeeded || done.Recovery.WarnSent || done.Result.WarnFailedNote != "Couldn’t warn players before the restart." {
		t.Fatal(done)
	}
	if got := c.received(); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestCancelWhileRetryingWarning(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		replying bool
		want     []string
	}{
		{"connecting", false, nil},
		{"awaiting reply", true, []string{"say Server restart in 1 minute.", "say Server restart cancelled."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := setup(t)
			arrived, resume := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(resume) })
			defer unblock()
			hold := sync.OnceFunc(func() {
				close(arrived)
				<-resume
			})
			c := &warningConsole{drop: 1}
			if tc.replying {
				c.reply = hold
			} else {
				c.connect = hold
			}
			before := f.startedAt()
			job := f.warnedRestart(t, c)
			select {
			case <-arrived:
			case <-time.After(10 * time.Second):
				t.Fatal("the warning never reached the console")
			}
			if current, err := f.runner.Get(ctx, job.ID); err != nil || current == nil || current.Phase != ops.PhaseWarningPlayers {
				t.Fatalf("expected the warning to be in progress, got %+v, %v", current, err)
			}
			if err := f.jobs.Cancel(ctx, f.admin, f.adminSession, f.serverID, job.ID); err != nil {
				t.Fatal(err)
			}
			unblock()
			// Cancel commits before the handler finishes sending or calling off the warning.
			f.runner.Stop()
			done := finished(t, f.runner, job.ID)
			if done.Status != ops.Cancelled || f.startedAt() != before || !f.running() || !slices.Equal(c.received(), tc.want) {
				t.Fatalf("status %s, running %t, restarted %t, commands %q", done.Status, f.running(), f.startedAt() != before, c.received())
			}
		})
	}
}

// Ludock restarted while a restart was still trying to send its warning.
// The restart resumes queued, which doesn't keep that phase, and tries to
// send the warning again rather than counting down one nobody heard.
func TestResumedWarningIsSentAgain(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.jobs.Poll = 20 * time.Millisecond
	f.jobs.WarningLead = 300 * time.Millisecond
	// Long after the time it would have given, nobody was told, so it isn't
	// too late either.
	for _, until := range []time.Duration{time.Minute, -10 * time.Minute} {
		runner, id := f.interruptedWarning(t, ops.PhaseWarningPlayers, ops.Recovery{WarnUntil: time.Now().Add(until).UnixMilli()})
		done := finished(t, runner, id)
		if done.Status != ops.Succeeded || done.Recovery.WarnSent || done.Result.WarnFailedNote != "Couldn’t warn players before the restart." {
			t.Fatalf("%+v", done)
		}
		runner.Stop()
	}
}

// A server whose sharing is paused, awaiting review of a change to its game
// or data folders, hears only an administrator's own actions: their warned
// restart warns players, but its call-off, sent on Ludock's authority, isn't.
func TestCallOffSkipsAServerAwaitingReview(t *testing.T) {
	t.Parallel()
	f := setup(t)
	if _, err := f.jobs.DB.Exec("UPDATE logical_servers SET sharing_paused=1 WHERE id=?", f.serverID); err != nil {
		t.Fatal(err)
	}
	c := &warningConsole{}
	job := f.warnedRestart(t, c)
	waitFor(t, f.runner, job.ID, func(current *ops.Job) bool { return current.Recovery.WarnSent })
	if err := f.jobs.Cancel(ctx, f.admin, f.adminSession, f.serverID, job.ID); err != nil {
		t.Fatal(err)
	}
	finished(t, f.runner, job.ID)
	if got := c.received(); !slices.Equal(got, []string{"say Server restart in 1 minute."}) {
		t.Fatal(got)
	}
}

// A warned restart that comes too late says whether Ludock was down or, as
// when a long download keeps the server, other work held it up.
func TestWarnedTooLateReason(t *testing.T) {
	due := time.Now().Add(-6 * time.Minute)
	for started, want := range map[time.Time]string{
		due.Add(time.Minute): "Ludock wasn’t running when the server was due to restart",
		due.Add(-time.Hour):  "Other work held the server up for more than five minutes after it was due to restart",
	} {
		job := &ops.Context{Job: &ops.Job{Kind: ops.KindRestart, Recovery: ops.Recovery{WarnSent: true, WarnUntil: due.UnixMilli()}}}
		err := (&Jobs{started: started}).warnedTooLate(job)
		if err == nil || err.Error() != want+", so it didn’t. Players had been told it would." {
			t.Error(err)
		}
	}
}
