package web

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/Crunging/Ludock/internal/app"
	"github.com/Crunging/Ludock/internal/auth"
	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/config"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/db/dbtest"
	"github.com/Crunging/Ludock/internal/docker"
	"github.com/Crunging/Ludock/internal/docker/fakedocker"
)

type pages struct {
	t       *testing.T
	engine  *fakedocker.Engine
	app     *app.App
	web     *Server
	handler http.Handler
	server  string // logical ID of the stopped "valheim" container
	docker  string
	admin   *auth.Principal
}

func newPages(t *testing.T) *pages { return newPagesWith(t, nil) }

func newDataPages(t *testing.T) *pages {
	return newPagesWith(t, []docker.MountPoint{{Type: "volume", Name: "valheim-data", Destination: "/config", RW: true}})
}

func newPagesWith(t *testing.T, mounts []docker.MountPoint) *pages {
	t.Helper()
	engine, err := fakedocker.Start(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { engine.Close() })
	dockerID := engine.AddContainer(fakedocker.GameOptions{Name: "valheim", Image: "lloesche/valheim-server", Mounts: mounts})
	d := dbtest.Open(t)
	services, err := app.New(config.Config{DockerSocket: engine.Socket}, d, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := services.Servers.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	services.Auth.Hasher = pageHasher{services.Auth.Hasher}
	p := &pages{t: t, engine: engine, app: services, docker: dockerID}
	p.web = &Server{App: services, DB: d, Auth: services.Auth, ClientIP: services.ClientIP,
		Docker: func(context.Context) error { return nil }}
	p.handler = p.web.Handler()
	admin := p.user("u-admin", "admin", db.RoleAdmin)
	views, err := services.Servers.List(context.Background(), &admin.User)
	if err != nil || len(views) != 1 {
		t.Fatal(views, err)
	}
	p.server = views[0].ID
	p.admin = admin
	return p
}

// Page tests create the same accounts in separate databases. Share one hash
// per fixture password and one verification per password and stored hash.
var fixtureHashes, verifications sync.Map

func fixtureHash(password string) (string, error) {
	hash, _ := fixtureHashes.LoadOrStore(password, sync.OnceValues(func() (string, error) {
		return auth.Argon2{}.Hash(password)
	}))
	return hash.(func() (string, error))()
}

type pageHasher struct{ auth.Hasher }

func (h pageHasher) Verify(password, encoded string) bool {
	verify, _ := verifications.LoadOrStore([2]string{password, encoded}, sync.OnceValue(func() bool {
		return h.Hasher.Verify(password, encoded)
	}))
	return verify.(func() bool)()
}

func (p *pages) user(id, username string, role db.Role) *auth.Principal {
	p.t.Helper()
	ctx := context.Background()
	password := "password-" + id
	hash, err := fixtureHash(password)
	if err != nil {
		p.t.Fatal(err)
	}
	if err := p.app.DB.CreateUser(ctx, db.UserRecord{User: db.User{ID: id, Username: username, Role: role, CreatedAt: 1},
		PasswordHash: hash}); err != nil {
		p.t.Fatal(err)
	}
	principal, err := p.app.Auth.Login(ctx, username, password, auth.Client{})
	if err != nil {
		p.t.Fatal(err)
	}
	return principal
}

func (p *pages) grant(principal *auth.Principal, capabilities ...authz.Capability) {
	p.t.Helper()
	if err := p.app.Authz.Share(context.Background(), &p.admin.User, p.admin.TokenHash, principal.User.ID, p.server, capabilities); err != nil {
		p.t.Fatal(err)
	}
}

func (p *pages) do(method, target string, principal *auth.Principal, body io.Reader, headers map[string]string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, "http://panel.example"+target, body)
	if principal != nil {
		request.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: principal.Token})
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response := httptest.NewRecorder()
	p.handler.ServeHTTP(response, request)
	return response
}

func (p *pages) post(target string, principal *auth.Principal, csrf string) *httptest.ResponseRecorder {
	return p.do("POST", target, principal, strings.NewReader(url.Values{"_csrf": {csrf}}.Encode()), map[string]string{"HX-Request": "true"})
}

func (p *pages) action(target string, principal *auth.Principal, values url.Values) *http.Response {
	if values == nil {
		values = url.Values{}
	}
	values.Set("_csrf", CSRFToken(principal.Token))
	return p.do("POST", target, principal, strings.NewReader(values.Encode()),
		map[string]string{"HX-Request": "true", "HX-Target": "div#detail-status"}).Result()
}

func (p *pages) queued(t *testing.T) (kind string, input string) {
	t.Helper()
	p.app.DB.QueryRow("SELECT kind,input_json FROM operations ORDER BY created_at DESC LIMIT 1").Scan(&kind, &input)
	return kind, input
}

// Page tests leave the queue stopped.
func (p *pages) started() bool {
	var count int
	p.app.DB.QueryRow("SELECT COUNT(*) FROM operations WHERE kind='start'").Scan(&count)
	return count > 0
}
