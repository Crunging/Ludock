package web

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/events"
)

const (
	maxStreams           = 512
	maxStreamsPerUser    = 32
	maxStreamsPerSession = 16
	reservedAdminStreams = maxStreamsPerUser
)

type streamCounts struct {
	mu             sync.Mutex
	total, members int
	user, session  map[string]int
}

func (c *streamCounts) admit(userID, tokenHash string, admin bool) (int, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.user == nil {
		c.user, c.session = map[string]int{}, map[string]int{}
	}
	switch {
	case c.session[tokenHash] >= maxStreamsPerSession:
		return http.StatusTooManyRequests, "Event stream session limit reached"
	case c.user[userID] >= maxStreamsPerUser:
		return http.StatusTooManyRequests, "Event stream user limit reached"
	case c.total >= maxStreams:
		return http.StatusServiceUnavailable, "Event stream limit reached"
	case !admin && c.members >= maxStreams-reservedAdminStreams:
		return http.StatusServiceUnavailable, "Event stream capacity reserved for administrators"
	}
	c.total++
	if !admin {
		c.members++
	}
	c.user[userID]++
	c.session[tokenHash]++
	return 0, ""
}

func (c *streamCounts) release(userID, tokenHash string, admin bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.total--
	if !admin {
		c.members--
	}
	if c.user[userID]--; c.user[userID] == 0 {
		delete(c.user, userID)
	}
	if c.session[tokenHash]--; c.session[tokenHash] == 0 {
		delete(c.session, tokenHash)
	}
}

func (s *Server) streamsDone() <-chan struct{} {
	s.streamsMu.Lock()
	defer s.streamsMu.Unlock()
	if s.streamsClosed == nil {
		s.streamsClosed = make(chan struct{})
	}
	return s.streamsClosed
}

// CloseStreams lets http.Server.Shutdown finish before the sessions expire.
func (s *Server) CloseStreams() {
	s.streamsMu.Lock()
	defer s.streamsMu.Unlock()
	if s.streamsClosed == nil {
		s.streamsClosed = make(chan struct{})
	}
	select {
	case <-s.streamsClosed:
	default:
		close(s.streamsClosed)
	}
}

func (s *Server) events(w http.ResponseWriter, r *http.Request, request *Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming unsupported", http.StatusInternalServerError)
		return
	}
	user := request.User()
	admin := user.Role == db.RoleAdmin
	if status, message := s.openStreams.admit(user.ID, request.Principal.TokenHash, admin); status != 0 {
		http.Error(w, message, status)
		return
	}
	defer s.openStreams.release(user.ID, request.Principal.TokenHash, admin)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	messages := make(chan string, 64)
	closed := make(chan struct{})
	var once = make(chan struct{}, 1)
	server := r.URL.Query().Get("server")
	subscriber := &events.Subscriber{
		Validate: func(ctx context.Context) *db.SessionUser {
			principal, err := s.App.Auth.Session(ctx, request.Principal.Token)
			if err != nil || principal == nil {
				return nil
			}
			return &principal.User
		},
		Send: func(event events.Event) {
			id := event.ServerID
			select {
			case messages <- id:
			default:
			}
		},
		Close: func(string) {
			select {
			case once <- struct{}{}:
				close(closed)
			default:
			}
		},
	}
	// Following a server increases player polling. Only echo a visible
	// logical ID in the catch-up event, since the query can contain newlines.
	visible := true
	if server != "" {
		seen, err := s.App.Authz.Has(r.Context(), user, server, authz.ServerView)
		visible = err == nil && seen
		subscriber.Follows = func(id string) bool { return visible && id == server }
	}
	unsubscribe := s.App.Events.Subscribe(subscriber)
	defer unsubscribe()
	// Subscribe before checking for changes since the page was rendered.
	if told := r.URL.Query().Get("told"); visible && told != "" && told != strconv.FormatUint(s.App.Events.Told(), 10) {
		messages <- server
	}
	fmt.Fprint(w, "retry: 5000\n\n")
	flusher.Flush()
	heartbeat := time.NewTicker(25 * time.Second)
	defer heartbeat.Stop()
	shutdown := s.streamsDone()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-shutdown:
			return
		case <-closed:
			fmt.Fprint(w, "event: expired\ndata: signin\n\n")
			flusher.Flush()
			return
		case id := <-messages:
			// A change to a different visible game updates just the switcher.
			// Only the selected game needs the detailed refresh and player polling.
			if server == "" || (id != "" && server != id) {
				fmt.Fprint(w, "event: server\ndata:\n\n")
			}
			if id == "" {
				fmt.Fprint(w, "event: refresh\ndata:\n\n")
			} else if server == id {
				fmt.Fprintf(w, "event: server-%s\ndata:\n\n", id)
			}
			flusher.Flush()
		case <-heartbeat.C:
			if principal, _ := s.App.Auth.Session(r.Context(), request.Principal.Token); principal == nil {
				fmt.Fprint(w, "event: expired\ndata: signin\n\n")
				flusher.Flush()
				return
			}
			fmt.Fprint(w, ": keep-alive\n\n")
			flusher.Flush()
		}
	}
}
