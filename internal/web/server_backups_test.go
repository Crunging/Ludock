package web

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/docker/fakedocker"
)

func TestCreateBackupNeedsTheGrant(t *testing.T) {
	t.Parallel()
	p := newDataPages(t)
	operator := p.user("u-operator", "operator", db.RoleMember)
	p.grant(operator, authz.ServerView)
	if response := p.action("/servers/"+p.server+"/backups", operator, nil); response.StatusCode != http.StatusForbidden {
		t.Fatal(response.StatusCode)
	}
	p.grant(operator, authz.ServerView, authz.BackupsCreate)
	if response := p.action("/servers/"+p.server+"/backups", operator, nil); response.StatusCode != http.StatusConflict ||
		!strings.Contains(readBody(t, response), "out of date") {
		t.Fatal("old page", response.StatusCode)
	}
	response := p.action("/servers/"+p.server+"/backups", operator, url.Values{"bindingRevision": {"1"}})
	if response.StatusCode != http.StatusOK || !strings.Contains(response.Header.Get("HX-Location"), "tab=backups&operation=") {
		t.Fatal(response.StatusCode, response.Header)
	}
	if kind, _ := p.queued(t); kind != "backup" {
		t.Fatal(kind)
	}
	// Operators see the summary, never the archive list.
	page := p.do("GET", "/servers/"+p.server+"?tab=backups", operator, nil, nil).Body.String()
	if !strings.Contains(page, "Last backup: never") || strings.Contains(page, "backup-list") || strings.Contains(page, "administrator") {
		t.Fatal(page)
	}
}

func TestRestoreChecksConfirmationAndBackup(t *testing.T) {
	t.Parallel()
	p := newPages(t)
	const backupID = "11111111-1111-4111-8111-111111111111"
	p.backup(t, backupID, p.server, "")
	operator := p.user("u-operator", "operator", db.RoleMember)
	p.grant(operator, authz.ServerView, authz.BackupsCreate)
	path := "/servers/" + p.server + "/restores"
	form := url.Values{"backupId": {backupID}, "confirmation": {"valheim"}, "bindingRevision": {"1"}}
	if response := p.action(path, operator, form); response.StatusCode != http.StatusForbidden {
		t.Fatal("operator", response.StatusCode)
	}
	form.Set("confirmation", "Valheim")
	if response := p.action(path, p.admin, form); response.StatusCode != http.StatusBadRequest {
		t.Fatal("confirmation", response.StatusCode)
	}
	// A form opened before the server was renamed asks again for its new name.
	stale := p.action(path, p.admin, url.Values{"backupId": {backupID}, "confirmation": {"minecraft"}, "shownName": {"minecraft"}, "bindingRevision": {"1"}})
	if body := readBody(t, stale); stale.StatusCode != http.StatusBadRequest || !strings.Contains(body, "This server is now called valheim.") ||
		!strings.Contains(body, `data-confirm-value="valheim"`) {
		t.Fatal("renamed", stale.StatusCode, body)
	}
	form.Set("confirmation", "valheim")
	form.Set("backupId", "22222222-2222-4222-8222-222222222222")
	if response := p.action(path, p.admin, form); response.StatusCode != http.StatusConflict {
		t.Fatal("missing", response.StatusCode)
	}
	// The name still matches when Compose recreates the same game.
	p.docker = p.engine.Recreate(p.docker, nil)
	form.Set("backupId", backupID)
	if response := p.action(path, p.admin, form); response.StatusCode != http.StatusConflict || !strings.Contains(readBody(t, response), "out of date") {
		t.Fatal("replacement", response.StatusCode)
	}
	if kind, _ := p.queued(t); kind != "" {
		t.Fatal("queued", kind)
	}
	form.Set("bindingRevision", "2")
	if response := p.action(path, p.admin, form); response.StatusCode != http.StatusOK {
		t.Fatal("restore", response.StatusCode)
	}
	if kind, input := p.queued(t); kind != "restore" || !strings.Contains(input, `"backupId":"`+backupID+`"`) ||
		!strings.Contains(input, `"confirmedByName":true`) {
		t.Fatal(kind, input)
	}
	// The form isn't offered while the restore is queued, and is once it ends.
	open := func() string {
		return p.do("GET", "/servers/"+p.server+"?tab=backups&restore="+backupID, p.admin, nil, nil).Body.String()
	}
	if page := open(); strings.Contains(page, "Restore game data") {
		t.Fatal(page)
	}
	p.app.DB.Exec("UPDATE operations SET status='succeeded'")
	page := open()
	if !strings.Contains(page, "Restore game data") || !strings.Contains(page, "/backups/"+backupID+"/download") {
		t.Fatal(page)
	}
	// Delete carries one action and nothing a template branch left behind.
	if strings.Contains(page, `" else`) || strings.Count(page, "/backups/"+backupID+"/delete") != 1 {
		t.Fatal(page)
	}
}

