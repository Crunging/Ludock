package schedules

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Crunging/Ludock/internal/apperr"
	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/db/dbtest"
	"github.com/Crunging/Ludock/internal/docker"
	"github.com/Crunging/Ludock/internal/docker/fakedocker"
	"github.com/Crunging/Ludock/internal/identity"
	"github.com/Crunging/Ludock/internal/locks"
	"github.com/Crunging/Ludock/internal/notify"
	"github.com/Crunging/Ludock/internal/ops"
	"github.com/Crunging/Ludock/internal/schedtime"
	"github.com/Crunging/Ludock/internal/self"
	"github.com/Crunging/Ludock/internal/servers"
)

var ctx = context.Background()

var (
	admin  = &db.SessionUser{ID: "11111111-1111-4111-8111-111111111111", Username: "owner", Role: db.RoleAdmin}
	friend = &db.SessionUser{ID: "22222222-2222-4222-8222-222222222222", Username: "friend", Role: db.RoleMember}
	// adminSession and friendSession are their token hashes in the current
	// setup.
	adminSession, friendSession string
)

var base = Input{Kind: "recurring", Action: "start", Enabled: true, Time: "08:00", Days: []int{0, 1, 2, 3, 4, 5, 6}, Timezone: "America/Los_Angeles"}

func session(actor *db.SessionUser) string {
	if actor.ID == admin.ID {
		return adminSession
	}
	return friendSession
}

func at(value string) int64 {
	t, _ := time.Parse(time.RFC3339, value)
	return t.UnixMilli()
}

var due = at("2026-09-09T15:00:00Z")

type fixture struct {
	s        *Service
	serverID string
	obs      identity.Observation
	engine   *fakedocker.Engine
}

func setup(t *testing.T) *fixture {
	t.Helper()
	d := dbtest.Open(t)
	for _, user := range []*db.SessionUser{admin, friend} {
		d.CreateUser(ctx, db.UserRecord{User: db.User{ID: user.ID, Username: user.Username, Role: user.Role, CreatedAt: 1}, PasswordHash: "x"})
	}
	adminSession, friendSession = dbtest.Session(t, d, admin.ID), dbtest.Session(t, d, friend.ID)
	store := &identity.Store{DB: d}
	engine, err := fakedocker.Start(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { engine.Close() })
	id := engine.AddContainer(fakedocker.GameOptions{Name: "world", Image: "itzg/minecraft-server"})
	obs := identity.Observation{ContainerID: id, Name: "world", DisplayName: "World", GameType: "minecraft"}
	list, _ := store.Reconcile(ctx, []identity.Observation{obs}, "", 0)
	authorization := &authz.Service{DB: d, Servers: store}
	serverService := &servers.Service{DB: d, Identity: store, Authz: authorization, Observer: &servers.Observer{Docker: docker.New(engine.Socket), Own: self.New(nil, "")}}
	f := &fixture{s: &Service{DB: d, Authz: authorization, Identity: store, Runner: &ops.Runner{DB: d, Locks: locks.New()}, Locks: locks.New(),
		Servers: serverService}, serverID: list[0].ID, obs: obs, engine: engine}
	f.grant(t, authz.ServerView, authz.ServerStart, authz.SchedulesManage)
	previous := db.Now
	db.Now = func() int64 { return due - 3600_000 }
	t.Cleanup(func() { db.Now = previous })
	return f
}

