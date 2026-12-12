package events

import (
	"context"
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
	"github.com/Crunging/Ludock/internal/self"
	"github.com/Crunging/Ludock/internal/servers"
)

var ctx = context.Background()

type recorder struct {
	mu       sync.Mutex
	user     *db.SessionUser
	messages []Event
	closed   bool
}

func (r *recorder) subscriber(d *db.DB) *Subscriber {
	return &Subscriber{
		Validate: func(context.Context) *db.SessionUser { return r.user },
		Send:     func(event Event) { r.mu.Lock(); r.messages = append(r.messages, event); r.mu.Unlock() },
		Close:    func(string) { r.mu.Lock(); r.closed = true; r.mu.Unlock() },
	}
}

func (r *recorder) events() []Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Event(nil), r.messages...)
}

type fixture struct {
	engine        *fakedocker.Engine
	hub           *Hub
	authz         *authz.Service
	first, second string
	refreshes     atomic.Int32
	admin, friend *db.SessionUser
	stranger      *db.SessionUser
	// adminSession is the admin's token hash.
	adminSession string
}

func setup(t *testing.T) *fixture {
	t.Helper()
	engine, err := fakedocker.Start(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { engine.Close() })
	d := dbtest.Open(t)
	store := &identity.Store{DB: d}
	authorization := &authz.Service{DB: d, Servers: store}
	service := &servers.Service{DB: d, Identity: store, Authz: authorization, Observer: &servers.Observer{Docker: docker.New(engine.Socket), Own: self.New(nil, "")}}
	f := &fixture{engine: engine, authz: authorization,
		admin:    &db.SessionUser{ID: "admin", Role: db.RoleAdmin},
		friend:   &db.SessionUser{ID: "friend", Role: db.RoleMember},
		stranger: &db.SessionUser{ID: "stranger", Role: db.RoleMember}}
	for _, user := range []*db.SessionUser{f.admin, f.friend, f.stranger} {
		d.CreateUser(ctx, db.UserRecord{User: db.User{ID: user.ID, Username: user.ID, Role: user.Role, CreatedAt: 1}, PasswordHash: "x"})
	}
	f.adminSession = dbtest.Session(t, d, f.admin.ID)
	f.first = engine.AddContainer(fakedocker.GameOptions{ID: "first", Name: "first", Image: "itzg/minecraft-server", Running: true})
	f.second = engine.AddContainer(fakedocker.GameOptions{ID: "second", Name: "second", Image: "itzg/minecraft-server", Running: true})
	if _, err := service.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	f.hub = &Hub{Docker: docker.New(engine.Socket), Identity: store, Authz: authorization,
		Refresh: func(ctx context.Context) error { f.refreshes.Add(1); _, err := service.RefreshNow(ctx); return err }}
	t.Cleanup(f.hub.Stop)
	logical, _ := store.List(ctx, "")
	for _, server := range logical {
		if server.ContainerID == "first" {
			authorization.Share(ctx, f.admin, f.adminSession, "friend", server.ID, []authz.Capability{authz.ServerView})
		}
	}
	return f
}

func (f *fixture) client(user *db.SessionUser) *recorder {
	r := &recorder{user: user}
	f.hub.mu.Lock()
	if f.hub.subscribers == nil {
		f.hub.subscribers = map[*Subscriber]bool{}
	}
	f.hub.subscribers[r.subscriber(nil)] = true
	f.hub.mu.Unlock()
	return r
}

func TestDecodeSkipsMalformedAndBoundsRecords(t *testing.T) {
	var events []dockerEvent
	Decode(strings.NewReader("malformed\nnull\n[]\n{\"Action\":\"start\"}\n"), func(event dockerEvent) { events = append(events, event) })
	if len(events) != 1 {
		t.Fatal(events)
	}
	if err := Decode(strings.NewReader(strings.Repeat("a", 1<<20+1)), func(dockerEvent) {}); err == nil {
		t.Fatal("accepted oversized record")
	}
}

// Each viewer gets only their servers' events. A batch that starts games
// prompts one player check across all their open pages.
func TestScopedDelivery(t *testing.T) {
	f := setup(t)
	owner, allowed, denied := f.client(f.admin), f.client(f.friend), f.client(f.stranger)
	polls := 0
	f.hub.Watching = func() { polls++ }
	f.hub.dispatch(ctx, []change{{"start", "second", 1}})
	if len(owner.events()) != 1 || len(allowed.events()) != 0 || len(denied.events()) != 0 {
		t.Fatal(owner.events(), allowed.events(), denied.events())
	}
	if polls != 1 {
		t.Fatal("player checks after a start", polls)
	}
	f.hub.dispatch(ctx, []change{{"stop", "first", 1}})
	if events := allowed.events(); len(events) != 1 || !identity.ValidID(events[0].ServerID) || events[0].Action != "stop" {
		t.Fatal(events)
	}
	f.hub.dispatch(ctx, []change{{"health_status: healthy", "first", 2}, {"health_status: healthy", "second", 2}})
	if polls != 2 {
		t.Fatal("player checks after a stop and both games becoming healthy", polls)
	}
	// A removed server sends former viewers a content-free refresh.
	f.engine.RemoveContainer("first")
	f.hub.dispatch(ctx, []change{{"destroy", "first", 2}})
	if events := allowed.events(); events[len(events)-1] != (Event{Action: "refresh", Time: 2}) {
		t.Fatal(events)
	}
	if len(denied.events()) != 0 {
		t.Fatal("stranger saw an event")
	}
}