// backup records a complete backup of server taken from the binding it has
// now, or from fingerprint when one is given; the game is valheim.
func (p *pages) backup(t *testing.T, id, server, fingerprint string) {
	t.Helper()
	if _, err := p.app.DB.Exec(`INSERT INTO backups (id,server_id,binding_fingerprint,destination,roots_json,size,checksum,created_at,state,game_type)
    SELECT ?,id,COALESCE(NULLIF(?,''),binding_fingerprint),'/backups','[]',10,'c',1,'complete','valheim' FROM logical_servers WHERE id=?`,
		id, fingerprint, server); err != nil {
		t.Fatal(err)
	}
}

// A backup taken before the server's data moved to other host storage
// restores only with the confirmation the page sends, for the binding the
// page showed; a forged or stale request is refused before anything is queued.
func TestRestoreAfterDataMovedNeedsConfirmation(t *testing.T) {
	t.Parallel()
	p := newPages(t)
	const moved = "11111111-1111-4111-8111-111111111111"
	p.backup(t, moved, p.server, "an-earlier-binding")
	values := url.Values{"backupId": {moved}, "confirmation": {"valheim"}, "bindingRevision": {"1"}}
	if response := p.action("/servers/"+p.server+"/restores", p.admin, values); response.StatusCode != http.StatusBadRequest ||
		!strings.Contains(readBody(t, response), "lived somewhere else") {
		t.Fatal(response.StatusCode)
	}
	if kind, _ := p.queued(t); kind != "" {
		t.Fatal("queued", kind)
	}
	page := p.do("GET", "/servers/"+p.server+"?tab=backups&restore="+moved, p.admin, nil, nil).Body.String()
	if !strings.Contains(page, "Taken when the server’s data lived somewhere else") || !strings.Contains(page, `name="dataMoved" value="true"`) {
		t.Fatal(page)
	}
	values.Set("dataMoved", "true")
	values.Set("bindingRevision", "0")
	if response := p.action("/servers/"+p.server+"/restores", p.admin, values); response.StatusCode != http.StatusConflict ||
		!strings.Contains(readBody(t, response), "out of date") {
		t.Fatal("stale", response.StatusCode)
	}
	values.Set("bindingRevision", "1")
	if response := p.action("/servers/"+p.server+"/restores", p.admin, values); response.StatusCode != http.StatusOK {
		t.Fatal(response.StatusCode, readBody(t, response))
	}
	if kind, input := p.queued(t); kind != "restore" || !strings.Contains(input, `"dataMoved":true`) {
		t.Fatal(kind, input)
	}
}

