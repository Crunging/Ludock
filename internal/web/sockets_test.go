package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/Crunging/Ludock/internal/auth"
	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/docker/fakedocker"
)

// dial opens a console socket. forwarded are header names and values a
// reverse proxy would add.
func (p *pages) dial(t *testing.T, server *httptest.Server, principal *auth.Principal, mode, origin string, forwarded ...string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	header := http.Header{}
	for index := 0; index+1 < len(forwarded); index += 2 {
		header.Set(forwarded[index], forwarded[index+1])
	}
	if principal != nil {
		header.Set("Cookie", auth.SessionCookie+"="+principal.Token)
	}
	if origin == "" {
		origin = server.URL
	}
	header.Set("Origin", origin)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	conn, response, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/console/"+p.server+"?mode="+mode,
		&websocket.DialOptions{HTTPHeader: header})
	if conn != nil {
		t.Cleanup(func() { conn.CloseNow() })
	}
	return conn, response, err
}

func readMessage(t *testing.T, conn *websocket.Conn) (map[string]string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, data, err := conn.Read(ctx)
	if err != nil {
		return nil, err
	}
	var message map[string]string
	json.Unmarshal(data, &message)
	return message, nil
}

func TestConsoleSocketAuthorization(t *testing.T) {
	t.Parallel()
	p := newPages(t)
	p.engine.Update(p.docker, func(c *fakedocker.Container) { c.Logs = []string{"world loaded"} })
	server := httptest.NewServer(p.handler)
	t.Cleanup(server.Close)

	if _, response, err := p.dial(t, server, nil, "logs", ""); err == nil || response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatal("anonymous", err)
	}
	if _, response, err := p.dial(t, server, p.admin, "logs", "https://attacker.example"); err == nil || response == nil || response.StatusCode != http.StatusForbidden {
		t.Fatal("cross-origin", err)
	}
	// A proxy that changes Host names the public address in forwarded
	// headers, as it does for forms; another site still can't connect
	// through it.
	proxy := []string{"X-Forwarded-Proto", "https", "X-Forwarded-Host", "panel.example", "X-Forwarded-Port", "8443"}
	if _, _, err := p.dial(t, server, p.admin, "logs", "https://panel.example:8443", proxy...); err != nil {
		t.Fatal("behind a proxy", err)
	}
	if _, response, err := p.dial(t, server, p.admin, "logs", "https://attacker.example", proxy...); err == nil || response == nil || response.StatusCode != http.StatusForbidden {
		t.Fatal("cross-origin behind a proxy", err)
	}
	operator := p.user("u-operator", "operator", db.RoleMember)
	p.grant(operator, authz.ServerView)
	if _, response, err := p.dial(t, server, operator, "shell", ""); err == nil || response == nil || response.StatusCode != http.StatusForbidden {
		t.Fatal("operator shell", err)
	}
	// Without the logs grant the socket opens, explains, and closes with a
	// policy code the page treats as access denied.
	conn, _, err := p.dial(t, server, operator, "logs", "")
	if err != nil {
		t.Fatal(err)
	}
	message, _ := readMessage(t, conn)
	if message["type"] != "error" {
		t.Fatal(message)
	}
	if _, err := readMessage(t, conn); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Fatal("close", err)
	}

	p.grant(operator, authz.ServerView, authz.LogsRead)
	conn, _, err = p.dial(t, server, operator, "logs", "")
	if err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	for !strings.Contains(output.String(), "world loaded") {
		message, err := readMessage(t, conn)
		if err != nil {
			t.Fatal(output.String(), err)
		}
		output.WriteString(message["data"])
	}
	// Signing out ends the stream with a policy close.
	operatorPrincipal := operator
	if err := p.app.Auth.Logout(context.Background(), operatorPrincipal.Token, auth.Client{}); err != nil {
		t.Fatal(err)
	}
	conn.Write(context.Background(), websocket.MessageText, []byte(`{"type":"input","data":"x"}`))
	for {
		if _, err := readMessage(t, conn); err != nil {
			if websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
				t.Fatal("after sign-out", err)
			}
			break
		}
	}
}

func TestConsoleSocketCaps(t *testing.T) {
	t.Parallel()
	p := newPages(t)
	server := httptest.NewServer(p.handler)
	t.Cleanup(server.Close)
	for index := range maxSocketsPerSession {
		if _, _, err := p.dial(t, server, p.admin, "logs", ""); err != nil {
			t.Fatal(index, err)
		}
	}
	if _, response, err := p.dial(t, server, p.admin, "logs", ""); err == nil || response.StatusCode != http.StatusTooManyRequests {
		t.Fatal("ninth socket", err)
	}
}

func TestShutdownSkipsPendingAdmissions(t *testing.T) {
	t.Parallel()
	server := &Server{}
	// A request between admission and the upgrade has no connection yet.
	pending := &socketChannel{userID: "u", tokenHash: "t"}
	if status, _ := server.sockets.admit(pending); status != 0 {
		t.Fatal(status)
	}
	server.CloseSockets()
	pending.Close(1001, "again")
	if status, _ := server.sockets.admit(&socketChannel{userID: "v", tokenHash: "w"}); status != http.StatusServiceUnavailable {
		t.Fatal("admitted a socket during shutdown")
	}
}

