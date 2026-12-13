package web

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/docker/fakedocker"
	"github.com/Crunging/Ludock/internal/schedules"
)

// Updating needs an administrator, skipping its backup needs the server's
// name typed, and a container Docker removes on stop is never replaced.
func TestUpdatesNeedAdminAndConfirmation(t *testing.T) {
	t.Parallel()
	p := newDataPages(t)
	operator := p.user("u-operator", "operator", db.RoleMember)
	p.grant(operator, authz.ServerView, authz.ServerRestart)
	updateForm := func() url.Values {
		t.Helper()
		page := p.do("GET", "/fragments/servers/"+p.server+"/update", p.admin, nil, map[string]string{"HX-Request": "true"})
		revision := regexp.MustCompile(`name="bindingRevision" value="([0-9]+)"`).FindStringSubmatch(page.Body.String())
		if revision == nil {
			t.Fatal("missing update form revision")
		}
		return url.Values{"bindingRevision": {revision[1]}, "createBackup": {"true"}}
	}
	values := updateForm()
	if response := p.action("/servers/"+p.server+"/updates", operator, values); response.StatusCode != http.StatusForbidden {
		t.Fatal(response.StatusCode)
	}
	// Compose changes the image tag while the administrator is confirming the update.
	p.docker = p.engine.Recreate(p.docker, url.Values{"image": {"lloesche/valheim-server:testing"}})
	if response := p.action("/servers/"+p.server+"/updates", p.admin, values); response.StatusCode != http.StatusConflict ||
		!strings.Contains(readBody(t, response), "changed in Docker") {
		t.Fatal("outdated update", response.StatusCode)
	}
	if kind, _ := p.queued(t); kind != "" {
		t.Fatal("queued", kind)
	}
	// Skipping the backup needs the server's name typed.
	values = updateForm()
	values.Set("createBackup", "false")
	if response := p.action("/servers/"+p.server+"/updates", p.admin, values); response.StatusCode != http.StatusBadRequest {
		t.Fatal(response.StatusCode)
	}
	// A member who can restart isn't offered the Update tab at all.
	if body := p.do("GET", "/servers/"+p.server, operator, nil, nil).Body.String(); strings.Contains(body, "tab=update") {
		t.Fatal(body)
	}
	if response := p.do("GET", "/fragments/servers/"+p.server+"/update", operator, nil, map[string]string{"HX-Request": "true"}); response.Code == http.StatusOK {
		t.Fatal(response.Code)
	}
	// Docker deletes a --rm container when it stops, so it can't be replaced:
	// a forged request is refused.
	p.engine.Update(p.docker, func(c *fakedocker.Container) { c.HostConfig = map[string]any{"AutoRemove": true} })
	values.Set("skipBackupConfirmation", "valheim")
	if response := p.action("/servers/"+p.server+"/updates", p.admin, values); response.StatusCode != http.StatusConflict ||
		!strings.Contains(readBody(t, response), "started with --rm") {
		t.Fatal("update with --rm", response.StatusCode)
	}
	// A server with no data folders has nothing to back up first: a form
	// opened earlier, or a forged request, is refused before any image is
	// pulled, and so is a backup, a restart, a schedule that would back it
	// up, and resuming one saved while it had folders.
	p.engine.Update(p.docker, func(c *fakedocker.Container) { c.HostConfig = nil })
	paused, err := p.app.Schedules.Create(context.Background(), &p.admin.User, p.admin.TokenHash, p.server, schedules.Input{Kind: "recurring",
		Action: "backup", Time: "08:00", Timezone: "UTC", Days: []int{1}})
	if err != nil {
		t.Fatal(err)
	}
	p.engine.Update(p.docker, func(c *fakedocker.Container) {
		c.HostConfig, c.Mounts = nil, nil
		c.State.Running, c.State.Status = true, "running"
	})
	if _, err := p.app.Servers.RefreshNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	values = updateForm()
	if response := p.action("/servers/"+p.server+"/updates", p.admin, values); response.StatusCode != http.StatusConflict ||
		!strings.Contains(readBody(t, response), "no data folder it can back up") {
		t.Fatal("update without data folders", response.StatusCode)
	}
	p.engine.Update(p.docker, func(*fakedocker.Container) {
		if requests := strings.Join(p.engine.Requests, "\n"); strings.Contains(requests, "/images/create") {
			t.Error("pulled an image for an update that couldn't back up first")
		}
	})
	for _, form := range []url.Values{{"action": {"backup"}}, {"action": {"restart"}, "createBackup": {"true"}}} {
		form.Set("kind", "recurring")
		form.Set("time", "09:00")
		form.Set("timezone", "UTC")
		form.Set("days", "1")
		if response := p.action("/servers/"+p.server+"/schedules", p.admin, form); response.StatusCode != http.StatusConflict {
			t.Fatal(form, response.StatusCode)
		}
	}
	resume := url.Values{"enabled": {"true"}, "revision": {strconv.FormatInt(paused.Revision, 10)}}
	if response := p.action("/servers/"+p.server+"/schedules/"+paused.ID+"/toggle", p.admin, resume); response.StatusCode != http.StatusConflict {
		t.Fatal("resuming:", response.StatusCode)
	}
	restart := "/servers/" + p.server + "/restart"
	if response := p.action(restart, p.admin, nil); response.StatusCode != http.StatusConflict ||
		!strings.Contains(readBody(t, response), "out of date") {
		t.Fatal("restart from an old page", response.StatusCode)
	}
	if response := p.action(restart, p.admin, values); response.StatusCode != http.StatusConflict ||
		!strings.Contains(readBody(t, response), "no data folder it can back up") {
		t.Fatal("restart with a backup first:", response.StatusCode)
	}
	if response := p.action("/servers/"+p.server+"/backups", p.admin, values); response.StatusCode != http.StatusConflict ||
		!strings.Contains(readBody(t, response), "no data folder it can back up") {
		t.Fatal("create backup:", response.StatusCode)
	}
}
