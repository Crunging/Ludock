package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Crunging/Ludock/internal/auth"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/db/dbtest"
	"github.com/Crunging/Ludock/internal/docker"
	"github.com/Crunging/Ludock/internal/docker/fakedocker"
	"github.com/Crunging/Ludock/internal/monitor"
	"github.com/Crunging/Ludock/internal/notify"
	"github.com/Crunging/Ludock/internal/schedtime"
	"github.com/Crunging/Ludock/internal/schedules"
	"github.com/Crunging/Ludock/internal/web/views"
)

type postingAs struct {
	session *auth.Principal
	csrf    string
}

// Players can't reach loopback, private, or link-local addresses, nor names
// only a local network resolves, from elsewhere.
func TestLocalHost(t *testing.T) {
	t.Parallel()
	for _, host := range []string{"127.0.0.1", "::1", "localhost", "panel.localhost", "10.0.0.5", "172.16.3.4", "192.168.1.20",
		"fd00::1", "fe80::1", "169.254.1.1", "::ffff:192.168.1.2", "0.0.0.0", "nas", "nas.local", "box.lan", "server.home.arpa",
		"NAS.LOCAL.", "[::1]", "[fd00::1]"} {
		if !localHost(host) {
			t.Error("not local:", host)
		}
	}
	for _, host := range []string{"203.0.113.10", "2001:db8::1", "play.example.com", "100.100.1.1", "[2001:db8::1]", ""} {
		if localHost(host) {
			t.Error("local:", host)
		}
	}
	if !loopbackHost("127.0.0.1") || !loopbackHost("[::1]") || !loopbackHost("localhost") || loopbackHost("192.168.1.20") {
		t.Fatal("loopback")
	}
}

// Nightly backups start at 04:00 a quarter hour apart, avoiding existing
// backups and each server's other schedules across daylight-saving changes.
func TestBackupTimesStaggerAcrossDaylightSaving(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	idle := func(count int) [][]schedules.Input { return make([][]schedules.Input, count) }
	if times := backupTimes(nil, idle(3), "UTC", now); !slices.Equal(times, []string{"04:00", "04:15", "04:30"}) {
		t.Fatal(times)
	}
	paused := nightlyBackup("04:30", "UTC")
	paused.Enabled = false
	taken := []schedules.Input{nightlyBackup("04:00", "UTC"), paused}
	if times := backupTimes(taken, idle(3), "UTC", now); !slices.Equal(times, []string{"04:15", "04:45", "05:00"}) {
		t.Fatal(times)
	}
	// A Monday restart in UTC takes Tuesday at 04:00 in Tokyo on the first server.
	restart := schedules.Input{Kind: "recurring", Action: "restart", Enabled: true, Time: "19:00", Timezone: "UTC", Days: []int{1}}
	if times := backupTimes(nil, [][]schedules.Input{{restart}, nil}, "Asia/Tokyo", now); !slices.Equal(times, []string{"04:15", "04:00"}) {
		t.Fatal(times)
	}
	// Berlin is one hour ahead of UTC in winter and two in summer.
	taken = []schedules.Input{nightlyBackup("03:00", "UTC")}
	if times := backupTimes(taken, idle(4), "Europe/Berlin", now); !slices.Equal(times, []string{"04:15", "04:30", "04:45", "05:15"}) {
		t.Fatal(times)
	}
	if times := backupTimes(nil, idle(9), "UTC", now); times[8] != "04:05" {
		t.Fatal(times)
	}
	if times := backupTimes(nil, idle(30), "UTC", now); len(times) != 30 || times[24] != "04:00" {
		t.Fatal(times)
	}
	times := backupTimes(nil, idle(8), "UTC", now)
	for _, zone := range []string{"America/New_York", "Europe/Berlin", "Australia/Sydney", "Australia/Lord_Howe", "America/Santiago",
		"America/Havana", "Asia/Beirut", "Africa/Casablanca", "Pacific/Auckland", "America/St_Johns"} {
		location, _ := schedtime.Location(zone)
		for day := 0; day < 366; day++ {
			// 03:00 exists on every day in these zones; midnight doesn't in Santiago.
			before := time.Date(2026, 1, 1+day, 3, 0, 0, 0, location)
			date := before.Format("2006-01-02 ")
			var previous int64
			for index, at := range times {
				input := schedtime.Input{Kind: "recurring", Enabled: true, Time: at, Timezone: zone, Days: []int{0, 1, 2, 3, 4, 5, 6}}
				next, ok := schedtime.NextRun(input, before.UnixMilli(), "")
				if run := time.UnixMilli(next).In(location); !ok || run.Format("2006-01-02 15:04") != date+at {
					t.Fatalf("%s %s%s: %v %v", zone, date, at, run, ok)
				}
				if index > 0 && next-previous != 15*60_000 {
					t.Fatalf("%s %s%s is %d ms after the one before", zone, date, at, next-previous)
				}
				previous = next
			}
		}
	}
}

