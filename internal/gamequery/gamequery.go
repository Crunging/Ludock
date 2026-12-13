// Package gamequery asks a game server for its status over the game's own
// query protocol: Minecraft's Server List Ping and Valve's A2S_INFO. Every
// reply is untrusted: anything malformed, oversized, or unexpected is no
// answer, never a guess. The same code runs in the network console helper.
package gamequery

import (
	"context"
	"errors"
	"net"
	"strconv"
	"time"
)

type Protocol string

const (
	MinecraftPing Protocol = "minecraft-ping"
	ValveA2S      Protocol = "a2s"
)

// Timeout bounds one query, including retries.
const Timeout = 5 * time.Second

// maxCount bounds player counts, which no real server approaches.
const maxCount = 1_000_000

// Status is what a game said about itself.
type Status struct {
	// Counted: the reply included how many are online.
	Counted bool
	Online  int
	Max     int // 0 when the game doesn't say
	// Listed: Names is everyone online, as when nobody is, or Minecraft's
	// player sample holds every player.
	Listed bool     `json:",omitempty"`
	Names  []string `json:",omitempty"`
}

// maxListed bounds the names a reply may list.
const maxListed = 100

// Lists reports whether the status names exactly these players, in any
// order.
func (s Status) Lists(names []string) bool {
	if !s.Listed || len(s.Names) != len(names) {
		return false
	}
	count := map[string]int{}
	for _, name := range names {
		count[name]++
	}
	for _, name := range s.Names {
		if count[name]--; count[name] < 0 {
			return false
		}
	}
	return true
}

// ErrNoAnswer is a game that didn't answer, or answered with something
// that isn't a valid status reply.
var ErrNoAnswer = errors.New("the game did not answer its status query")

// Query calls authorize, if set, before each write and returns its error
// unchanged. Network failures and invalid replies give ErrNoAnswer.
func Query(ctx context.Context, protocol Protocol, host string, port int, authorize func() error) (Status, error) {
	var dialer net.Dialer
	return query(ctx, protocol, host, port, authorize, dialer.DialContext)
}

func query(ctx context.Context, protocol Protocol, host string, port int, authorize func() error,
	dial func(context.Context, string, string) (net.Conn, error)) (Status, error) {
	if authorize == nil {
		authorize = func() error { return nil }
	}
	if port < 1 || port > 65535 {
		return Status{}, errors.New("invalid status query port")
	}
	var network string
	switch protocol {
	case MinecraftPing:
		network = "tcp"
	case ValveA2S:
		network = "udp"
	default:
		return Status{}, errors.New("unsupported status query protocol")
	}

	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	conn, err := dial(ctx, network, net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return Status{}, ErrNoAnswer
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)

	if protocol == ValveA2S {
		return a2s(ctx, conn, authorize)
	}
	return minecraft(conn, host, port, authorize)
}

func counts(online, capacity int64) (Status, bool) {
	if online < 0 || capacity < 0 || online > maxCount || capacity > maxCount {
		return Status{}, false
	}
	return Status{Counted: true, Online: int(online), Max: int(capacity), Listed: online == 0}, true
}
