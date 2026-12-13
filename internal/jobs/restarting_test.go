package jobs

import (
	"fmt"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Crunging/Ludock/internal/console"
	"github.com/Crunging/Ludock/internal/docker/fakedocker"
	"github.com/Crunging/Ludock/internal/ops"
	"github.com/Crunging/Ludock/internal/schedules"
)

// serverTrace records, in order, what reached the game: its console's
// commands and Docker's requests to stop, start, or replace it.
type serverTrace struct {
	f        *fixture
	mu       sync.Mutex
	from     int
	commands []tracedCommand
}

type tracedCommand struct {
	// at is how many Docker requests came before it.
	at   int
	text string
}

// consoleTrace gives the fixture's game an RCON console that records every
// command it receives into the trace returned.
func (f *fixture) consoleTrace(t *testing.T) *serverTrace {
	t.Helper()
	trace := &serverTrace{f: f}
	port, err := fakedocker.ServeRCON("rcon-secret", func(command string) string {
		at := len(trace.requests())
		trace.mu.Lock()
		text := strings.Fields(command)[0]
		if strings.HasSuffix(command, " cancelled.") {
			text += " cancelled"
		}
		trace.commands = append(trace.commands, tracedCommand{at, text})
		trace.mu.Unlock()
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	f.engine.Update(f.game, func(c *fakedocker.Container) {
		c.Config.Labels["ludock.console.host"], c.Config.Labels["ludock.console.port"] = "127.0.0.1", fmt.Sprint(port)
		c.Config.Env = append(c.Config.Env, "RCON_PASSWORD=rcon-secret")
	})
	if _, err := f.jobs.Servers.RefreshNow(ctx); err != nil {
		t.Fatal(err)
	}
	return trace
}

// requests reads the fake daemon's requests under its lock, which Update
// on Ludock's own container, never removed, takes.
func (s *serverTrace) requests() []string {
	var requests []string
	s.f.engine.Update("ludock", func(*fakedocker.Container) { requests = slices.Clone(s.f.engine.Requests) })
	return requests
}

// start begins the trace at the work about to run.
func (s *serverTrace) start() {
	from := len(s.requests())
	s.mu.Lock()
	defer s.mu.Unlock()
	s.from, s.commands = from, nil
}

// lines reads the trace as "console <command>", "stop" and "start" of the
// server, "work" for the first container created after the stop, such as
// the helper that copies the data or the update's replacement, and the
// replacement's "start replacement" and "rename".
func (s *serverTrace) lines() []string {
	requests := s.requests()[s.from:]
	s.mu.Lock()
	defer s.mu.Unlock()
	renamed := map[string]bool{}
	for _, request := range requests {
		if container, ok := strings.CutSuffix(request, "/rename"); ok {
			renamed[path.Base(container)] = true
		}
	}
	var lines []string
	add := func(line string) {
		if len(lines) == 0 || lines[len(lines)-1] != line {
			lines = append(lines, line)
		}
	}
	commands := s.commands
	for index, request := range requests {
		for len(commands) > 0 && commands[0].at <= s.from+index {
			add("console " + commands[0].text)
			commands = commands[1:]
		}
		method, target, _ := strings.Cut(request, " ")
		if method != "POST" {
			continue
		}
		container, action := path.Base(path.Dir(target)), path.Base(target)
		switch {
		case container == "images" && action == "create":
			add("pull")
		case container == s.f.game && (action == "stop" || action == "start"):
			add(action)
		case renamed[container] && (action == "start" || action == "rename"):
			add(action + " replacement")
		case action == "create" && slices.Contains(lines, "stop") && !slices.Contains(lines, "work"):
			add("work")
		}
	}
	for _, command := range commands {
		add("console " + command.text)
	}
	return lines
}

// A game that keeps exiting under its restart policy leaves Docker showing
// its container restarting, between runs too short for anyone to join.
// Stop, and each piece of work that stops the server, treat it as a server
// they can stop: nobody is warned and no save is sent, since no game is
// there to hear either, and Activity says the game couldn't be asked to
// save. The server is stopped, the work done, and the server started again
// as it was, under its restart policy, which Activity says goes on
// restarting it unless the work fixed the cause. Docker keeps the game's
// last exit, a kill here, which isn't taken for a forced stop. Work that
// starts during one of the loop's brief runs, once Ludock has seen it
// restarting and before the game has answered, is the same. A running server is warned and saved first, as the first row
// shows.
func TestWorkOnARestartingServer(t *testing.T) {
	t.Parallel()
	warned := map[string]any{WarnInput: true}
	withWarning := func(input map[string]any) map[string]any {
		input[WarnInput] = true
		return input
	}
	for _, c := range []struct {
		name, kind string
		input      func(*testing.T, *fixture) map[string]any
		// running: a server that runs normally; brief: one caught in a run
		// between restarts; stale: one whose restart Ludock last saw long
		// before that run, which counts as running normally.
		running, brief, stale bool
		scheduled             bool
		status                string
		trace                 []string
	}{
		{name: "running backup", kind: ops.KindBackup, running: true, trace: []string{"console say", "console save-all", "stop", "work", "start"}},
		{name: "stop", kind: ops.KindStop, trace: []string{"stop"}},
		{name: "backup", kind: ops.KindBackup, trace: []string{"stop", "work", "start"}},
		{name: "backup in a brief run", kind: ops.KindBackup, brief: true, trace: []string{"stop", "work", "start"}},
		{name: "stop in a brief run", kind: ops.KindStop, brief: true, trace: []string{"stop"}},
		{name: "backup in a run long after a restart was seen", kind: ops.KindBackup, brief: true, stale: true,
			trace: []string{"console say", "console save-all", "stop", "work", "start"}},
		{name: "restart with a backup", kind: ops.KindRestart, input: func(*testing.T, *fixture) map[string]any {
			return withWarning(map[string]any{"createBackup": true})
		}, trace: []string{"stop", "work", "start"}},
		{name: "restore", kind: ops.KindRestore, input: func(t *testing.T, f *fixture) map[string]any {
			return withWarning(map[string]any{"backupId": f.run(t, ops.KindBackup, nil).Result.BackupID, "confirmation": "mc"})
		}, trace: []string{"stop", "work", "start"}},
		{name: "undo a restore", kind: ops.KindUndoRestore, input: func(t *testing.T, f *fixture) map[string]any {
			f.stoppedRestore(t)
			return warned
		}, trace: []string{"stop", "work", "start"}},
		{name: "update", kind: ops.KindUpdate, input: func(_ *testing.T, f *fixture) map[string]any {
			f.engine.AddImage("itzg/minecraft-server")
			return withWarning(map[string]any{"request": map[string]any{"skipBackupConfirmation": "mc", "forceRecreate": true}})
		}, trace: []string{"pull", "stop", "work", "start replacement", "rename replacement"}},
		{name: "scheduled newer image", kind: ops.KindUpdate, running: true, scheduled: true, trace: []string{"pull", "console say", "console save-all", "stop", "work", "start replacement", "rename replacement"}},
		{name: "scheduled current image", kind: ops.KindUpdate, running: true, scheduled: true, status: ops.AlreadyCurrent, trace: []string{"pull"}},
		{name: "cancelled scheduled update", kind: ops.KindUpdate, running: true, scheduled: true, status: ops.Cancelled, trace: []string{"pull", "console say", "console say cancelled"}},
		{name: "scheduled update, slow download", kind: ops.KindUpdate, running: true, scheduled: true, status: slowDownload, trace: []string{"pull"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := setup(t)
			f.jobs.WarningLead = time.Second
			trace := f.consoleTrace(t)
			input := warned
			if c.input != nil {
				input = c.input(t, f)
			}
			if !c.running {
				f.engine.CrashLoop(f.game, false)
				f.engine.Update(f.game, func(c *fakedocker.Container) { c.State.ExitCode = 137 })
			}
			if c.brief {
				if c.stale {
					f.engine.Update(f.game, func(c *fakedocker.Container) {
						c.State.FinishedAt = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
					})
				}
				if _, err := f.jobs.Servers.RefreshNow(ctx); err != nil {
					t.Fatal(err)
				}
				f.engine.CrashLoop(f.game, true)
			}
			trace.start()
			var job *ops.Job
			if c.scheduled {
				job = f.runScheduledUpdate(t, c.status)
			} else {
				job = f.run(t, c.kind, input)
			}
			if got := trace.lines(); !slices.Equal(got, c.trace) {
				t.Errorf("trace:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(c.trace, "\n"))
			}
			if c.status == ops.Cancelled || c.status == slowDownload {
				return
			}
			if c.status == ops.AlreadyCurrent {
				if job.Status != ops.AlreadyCurrent {
					t.Fatalf("%+v", job)
				}
				return
			}
			result := job.Result
			if job.Status != ops.Succeeded || result.ForceStopped || result.WarnFailedNote != "" {
				t.Fatalf("%s %q %+v", job.Status, job.Error, result)
			}
			if c.running || c.stale {
				return
			}
			if job.Recovery.WarnUntil != 0 || !result.WarnSkipped || result.SaveStatus != "skipped" || result.SaveReason != "restarting" {
				t.Errorf("warned or saved: %+v", result)
			}
			if running := f.containerNamed("mc").State.Running; running != (c.kind != ops.KindStop) ||
				(c.kind != ops.KindStop && !strings.Contains(result.Guidance, "goes on restarting")) {
				t.Errorf("running %v, guidance %q", running, result.Guidance)
			}
			if c.kind == ops.KindUndoRestore && !strings.Contains(result.UndoNote, "back in place") {
				t.Errorf("not undone: %q", result.UndoNote)
			}
		})
	}

	// Docker started another run just before the stop reached it, and had to
	// kill that one: a forced stop, which a plain stop says and after which a
	// backup goes no further.
	for _, kind := range []string{ops.KindStop, ops.KindBackup} {
		f := setup(t)
		f.engine.CrashLoop(f.game, false)
		f.engine.OnStop = func(c *fakedocker.Container) {
			if c.ID == f.game {
				f.engine.Update(c.ID, func(c *fakedocker.Container) {
					c.State.StartedAt, c.State.ExitCode = time.Now().UTC().Format(time.RFC3339Nano), 137
				})
			}
		}
		job := f.run(t, kind, nil)
		if kind == ops.KindStop && (job.Status != ops.Succeeded || !job.Result.ForceStopped) {
			t.Fatalf("stop: %s %+v", job.Status, job.Result)
		}
		if kind == ops.KindBackup && (job.Status != ops.Failed || !strings.Contains(job.Error, "forced to stop")) {
			t.Fatalf("backup: %s %q", job.Status, job.Error)
		}
	}
}

func (f *fixture) scheduler() *schedules.Service {
	return &schedules.Service{DB: f.jobs.DB, Authz: f.jobs.Authz, Identity: f.jobs.Identity, Servers: f.jobs.Servers,
		Runner: f.runner, Locks: f.jobs.Locks, Console: console.Broadcaster{Runtime: f.jobs.Console}, Players: schedules.ServerPlayers{Servers: f.jobs.Servers, Players: f.jobs.Players}}
}

// Ludock restarts while a scheduled update downloads its image. Back within
// five minutes of the scheduled time, the check runs again and the update
// counts down; back later, the run is missed and nothing is updated.
func TestUpdateCheckInterrupted(t *testing.T) {
	t.Parallel()
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprint("late ", late), func(t *testing.T) {
			t.Parallel()
			f := setup(t)
			f.withPlayers(1)
			scheduler := f.scheduler()
			at := time.Now().UTC().Truncate(time.Minute).Add(2 * time.Minute)
			item, err := scheduler.Create(ctx, f.admin, f.adminSession, f.serverID, schedules.Input{Kind: "once", Action: "update", Enabled: true,
				Date: at.Format("2006-01-02"), Time: at.Format("15:04"), Timezone: "UTC", WaitForEmpty: &schedules.WaitForEmpty{Minutes: 5, Then: schedules.WaitRun}})
			if err != nil {
				t.Fatal(err)
			}
			f.runner.Stop()
			scheduler.Run(ctx, at.UnixMilli())
			var id string
			if err := f.jobs.DB.QueryRow("SELECT last_operation_id FROM schedules WHERE id=?", item.ID).Scan(&id); err != nil {
				t.Fatal(err)
			}
			if _, err := f.jobs.DB.Exec("UPDATE operations SET status='running',phase='pulling' WHERE id=?", id); err != nil {
				t.Fatal(err)
			}
			if late {
				if _, err := f.jobs.DB.Exec("UPDATE schedules SET last_run_at=? WHERE id=?", time.Now().Add(-6*time.Minute).UnixMilli(), item.ID); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.runner.Start(ctx, nil); err != nil {
				t.Fatal(err)
			}
			check := finished(t, f.runner, id)
			items, err := scheduler.List(ctx, f.admin, f.serverID)
			if err != nil || len(items) != 1 {
				t.Fatal(items, err)
			}
			if want := map[bool]string{false: ops.Succeeded, true: ops.Interrupted}[late]; check.Status != want || (items[0].WaitingUntil != 0) == late {
				t.Fatalf("%+v, %+v", check, items[0])
			}
		})
	}
}

// slowDownload is a scheduled update whose image arrives too late for its
// first warning.
const slowDownload = "slow download"

// The check runs before the first warning, even when its lead is longer
// than the player wait. Advancing the clock drives the real schedule and job.
// A download that ends too late for that warning moves the run back instead
// of shortening the countdown.
func (f *fixture) runScheduledUpdate(t *testing.T, outcome string) *ops.Job {
	t.Helper()
	f.jobs.Servers.Looping = nil
	source := f.withPlayers(1)
	scheduler := f.scheduler()
	at := time.Now().UTC().Truncate(time.Minute).Add(time.Hour)
	if outcome == slowDownload {
		at = at.Add(2*time.Minute - time.Hour)
	}
	input := schedules.Input{Kind: "once", Action: "update", Enabled: true, Date: at.Format("2006-01-02"), Time: at.Format("15:04"), Timezone: "UTC", CreateBackup: true,
		Announcements: &schedules.Announcements{LeadMinutes: []int{5}}, WaitForEmpty: &schedules.WaitForEmpty{Minutes: 1, Then: schedules.WaitRun}}
	if outcome == ops.AlreadyCurrent {
		original := f.engine.Container(f.game)
		f.engine.PublishImage(original.Config.Image, original.Image)
	}
	item, err := scheduler.Create(ctx, f.admin, f.adminSession, f.serverID, input)
	if err != nil {
		t.Fatal(err)
	}
	lastJob := func() *ops.Job {
		var id string
		if err := f.jobs.DB.QueryRow("SELECT last_operation_id FROM schedules WHERE id=?", item.ID).Scan(&id); err != nil {
			items, _ := scheduler.List(ctx, f.admin, f.serverID)
			t.Fatalf("expected queued job: %v %+v", err, items)
		}
		return finished(t, f.runner, id)
	}
	warning := at.Add(-4 * time.Minute).UnixMilli()
	scheduler.Announce(ctx, warning)
	scheduler.Wait()
	scheduler.Run(ctx, warning)
	check := lastJob()
	scheduler.Announce(ctx, warning)
	scheduler.Wait()
	scheduler.Run(ctx, at.UnixMilli())
	items, err := scheduler.List(ctx, f.admin, f.serverID)
	if err != nil || len(items) != 1 {
		t.Fatal(items, err)
	}
	if outcome == ops.AlreadyCurrent {
		if reads, _ := source.counts(); reads != 0 || items[0].WaitingUntil != 0 || len(f.alerts) != 0 {
			t.Fatal(items, reads, f.alerts)
		}
		return check
	}
	if check.Status != ops.Succeeded || items[0].WaitingUntil == 0 {
		t.Fatal(check, items)
	}
	if outcome == slowDownload {
		if late := items[0].WaitingUntil - at.Add(time.Minute).UnixMilli(); late < 2*60_000 {
			t.Fatal("the countdown was cut short by", -late)
		}
		return nil
	}
	if outcome == ops.Cancelled {
		if err := scheduler.CancelWait(ctx, f.admin, f.adminSession, f.serverID, item.ID, items[0].LastSlot); err != nil {
			t.Fatal(err)
		}
		scheduler.Wait()
	}
	scheduler.Run(ctx, at.Add(time.Minute).UnixMilli())
	if outcome == ops.Cancelled {
		items, err = scheduler.List(ctx, f.admin, f.serverID)
		if err != nil || len(items) != 1 || !strings.HasPrefix(items[0].LastResult, "Cancelled by admin") || items[0].LastOperation != nil {
			t.Fatal(items, err)
		}
		return nil
	}
	job := lastJob()
	if job.Recovery.BackupID == "" {
		t.Fatalf("scheduled update did not back up: %+v", job)
	}
	return job
}