// Requests the list never sends: a member's, one without the session's
// CSRF token, an unknown item, and a missing time zone change nothing.
// Automatic restart stays off.
func TestChecklistRefusesForgedRequests(t *testing.T) {
	t.Parallel()
	p := newPages(t)
	ctx := context.Background()
	member := p.user("u-member", "member", db.RoleMember)
	post := func(target string, principal *postingAs, values url.Values) int {
		values.Set("_csrf", principal.csrf)
		return p.do("POST", target, principal.session, strings.NewReader(values.Encode()), map[string]string{"HX-Request": "true"}).Code
	}
	asMember := &postingAs{member, CSRFToken(member.Token)}
	forged := &postingAs{p.admin, "not-a-token"}
	asAdmin := &postingAs{p.admin, CSRFToken(p.admin.Token)}
	for _, attempt := range []struct {
		as     *postingAs
		target string
		values url.Values
		status int
	}{
		{asMember, "/checklist/backups", url.Values{"timezone": {"UTC"}}, http.StatusForbidden},
		{forged, "/checklist/backups", url.Values{"timezone": {"UTC"}}, http.StatusForbidden},
		{asAdmin, "/checklist/backups", url.Values{"timezone": {"Mars/Olympus"}}, http.StatusBadRequest},
		{asMember, "/checklist/recovery", url.Values{"server": {p.server}}, http.StatusForbidden},
		{forged, "/checklist/recovery", url.Values{"server": {p.server}}, http.StatusForbidden},
		{asMember, "/checklist/restore", url.Values{}, http.StatusForbidden},
		{forged, "/checklist/restore", url.Values{}, http.StatusForbidden},
		{asMember, "/checklist/address/dismiss", url.Values{}, http.StatusForbidden},
		{forged, "/checklist/address/dismiss", url.Values{}, http.StatusForbidden},
		{asAdmin, "/checklist/everything/dismiss", url.Values{}, http.StatusNotFound},
	} {
		if status := post(attempt.target, attempt.as, attempt.values); status != attempt.status {
			t.Fatal(attempt.target, attempt.values, status)
		}
	}
	if dismissed := p.web.checklistDismissed(ctx, p.admin.User.ID); len(dismissed) != 0 {
		t.Fatal(dismissed)
	}
	if list, err := p.app.Schedules.List(ctx, &p.admin.User, p.server); err != nil || len(list) != 0 {
		t.Fatal(list, err)
	}
	if availability, err := p.app.Monitor.Get(ctx, p.server); err != nil || availability.Policy.Recover {
		t.Fatal(availability, err)
	}
	if response := p.do("GET", "/fragments/checklist", member, nil, map[string]string{"HX-Request": "true"}); response.Code != http.StatusForbidden {
		t.Fatal(response.Code)
	}
	// The administrator's own dismissal is remembered once and audited.
	for range 2 {
		if status := post("/checklist/address/dismiss", asAdmin, url.Values{}); status != http.StatusOK {
			t.Fatal(status)
		}
	}
	if dismissed := p.web.checklistDismissed(ctx, p.admin.User.ID); !slices.Equal(dismissed, []string{views.ChecklistAddress}) {
		t.Fatal(dismissed)
	}
	other := p.user("u-second", "second", db.RoleAdmin)
	if post("/checklist/two-factor/dismiss", asAdmin, url.Values{}) != http.StatusOK || !slices.Equal(p.web.checklistDismissed(ctx, other.User.ID), []string{views.ChecklistAddress}) {
		t.Fatal("personal dismissal affected another account")
	}
	if post("/checklist/restore", &postingAs{other, CSRFToken(other.Token)}, url.Values{}) != http.StatusOK || !slices.Equal(p.web.checklistDismissed(ctx, p.admin.User.ID), []string{views.ChecklistTwoFactor}) {
		t.Fatal("restored another account's suggestion")
	}
}

