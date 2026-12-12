// Package events turns Docker container events into per-viewer server
// change notifications. Only logical server IDs leave this package, and only
// after a fresh discovery snapshot and grant check.
package events

import (
	"context"
	"encoding/json"
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/docker"
	"github.com/Crunging/Ludock/internal/identity"
	"github.com/Crunging/Ludock/internal/launch"
	"github.com/Crunging/Ludock/internal/logging"
)

var log = logging.New("events")

// StateActions are the container events that change what a viewer sees.
var StateActions = map[string]bool{"create": true, "start": true, "stop": true, "die": true, "kill": true,
	"restart": true, "destroy": true, "rename": true, "pause": true, "unpause": true, "update": true, "oom": true,
	"health_status: healthy": true, "health_status: unhealthy": true, "health_status: starting": true}

// Action "refresh" asks a page to reload what it shows without naming a
// server, so it can reach a viewer even after their access ends.
type Event struct {
	Action   string
	ServerID string
	Time     int64 // Unix seconds
}

// Subscriber receives events for one authenticated viewer.
type Subscriber struct {
	// Validate returns the current principal, or nil once the session is gone.
	Validate func(ctx context.Context) *db.SessionUser
	// Send must not block.
	Send func(Event)
	// Close ends the subscription after authentication expired.
	Close func(reason string)
	// Follows reports whether the viewer's page shows a server's players;
	// nil follows every server's, as the server list does.
	Follows func(serverID string) bool
}

func (s *Subscriber) showsPlayers(serverID string) bool {
	return s.Follows == nil || s.Follows(serverID)
}

// Hub streams Docker events while anyone listens.
type Hub struct {
	Docker   *docker.Client
	Identity *identity.Store
	Authz    *authz.Service
	// Refresh reconciles the fleet (servers.Service.Refresh).
	Refresh func(ctx context.Context) error
	// Watching, when set, is told when a viewer subscribes or a game they
	// follow may be ready for players. It must not block.
	Watching func()

	mu          sync.Mutex
	subscribers map[*Subscriber]bool
	cancel      context.CancelFunc
	// streams counts running streams, including cancelled ones still
	// finishing a batch after their last viewer left.
	streams    sync.WaitGroup
	deliveries sync.WaitGroup
	stopped    bool
	// told counts the changes viewers were told of. It changes under mu, so
	// a stream either is told of a change or subscribes after its count.
	told atomic.Uint64
}

// Told is a mark a page takes before it reads what it shows, so its stream
// can tell whether a change came before the stream opened.
func (h *Hub) Told() uint64 { return h.told.Load() }

type dockerEvent struct {
	Action string `json:"Action"`
	Actor  struct {
		ID string `json:"ID"`
		// Attributes include the container's labels.
		Attributes map[string]string `json:"Attributes"`
	} `json:"Actor"`
	ID   string   `json:"id"`
	Time *float64 `json:"time"`
}

type change struct {
	action, containerID string
	time                int64
}

func stateChange(event dockerEvent) (change, bool) {
	// Ludock's own helpers come and go with every file listing and console
	// query; none of them is a server.
	if !StateActions[event.Action] || event.Actor.Attributes[launch.InternalLabel] != "" {
		return change{}, false
	}
	id := event.Actor.ID
	if id == "" {
		id = event.ID
	}
	if !docker.ContainerIDPattern.MatchString(id) {
		return change{}, false
	}
	when := time.Now().Unix()
	if event.Time != nil {
		when = int64(*event.Time)
	}
	return change{event.Action, id, when}, true
}

// Decode reads newline-delimited Docker events, skipping malformed records
// and failing on a record over 1 MiB.
func Decode(source io.Reader, deliver func(dockerEvent)) error {
	return docker.DecodeJSONLines(source, 1<<20, true, func(raw json.RawMessage) error {
		var event dockerEvent
		if json.Unmarshal(raw, &event) == nil && len(raw) > 0 && raw[0] == '{' {
			deliver(event)
		}
		return nil
	})
}

// Watched reports whether anyone has a page open that follows server changes.
func (h *Hub) Watched() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subscribers) > 0
}

// Follows reports whether any open page shows a server's players.
func (h *Hub) Follows(serverID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for subscriber := range h.subscribers {
		if subscriber.showsPlayers(serverID) {
			return true
		}
	}
	return false
}

