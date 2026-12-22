package web

import (
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Crunging/Ludock/internal/api"
	"github.com/Crunging/Ludock/internal/auth"
	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/ops"
)

func TestPagesRequireASession(t *testing.T) {
	t.Parallel()
	p := newPages(t)
	response := p.do("GET", "/fragments/servers", nil, nil, map[string]string{"HX-Request": "true"})
	if response.Code != http.StatusUnauthorized || response.Header().Get("HX-Redirect") != "/login" {
		t.Fatal(response.Code, response.Header())
	}
	for current, want := range map[string]string{
		"http://ludock.test/servers/x?tab=backups": "/login?next=%2Fservers%2Fx%3Ftab%3Dbackups",
		"http://ludock.test//evil.test/x":          "/login?next=%2F",
	} {
		response = p.do("GET", "/fragments/servers", nil, nil, map[string]string{"HX-Request": "true", "HX-Current-URL": current})
		if got := response.Header().Get("HX-Redirect"); got != want {
			t.Errorf("%s returns to %s, not %s", current, got, want)
		}
	}
	response = p.post("/servers/"+p.server+"/start", nil, "")
	if response.Code != http.StatusUnauthorized || p.started() {
		t.Fatal(response.Code, p.started())
	}
}

func TestActionsRequireTheSessionCSRFToken(t *testing.T) {
	t.Parallel()
	p := newPages(t)
	admin, err := p.app.Auth.Login(context.Background(), "admin", "password-u-admin", auth.Client{})
	if err != nil {
		t.Fatal(err)
	}
	other := p.user("u-other", "other", db.RoleAdmin)
	for _, csrf := range []string{"", "not-a-token", CSRFToken(other.Token)} {
		if response := p.post("/servers/"+p.server+"/start", admin, csrf); response.Code != http.StatusForbidden || p.started() {
			t.Fatalf("csrf %q: %d started=%v", csrf, response.Code, p.started())
		}
	}
	response := p.do("POST", "/servers/"+p.server+"/start", admin, strings.NewReader(""),
		map[string]string{"HX-Request": "true", "X-CSRF-Token": CSRFToken(admin.Token)})
	if response.Code != http.StatusOK || response.Header().Get("HX-Trigger") != "servers-changed" || !p.started() {
		t.Fatal(response.Code, response.Header(), response.Body.String())
	}
}

func TestAPIRequiresOriginSessionAndAccess(t *testing.T) {
	t.Parallel()
	p := newPages(t)
	member := p.user("u-member", "member", db.RoleMember)
	p.grant(member, authz.ServerView)
	target := api.Prefix + "/servers/" + p.server + "/start"
	const panel = "http://panel.example"
	token := CSRFToken(member.Token)
	for _, test := range []struct {
		who          *auth.Principal
		origin, csrf string
		status       int
		code         string
	}{
		{p.admin, "", CSRFToken(p.admin.Token), 403, "INVALID_ORIGIN"},
		{p.admin, "http://another.example", CSRFToken(p.admin.Token), 403, "INVALID_ORIGIN"},
		{nil, panel, token, 401, "AUTH_REQUIRED"},
		{p.admin, panel, token, 403, "INVALID_CSRF"},
		{p.admin, panel, "", 403, "INVALID_CSRF"},
		{member, panel, token, 403, "FORBIDDEN"},
	} {
		r := p.do("POST", target, test.who, nil, map[string]string{"Origin": test.origin, api.CSRFHeader: test.csrf})
		var failure api.Failure
		if r.Code != test.status || json.Unmarshal(r.Body.Bytes(), &failure) != nil || failure.Error.Code != test.code || p.started() {
			t.Fatalf("want %s, got %d %s", test.code, r.Code, r.Body)
		}
	}
	p.grant(member, authz.ServerView, authz.ServerStart)
	r := p.do("POST", target, member, nil, map[string]string{"Origin": panel, api.CSRFHeader: token})
	var accepted struct{ ID, ServerID, Status string }
	if r.Code != http.StatusAccepted || json.Unmarshal(r.Body.Bytes(), &accepted) != nil || accepted.ID == "" || accepted.Status != ops.Queued || accepted.ServerID != p.server || !p.started() {
		t.Fatal(r.Code, r.Body.String())
	}
}