// A stale confirmation cannot move a backup or add one beside a suspended schedule.
// The checklist links to each suspended server and keeps unrelated servers
// out of the folder reminder.
func TestChecklistBackupsRecheckPlans(t *testing.T) {
	t.Parallel()
	p := newDataPages(t)
	ctx := context.Background()
	if err := p.app.DB.SetSetting(ctx, p.app.DB, "backups", map[string]any{"destination": t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	// While the confirmation is open, a new server takes the first slot.
	var proposal string
	for _, item := range p.web.checklistView(httptest.NewRequest("GET", "/", nil), &Request{Principal: p.admin}).Items {
		if item.Key == views.ChecklistBackups {
			proposal = item.Options[0].Name
		}
	}
	if proposal == "" {
		t.Fatal("missing nightly backup proposal")
	}
	values := url.Values{"_csrf": {CSRFToken(p.admin.Token)}, "timezone": {"UTC"}, "server": {proposal}}
	removed := p.engine.AddContainer(fakedocker.GameOptions{Name: "minecraft", Image: "itzg/minecraft-server",
		Mounts: []docker.MountPoint{{Type: "volume", Name: "minecraft-data", Destination: "/data", RW: true}}})
	response := p.do("POST", "/checklist/backups", p.admin, strings.NewReader(values.Encode()), map[string]string{"HX-Request": "true"})
	if list, err := p.app.Schedules.List(ctx, &p.admin.User, p.server); err != nil || len(list) != 0 || !strings.Contains(response.Body.String(), "Backup plans changed") {
		t.Fatal("changed the approved time without asking", list, err)
	}
	p.engine.Update(p.engine.Recreate(removed, nil), func(c *fakedocker.Container) { c.HostConfig = map[string]any{"AutoRemove": true} })
	if _, err := p.app.Servers.RefreshNow(ctx); err != nil {
		t.Fatal(err)
	}
	other := p.user("u-other", "other", db.RoleAdmin)
	nightly := schedules.Input{Kind: "recurring", Action: "backup", Enabled: true, Time: "04:00", Timezone: "UTC", Days: []int{0, 1, 2, 3, 4, 5, 6}}
	if _, err := p.app.Schedules.Create(ctx, &other.User, other.TokenHash, p.server, nightly); err != nil {
		t.Fatal(err)
	}
	checklist := func() string {
		return p.do("GET", "/fragments/checklist", p.admin, nil, map[string]string{"HX-Request": "true"}).Body.String()
	}
	if body := checklist(); strings.Contains(body, "Back up your servers") {
		t.Fatal(body)
	}
	// When folders are the only issue left, the --rm server doesn't belong here.
	p.engine.AddContainer(fakedocker.GameOptions{Name: "nested", Image: "itzg/minecraft-server", Mounts: []docker.MountPoint{
		{Type: "volume", Name: "world", Destination: "/data", RW: true},
		{Type: "volume", Name: "plugins", Destination: "/data/plugins", RW: true},
	}})
	if _, err := p.app.Servers.RefreshNow(ctx); err != nil {
		t.Fatal(err)
	}
	if body := checklist(); !strings.Contains(body, ">nested</a>") || strings.Contains(body, ">minecraft</a>") {
		t.Fatal(body)
	}
	if err := dbtest.UpdateUserAccess(ctx, p.app.DB, other.User.ID, db.RoleAdmin, true); err != nil {
		t.Fatal(err)
	}
	if page := p.do("GET", "/servers/"+p.server+"?tab=schedules", p.admin, nil, nil).Body.String(); !strings.Contains(page, "Suspended") {
		t.Fatal(page)
	}
	body := checklist()
	if !strings.Contains(body, "Backups are suspended for valheim.") || !strings.Contains(body, ">minecraft</a>") ||
		strings.Contains(body, `hx-post="/checklist/backups"`) {
		t.Fatal(body)
	}
	// With nothing else to schedule, the item's button is its one link.
	if strings.Count(body, "?tab=schedules") != 1 || !strings.Contains(body, "Review schedule") {
		t.Fatal(body)
	}
	p.do("POST", "/checklist/backups", p.admin, strings.NewReader(values.Encode()), map[string]string{"HX-Request": "true"})
	if list, err := p.app.Schedules.List(ctx, &p.admin.User, p.server); err != nil || len(list) != 1 {
		t.Fatal(list, err)
	}

	// Two suspended servers need two different links.
	container := p.engine.AddContainer(fakedocker.GameOptions{Name: "creative", Image: "itzg/minecraft-server",
		Mounts: []docker.MountPoint{{Type: "volume", Name: "creative-data", Destination: "/data", RW: true}}})
	if _, err := p.app.Servers.RefreshNow(ctx); err != nil {
		t.Fatal(err)
	}
	var creative string
	if err := p.app.DB.QueryRowContext(ctx, "SELECT id FROM logical_servers WHERE container_id=?", container).Scan(&creative); err != nil {
		t.Fatal(err)
	}
	owner := p.user("u-owner", "owner", db.RoleAdmin)
	if _, err := p.app.Schedules.Create(ctx, &owner.User, owner.TokenHash, creative, nightly); err != nil {
		t.Fatal(err)
	}
	if err := dbtest.UpdateUserAccess(ctx, p.app.DB, owner.User.ID, db.RoleAdmin, true); err != nil {
		t.Fatal(err)
	}
	body = checklist()
	for id, name := range map[string]string{creative: "creative", p.server: "valheim"} {
		if !strings.Contains(body, `href="/servers/`+id+`?tab=schedules">`+name+`</a>`) {
			t.Errorf("missing schedule link for %s", name)
		}
	}
}

// Automatic restart is offered for a monitored server whose game answers,
// but not while its alerts are paused for maintenance, when restarts can't run.
func TestChecklistRecoverySkipsMaintenance(t *testing.T) {
	t.Parallel()
	p := newPages(t)
	ctx := context.Background()
	offered := func() bool {
		body := p.do("GET", "/fragments/checklist", p.admin, nil, map[string]string{"HX-Request": "true"}).Body.String()
		return strings.Contains(body, "/checklist/recovery")
	}
	if !offered() {
		t.Fatal("not offered for a monitored server")
	}
	policy := monitor.DefaultPolicy()
	policy.Maintenance = true
	if _, err := p.app.Monitor.Configure(ctx, p.admin.User.ID, p.admin.TokenHash, p.server, policy); err != nil {
		t.Fatal(err)
	}
	if offered() {
		t.Fatal("offered during maintenance")
	}
}

// "Get alerts" is done once a destination is on, unless everything sent to
// it has failed; then the item names it and why. A destination that worked
// before and fails now is left to Needs attention.
func TestChecklistAlertsWorking(t *testing.T) {
	t.Parallel()
	on := func(d notify.Destination) notify.Configuration {
		return notify.Configuration{Destination: d, Enabled: true, Configured: true}
	}
	refused := notify.Health{Failed: true, Failing: true, Reason: "Unable to reach ntfy."}
	for _, c := range []struct {
		name           string
		configurations []notify.Configuration
		healths        map[notify.Destination]notify.Health
		on             bool
		unproven       notify.Destination
	}{
		{"none on", []notify.Configuration{{Destination: notify.Ntfy, Configured: true}}, nil, false, ""},
		{"players only", []notify.Configuration{{Destination: notify.Ntfy, Enabled: true, Configured: true, Config: notify.Config{Alerts: notify.PlayerChanges}}}, nil, false, ""},
		{"on, nothing sent yet", []notify.Configuration{on(notify.Ntfy)}, nil, true, ""},
		{"only failures", []notify.Configuration{on(notify.Ntfy)}, map[notify.Destination]notify.Health{notify.Ntfy: refused}, false, notify.Ntfy},
		{"one failed retry", []notify.Configuration{on(notify.Ntfy)},
			map[notify.Destination]notify.Health{notify.Ntfy: {Failed: true, Reason: "Unable to reach ntfy."}}, false, notify.Ntfy},
		{"worked before", []notify.Configuration{on(notify.Ntfy)},
			map[notify.Destination]notify.Health{notify.Ntfy: {Failed: true, Failing: true, Delivered: true}}, true, ""},
		{"another works", []notify.Configuration{on(notify.Ntfy), on(notify.Email)},
			map[notify.Destination]notify.Health{notify.Ntfy: refused, notify.Email: {Delivered: true}}, true, ""},
	} {
		working, unproven, reason := alertsWorking(c.configurations, c.healths)
		if working != c.on || unproven != c.unproven || (unproven != "" && reason != "Unable to reach ntfy.") {
			t.Errorf("%s: %v %q %q", c.name, working, unproven, reason)
		}
	}
	items := checklistItems(checklistState{TwoFactor: true, Unproven: notify.Ntfy, UnprovenReason: "Unable to reach ntfy."})
	if len(items) != 1 || items[0].Key != views.ChecklistAlerts || items[0].Destination != notify.Ntfy {
		t.Fatal(items)
	}
}