func (f *fixture) grant(t *testing.T, capabilities ...authz.Capability) {
	t.Helper()
	if err := f.s.Authz.Share(ctx, admin, adminSession, friend.ID, f.serverID, capabilities); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) operations(t *testing.T) int {
	t.Helper()
	var count int
	if err := f.s.DB.QueryRow("SELECT COUNT(*) FROM operations").Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func (f *fixture) claims(t *testing.T) int {
	t.Helper()
	var count int
	if err := f.s.DB.QueryRow("SELECT COUNT(*) FROM schedule_announcements").Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func (f *fixture) first(t *testing.T, actor *db.SessionUser) Schedule {
	t.Helper()
	list, err := f.s.List(ctx, actor, f.serverID)
	if err != nil || len(list) == 0 {
		t.Fatal(list, err)
	}
	return list[0]
}

// Backing up first needs backup access. An update schedule loses its authority
// when its owner becomes a member, even if they still manage schedules.
func TestScheduleBackupAndUpdateAccess(t *testing.T) {
	f := setup(t)
	withBackup := base
	withBackup.CreateBackup = true
	if _, err := f.s.Create(ctx, admin, adminSession, f.serverID, withBackup); err == nil || !strings.Contains(err.Error(), "only available for restart") {
		t.Fatal(err)
	}
	withBackup.Action = "restart"
	schedule, err := f.s.Create(ctx, admin, adminSession, f.serverID, withBackup)
	if err != nil || !schedule.CreateBackup {
		t.Fatal(err)
	}
	plain := withBackup
	plain.CreateBackup = false
	updated, _ := f.s.Update(ctx, admin, adminSession, f.serverID, schedule.ID, 1, plain)
	if updated.Revision != 2 || updated.CreateBackup {
		t.Fatal(updated)
	}
	// Backup restarts need backups.create for the requester.
	f.grant(t, authz.ServerView, authz.ServerRestart, authz.SchedulesManage)
	if _, err := f.s.Create(ctx, friend, friendSession, f.serverID, withBackup); !apperr.Is(err, "FORBIDDEN") {
		t.Fatal(err)
	}
	if err := dbtest.UpdateUserAccess(ctx, f.s.DB, friend.ID, db.RoleAdmin, false); err != nil {
		t.Fatal(err)
	}
	update := plain
	update.Action = "update"
	owned, err := f.s.Create(ctx, friend, friendSession, f.serverID, update)
	if err != nil {
		t.Fatal(err)
	}
	if err := dbtest.UpdateUserAccess(ctx, f.s.DB, friend.ID, db.RoleMember, false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Update(ctx, friend, friendSession, f.serverID, owned.ID, owned.Revision, plain); !errors.Is(err, errNotFound) {
		t.Fatal(err)
	}
	f.s.Run(ctx, due)
	var result string
	if err := f.s.DB.QueryRow("SELECT last_result FROM schedules WHERE id=?", owned.ID).Scan(&result); err != nil || result != unavailableMessages[ActionAccessRemoved] {
		t.Fatal(result, err)
	}
}

func TestRunsOncePerSlotWithoutCatchingUp(t *testing.T) {
	f := setup(t)
	if _, err := f.s.Create(ctx, friend, friendSession, f.serverID, base); err != nil {
		t.Fatal(err)
	}
	f.s.Run(ctx, due)
	f.s.Run(ctx, due+30_000)
	if f.operations(t) != 1 {
		t.Fatal(f.operations(t))
	}
	f.s.DB.Exec("UPDATE operations SET status='succeeded'")
	f.s.Run(ctx, due+86400_000+16*60_000)
	if f.operations(t) != 1 {
		t.Fatal("caught up a slot past its grace period")
	}
	// A tick held up by a slow daemon still runs the slot, once.
	f.s.Run(ctx, due+2*86400_000+3*60_000)
	f.s.Run(ctx, due+2*86400_000+4*60_000)
	if f.operations(t) != 2 {
		t.Fatal("did not run a slot within its grace period", f.operations(t))
	}
	var input string
	f.s.DB.QueryRow("SELECT input_json FROM operations ORDER BY created_at LIMIT 1").Scan(&input)
	if !strings.Contains(input, `"scheduleId"`) || strings.Contains(input, "createBackup") {
		t.Fatal(input)
	}
}

// A schedule saved just after its minute does not run for that minute, and a
// run blocked by another operation on the server is retried instead of
// skipped while its grace period lasts.
func TestLateRunsRespectSavesAndRetryConflicts(t *testing.T) {
	f := setup(t)
	db.Now = func() int64 { return due + 60_000 }
	if _, err := f.s.Create(ctx, friend, friendSession, f.serverID, base); err != nil {
		t.Fatal(err)
	}
	f.s.Run(ctx, due+2*60_000)
	if f.operations(t) != 0 {
		t.Fatal("ran a minute that passed before the schedule was saved")
	}
	// Saved during its own minute, it still runs for that minute.
	f.s.DB.Exec("DELETE FROM schedules")
	db.Now = func() int64 { return due + 30_000 }
	if _, err := f.s.Create(ctx, friend, friendSession, f.serverID, base); err != nil {
		t.Fatal(err)
	}
	f.s.Run(ctx, due+45_000)
	if f.operations(t) != 1 {
		t.Fatal("skipped the minute the schedule was saved in")
	}
	f.s.DB.Exec("DELETE FROM operations")
	db.Now = func() int64 { return due - 3600_000 }
	f.s.DB.Exec("DELETE FROM schedules")
	schedule, err := f.s.Create(ctx, friend, friendSession, f.serverID, base)
	if err != nil {
		t.Fatal(err)
	}
	// Saved while the clock ran a day ahead, it runs once that is corrected.
	f.s.DB.Exec("UPDATE schedules SET changed_at=?", due+24*3600_000)
	f.s.Run(ctx, due)
	if f.operations(t) != 1 {
		t.Fatal("a schedule saved while the clock ran ahead didn't run")
	}
	f.s.DB.Exec("DELETE FROM operations")
	f.s.DB.Exec("UPDATE schedules SET changed_at=?,last_slot=NULL,last_result=NULL", due-3600_000)
	busy, err := f.s.Runner.Enqueue(ctx, nil, ops.EnqueueOptions{ServerID: f.serverID, ActorID: admin.ID, Kind: "backup"})
	if err != nil {
		t.Fatal(err)
	}
	f.s.Run(ctx, due)
	if saved := f.first(t, friend); saved.LastSlot != "" || saved.LastResult != "" {
		t.Fatal("consumed a slot blocked by another operation", saved.LastResult)
	}
	f.s.DB.Exec("UPDATE operations SET status='succeeded' WHERE id=?", busy.ID)
	f.s.Run(ctx, due+5*60_000)
	if f.operations(t) != 2 || f.first(t, friend).LastSlot == "" {
		t.Fatal("did not run the slot once the operation finished", schedule.ID)
	}
	// Blocked on the last check of its grace period, a run is skipped.
	f.s.DB.Exec("DELETE FROM operations WHERE id<>?", busy.ID)
	f.s.DB.Exec("UPDATE operations SET status='running'")
	f.s.DB.Exec("UPDATE schedules SET last_slot=NULL,last_result=NULL")
	f.s.Run(ctx, due+schedtime.RecurringGraceMs-10_000)
	if result := f.first(t, friend).LastResult; !strings.HasPrefix(result, "Skipped") {
		t.Fatal(result)
	}

	// Compose removes a container before it creates the next: a run due then
	// waits for it, and says the server is missing only once it runs out of time.
	reset := func() {
		f.s.DB.Exec("DELETE FROM operations")
		f.s.DB.Exec("UPDATE schedules SET last_slot=NULL,last_result=NULL")
	}
	reset()
	f.s.Identity.Reconcile(ctx, nil, "", 0)
	f.s.Run(ctx, due)
	if saved := f.first(t, admin); saved.LastSlot != "" || saved.LastResult != "" {
		t.Fatal("gave up on a server that was missing for a moment:", saved.LastResult)
	}
	f.s.Identity.Reconcile(ctx, []identity.Observation{f.obs}, "", 0)
	f.s.Run(ctx, due+60_000)
	if f.operations(t) != 1 {
		t.Fatal("did not run once the server was back", f.first(t, admin).LastResult)
	}
	reset()
	f.s.Identity.Reconcile(ctx, nil, "", 0)
	f.s.Run(ctx, due+schedtime.RecurringGraceMs-10_000)
	if result := f.first(t, admin).LastResult; !strings.HasPrefix(result, "Suspended: Ludock can’t find") {
		t.Fatal(result)
	}
	f.s.Identity.Reconcile(ctx, []identity.Observation{f.obs}, "", 0)

	// Due while Ludock updates itself, which queues no work, a run goes
	// ahead once it is back within its grace period.
	f.s.DB.Exec("DELETE FROM operations")
	f.s.DB.Exec("UPDATE schedules SET last_slot=NULL,last_result=NULL")
	f.s.DB.SetSetting(ctx, nil, "ludock.update", map[string]string{"id": "update", "state": "updating"})
	f.s.Run(ctx, due)
	saved := f.first(t, friend)
	if saved.LastSlot != "" || saved.LastResult != "" || f.operations(t) != 0 {
		t.Fatal("a run due during an update was used up", saved.LastResult)
	}
	// Nor does a member's change go through, which a put-back would undo.
	if _, err := f.s.SetEnabled(ctx, friend, friendSession, f.serverID, saved.ID, saved.Revision, false); !errors.Is(err, db.ErrLudockUpdating) {
		t.Fatal("paused a schedule during an update", err)
	}
	if _, err := f.s.Create(ctx, friend, friendSession, f.serverID, base); !errors.Is(err, db.ErrLudockUpdating) {
		t.Fatal("created a schedule during an update", err)
	}
	f.s.DB.Exec("DELETE FROM settings WHERE key='ludock.update'")
	f.s.Run(ctx, due+2*60_000)
	if f.operations(t) != 1 || f.first(t, friend).LastSlot == "" {
		t.Fatal("a run due during an update didn't go ahead after it")
	}

	// A restart due while the game is still starting, as after another
	// schedule at the same time, waits until it answers, and goes ahead on
	// the last check of its grace period if it never does.
	f.s.DB.Exec("DELETE FROM operations")
	f.s.DB.Exec("DELETE FROM schedules")
	f.grant(t, authz.ServerView, authz.ServerRestart, authz.SchedulesManage)
	restart := base
	restart.Action = "restart"
	if _, err := f.s.Create(ctx, friend, friendSession, f.serverID, restart); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Servers.Observer.Docker.Start(ctx, f.obs.ContainerID); err != nil {
		t.Fatal(err)
	}
	starting := true
	f.s.Servers.Looping = func(context.Context, string, servers.Container) bool { return starting }
	f.s.Run(ctx, due)
	if f.operations(t) != 0 || f.first(t, friend).LastSlot != "" {
		t.Fatal("restarted a game still starting")
	}
	starting = false
	f.s.Run(ctx, due+60_000)
	if f.operations(t) != 1 {
		t.Fatal("did not restart once the game answered")
	}
	f.s.DB.Exec("DELETE FROM operations")
	f.s.DB.Exec("UPDATE schedules SET last_slot=NULL,last_result=NULL")
	starting = true
	f.s.Run(ctx, due+schedtime.RecurringGraceMs-10_000)
	if f.operations(t) != 1 {
		t.Fatal("did not go ahead at the end of the grace period")
	}
}

// Revoked actions, disabled or deleted owners, and paused sharing stop a
// schedule. An administrator saving a deleted owner's schedule takes it over.
func TestScheduleAuthorityChanges(t *testing.T) {
	f := setup(t)
	f.s.Create(ctx, friend, friendSession, f.serverID, base)
	if f.first(t, friend).NextRunAt == 0 {
		t.Fatal("no next run")
	}
	f.grant(t, authz.ServerView, authz.SchedulesManage)
	f.s.Run(ctx, due)
	schedule := f.first(t, admin)
	if f.operations(t) != 0 || !strings.HasPrefix(schedule.LastResult, "Suspended: the schedule owner can no longer") ||
		schedule.NextRunUnavailableReason != ActionAccessRemoved {
		t.Fatal(schedule)
	}
	f.grant(t, authz.ServerView, authz.ServerStart, authz.SchedulesManage)
	dbtest.UpdateUserAccess(ctx, f.s.DB, friend.ID, db.RoleMember, true)
	f.s.Run(ctx, due+86400_000)
	if f.operations(t) != 0 || f.first(t, admin).NextRunUnavailableReason != OwnerDisabled {
		t.Fatal(f.first(t, admin))
	}
	dbtest.UpdateUserAccess(ctx, f.s.DB, friend.ID, db.RoleMember, false)
	// A material change pauses the friend's schedule until an administrator
	// confirms it, and the same schedule then runs again.
	changed := f.obs
	changed.GameType = "factorio"
	pending, _ := f.s.Identity.Reconcile(ctx, []identity.Observation{changed}, "", 0)
	f.s.Run(ctx, due+2*86400_000)
	if f.operations(t) != 0 || f.first(t, admin).NextRunUnavailableReason != SharingPaused ||
		!strings.HasPrefix(f.first(t, admin).LastResult, "Suspended: the server is paused until an administrator confirms a change to it") {
		t.Fatal(f.first(t, admin))
	}
	if err := f.s.Identity.ResumeSharing(ctx, admin.ID, adminSession, f.serverID, pending[0].BindingRevision); err != nil {
		t.Fatal(err)
	}
	if f.first(t, admin).NextRunUnavailableReason != "" {
		t.Fatal(f.first(t, admin))
	}
	dbtest.DeleteUser(ctx, f.s.DB, friend.ID)
	f.s.Run(ctx, due+3*86400_000)
	schedule = f.first(t, admin)
	if f.operations(t) != 0 || schedule.NextRunUnavailableReason != OwnerMissing || schedule.OwnerName != "" ||
		schedule.LastResult != "Suspended: the schedule owner no longer exists" {
		t.Fatal(schedule)
	}
	if _, err := f.s.Update(ctx, admin, adminSession, f.serverID, schedule.ID, schedule.Revision, schedule.Input); err != nil {
		t.Fatal(err)
	}
	f.s.Run(ctx, due+4*86400_000)
	if schedule = f.first(t, admin); f.operations(t) != 1 || schedule.OwnerName != admin.Username {
		t.Fatal(schedule)
	}
}

func TestStaleEditsAndOwnership(t *testing.T) {
	f := setup(t)
	schedule, _ := f.s.Create(ctx, friend, friendSession, f.serverID, base)
	if _, err := f.s.SetEnabled(ctx, friend, friendSession, f.serverID, schedule.ID, 1, false); err != nil {
		t.Fatal(err)
	}
	later := base
	later.Time = "09:00"
	if _, err := f.s.Update(ctx, friend, friendSession, f.serverID, schedule.ID, 1, later); !apperr.Is(err, "SCHEDULE_CHANGED") {
		t.Fatal(err)
	}
	if _, err := f.s.SetEnabled(ctx, friend, friendSession, f.serverID, schedule.ID, 1, true); !apperr.Is(err, "SCHEDULE_CHANGED") {
		t.Fatal(err)
	}
	current := f.first(t, friend)
	if current.Revision != 2 || current.Enabled || current.Time != "08:00" {
		t.Fatal(current)
	}
	// A member can't change another owner's schedule; a stale admin
	// principal is rechecked.
	owned, _ := f.s.Create(ctx, admin, adminSession, f.serverID, base)
	stale := &db.SessionUser{ID: friend.ID, Username: friend.Username, Role: db.RoleAdmin}
	if _, err := f.s.Update(ctx, stale, friendSession, f.serverID, owned.ID, 1, later); !apperr.Is(err, "NOT_FOUND") {
		t.Fatal(err)
	}
	backup := base
	backup.Action = "backup"
	if _, err := f.s.Update(ctx, friend, friendSession, f.serverID, schedule.ID, 2, backup); !apperr.Is(err, "FORBIDDEN") {
		t.Fatal(err)
	}
	if _, err := f.s.Update(ctx, admin, adminSession, f.serverID, schedule.ID, 2, backup); err == nil || !strings.Contains(err.Error(), "can no longer") {
		t.Fatal(err)
	}
}

// Pausing allowed after revocation but not resume.
func TestPauseAfterRevocation(t *testing.T) {
	f := setup(t)
	schedule, _ := f.s.Create(ctx, friend, friendSession, f.serverID, base)
	f.grant(t, authz.ServerView, authz.SchedulesManage)
	paused, err := f.s.SetEnabled(ctx, friend, friendSession, f.serverID, schedule.ID, 1, false)
	if err != nil || paused.Enabled || paused.NextRunAt != 0 {
		t.Fatal(paused, err)
	}
	for _, actor := range []*db.SessionUser{friend, admin} {
		if _, err := f.s.SetEnabled(ctx, actor, session(actor), f.serverID, schedule.ID, 2, true); err == nil {
			t.Fatal("resumed without action access")
		}
	}
}

func TestOneTimeSchedules(t *testing.T) {
	f := setup(t)
	once := Input{Kind: "once", Action: "restart", Enabled: true, Date: "2026-09-09", Time: "08:00", Timezone: "America/Los_Angeles",
		Announcements: &Announcements{LeadMinutes: []int{1}}}
	f.grant(t, authz.ServerView, authz.ServerRestart, authz.SchedulesManage, authz.ConsoleExecute)
	past := once
	past.Date = "2026-09-08"
	if _, err := f.s.Create(ctx, friend, friendSession, f.serverID, past); !apperr.Is(err, "SCHEDULE_TIME_PAST") {
		t.Fatal(err)
	}
	gap := once
	gap.Date, gap.Time = "2027-03-14", "02:30"
	if _, err := f.s.Create(ctx, friend, friendSession, f.serverID, gap); !apperr.Is(err, "SCHEDULE_TIME_INVALID") {
		t.Fatal(err)
	}
	schedule, err := f.s.Create(ctx, friend, friendSession, f.serverID, once)
	if err != nil || schedule.NextRunAt != due {
		t.Fatal(schedule, err)
	}
	f.s.Announce(ctx, due-minute)
	f.s.Wait()
	f.s.Run(ctx, due-1)
	if f.claims(t) != 1 || f.operations(t) != 0 {
		t.Fatal("expected just the warning before the restart was due")
	}
	f.s.Run(ctx, due)
	if f.operations(t) != 1 {
		t.Fatal("restart did not queue on time")
	}
	if _, err := f.s.DB.Exec("UPDATE operations SET status='succeeded'"); err != nil {
		t.Fatal(err)
	}
	f.s.Run(ctx, due+2*minute)
	current := f.first(t, friend)
	if f.operations(t) != 1 || current.CompletedAt == 0 || current.NextRunAt != 0 {
		t.Fatal(current)
	}
	// A run missed while Ludock was stopped is recorded, not replayed.
	missedRun := once
	missedRun.Date = "2026-09-10"
	second, err := f.s.Create(ctx, friend, friendSession, f.serverID, missedRun)
	if err != nil {
		t.Fatal(err)
	}
	f.s.Run(ctx, second.NextRunAt+schedtime.OneTimeGraceMs)
	list, err := f.s.List(ctx, friend, f.serverID)
	if err != nil || !slices.ContainsFunc(list, func(s Schedule) bool {
		return s.ID == second.ID && s.CompletedAt != 0 && s.LastResult == "Missed: Ludock was not running at the scheduled time"
	}) {
		t.Fatal("missed run not recorded", list, err)
	}
	if f.operations(t) != 1 {
		t.Fatal("missed run replayed")
	}
}

// Invalid saved schedules are reported not run.
func TestInvalidSavedSchedules(t *testing.T) {
	f := setup(t)
	f.s.DB.Exec(`INSERT INTO schedules(id,server_id,owner_id,input_json,binding_revision,created_at,changed_at) VALUES('33333333-3333-4333-8333-333333333333',?,?,'{"kind":"recurring","action":"explode"}',1,1,1)`,
		f.serverID, friend.ID)
	f.s.Run(ctx, due)
	var result string
	f.s.DB.QueryRow("SELECT last_result FROM schedules").Scan(&result)
	if result != "Suspended: saved schedule configuration is invalid; recreate this schedule" || f.operations(t) != 0 {
		t.Fatal(result)
	}
	if list, err := f.s.List(ctx, admin, f.serverID); err != nil || len(list) != 1 {
		t.Fatal("damaged schedule hides the list", err)
	}
}

// Warning is claimed only when the claim commits.
func TestWarningClaimCommits(t *testing.T) {
	f := setup(t)
	schedule, err := f.s.Create(ctx, admin, adminSession, f.serverID, base)
	if err != nil {
		t.Fatal(err)
	}
	r := &row{id: schedule.ID, revision: schedule.Revision}
	// The cleanup of an expired warning in the claim transaction fails,
	// rolling back the insert.
	for _, statement := range []string{
		`INSERT INTO schedule_announcements(schedule_id,slot,lead_minutes) VALUES ('` + schedule.ID + `','2026-09-01T08:00',5)`,
		`CREATE TRIGGER fail_cleanup BEFORE DELETE ON schedule_announcements BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`} {
		if _, err := f.s.DB.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	slot := "2026-09-09T08:00"
	if f.s.claimAnnouncement(ctx, r, slot, 5, due) {
		t.Fatal("claimed a warning whose claim rolled back")
	}
	f.s.DB.Exec("DROP TRIGGER fail_cleanup")
	if !f.s.claimAnnouncement(ctx, r, slot, 5, due) || f.s.claimAnnouncement(ctx, r, slot, 5, due) {
		t.Fatal("a committed claim must be taken exactly once")
	}
}

// Run read before an edit leaves the slot to the edit.
func TestRunRacingAnEdit(t *testing.T) {
	f := setup(t)
	schedule, err := f.s.Create(ctx, friend, friendSession, f.serverID, base)
	if err != nil {
		t.Fatal(err)
	}
	stale, _ := f.s.get(ctx, f.s.DB, schedule.ID, f.serverID)
	// An edit that keeps this Wednesday's slot.
	edited := base
	edited.Days = []int{1, 2, 3, 4, 5, 6}
	if _, err := f.s.Update(ctx, friend, friendSession, f.serverID, schedule.ID, schedule.Revision, edited); err != nil {
		t.Fatal(err)
	}
	f.s.runOne(ctx, stale, due)
	if f.operations(t) != 0 {
		t.Fatal("queued the edited schedule's old revision")
	}
	f.s.Run(ctx, due)
	var input string
	f.s.DB.QueryRow("SELECT input_json FROM operations").Scan(&input)
	if !strings.Contains(input, `"scheduleRevision":2`) {
		t.Fatal(input)
	}
}

// Writes stop when access changed after their checks.
func TestWritesRecheckAccess(t *testing.T) {
	f := setup(t)
	before, err := authorityState(ctx, f.s.DB, f.serverID, friend.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The friend loses schedules.manage after a write's checks ran.
	f.grant(t, authz.ServerView, authz.ServerStart)
	err = f.s.DB.Tx(ctx, func(tx *sql.Tx) error { return assertUnchanged(ctx, tx, before, f.serverID, friend.ID) })
	if !errors.Is(err, errAccessChanged) {
		t.Fatal(err)
	}
}

func TestInternalErrorsLeaveTheSlotToRetry(t *testing.T) {
	f := setup(t)
	if _, err := f.s.Create(ctx, friend, friendSession, f.serverID, base); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.DB.Exec("ALTER TABLE operations RENAME TO operations_unavailable"); err != nil {
		t.Fatal(err)
	}
	f.s.Run(ctx, due)
	f.s.DB.Exec("ALTER TABLE operations_unavailable RENAME TO operations")
	f.s.Run(ctx, due+15_000)
	if f.operations(t) != 1 {
		t.Fatal("a database error consumed the slot")
	}
}

// Schedule removed right after creation is not found.
func TestScheduleRemovedAfterCreate(t *testing.T) {
	f := setup(t)
	// The schedule is deleted as soon as it commits.
	if _, err := f.s.DB.Exec(`CREATE TRIGGER gone AFTER INSERT ON schedules BEGIN DELETE FROM schedules WHERE id = NEW.id; END`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Create(ctx, friend, friendSession, f.serverID, base); !apperr.Is(err, "NOT_FOUND") {
		t.Fatal(err)
	}
}

func TestConcurrentScheduleWritesDoNotStall(t *testing.T) {
	f := setup(t)
	var created []Schedule
	for range 8 {
		schedule, err := f.s.Create(ctx, admin, adminSession, f.serverID, base)
		if err != nil {
			t.Fatal(err)
		}
		created = append(created, *schedule)
	}
	// More writers than pooled connections: none may wait on another for a
	// connection while holding the write lock.
	started := time.Now()
	errs := make(chan error, len(created))
	for _, schedule := range created {
		go func() {
			_, err := f.s.SetEnabled(ctx, admin, adminSession, f.serverID, schedule.ID, schedule.Revision, false)
			errs <- err
		}()
	}
	for range created {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	// A writer stalled behind another waits out SQLite's 5-second busy timeout.
	if elapsed := time.Since(started); elapsed > 4*time.Second {
		t.Fatal("concurrent writes stalled for", elapsed)
	}
}

// A command schedule takes one trimmed line of at most MaxCommandLength
// characters without control characters, and other actions take none.
func TestCommandInputValidation(t *testing.T) {
	command := func(text string) Input {
		input := base
		input.Action, input.Command = "command", text
		return input
	}
	trimmed := command("  say hello  ")
	if err := trimmed.Validate(); err != nil || trimmed.Command != "say hello" {
		t.Fatal(err, trimmed.Command)
	}
	longest := command(strings.Repeat("é", MaxCommandLength))
	if err := longest.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"", "   ", strings.Repeat("a", MaxCommandLength+1), "save-all\nstop", "save-all\rstop",
		"say\thi", "say \x00", "say \x7f", "say \u0085stop", "say  stop", "say  stop", "say \xff"} {
		input := command(text)
		if err := input.Validate(); !apperr.Is(err, "INVALID_REQUEST") {
			t.Errorf("%q: %v", text, err)
		}
	}
	start := base
	start.Command = "save-all"
	if err := start.Validate(); !apperr.Is(err, "INVALID_REQUEST") {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(longest)
	if saved, err := ParseSaved(string(encoded)); err != nil || saved.Command != longest.Command || payloadSize(longest) != nil {
		t.Fatal(err)
	}
}

// Saving or resuming a command schedule needs console access, even in a
// request the form would not send, and a run whose owner lost it is refused
// without queueing anything.
func TestCommandSchedulesNeedConsoleAccess(t *testing.T) {
	f := setup(t)
	input := base
	input.Action, input.Command = "command", "save-all"
	if _, err := f.s.Create(ctx, friend, friendSession, f.serverID, input); !apperr.Is(err, "FORBIDDEN") {
		t.Fatal(err)
	}
	f.grant(t, authz.ServerView, authz.ConsoleExecute, authz.SchedulesManage)
	schedule, err := f.s.Create(ctx, friend, friendSession, f.serverID, input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.SetEnabled(ctx, friend, friendSession, f.serverID, schedule.ID, 1, false); err != nil {
		t.Fatal(err)
	}
	f.grant(t, authz.ServerView, authz.SchedulesManage)
	if _, err := f.s.SetEnabled(ctx, friend, friendSession, f.serverID, schedule.ID, 2, true); !apperr.Is(err, "FORBIDDEN") {
		t.Fatal(err)
	}
	f.grant(t, authz.ServerView, authz.ConsoleExecute, authz.SchedulesManage)
	if _, err := f.s.SetEnabled(ctx, friend, friendSession, f.serverID, schedule.ID, 2, true); err != nil {
		t.Fatal(err)
	}
	f.grant(t, authz.ServerView, authz.SchedulesManage)
	f.s.Run(ctx, due)
	if last := f.first(t, friend); f.operations(t) != 0 || !strings.HasPrefix(last.LastResult, "Suspended: the schedule owner can no longer do this action") {
		t.Fatal(last.LastResult)
	}
}

// A command due while the server is busy is skipped for that slot, without
// waiting, retrying, or notifying.
func TestCommandSkippedWhileServerBusy(t *testing.T) {
	f := setup(t)
	var notified []string
	f.s.Queue = func(_ context.Context, _ *sql.Tx, _ notify.Alert, key, message string) (bool, error) {
		notified = append(notified, key)
		return true, nil
	}
	input := base
	input.Action, input.Command = "command", "save-all"
	if _, err := f.s.Create(ctx, admin, adminSession, f.serverID, input); err != nil {
		t.Fatal(err)
	}
	release, err := f.s.Locks.Acquire([]string{locks.ServerKey(f.serverID)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.s.Run(ctx, due)
	release()
	f.s.Run(ctx, due+15_000)
	last := f.first(t, admin)
	if f.operations(t) != 0 || last.LastResult != string(SkipBusy) || last.LastRunAt != due || len(notified) != 0 {
		t.Fatal(last, notified)
	}
}

// Everyone who manages a server's schedules sees all of them, with their
// owners, but another owner's console command only once they could send it
// themselves.
func TestOthersCommandsNeedConsoleAccess(t *testing.T) {
	f := setup(t)
	command := base
	command.Action, command.Command = "command", "op someone"
	if _, err := f.s.Create(ctx, admin, adminSession, f.serverID, command); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Create(ctx, friend, friendSession, f.serverID, base); err != nil {
		t.Fatal(err)
	}
	owned := func() Schedule {
		list, err := f.s.List(ctx, friend, f.serverID)
		if err != nil || len(list) != 2 {
			t.Fatal(list, err)
		}
		index := slices.IndexFunc(list, func(item Schedule) bool { return item.OwnerID == admin.ID })
		if other := list[1-index]; other.OwnerName != "friend" || list[index].OwnerName != "owner" {
			t.Fatal(list)
		}
		return list[index]
	}
	if command := owned(); command.Command != "" || !command.CommandHidden {
		t.Fatal("showed another owner's command without console access")
	}
	f.grant(t, authz.ServerView, authz.ServerStart, authz.SchedulesManage, authz.ConsoleExecute)
	if command := owned(); command.Command != "op someone" || command.CommandHidden {
		t.Fatal(command)
	}
}