// A backup of another game is refused with the reason, and the page offers
// no restore for it; a backup of another server can't be restored here even
// when its folders match.
func TestRestoreRefusesOtherGamesAndServers(t *testing.T) {
	t.Parallel()
	p := newPages(t)
	const otherGame, otherServer = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	p.backup(t, otherGame, p.server, "an-earlier-binding")
	p.app.DB.Exec("UPDATE backups SET game_type='minecraft' WHERE id=?", otherGame)
	values := url.Values{"backupId": {otherGame}, "confirmation": {"valheim"}, "dataMoved": {"true"}, "bindingRevision": {"1"}}
	if response := p.action("/servers/"+p.server+"/restores", p.admin, values); response.StatusCode != http.StatusConflict ||
		!strings.Contains(readBody(t, response), "holds Minecraft data, but the server now runs Valheim") {
		t.Fatal(response.StatusCode)
	}
	page := p.do("GET", "/servers/"+p.server+"?tab=backups&restore="+otherGame, p.admin, nil, nil).Body.String()
	if !strings.Contains(page, "Can’t be restored here.") || strings.Contains(page, "Restore game data") || strings.Contains(page, "restore="+otherGame) {
		t.Fatal(page)
	}
	p.engine.AddContainer(fakedocker.GameOptions{Name: "valheim-two", Image: "lloesche/valheim-server"})
	if _, err := p.app.Servers.RefreshNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	var other string
	p.app.DB.QueryRow("SELECT id FROM logical_servers WHERE id<>?", p.server).Scan(&other)
	p.backup(t, otherServer, other, "")
	values.Set("backupId", otherServer)
	if response := p.action("/servers/"+p.server+"/restores", p.admin, values); response.StatusCode != http.StatusConflict ||
		!strings.Contains(readBody(t, response), "Backup not found") {
		t.Fatal(response.StatusCode)
	}
	if kind, _ := p.queued(t); kind != "" {
		t.Fatal("queued", kind)
	}
}

func TestStaleKeepAndReleasePreserveTheNote(t *testing.T) {
	t.Parallel()
	p := newPages(t)
	const id = "22222222-2222-4222-8222-222222222222"
	p.backup(t, id, p.server, "")
	path := "/servers/" + p.server + "/backups/" + id
	if response := p.action(path+"/keep", p.admin, url.Values{"note": {"Next season"}}); response.StatusCode != http.StatusOK {
		t.Fatal("keep", response.StatusCode)
	}
	if response := p.action(path+"/keep", p.admin, url.Values{"note": {"Old draft"}}); response.StatusCode != http.StatusConflict {
		t.Error("second note", response.StatusCode)
	}
	if response := p.action(path+"/release", p.admin, url.Values{"keptAt": {"1"}}); response.StatusCode != http.StatusConflict {
		t.Error("earlier release", response.StatusCode)
	}
	if backup, err := p.app.Backups.Get(context.Background(), p.server, id); err != nil || backup.KeptAt == 0 || backup.Note != "Next season" {
		t.Fatal("lost the kept backup or its note", err)
	}
}