func TestCSRFTokenMaskedPerPage(t *testing.T) {
	t.Parallel()
	p := newPages(t)
	other := p.user("u-other", "other", db.RoleAdmin)
	pageToken := func(principal *auth.Principal) string {
		response := p.do("GET", "/", principal, nil, map[string]string{"Accept-Encoding": "gzip"})
		if response.Header().Get("Content-Encoding") != "gzip" {
			t.Fatal("page is not compressed", response.Header())
		}
		reader, err := gzip.NewReader(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		page, _ := io.ReadAll(reader)
		token := regexp.MustCompile(`<meta name="csrf-token" content="([0-9a-f]+)"`).FindSubmatch(page)
		if token == nil {
			t.Fatal("page has no CSRF token")
		}
		return string(token[1])
	}
	first, second := pageToken(p.admin), pageToken(p.admin)
	if first == second || first == CSRFToken(p.admin.Token) {
		t.Fatal("pages share a token", first, second)
	}
	if response := p.post("/servers/"+p.server+"/start", p.admin, pageToken(other)); response.Code != http.StatusForbidden || p.started() {
		t.Fatal("another session's masked token", response.Code, p.started())
	}
	if response := p.post("/servers/"+p.server+"/start", p.admin, second); response.Code != http.StatusOK || !p.started() {
		t.Fatal(response.Code, response.Body.String())
	}
}

func TestFormsRejectMultipartBodies(t *testing.T) {
	t.Parallel()
	p := newPages(t)
	admin, err := p.app.Auth.Login(context.Background(), "admin", "password-u-admin", auth.Client{})
	if err != nil {
		t.Fatal(err)
	}
	body := "--x\r\nContent-Disposition: form-data; name=\"_csrf\"\r\n\r\n" + CSRFToken(admin.Token) + "\r\n--x--\r\n"
	for _, target := range []string{"/login", "/servers/" + p.server + "/start"} {
		response := p.do("POST", target, admin, strings.NewReader(body), map[string]string{"Content-Type": "multipart/form-data; boundary=x"})
		if response.Code != http.StatusUnsupportedMediaType || p.started() {
			t.Fatalf("%s: %d started=%v", target, response.Code, p.started())
		}
	}
}

// revokingBody signs the session out while the form is still arriving.
type revokingBody struct {
	io.Reader
	revoke func()
}

func (b *revokingBody) Read(buffer []byte) (int, error) {
	if b.revoke != nil {
		b.revoke()
		b.revoke = nil
	}
	return b.Reader.Read(buffer)
}

func TestSessionRevokedDuringBody(t *testing.T) {
	t.Parallel()
	p := newPages(t)
	admin, err := p.app.Auth.Login(context.Background(), "admin", "password-u-admin", auth.Client{})
	if err != nil {
		t.Fatal(err)
	}
	body := &revokingBody{Reader: strings.NewReader(url.Values{"_csrf": {CSRFToken(admin.Token)}}.Encode()), revoke: func() {
		if err := p.app.Auth.Logout(context.Background(), admin.Token, auth.Client{}); err != nil {
			t.Error(err)
		}
	}}
	response := p.do("POST", "/servers/"+p.server+"/start", admin, body, map[string]string{"HX-Request": "true"})
	if response.Code != http.StatusUnauthorized || p.started() {
		t.Fatal(response.Code, p.started())
	}
}

// Revoke access after the request check but before the write.
func TestWritesRecheckAccessInside(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const backupID = "33333333-3333-4333-8333-333333333333"
	member := func(p *pages, capabilities ...authz.Capability) *auth.Principal {
		who := p.user("u-member", "member", db.RoleMember)
		p.grant(who, capabilities...)
		return who
	}
	queued := func(t *testing.T, p *pages) bool { kind, _ := p.queued(t); return kind != "" }
	for _, test := range []struct {
		name    string
		setup   func(t *testing.T, p *pages) (*auth.Principal, string)
		form    url.Values
		revoke  string // ?1 is the user ID, ?2 the session token hash.
		status  int
		written func(t *testing.T, p *pages) bool
	}{
		{name: "backup", revoke: "DELETE FROM server_grants WHERE user_id=?1", status: http.StatusNotFound, written: queued,
			form: url.Values{"bindingRevision": {"1"}},
			setup: func(t *testing.T, p *pages) (*auth.Principal, string) {
				return member(p, authz.ServerView, authz.BackupsCreate), "/servers/" + p.server + "/backups"
			}},
		{name: "restart", revoke: "UPDATE users SET disabled=1 WHERE id=?1", status: http.StatusUnauthorized, written: queued,
			form: url.Values{"bindingRevision": {"1"}},
			setup: func(t *testing.T, p *pages) (*auth.Principal, string) {
				if err := p.app.Docker.Start(ctx, p.docker); err != nil {
					t.Fatal(err)
				}
				return member(p, authz.ServerView, authz.ServerRestart), "/servers/" + p.server + "/restart"
			}},
		{name: "cancel", revoke: `UPDATE server_grants SET capabilities_json='["server.view"]' WHERE user_id=?1`, status: http.StatusForbidden,
			setup: func(t *testing.T, p *pages) (*auth.Principal, string) {
				server, _ := p.app.Identity.Get(ctx, p.server)
				job, err := p.app.Runner.Enqueue(ctx, nil, ops.EnqueueOptions{ServerID: p.server, ActorID: p.admin.User.ID, Kind: ops.KindRestart,
					BindingRevision: server.BindingRevision})
				if err != nil {
					t.Fatal(err)
				}
				return member(p, authz.ServerView, authz.ServerRestart), "/servers/" + p.server + "/operations/" + job.ID + "/cancel"
			},
			written: func(t *testing.T, p *pages) bool {
				var status string
				p.app.DB.QueryRow("SELECT status FROM operations").Scan(&status)
				return status != ops.Queued
			}},
		{name: "delete backup", revoke: "DELETE FROM sessions WHERE token_hash=?2", status: http.StatusUnauthorized,
			setup: func(t *testing.T, p *pages) (*auth.Principal, string) {
				folder := t.TempDir()
				p.app.Backups.Storage.Roots = []string{folder}
				if err := os.WriteFile(filepath.Join(folder, backupID+".tar"), []byte("archive"), 0o600); err != nil {
					t.Fatal(err)
				}
				p.backup(t, backupID, p.server, "")
				p.app.DB.Exec("UPDATE backups SET destination=?, size=7 WHERE id=?", folder, backupID)
				return p.admin, "/servers/" + p.server + "/backups/" + backupID + "/delete"
			},
			written: func(t *testing.T, p *pages) bool {
				_, err := os.Stat(filepath.Join(p.app.Backups.Storage.Roots[0], backupID+".tar"))
				found, _ := p.app.Backups.Exists(ctx, backupID, true)
				return err != nil || !found
			}},
		{name: "image check", revoke: "DELETE FROM sessions WHERE token_hash=?2", status: http.StatusUnauthorized,
			setup: func(t *testing.T, p *pages) (*auth.Principal, string) {
				return p.admin, "/servers/" + p.server + "/update-check"
			},
			written: func(t *testing.T, p *pages) bool { return len(p.engine.RegistryAuth) != 0 }},
		{name: "start", revoke: "DELETE FROM server_grants WHERE user_id=?1", status: http.StatusNotFound,
			setup: func(t *testing.T, p *pages) (*auth.Principal, string) {
				return member(p, authz.ServerView, authz.ServerStart), "/servers/" + p.server + "/start"
			},
			written: func(t *testing.T, p *pages) bool {
				// A refused start must leave outage tracking active.
				var paused int
				p.app.DB.QueryRow("SELECT COUNT(*) FROM availability WHERE suppressed_until > 0").Scan(&paused)
				return paused != 0 || p.started()
			}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			p := newDataPages(t)
			who, target := test.setup(t, p)
			p.app.Authz.Rechecking = func(tx *sql.Tx) {
				if _, err := tx.Exec(test.revoke, who.User.ID, who.TokenHash); err != nil {
					t.Error(err)
				}
			}
			response := p.action(target, who, test.form)
			if response.StatusCode != test.status || test.written(t, p) {
				t.Fatal(response.StatusCode, test.written(t, p), readBody(t, response))
			}
		})
	}
	for _, test := range []struct {
		name, revoke, target, form string
		handler                    func(p *pages) func(http.ResponseWriter, *http.Request, *Request)
		// setup returns the path's session ID, if it has one.
		setup func(t *testing.T, p *pages, who *auth.Principal) string
		// written reports whether the change went through, or for a form,
		// whether it showed what is saved.
		written func(t *testing.T, p *pages, who *auth.Principal, body string) bool
	}{
		{name: "settings form", revoke: "DELETE FROM sessions WHERE token_hash=?2", target: "/settings/upload-limit", form: "limit=lots",
			handler: func(p *pages) func(http.ResponseWriter, *http.Request, *Request) { return p.web.saveUploadLimit },
			written: func(t *testing.T, p *pages, who *auth.Principal, body string) bool {
				return strings.Contains(body, "limit")
			}},
		{name: "sign out a session", revoke: "UPDATE users SET disabled=1 WHERE id=?1", target: "/account/sessions/{id}/revoke",
			handler: func(p *pages) func(http.ResponseWriter, *http.Request, *Request) { return p.web.revokeSession },
			setup: func(t *testing.T, p *pages, who *auth.Principal) string {
				other, err := p.app.Auth.Login(ctx, who.User.Username, "password-"+who.User.ID, auth.Client{})
				if err != nil {
					t.Fatal(err)
				}
				var id string
				p.app.DB.QueryRow("SELECT session_id FROM sessions WHERE token_hash=?", other.TokenHash).Scan(&id)
				return id
			},
			written: func(t *testing.T, p *pages, who *auth.Principal, body string) bool {
				var sessions int
				p.app.DB.QueryRow("SELECT COUNT(*) FROM sessions WHERE user_id=?", who.User.ID).Scan(&sessions)
				return sessions != 2
			}},
		{name: "set up two-factor", revoke: "DELETE FROM sessions WHERE token_hash=?2", target: "/account/two-factor/setup",
			handler: func(p *pages) func(http.ResponseWriter, *http.Request, *Request) { return p.web.beginTwoFactor },
			written: func(t *testing.T, p *pages, who *auth.Principal, body string) bool {
				var pending int
				p.app.DB.QueryRow("SELECT COUNT(*) FROM users WHERE id=? AND totp_pending IS NOT NULL", who.User.ID).Scan(&pending)
				return pending != 0
			}},
		{name: "cancel two-factor setup", revoke: "DELETE FROM sessions WHERE token_hash=?2", target: "/account/two-factor/cancel",
			handler: func(p *pages) func(http.ResponseWriter, *http.Request, *Request) { return p.web.cancelTwoFactor },
			setup: func(t *testing.T, p *pages, who *auth.Principal) string {
				if _, err := p.app.Auth.BeginTwoFactor(ctx, who); err != nil {
					t.Fatal(err)
				}
				return ""
			},
			written: func(t *testing.T, p *pages, who *auth.Principal, body string) bool {
				var pending int
				p.app.DB.QueryRow("SELECT COUNT(*) FROM users WHERE id=? AND totp_pending IS NOT NULL", who.User.ID).Scan(&pending)
				return pending == 0
			}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			p := newPages(t)
			who := p.admin
			sessionID := ""
			if test.setup != nil {
				sessionID = test.setup(t, p, who)
			}
			request := &Request{Principal: who, CSRF: CSRFToken(who.Token)}
			if _, err := p.app.DB.Exec(test.revoke, who.User.ID, who.TokenHash); err != nil {
				t.Fatal(err)
			}
			form := httptest.NewRequest("POST", "http://panel.example"+strings.Replace(test.target, "{id}", sessionID, 1),
				strings.NewReader(test.form))
			form.SetPathValue("id", sessionID)
			form.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			form.Header.Set("HX-Request", "true")
			response := httptest.NewRecorder()
			test.handler(p)(response, form, request)
			if body := response.Body.String(); response.Code != http.StatusUnauthorized || test.written(t, p, who, body) {
				t.Fatal(response.Code, test.written(t, p, who, body), body)
			}
		})
	}
}
