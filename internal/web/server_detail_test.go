package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Crunging/Ludock/internal/auth"
	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/docker"
	"github.com/Crunging/Ludock/internal/docker/fakedocker"
	"github.com/Crunging/Ludock/internal/ops"
	"github.com/Crunging/Ludock/internal/schedules"
)

// A viewer sees only the tabs and actions they can use. An old address
// that players can't join remains in the administrator's editor. Reopening
// the page after a start elsewhere shows the current controls.
func TestServerDetailFollowsGrants(t *testing.T) {
	t.Parallel()
	p := newPages(t)
	now := time.Now()
	p.app.Servers.Now = func() time.Time { return now }
	viewer := p.user("u-viewer", "viewer", db.RoleMember)
	for _, target := range []string{"/servers/" + p.server, "/fragments/servers/" + p.server + "/live",
		"/fragments/servers/" + p.server + "/overview", "/fragments/servers/" + p.server + "/activity"} {
		if response := p.do("GET", target, viewer, nil, map[string]string{"HX-Request": "true"}); response.Code != http.StatusNotFound ||
			strings.Contains(response.Body.String(), "valheim") {
			t.Fatal(target, response.Code)
		}
	}
	p.grant(viewer, authz.ServerView)
	if _, err := p.app.DB.Exec("UPDATE logical_servers SET join_address='0.0.0.0:2456' WHERE id=?", p.server); err != nil {
		t.Fatal(err)
	}
	page := p.do("GET", "/servers/"+p.server+"?tab=backups", viewer, nil, nil)
	body := page.Body.String()
	if page.Code != http.StatusOK || !strings.Contains(body, "valheim") || strings.Contains(body, "tab=backups") ||
		strings.Contains(body, "/servers/"+p.server+"/start") || strings.Contains(body, "/availability") || strings.Contains(body, "0.0.0.0:2456") {
		t.Fatal(page.Code, body)
	}
	admin := p.do("GET", "/servers/"+p.server, p.admin, nil, nil).Body.String()
	for _, want := range []string{"tab=backups", "tab=schedules", "tab=update", "/servers/" + p.server + "/start", "/servers/" + p.server + "/availability",
		`name="previousAddress" value="0.0.0.0:2456"`, "Check saved address"} {
		if !strings.Contains(admin, want) {
			t.Error("admin page lacks", want)
		}
	}
	if err := docker.New(p.engine.Socket).Start(context.Background(), p.docker); err != nil {
		t.Fatal(err)
	}
	admin = p.do("GET", "/servers/"+p.server, p.admin, nil, nil).Body.String()
	if !strings.Contains(admin, "/servers/"+p.server+"/stop") {
		t.Error("server started outside Ludock, expected Stop")
	}
	// Outages Ludock logged are under Everything, which only administrators
	// open; their server's Activity links there.
	outages := `href="/activity?action=outage&amp;serverId=` + p.server + `&amp;show=everything"`
	for user, want := range map[*auth.Principal]bool{viewer: false, p.admin: true} {
		if body := p.do("GET", "/servers/"+p.server+"?tab=activity", user, nil, nil).Body.String(); strings.Contains(body, outages) != want {
			t.Error(user.User.Username, want, body)
		}
	}
}

// The page opens without waiting for Docker to measure the server, then asks
// for the figures itself.
func TestServerOpensBeforeItsStatistics(t *testing.T) {
	t.Parallel()
	p := newPages(t)
	now := time.Now()
	p.app.Servers.Observer.Now = func() time.Time { return now }
	if err := docker.New(p.engine.Socket).Start(context.Background(), p.docker); err != nil {
		t.Fatal(err)
	}
	// A whole page finds out that the server started; the overview trusts it.
	p.do("GET", "/servers/"+p.server, p.admin, nil, nil)
	overview := "/fragments/servers/" + p.server + "/overview?wait=1"
	if body := p.do("GET", overview, p.admin, nil, nil).Body.String(); !strings.Contains(body, "overview-figure") || strings.Contains(body, overview) {
		t.Fatal(body)
	}
	now = now.Add(time.Minute)
	p.engine.AddFault("/stats", 0, true, 0)
	if body := p.do("GET", "/servers/"+p.server, p.admin, nil, nil).Body.String(); !strings.Contains(body, "Reading…") || !strings.Contains(body, overview) {
		t.Fatal(body)
	}
}