// Only administrators manage archives. Once the container is gone, the
// server stays listed until its backups are gone too. Servers removed on
// older installs still appear in Settings so their backups can be reached.
func TestArchiveAccessNeedsAnAdministrator(t *testing.T) {
	t.Parallel()
	p := newPages(t)
	operator := p.user("u-operator", "operator", db.RoleMember)
	p.grant(operator, authz.ServerView, authz.BackupsCreate)
	backup := "/servers/" + p.server + "/backups/11111111-1111-4111-8111-111111111111"
	if response := p.do("GET", backup+"/download", operator, nil, nil); response.Code == http.StatusOK {
		t.Fatal(response.Code)
	}
	if response := p.action(backup+"/retry-copy", operator, nil); response.StatusCode != http.StatusForbidden {
		t.Fatal("retry copy", response.StatusCode)
	}
	for _, action := range []string{"/delete", "/check", "/keep", "/release"} {
		if response := p.action(backup+action, operator, nil); response.StatusCode != http.StatusForbidden {
			t.Fatal(action, response.StatusCode)
		}
		// A missing backup is a conflict, as for every backup failure.
		if response := p.action(backup+action, p.admin, nil); response.StatusCode != http.StatusConflict {
			t.Fatal(action, response.StatusCode, readBody(t, response))
		}
	}
	if response := p.do("GET", backup+"/download", p.admin, nil, nil); response.Code != http.StatusConflict {
		t.Fatal(response.Code)
	}
	folder := t.TempDir()
	p.app.Backups.Storage.Roots = []string{folder}
	const id = "22222222-2222-4222-8222-222222222222"
	if err := os.WriteFile(filepath.Join(folder, id+".tar"), []byte("archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	p.backup(t, id, p.server, "")
	p.app.DB.Exec("UPDATE backups SET destination=?, size=7 WHERE id=?", folder, id)
	p.engine.RemoveContainer(p.docker)
	if _, err := p.app.Servers.RefreshNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	backup = "/servers/" + p.server + "/backups/" + id
	page := p.do("GET", "/servers/"+p.server+"?tab=backups&keep="+id, p.admin, nil, nil).Body.String()
	for _, want := range []string{backup + "/download", "browse=" + id, backup + "/check", backup + "/delete"} {
		if !strings.Contains(page, want) {
			t.Fatal(want, page)
		}
	}
	for _, offered := range []string{"can’t be shown", "restore=" + id, "keep=" + id, "keep-backup", "backup-readiness"} {
		if strings.Contains(page, offered) {
			t.Fatal(offered, page)
		}
	}
	if response := p.do("GET", backup+"/download", p.admin, nil, nil); response.Code != http.StatusOK || response.Body.String() != "archive" {
		t.Fatal(response.Code)
	}
	// A link to a second copy that's gone must never return the original.
	for _, path := range []string{"/download?copy=1", "/file?copy=1&root=data&path=level.dat"} {
		if response := p.do("GET", backup+path, p.admin, nil, nil); response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "The second copy is unavailable") {
			t.Fatal(response.Code, response.Body.String())
		}
	}
	if response := p.do("GET", "/servers/"+p.server+"?tab=backups", operator, nil, nil); response.Code != http.StatusNotFound {
		t.Fatal(response.Code)
	}
	if response := p.do("GET", backup+"/download", operator, nil, nil); response.Code == http.StatusOK {
		t.Fatal(response.Code)
	}
	if response := p.action(backup+"/delete", operator, nil); response.StatusCode == http.StatusOK {
		t.Fatal(response.StatusCode)
	}
	restore := url.Values{"backupId": {id}, "confirmation": {"valheim"}}
	if response := p.action("/servers/"+p.server+"/restores", p.admin, restore); response.StatusCode != http.StatusForbidden {
		t.Fatal("restore", response.StatusCode)
	}
	if response := p.action("/servers/"+p.server+"/backups", p.admin, nil); response.StatusCode != http.StatusForbidden {
		t.Fatal("backup", response.StatusCode)
	}
	if panel := p.do("GET", "/fragments/servers/"+p.server+"/update", p.admin, nil, map[string]string{"HX-Request": "true"}).Body.String(); !strings.Contains(panel, "can’t find this server in Docker") ||
		strings.Contains(panel, "Check again") {
		t.Fatal(panel)
	}
	if kind, _ := p.queued(t); kind != "" {
		t.Fatal("queued", kind)
	}
	if response := p.post("/servers/"+p.server+"/remove", p.admin, CSRFToken(p.admin.Token)); response.Code != http.StatusConflict ||
		!strings.Contains(response.Body.String(), "Delete this server’s backups on its Backups tab") {
		t.Fatal(response.Code, response.Body.String())
	}
	if page := p.do("GET", "/servers/"+p.server, p.admin, nil, nil).Body.String(); !strings.Contains(page, "move them to its new server") ||
		strings.Contains(page, "/servers/"+p.server+"/remove") {
		t.Fatal(page)
	}
	storage := func() string {
		return p.do("GET", "/fragments/settings/backup-storage", p.admin, nil, map[string]string{"HX-Request": "true"}).Body.String()
	}
	link := `href="/servers/` + p.server + `?tab=backups">valheim</a> (1 backup)`
	if strings.Contains(storage(), link) {
		t.Fatal(storage())
	}
	if _, err := p.app.DB.Exec(`INSERT INTO settings (key, value_json) SELECT 'server.choice:' || external_identity,
    '{"managed":false}' FROM logical_servers WHERE id=?`, p.server); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(storage(), link) {
		t.Fatal(storage())
	}
	for _, path := range []string{"/api/v1/servers/" + p.server, "/api/v1/servers/" + p.server + "/backups"} {
		if response := p.do("GET", path, p.admin, nil, nil); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), p.server) && !strings.Contains(response.Body.String(), id) {
			t.Fatal(path, response.Code, response.Body.String())
		}
		if response := p.do("GET", path, operator, nil, nil); response.Code < 400 || strings.Contains(response.Body.String(), id) {
			t.Fatal(path, response.Code, response.Body.String())
		}
	}
	// Opened from there, its page says once that it was removed, not that
	// Docker can't find it, shows nothing of the monitoring that no longer
	// checks it, and its Update tab says why it can't be updated.
	for _, tab := range []string{"", "?tab=backups"} {
		page := p.do("GET", "/servers/"+p.server+tab, p.admin, nil, nil).Body.String()
		if !strings.Contains(page, "Removed from Ludock") || strings.Count(page, "This server was removed from Ludock.") != 1 ||
			strings.Contains(page, "can’t find this server") || strings.Contains(page, "availability-title") {
			t.Fatal(tab, page)
		}
	}
	if panel := p.do("GET", "/fragments/servers/"+p.server+"/update", p.admin, nil, map[string]string{"HX-Request": "true"}).Body.String(); !strings.Contains(panel, "This server was removed from Ludock, so it can’t be updated.") {
		t.Fatal(panel)
	}
	if response := p.action(backup+"/delete", p.admin, nil); response.StatusCode != http.StatusOK {
		t.Fatal(response.StatusCode, readBody(t, response))
	}
	if _, err := os.Stat(filepath.Join(folder, id+".tar")); !os.IsNotExist(err) {
		t.Fatal("archive left", err)
	}
	if strings.Contains(storage(), link) {
		t.Fatal(storage())
	}
	if response := p.post("/servers/"+p.server+"/remove", p.admin, CSRFToken(p.admin.Token)); response.Header().Get("HX-Redirect") != "/" {
		t.Fatal(response.Code, response.Body.String())
	}
}

