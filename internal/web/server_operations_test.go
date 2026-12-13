package web

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/db"
)

func TestDiscoveryIsNotPermission(t *testing.T) {
	t.Parallel()
	p := newPages(t)
	viewer := p.user("u-viewer", "viewer", db.RoleMember)
	page := p.do("GET", "/fragments/servers", viewer, nil, map[string]string{"HX-Request": "true"})
	if page.Code != http.StatusOK || strings.Contains(page.Body.String(), "valheim") {
		t.Fatal(page.Code, page.Body.String())
	}
	// An unknown server and an ungranted one look the same.
	missing := p.post("/servers/srv_missing/start", viewer, CSRFToken(viewer.Token))
	hidden := p.post("/servers/"+p.server+"/start", viewer, CSRFToken(viewer.Token))
	if hidden.Code != http.StatusNotFound || missing.Code != hidden.Code || missing.Body.String() != hidden.Body.String() || p.started() {
		t.Fatal(hidden.Code, hidden.Body.String(), missing.Body.String())
	}

	operator := p.user("u-operator", "operator", db.RoleMember)
	p.grant(operator, authz.ServerView)
	page = p.do("GET", "/fragments/servers", operator, nil, map[string]string{"HX-Request": "true"})
	if !strings.Contains(page.Body.String(), "valheim") || strings.Contains(page.Body.String(), "/servers/"+p.server+"/start") {
		t.Fatal(page.Body.String())
	}
	if response := p.post("/servers/"+p.server+"/start", operator, CSRFToken(operator.Token)); response.Code != http.StatusForbidden || p.started() {
		t.Fatal(response.Code, response.Body.String())
	}
	p.grant(operator, authz.ServerView, authz.ServerStart)
	if response := p.post("/servers/"+p.server+"/start", operator, CSRFToken(operator.Token)); response.Code != http.StatusOK || !p.started() {
		t.Fatal(response.Code, response.Body.String())
	}
}