// A health check still starting after its alert gets a warning. Reopening
// the dashboard after it passes clears the warning before monitoring catches up.
func TestSlowStartOnDashboard(t *testing.T) {
	t.Parallel()
	p := newPages(t)
	ctx := context.Background()
	now := time.Now()
	p.app.Servers.Now = func() time.Time { return now }
	started := now.Add(-time.Hour)
	p.engine.Update(p.docker, func(c *fakedocker.Container) {
		c.State = docker.ContainerState{Running: true, Status: "running",
			StartedAt: started.UTC().Format(time.RFC3339Nano), Health: &docker.HealthState{Status: "starting"}}
	})
	current, err := p.app.Servers.RefreshNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	check := func(want string) {
		t.Helper()
		for _, url := range []string{"/", "/fragments/servers", "/servers/" + p.server} {
			body := p.do("GET", url, p.admin, nil, map[string]string{"HX-Request": "true"}).Body.String()
			if !strings.Contains(body, want) || strings.Contains(body, "Slow start") != (want == "Slow start") {
				t.Errorf("%s: expected %s", url, want)
			}
		}
	}
	check("Starting")
	if err := p.app.Monitor.Check(ctx, current, started.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	check("Slow start")
	viewer := p.user("u-viewer", "viewer", db.RoleMember)
	p.grant(viewer, authz.ServerView)
	for user, want := range map[*auth.Principal]bool{viewer: false, p.admin: true} {
		body := p.do("GET", "/servers/"+p.server, user, nil, nil).Body.String()
		if strings.Contains(body, "/console/"+p.server+"?mode=logs") != want {
			t.Errorf("startup log link for %s, want %t", user.User.Username, want)
		}
	}
	p.engine.Update(p.docker, func(c *fakedocker.Container) { c.State.Health.Status = "healthy" })
	check("Running")
}

// Monitoring settings need an administrator.
func TestMonitoringSettingsNeedAdmin(t *testing.T) {
	t.Parallel()
	p := newPages(t)
	operator := p.user("u-operator", "operator", db.RoleMember)
	p.grant(operator, authz.ServerView)
	form := url.Values{"enabled": {"true"}, "graceSeconds": {"300"}, "diskPercent": {"90"}, "memoryPercent": {"90"}, "memoryMinutes": {"5"}}
	response := p.do("POST", "/servers/"+p.server+"/availability", operator,
		strings.NewReader(url.Values{"_csrf": {CSRFToken(operator.Token)}, "enabled": {"true"}, "graceSeconds": {"300"}}.Encode()),
		map[string]string{"HX-Request": "true"})
	if response.Code != http.StatusForbidden {
		t.Fatal(response.Code)
	}
	for grace, status := range map[string]int{"5": 400, "ten": 400, "300": 200} {
		form.Set("graceSeconds", grace)
		form.Set("_csrf", CSRFToken(p.admin.Token))
		response = p.do("POST", "/servers/"+p.server+"/availability", p.admin, strings.NewReader(form.Encode()),
			map[string]string{"HX-Request": "true"})
		if response.Code != status {
			t.Fatal(grace, response.Code, response.Body.String())
		}
	}
	saved, _ := p.app.Monitor.Get(context.Background(), p.server)
	if !saved.Policy.Enabled || saved.Policy.GraceSeconds != 300 {
		t.Fatal(saved.Policy)
	}
}

// A server whose game changed is paused for the operator it was shared with:
// a forged start, which says it is paused, or confirmation from them fails, a confirmation for an
// older state of the server fails, and the administrator's confirmation
// restores the operator's access.
func TestConfirmChangeRestoresSharing(t *testing.T) {
	t.Parallel()
	p := newPages(t)
	ctx := context.Background()
	operator := p.user("u-operator", "operator", db.RoleMember)
	p.grant(operator, authz.ServerView, authz.ServerStart)
	before, _ := p.app.Identity.Get(ctx, p.server)
	p.engine.Update(p.docker, func(c *fakedocker.Container) { c.Config.Labels["ludock.game"] = "minecraft" })
	if _, err := p.app.Servers.RefreshNow(ctx); err != nil {
		t.Fatal(err)
	}
	paused, _ := p.app.Identity.Get(ctx, p.server)
	if !paused.SharingPaused {
		t.Fatalf("%+v", paused)
	}
	if response := p.post("/servers/"+p.server+"/start", operator, CSRFToken(operator.Token)); response.Code != http.StatusConflict ||
		!strings.Contains(response.Body.String(), "is paused until an administrator confirms a change to it") {
		t.Fatal("paused operator started the server:", response.Code, response.Body.String())
	}
	confirm := func(principal *auth.Principal, revision int64) *httptest.ResponseRecorder {
		form := url.Values{"_csrf": {CSRFToken(principal.Token)}, "bindingRevision": {strconv.FormatInt(revision, 10)}}
		return p.do("POST", "/servers/"+p.server+"/confirm-change", principal, strings.NewReader(form.Encode()),
			map[string]string{"HX-Request": "true"})
	}
	if response := confirm(operator, paused.BindingRevision); response.Code != http.StatusForbidden {
		t.Fatal("operator confirmed the change:", response.Code)
	}
	if response := confirm(p.admin, before.BindingRevision); response.Code != http.StatusConflict {
		t.Fatal("confirmed an older state of the server:", response.Code)
	}
	// Server details left open across the change or another admin's edit are stale too.
	for _, stale := range []struct {
		revision int64
		previous string
	}{{before.BindingRevision, ""}, {paused.BindingRevision, "old.example.com"}} {
		revision := strconv.FormatInt(stale.revision, 10)
		form := url.Values{"bindingRevision": {revision}, "previousAddress": {stale.previous}, "address": {"play.example.com"}}
		if result := p.adminPost("/servers/"+p.server+"/join-address", form); result.Code != http.StatusConflict {
			t.Fatal("saved a stale address form:", result.Code, result.Body)
		}
		form = url.Values{"bindingRevision": {revision}, "previousName": {stale.previous}, "name": {"New world"}}
		if result := p.adminPost("/servers/"+p.server+"/name", form); result.Code != http.StatusConflict {
			t.Fatal("saved a stale name form:", result.Code, result.Body)
		}
		form = url.Values{"bindingRevision": {revision}, "previousNote": {strconv.Quote(stale.previous)}, "note": {"New world"}}
		if result := p.adminPost("/servers/"+p.server+"/player-note", form); result.Code != http.StatusConflict {
			t.Fatal("saved a stale note form:", result.Code, result.Body)
		}
	}
	if current, _ := p.app.Identity.Get(ctx, p.server); !current.SharingPaused {
		t.Fatal("sharing resumed without a confirmation")
	}
	if response := confirm(p.admin, paused.BindingRevision); response.Code != http.StatusOK {
		t.Fatal(response.Code, response.Body.String())
	}
	if response := p.do("GET", "/servers/"+p.server, operator, nil, nil); response.Code != http.StatusOK {
		t.Fatal("confirmation did not restore access:", response.Code)
	}
}

// Selected operation fragment stays on its server.
func TestOperationFragmentScope(t *testing.T) {
	t.Parallel()
	p := newPages(t)
	job, _ := p.app.Runner.Enqueue(context.Background(), nil, ops.EnqueueOptions{ServerID: p.server, ActorID: p.admin.User.ID,
		Kind: "restart", BindingRevision: 1})
	viewer := p.user("u-viewer", "viewer", db.RoleMember)
	if response := p.do("GET", "/fragments/servers/"+p.server+"/operations/"+job.ID, viewer, nil, map[string]string{"HX-Request": "true"}); response.Code != http.StatusNotFound {
		t.Fatal(response.Code)
	}
	fragment := p.do("GET", "/fragments/servers/"+p.server+"/operations/"+job.ID, p.admin, nil, map[string]string{"HX-Request": "true"}).Body.String()
	if !strings.Contains(fragment, `hx-trigger="every 2s"`) || !strings.Contains(fragment, "Restart") {
		t.Fatal(fragment)
	}
}

// Someone who can't open the Backups tab follows a backup linked there,
// such as from the server list, in Activity instead.
func TestOperationLinkFallsBackToActivity(t *testing.T) {
	t.Parallel()
	p := newDataPages(t)
	viewer := p.user("u-viewer", "viewer", db.RoleMember)
	p.grant(viewer, authz.ServerView)
	if response := p.action("/servers/"+p.server+"/backups", p.admin, url.Values{"bindingRevision": {"1"}}); response.StatusCode != http.StatusOK {
		t.Fatal(response.StatusCode)
	}
	var operation string
	p.app.DB.QueryRow("SELECT id FROM operations ORDER BY created_at DESC LIMIT 1").Scan(&operation)
	body := p.do("GET", "/servers/"+p.server+"?tab=backups&operation="+operation, viewer, nil, nil).Body.String()
	if !strings.Contains(body, `id="selected-operation"`) || !strings.Contains(body, `id="tab-activity" aria-current="page"`) {
		t.Fatal(body)
	}
}

func TestLiveHeaderAnnouncesFinishedWork(t *testing.T) {
	t.Parallel()
	p := newDataPages(t)
	live := func(query, trigger string) string {
		t.Helper()
		response := p.do("GET", "/fragments/servers/"+p.server+"/live?"+query, p.admin, nil, map[string]string{"HX-Request": "true"})
		if got := response.Header().Get("HX-Trigger"); response.Code != http.StatusOK || got != trigger {
			t.Fatal(query, response.Code, got)
		}
		return response.Body.String()
	}
	live("tab=backups", "")
	if response := p.action("/servers/"+p.server+"/backups", p.admin, url.Values{"bindingRevision": {"1"}}); response.StatusCode != http.StatusOK {
		t.Fatal(response.StatusCode)
	}
	var running string
	if err := p.app.DB.QueryRow("SELECT id FROM operations ORDER BY created_at DESC LIMIT 1").Scan(&running); err != nil {
		t.Fatal(err)
	}
	query := "tab=backups&active=" + running
	live(query, "")
	page := p.do("GET", "/servers/"+p.server+"?tab=backups&operation="+running, p.admin, nil, nil).Body.String()
	if !strings.Contains(page, "Paused until the backup finishes.") {
		t.Fatal(page)
	}
	if _, err := p.app.DB.Exec("UPDATE operations SET status=? WHERE id=?", ops.Succeeded, running); err != nil {
		t.Fatal(err)
	}
	if body := live(query+"&operation=other", "operation-finished"); strings.Contains(body, "selected-operation") {
		t.Fatal("replaced unrelated progress", body)
	}
	if body := live(query+"&operation="+running, "operation-finished"); !strings.Contains(body, `hx-target="#selected-operation"`) || !strings.Contains(body, "Succeeded") {
		t.Fatal("missing result", body)
	}
}

// The recovery switch isn't on the form while Ludock can't tell whether the
// game supports it, such as when Docker is unreachable: saving another
// monitoring option then leaves recovery as it was. The switch being on the
// form and unticked turns it off.
func TestSavingMonitoringKeepsRecoveryNotOffered(t *testing.T) {
	t.Parallel()
	p := newPages(t)
	save := func(extra url.Values) {
		t.Helper()
		form := url.Values{"_csrf": {CSRFToken(p.admin.Token)}, "enabled": {"true"}, "graceSeconds": {"300"}, "diskPercent": {"90"},
			"memoryPercent": {"90"}, "memoryMinutes": {"5"}}
		for key, value := range extra {
			form[key] = value
		}
		response := p.do("POST", "/servers/"+p.server+"/availability", p.admin, strings.NewReader(form.Encode()),
			map[string]string{"HX-Request": "true"})
		if response.Code != http.StatusOK {
			t.Fatal(response.Code, response.Body.String())
		}
	}
	recover := func() bool {
		saved, _ := p.app.Monitor.Get(context.Background(), p.server)
		return saved.Policy.Recover
	}
	save(url.Values{"recoverOffered": {"true"}, "recover": {"true"}})
	if !recover() {
		t.Fatal("recovery was not switched on")
	}
	save(url.Values{"maintenance": {"true"}})
	if !recover() {
		t.Fatal("a form without the switch turned recovery off")
	}
	save(url.Values{"recoverOffered": {"true"}})
	if recover() {
		t.Fatal("unticking the switch left recovery on")
	}
}

// A running server started with --rm, which Docker deletes when it stops,
// is offered nothing that stops it: the page says why once, even on the
// Update tab, with no "never backed up" warning, the checklist skips it,
// schedules offer only what can run, forged requests, a stopping schedule
// or the backup check are refused, and a stopping schedule already saved
// says why it was skipped.
func TestDeletedOnStopServerOffersNoStop(t *testing.T) {
	t.Parallel()
	p := newPages(t)
	ctx := context.Background()
	restart := schedules.Input{Kind: "recurring", Action: "restart", Enabled: true, Time: "08:00", Timezone: "UTC", Days: []int{0, 1, 2, 3, 4, 5, 6}}
	if _, err := p.app.Schedules.Create(ctx, &p.admin.User, p.admin.TokenHash, p.server, restart); err != nil {
		t.Fatal(err)
	}
	p.engine.Update(p.docker, func(c *fakedocker.Container) {
		c.HostConfig = map[string]any{"AutoRemove": true}
		c.State.Running, c.State.Status = true, "running"
	})
	if _, err := p.app.Servers.RefreshNow(ctx); err != nil {
		t.Fatal(err)
	}
	detail := p.do("GET", "/servers/"+p.server, p.admin, nil, nil).Body.String()
	if strings.Count(detail, "started with --rm") != 1 || strings.Contains(detail, `/stop"`) || strings.Contains(detail, `/restart"`) ||
		strings.Contains(detail, "Last backup") {
		t.Fatal(detail)
	}
	if body := p.do("GET", "/fragments/servers", p.admin, nil, map[string]string{"HX-Request": "true"}).Body.String(); strings.Contains(body, "server-row__never") {
		t.Fatal(body)
	}
	panel := p.do("GET", "/fragments/servers/"+p.server+"/update", p.admin, nil, map[string]string{"HX-Request": "true"}).Body.String()
	if !strings.Contains(panel, "can’t update this server") || strings.Contains(panel, "started with --rm") || strings.Contains(panel, "/updates") {
		t.Fatal(panel)
	}
	if response := p.do("GET", "/fragments/servers/"+p.server+"/backups/preflight", p.admin, nil, map[string]string{"HX-Request": "true"}); response.Code != http.StatusConflict ||
		strings.Contains(response.Body.String(), "create-backup") {
		t.Fatal(response.Code, response.Body.String())
	}
	for _, action := range []string{"stop", "restart", "backup"} {
		form := url.Values{"kind": {"recurring"}, "action": {action}, "time": {"09:00"}, "timezone": {"UTC"}, "days": {"1"}}
		if response := p.action("/servers/"+p.server+"/schedules", p.admin, form); response.StatusCode != http.StatusConflict {
			t.Fatal(action, response.StatusCode)
		}
	}
	if body := p.do("GET", "/servers/"+p.server+"?tab=backups", p.admin, nil, nil).Body.String(); strings.Contains(body, `id="create-backup"`) {
		t.Fatal(body)
	}
	if body := p.do("GET", "/servers/"+p.server+"?tab=schedules", p.admin, nil, nil).Body.String(); strings.Contains(body, `value="restart"`) ||
		strings.Contains(body, `value="backup"`) || !strings.Contains(body, `value="start"`) {
		t.Fatal(body)
	}
	if body := p.do("GET", "/fragments/checklist", p.admin, nil, map[string]string{"HX-Request": "true"}).Body.String(); strings.Contains(body, "/checklist/recovery") {
		t.Fatal(body)
	}
	// Docker's deletion policy takes precedence over stale forms and missing data folders.
	for _, path := range []string{"/stop", "/restart", "/backups"} {
		if response := p.action("/servers/"+p.server+path, p.admin, nil); response.StatusCode != http.StatusConflict ||
			!strings.Contains(readBody(t, response), "started with --rm") {
			t.Fatal(path, response.StatusCode)
		}
	}
	next := time.Now().UTC().Truncate(24 * time.Hour).Add(8 * time.Hour)
	if !next.After(time.Now()) {
		next = next.Add(24 * time.Hour)
	}
	p.app.Schedules.Run(ctx, next.UnixMilli())
	list, err := p.app.Schedules.List(ctx, &p.admin.User, p.server)
	if err != nil || len(list) != 1 || !strings.Contains(list[0].LastResult, "started with --rm") {
		t.Fatal(list, err)
	}
	// Pinned by digest as well, the Update tab still says only the header's
	// reason, with nothing to check again.
	p.engine.Update(p.docker, func(c *fakedocker.Container) {
		c.Config.Image = "lloesche/valheim-server@sha256:" + strings.Repeat("5", 64)
	})
	if _, err := p.app.Servers.RefreshNow(ctx); err != nil {
		t.Fatal(err)
	}
	panel = p.do("GET", "/fragments/servers/"+p.server+"/update", p.admin, nil, map[string]string{"HX-Request": "true"}).Body.String()
	if !strings.Contains(panel, "can’t update this server") || strings.Contains(panel, "Check again") {
		t.Fatal(panel)
	}
}

// While Docker can't be reached, the saved state isn't read back as one
// Docker reported, and a supported game isn't called unsupported. A page a
// member can't open never says whether the server exists.
func TestUnreachableDockerIsNotAServerState(t *testing.T) {
	t.Parallel()
	p := newPages(t)
	p.engine.Close()
	for _, target := range []string{"/", "/servers/" + p.server, "/console/" + p.server} {
		body := p.do("GET", target, p.admin, nil, nil).Body.String()
		if !strings.Contains(body, "Unknown") || strings.Contains(body, "Docker reports it as") || strings.Contains(body, "supported games") {
			t.Error(target, body)
		}
	}
	stranger := p.user("u-stranger", "stranger", db.RoleMember)
	hidden := p.do("GET", "/servers/"+p.server, stranger, nil, nil)
	absent := p.do("GET", "/servers/00000000-0000-4000-8000-000000000000", stranger, nil, nil)
	for _, page := range []string{hidden.Body.String(), absent.Body.String()} {
		if !strings.Contains(page, "It may have been removed, or it isn’t shared with you.") {
			t.Error(page)
		}
	}
	if hidden.Code != http.StatusNotFound || absent.Code != hidden.Code {
		t.Error(hidden.Code, absent.Code)
	}
}