func TestSecondCopyProgress(t *testing.T) {
	t.Parallel()
	p := newPages(t)
	const id = "22222222-2222-4222-8222-222222222222"
	folder := t.TempDir()
	p.app.Backups.Storage.Roots = []string{folder}
	if err := os.WriteFile(filepath.Join(folder, id+".tar"), []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	p.backup(t, id, p.server, "")
	path := "/servers/" + p.server + "?tab=backups"
	refresh := regexp.MustCompile(`hx-get="([^"]+/backups\?archives=[^"]+)"`)
	tag := regexp.MustCompile(`name="archives" value="([^"]+)"`)
	var header string
	retry := db.Now() + 60_000
	for _, c := range []struct {
		state, problem, want string
		retryAt              int64
	}{
		{"pending", "", "Second copy waiting", 0},
		{"pending", "Out of space.", "Second copy failed. Out of space.", retry},
		{"failed", "Folder unavailable.", "Second copy failed. Folder unavailable.", retry},
		{"failed", "Folder unavailable.", "Retry now", retry + 1},
		{"failed", "Folder unavailable.", "Waiting to retry", 0},
		{"complete", "", "Second copy saved", 0},
	} {
		if _, err := p.app.DB.Exec("UPDATE backups SET destination=?, copy_state=?, copy_error=?, copy_next_at=? WHERE id=?",
			folder, c.state, c.problem, c.retryAt, id); err != nil {
			t.Fatal(err)
		}
		if header != "" {
			live := p.do("GET", header, p.admin, nil, nil)
			if live.Code != http.StatusOK || live.Header().Get("HX-Trigger") != "backups-changed" {
				t.Fatal("header missed", c.want)
			}
			header = ""
		}
		response := p.do("GET", path, p.admin, nil, nil)
		body := response.Body.String()
		if response.Code != http.StatusOK || !strings.Contains(body, c.want) {
			t.Fatal(c.want, response.Code, body)
		}
		next := refresh.FindStringSubmatch(body)
		if next == nil {
			t.Fatal("no refresh for", c.want)
		}
		path = next[1]
		if same := p.do("GET", path, p.admin, nil, nil); same.Code != http.StatusNoContent {
			t.Fatal("unchanged list", same.Code)
		}
		polling := strings.Contains(body, "load delay:500ms, every 5s")
		match := tag.FindStringSubmatch(body)
		if c.state == "complete" || c.retryAt != 0 {
			if polling || match == nil {
				t.Fatal("expected only the live header to watch", c.want)
			}
			header = "/fragments/servers/" + p.server + "/live?tab=backups&archives=" + match[1]
			quiet := p.do("GET", header, p.admin, nil, nil)
			if quiet.Code != http.StatusOK || quiet.Header().Get("HX-Trigger") != "" {
				t.Fatal("header reloads an unchanged list", c.want)
			}
		} else if !polling || match != nil {
			t.Fatal("expected only the copy poll to watch", c.want)
		}
	}
}

// One of two backups lost its archive: Settings and the server's Backups tab
// count only the one still there. While the folder can't be read, both pages
// count both backups as recorded and say so.
func TestBackupSpaceCountsArchivesFound(t *testing.T) {
	t.Parallel()
	p := newPages(t)
	folder := t.TempDir()
	p.app.Backups.Storage.Roots = []string{folder}
	const there, lost = "22222222-2222-4222-8222-222222222222", "33333333-3333-4333-8333-333333333333"
	if err := os.WriteFile(filepath.Join(folder, there+".tar"), []byte("archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{there, lost} {
		p.backup(t, id, p.server, "")
		p.app.DB.Exec("UPDATE backups SET destination=?, size=7 WHERE id=?", folder, id)
	}
	if page := p.do("GET", "/servers/"+p.server+"?tab=backups", p.admin, nil, nil).Body.String(); !strings.Contains(page, "1 backup uses 7 B.") {
		t.Fatal(page)
	}
	storage := func() string {
		return p.do("GET", "/fragments/settings/backup-storage", p.admin, nil, nil).Body.String()
	}
	if _, err := p.app.DB.Exec("UPDATE backups SET created_at=2 WHERE id=?", lost); err != nil {
		t.Fatal(err)
	}
	if page := storage(); !strings.Contains(page, "<dd>7 B") || strings.Contains(page, "As recorded") || !strings.Contains(page, "Latest file missing or incomplete") {
		t.Fatal(page)
	}
	if err := os.Rename(folder, folder+"-away"); err != nil {
		t.Fatal(err)
	}
	if page := storage(); !strings.Contains(page, "<dd>14 B") || !strings.Contains(page, "As recorded; a folder can’t be read") || !strings.Contains(page, "Couldn’t check latest file") {
		t.Fatal(page)
	}
	if page := p.do("GET", "/servers/"+p.server+"?tab=backups", p.admin, nil, nil).Body.String(); !strings.Contains(page, "2 backups use 14 B. As recorded; a folder can’t be read.") {
		t.Fatal(page)
	}
}

// The Backups tab follows work that is still running even without a link
// to it, such as after Dismiss, so the tab hears when the work ends and
// brings back the controls it paused.
func TestBackupsTabFollowsRunningWork(t *testing.T) {
	t.Parallel()
	p := newDataPages(t)
	if response := p.action("/servers/"+p.server+"/backups", p.admin, url.Values{"bindingRevision": {"1"}}); response.StatusCode != http.StatusOK {
		t.Fatal(response.StatusCode)
	}
	body := p.do("GET", "/servers/"+p.server+"?tab=backups", p.admin, nil, nil).Body.String()
	if !strings.Contains(body, `id="selected-operation"`) || !strings.Contains(body, `hx-trigger="every 2s"`) ||
		strings.Contains(body, ">Dismiss</a>") {
		t.Fatal(body)
	}
}
