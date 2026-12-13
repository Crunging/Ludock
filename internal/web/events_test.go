package web

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Crunging/Ludock/internal/auth"
	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/db"
)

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
	// A forged ID must never reach the catch-up event, even for an admin.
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