// A change Ludock read itself, such as who is online, reaches only the
// server's current viewers.
func TestChangedReachesOnlyViewers(t *testing.T) {
	f := setup(t)
	owner, allowed, denied := f.client(f.admin), f.client(f.friend), f.client(f.stranger)
	logical, _ := f.hub.Identity.List(ctx, "")
	for _, server := range logical {
		f.hub.Changed(ctx, server.ID)
	}
	if len(owner.events()) != 2 || len(denied.events()) != 0 {
		t.Fatal(owner.events(), denied.events())
	}
	if events := allowed.events(); len(events) != 1 || events[0].Action != "changed" || !identity.ValidID(events[0].ServerID) {
		t.Fatal(events)
	}
}

// Alerts, sharing changes and the public address reach different viewers
// without naming the servers.
func TestRefreshReachesIntendedViewers(t *testing.T) {
	f := setup(t)
	owner, allowed, denied := f.client(f.admin), f.client(f.friend), f.client(f.stranger)
	f.hub.NotifyAdmins(ctx)
	if events := owner.events(); len(events) != 1 || events[0].Action != "refresh" || events[0].ServerID != "" {
		t.Fatal(events)
	}
	if len(allowed.events()) != 0 || len(denied.events()) != 0 {
		t.Fatal(allowed.events(), denied.events())
	}
	logical, _ := f.hub.Identity.List(ctx, "")
	f.hub.SharingChanged(ctx, f.stranger.ID, logical[0].ID)
	if events := denied.events(); len(events) != 1 || events[0].Action != "refresh" || events[0].ServerID != "" {
		t.Fatal(events)
	}
	if len(owner.events()) != 1 || len(allowed.events()) != 0 {
		t.Fatal(owner.events(), allowed.events())
	}
	for _, server := range logical {
		f.hub.ServerListChanged(ctx, server.ID)
	}
	if events := allowed.events(); len(events) != 1 || events[0].Action != "refresh" || events[0].ServerID != "" {
		t.Fatal(events)
	}
	if len(owner.events()) != 3 || len(denied.events()) != 1 {
		t.Fatal(owner.events(), denied.events())
	}
	f.hub.PublicAddressChanged(ctx)
	if events := allowed.events(); len(events) != 2 || events[1].Action != "refresh" || events[1].ServerID != "" {
		t.Fatal(events)
	}
	if len(owner.events()) != 4 || len(denied.events()) != 1 {
		t.Fatal(owner.events(), denied.events())
	}
}

func TestIgnoresExecAndUnknownContainers(t *testing.T) {
	if _, ok := stateChange(dockerEvent{Action: "exec_create: secret-password"}); ok {
		t.Fatal("exec event accepted")
	}
	// A helper's start and destroy would otherwise force a discovery each.
	var helper dockerEvent
	helper.Action, helper.Actor.ID = "destroy", "abc123"
	helper.Actor.Attributes = map[string]string{"ludock.internal": "console-helper"}
	if _, ok := stateChange(helper); ok {
		t.Fatal("helper event accepted")
	}
	f := setup(t)
	owner := f.client(f.admin)
	f.hub.dispatch(ctx, []change{{"start", "unknown-container", 1}})
	if len(owner.events()) != 0 {
		t.Fatal(owner.events())
	}
}

// Rechecks grants and accounts before each event.
func TestEventsRecheckAccess(t *testing.T) {
	f := setup(t)
	socket := f.client(f.friend)
	f.hub.Watching = func() { t.Fatal("requested players for a game the viewer lost access to") }
	f.authz.DB.ExecContext(ctx, "DELETE FROM server_grants WHERE user_id = ?", "friend")
	f.hub.dispatch(ctx, []change{{"start", "first", 1}})
	if len(socket.events()) != 0 {
		t.Fatal(socket.events())
	}
	dbtest.UpdateUserAccess(ctx, f.authz.DB, "friend", db.RoleMember, true)
	f.hub.dispatch(ctx, []change{{"start", "first", 1}})
	if !socket.closed {
		t.Fatal("disabled account not closed")
	}
}

func TestBurstSharesOneRefreshPerBatch(t *testing.T) {
	f := setup(t)
	owner := &recorder{user: f.admin}
	unsubscribe := f.hub.Subscribe(owner.subscriber(nil))
	defer unsubscribe()
	// Let the stream connect before Docker emits the burst.
	time.Sleep(100 * time.Millisecond)
	for _, id := range []string{"first", "second"} {
		f.engine.Update(id, func(c *fakedocker.Container) { c.State.Running = false; c.State.Status = "exited" })
	}
	client := docker.New(f.engine.Socket)
	client.Start(ctx, "first")
	client.Start(ctx, "second")
	client.Stop(ctx, "first", nil)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && len(owner.events()) < 2 {
		time.Sleep(10 * time.Millisecond)
	}
	if len(owner.events()) < 2 || f.refreshes.Load() > 3 {
		t.Fatalf("events %v, refreshes %d", owner.events(), f.refreshes.Load())
	}
}