func TestShutdownEndsEventStreams(t *testing.T) {
	t.Parallel()
	p := newPages(t)
	server := httptest.NewServer(p.handler)
	t.Cleanup(server.Close)
	request, _ := http.NewRequest("GET", server.URL+"/events", nil)
	request.Header.Set("Cookie", auth.SessionCookie+"="+p.admin.Token)
	response, err := http.DefaultClient.Do(request)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatal(response, err)
	}
	defer response.Body.Close()
	ended := make(chan struct{})
	go func() {
		io.Copy(io.Discard, response.Body)
		close(ended)
	}()
	p.web.CloseStreams()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("event stream stayed open after shutdown began")
	}
}

// Each event stream stays open for the session, so one session's streams
// are capped.
func TestEventStreamLimit(t *testing.T) {
	t.Parallel()
	p := newPages(t)
	server := httptest.NewServer(p.handler)
	t.Cleanup(server.Close)
	open := func() *http.Response {
		request, _ := http.NewRequest("GET", server.URL+"/events", nil)
		request.Header.Set("Cookie", auth.SessionCookie+"="+p.admin.Token)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		return response
	}
	var streams []*http.Response
	for range maxStreamsPerSession {
		response := open()
		if response.StatusCode != http.StatusOK {
			t.Fatal(response.Status)
		}
		streams = append(streams, response)
	}
	if extra := open(); extra.StatusCode != http.StatusTooManyRequests {
		t.Fatal("opened a stream past the session limit:", extra.Status)
	}
	// Closing one frees its place.
	streams[0].Body.Close()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		response := open()
		if response.StatusCode == http.StatusOK {
			response.Body.Close()
			break
		}
		response.Body.Close()
		if time.Now().After(deadline) {
			t.Fatal("a closed stream kept its place")
		}
	}
	for _, response := range streams[1:] {
		response.Body.Close()
	}
}

// Members who fill every event stream they may open still leave room for an
// administrator's live updates.
func TestEventStreamsKeepAdminReserve(t *testing.T) {
	var counts streamCounts
	for member := 0; ; member++ {
		refused := false
		for session := range maxStreamsPerUser / maxStreamsPerSession {
			if status, _ := counts.admit(fmt.Sprint("member", member), fmt.Sprint(member, "/", session), false); status != 0 {
				refused = true
			}
		}
		if refused {
			break
		}
	}
	for range maxStreamsPerUser {
		if status, message := counts.admit("admin", "admin-session-"+fmt.Sprint(counts.total), true); status != 0 {
			t.Fatal(message)
		}
	}
}

// A server's page follows only that server's players, so only it is read
// often, and a server the viewer can't see is followed by no one; the
// server list follows every server. A change that came between a page
// being rendered and its stream opening starts the stream, but not for a
// server the viewer can't see or a forged ID, and a page rendered after the
// change is told nothing.
func TestEventStreamFollowsItsServer(t *testing.T) {
	t.Parallel()
	p := newPages(t)
	server := httptest.NewServer(p.handler)
	t.Cleanup(server.Close)
	open := func(principal *auth.Principal, query, first string) func() {
		t.Helper()
		request, _ := http.NewRequest("GET", server.URL+"/events"+query, nil)
		request.Header.Set("Cookie", auth.SessionCookie+"="+principal.Token)
		response, err := http.DefaultClient.Do(request)
		if err != nil || response.StatusCode != http.StatusOK {
			t.Fatal(response, err)
		}
		// The stream subscribes before its first line.
		wait := 5 * time.Second
		if first == "" {
			wait = 200 * time.Millisecond
		}
		var start []byte
		read := make(chan struct{})
		go func() {
			defer close(read)
			buffer := make([]byte, 256)
			for len(start) < len("retry: 5000\n\n"+first) || first == "" {
				n, err := response.Body.Read(buffer)
				start = append(start, buffer[:n]...)
				if err != nil {
					return
				}
			}
		}()
		select {
		case <-read:
		case <-time.After(wait):
		}
		return func() {
			response.Body.Close()
			<-read
			if string(start) != "retry: 5000\n\n"+first {
				t.Fatalf("the stream opened with %q", start)
			}
			for deadline := time.Now().Add(5 * time.Second); p.app.Events.Watched(); time.Sleep(10 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the stream stayed subscribed")
				}
			}
		}
	}
	member := p.user("u-member", "member", db.RoleMember)
	rendered := "&told=" + fmt.Sprint(p.app.Events.Told())
	p.app.Events.Changed(context.Background(), p.server)
	closed := open(member, "?server="+p.server+rendered, "")
	if p.app.Events.Follows(p.server) {
		t.Fatal("followed a server the viewer can't see")
	}
	closed()
	open(p.admin, "?server=x%0Aevent:+expired"+rendered, "")()
	p.grant(member, authz.ServerView)
	closed = open(member, "?server="+p.server+rendered, "event: server-"+p.server+"\ndata:\n\n")
	if !p.app.Events.Follows(p.server) || p.app.Events.Follows("another-server") {
		t.Fatal("a server page didn't follow only its server")
	}
	closed()
	open(p.admin, "?told="+fmt.Sprint(p.app.Events.Told()), "")()
	closed = open(p.admin, "?"+rendered[1:], "event: server\ndata:\n\nevent: refresh\ndata:\n\n")
	if !p.app.Events.Follows("another-server") {
		t.Fatal("the server list didn't follow every server")
	}
	closed()
}