// Subscribe adds a viewer and starts the Docker stream if needed. The
// returned function removes it.
func (h *Hub) Subscribe(subscriber *Subscriber) func() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.subscribers == nil {
		h.subscribers = map[*Subscriber]bool{}
	}
	h.subscribers[subscriber] = true
	if h.Watching != nil && !h.stopped {
		h.Watching()
	}
	if h.cancel == nil && !h.stopped {
		h.startLocked()
	}
	return func() {
		h.mu.Lock()
		delete(h.subscribers, subscriber)
		empty := len(h.subscribers) == 0
		cancel := h.cancel
		if empty {
			h.cancel = nil
		}
		h.mu.Unlock()
		if empty && cancel != nil {
			cancel()
		}
	}
}

func (h *Hub) startLocked() {
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	h.streams.Add(1)
	go func() {
		defer h.streams.Done()
		h.run(ctx)
	}()
}

// run follows the Docker event stream, reconnecting after failures. Bursts
// are coalesced: only state actions are queued, at most one per container,
// and each drained batch shares one discovery refresh.
func (h *Hub) run(ctx context.Context) {
	for ctx.Err() == nil {
		stream, err := h.Docker.Events(ctx, docker.Filters{"type": {"container"}})
		delay := 5 * time.Second
		if err == nil {
			positions := map[string]int{}
			var pending []change
			var mu sync.Mutex
			wake := make(chan struct{}, 1)
			drained := make(chan struct{})
			go func() {
				defer close(drained)
				for {
					select {
					case <-ctx.Done():
						return
					case _, ok := <-wake:
						if !ok {
							return
						}
					}
					for {
						mu.Lock()
						batch := pending
						pending = nil
						clear(positions)
						mu.Unlock()
						if len(batch) == 0 {
							break
						}
						if err := h.dispatch(ctx, batch); err != nil && ctx.Err() == nil {
							log.Warn("Unable to refresh Docker event state")
						}
					}
				}
			}()
			decodeErr := Decode(stream, func(event dockerEvent) {
				c, ok := stateChange(event)
				if !ok {
					return
				}
				mu.Lock()
				if index, exists := positions[c.containerID]; exists {
					pending[index] = c
				} else if len(pending) < 1024 {
					positions[c.containerID] = len(pending)
					pending = append(pending, c)
				}
				mu.Unlock()
				select {
				case wake <- struct{}{}:
				default:
				}
			})
			stream.Close()
			close(wake)
			<-drained
			if decodeErr == nil {
				delay = 2 * time.Second
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

// dispatch delivers a batch of changes after one refresh. Each viewer is
// validated and its visibility read once before and once after it.
func (h *Hub) dispatch(ctx context.Context, changes []change) error {
	h.deliveries.Add(1)
	defer h.deliveries.Done()
	before, err := h.Identity.List(ctx, "")
	if err != nil {
		return err
	}
	h.mu.Lock()
	subscribers := make([]*Subscriber, 0, len(h.subscribers))
	for subscriber := range h.subscribers {
		subscribers = append(subscribers, subscriber)
	}
	h.mu.Unlock()
	previous := byContainer(before)
	previouslyVisible := make([][]bool, len(subscribers))
	for i, subscriber := range subscribers {
		previouslyVisible[i] = make([]bool, len(changes))
		_, visible, err := h.Authz.EffectiveAll(ctx, subscriber.Validate(ctx), before)
		if err != nil {
			continue
		}
		for index, c := range changes {
			if server := previous[c.containerID]; server != nil && slices.Contains(visible[server.ID], authz.ServerView) {
				previouslyVisible[i][index] = true
			}
		}
	}
	if err := h.Refresh(ctx); err != nil {
		return err
	}
	// A stream that opened during the refresh belongs to a page that may
	// show what came before it.
	h.mu.Lock()
	h.told.Add(1)
	for subscriber := range h.subscribers {
		if !slices.Contains(subscribers, subscriber) {
			subscriber.Send(Event{Action: "refresh"})
		}
	}
	h.mu.Unlock()
	after, err := h.Identity.List(ctx, "")
	if err != nil {
		return err
	}
	current := byContainer(after)
	pollPlayers := false
	for i, subscriber := range subscribers {
		user, visible, err := h.Authz.EffectiveAll(ctx, subscriber.Validate(ctx), after)
		if err != nil {
			continue
		}
		if user == nil {
			subscriber.Close("Authentication expired")
			continue
		}
		for index, c := range changes {
			server := current[c.containerID]
			shown := server != nil && slices.Contains(visible[server.ID], authz.ServerView)
			if shown {
				subscriber.Send(Event{Action: c.action, ServerID: server.ID, Time: c.time})
				switch c.action {
				case "create", "start", "restart", "unpause", "health_status: healthy":
					pollPlayers = pollPlayers || subscriber.showsPlayers(server.ID)
				}
			} else if previouslyVisible[i][index] {
				subscriber.Send(Event{Action: "refresh", Time: c.time})
			}
		}
	}
	if pollPlayers && h.Watching != nil {
		h.Watching()
	}
	return nil
}

// Changed tells a server's current viewers that something Ludock reads from
// it, rather than from Docker, changed, such as who is online.
func (h *Hub) Changed(ctx context.Context, serverID string) {
	h.forEachViewer(ctx, func(subscriber *Subscriber, user *db.SessionUser) {
		if visible, err := h.Authz.Has(ctx, user, serverID, authz.ServerView); err == nil && visible {
			subscriber.Send(Event{Action: "changed", ServerID: serverID, Time: time.Now().Unix()})
		}
	})
}

// SharingChanged refreshes the member's open list and server page, including
// after removal when a server ID can no longer be sent.
func (h *Hub) SharingChanged(ctx context.Context, userID, serverID string) {
	h.forEachViewer(ctx, func(subscriber *Subscriber, user *db.SessionUser) {
		if user.ID == userID && subscriber.showsPlayers(serverID) {
			subscriber.Send(Event{Action: "refresh", Time: time.Now().Unix()})
		}
	})
}

// ServerListChanged refreshes admins and members with a saved share when
// a server leaves or returns. A hidden server's ID must stay out of the event.
func (h *Hub) ServerListChanged(ctx context.Context, serverID string) {
	h.forEachViewer(ctx, func(subscriber *Subscriber, user *db.SessionUser) {
		if !subscriber.showsPlayers(serverID) {
			return
		}
		if user.Role != db.RoleAdmin {
			grant, err := h.Authz.UserGrant(ctx, user.ID, serverID)
			if err != nil || grant == nil || !slices.Contains(grant.Capabilities, authz.ServerView) {
				return
			}
		}
		subscriber.Send(Event{Action: "refresh", Time: time.Now().Unix()})
	})
}

// PublicAddressChanged asks each open page to recompute its own join
// addresses. A cleared address depends on the host each viewer used.
func (h *Hub) PublicAddressChanged(ctx context.Context) {
	h.forEachViewer(ctx, func(subscriber *Subscriber, user *db.SessionUser) {
		if user.Role != db.RoleAdmin {
			grants, err := h.Authz.UserGrants(ctx, user.ID)
			if err != nil || !slices.ContainsFunc(grants, func(grant authz.Grant) bool {
				return subscriber.showsPlayers(grant.ServerID) && slices.Contains(grant.Capabilities, authz.ServerView)
			}) {
				return
			}
		}
		subscriber.Send(Event{Action: "refresh", Time: time.Now().Unix()})
	})
}

// NotifyAdmins tells administrators' open pages that something outside any one
// server changed, such as whether alerts are being delivered.
func (h *Hub) NotifyAdmins(ctx context.Context) {
	h.forEachViewer(ctx, func(subscriber *Subscriber, user *db.SessionUser) {
		if user.Role == db.RoleAdmin {
			subscriber.Send(Event{Action: "refresh", Time: time.Now().Unix()})
		}
	})
}

func (h *Hub) forEachViewer(ctx context.Context, send func(*Subscriber, *db.SessionUser)) {
	h.mu.Lock()
	h.told.Add(1)
	if h.stopped {
		h.mu.Unlock()
		return
	}
	h.deliveries.Add(1)
	defer h.deliveries.Done()
	subscribers := make([]*Subscriber, 0, len(h.subscribers))
	for subscriber := range h.subscribers {
		subscribers = append(subscribers, subscriber)
	}
	h.mu.Unlock()
	for _, subscriber := range subscribers {
		user := subscriber.Validate(ctx)
		if user == nil {
			subscriber.Close("Authentication expired")
			continue
		}
		send(subscriber, user)
	}
}

func byContainer(servers []identity.Server) map[string]*identity.Server {
	result := make(map[string]*identity.Server, len(servers))
	for index := range servers {
		if id := servers[index].ContainerID; id != "" {
			result[id] = &servers[index]
		}
	}
	return result
}

// Stop ends the stream and waits for in-flight deliveries, which still use
// the database for authorization.
func (h *Hub) Stop() {
	h.mu.Lock()
	h.stopped = true
	cancel := h.cancel
	h.cancel = nil
	h.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	// No stream starts once stopped; every dispatch runs inside one.
	h.streams.Wait()
	h.deliveries.Wait()
}
