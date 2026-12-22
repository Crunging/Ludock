package console

import (
	"context"
	"errors"
	"sync"
	"time"
)

// standbyIdle is how long a helper started ahead of a command is kept for
// one. The helper itself waits standbyLimit, so it never ends first.
const (
	standbyIdle  = time.Minute
	standbyLimit = standbyIdle + 30*time.Second
)

// Standby keeps one started console helper for the next command of a
// session, since starting one takes most of a command's time. It has been
// sent nothing, so it needs no server lock and is dropped by closing it.
type Standby struct {
	runtime *Runtime

	mu     sync.Mutex
	next   *preparation
	closed bool
}

type preparation struct {
	containerID string
	run         int64 // when the container started, which ends its network
	begun       time.Time
	cancel      context.CancelFunc
	done        chan struct{}
	helper      *consoleHelper // set once done, nil after a failure
	expiry      *time.Timer
}

// Prepare starts a helper for the container's current run in the background,
// unless one is already there for a while yet.
func (s *Standby) Prepare(containerID string, run int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if p := s.next; p != nil {
		if p.containerID == containerID && p.run == run && time.Since(p.begun) < standbyIdle/2 {
			return
		}
		p.discard()
	}
	ctx, cancel := context.WithTimeoutCause(context.Background(), preparationLimit, errPreparation)
	p := &preparation{containerID: containerID, run: run, begun: time.Now(), cancel: cancel, done: make(chan struct{})}
	p.expiry = time.AfterFunc(standbyIdle, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.next == p {
			s.next = nil
			p.discard()
		}
	})
	s.next = p
	go func() {
		defer cancel()
		defer close(p.done)
		helper, err := s.runtime.openHelper(ctx, containerID, standbyLimit, nil)
		if err != nil {
			// The command starts its own and reports what is wrong.
			return
		}
		p.helper = helper
	}()
}

// take hands over the helper for this run of the container, waiting for one
// that is still starting, or returns nil.
func (s *Standby) take(ctx context.Context, containerID string, run int64) *consoleHelper {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	p := s.next
	s.next = nil
	s.mu.Unlock()
	if p == nil {
		return nil
	}
	select {
	case <-p.done:
	case <-ctx.Done():
	}
	if ctx.Err() != nil || p.containerID != containerID || p.run != run || !p.expiry.Stop() || p.helper == nil {
		p.discard()
		return nil
	}
	if info, err := s.runtime.Docker.Inspect(ctx, p.helper.ref); err != nil || !info.State.Running {
		p.discard()
		return nil
	}
	return p.helper
}

// Close drops the helper and starts no more.
func (s *Standby) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.next != nil {
		s.next.discard()
		s.next = nil
	}
}

func (p *preparation) discard() {
	p.expiry.Stop()
	p.cancel()
	go func() {
		<-p.done
		if p.helper != nil {
			p.helper.conn.Close()
		}
	}()
}

const preparationLimit = 5 * time.Second

var errPreparation = errors.New("game console preparation timed out")
