package console

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Crunging/Ludock/internal/docker/fakedocker"
	"github.com/Crunging/Ludock/internal/gamequery"
	"github.com/Crunging/Ludock/internal/games"
)

func minecraftProbe(t *testing.T, list func(string) string) (*fakedocker.Engine, *Runtime, Target) {
	t.Helper()
	engine, runtime, id := setupNetworkHelper(t)
	rcon, err := fakedocker.ServeRCON("secret", list)
	if err != nil {
		t.Fatal(err)
	}
	engine.Update(id, func(c *fakedocker.Container) {
		c.Config.Env = []string{"RCON_PASSWORD=secret", fmt.Sprintf("RCON_PORT=%d", rcon), "OLD_PASSWORD=wrong"}
	})
	return engine, runtime, Target{ContainerID: id, State: "running"}
}

func TestProbeUsesOneHelper(t *testing.T) {
	t.Parallel()
	engine, runtime, target := minecraftProbe(t, func(string) string { return "There are 0 of a max of 5 players online:" })
	query, err := fakedocker.ServeMinecraftStatus(func() (int, int, bool) { return 3, 5, true })
	if err != nil {
		t.Fatal(err)
	}
	probe := Probe{Adapter: games.ResolveAdapter("minecraft", nil), Command: "list",
		Query: &games.StatusQuery{Protocol: gamequery.MinecraftPing, Port: query}}
	// A missing password skips RCON. A wrong one fails after the helper starts.
	for i, variable := range []string{"", "MISSING", "OLD_PASSWORD"} {
		if variable != "" {
			target.Labels = map[string]string{"ludock.console.password-env": variable}
		}
		result, err := runtime.Probe(ctx, target, probe, nil)
		if err != nil || result.Status == nil || !result.Status.Answered || result.Status.Online != 3 || len(engine.Creates) != i+1 {
			t.Fatalf("password variable %q: status %+v, %v, %d helpers", variable, result.Status, err, len(engine.Creates))
		}
		if variable == "" {
			if result.ResponseErr != nil || !strings.Contains(result.Response, "max of 5") {
				t.Fatal(result.Response, result.ResponseErr)
			}
		} else if result.ResponseErr == nil {
			t.Fatalf("console succeeded with %s", variable)
		}
		// The helper prints the raw reply, which Docker must not log.
		if logging := engine.HelperLogging(); logging["console-helper"] != "none" {
			t.Fatal(logging)
		}
	}
}

func TestProbeSkipsTheListTheQueryVouchesFor(t *testing.T) {
	t.Parallel()
	commands := make(chan string, 1)
	_, runtime, target := minecraftProbe(t, func(command string) string {
		select {
		case commands <- command:
		default:
			t.Errorf("unexpected extra command %q", command)
		}
		return "There are 1 of a max of 5 players online: Mara"
	})
	query, err := fakedocker.ServeMinecraftPlayers(func() ([]string, int, int, bool) { return []string{"Mara"}, 1, 5, true })
	if err != nil {
		t.Fatal(err)
	}
	probe := Probe{Adapter: games.ResolveAdapter("minecraft", nil), Command: "list",
		Query: &games.StatusQuery{Protocol: gamequery.MinecraftPing, Port: query}}
	for _, labels := range []map[string]string{nil, {"ludock.console.host": "127.0.0.1"}} {
		target.Labels = labels
		for _, known := range [][]string{{"Mara"}, {"Theo"}} {
			probe.Known = &known
			result, err := runtime.Probe(ctx, target, probe, nil)
			var sent string
			select {
			case sent = <-commands:
			default:
			}
			match := known[0] == "Mara"
			if err != nil || result.ResponseErr != nil || result.Status == nil || result.Unchanged != match ||
				(match && sent != "") || (!match && (sent != "list" || !strings.Contains(result.Response, "Mara"))) {
				t.Fatalf("%v, known %v: sent %q, unchanged %t, reply %q, status %+v, errors %v %v",
					labels, known, sent, result.Unchanged, result.Response, result.Status, result.ResponseErr, err)
			}
		}
	}

	// A matching sample that arrives after the command cannot replace its reply.
	slow, err := fakedocker.ServeMinecraftPlayers(func() ([]string, int, int, bool) {
		select {
		case sent := <-commands:
			return []string{"Mara"}, 1, 5, sent == "list"
		case <-time.After(gamequery.Timeout):
			return nil, 0, 0, false
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	known := []string{"Mara"}
	probe.Known, probe.Query.Port = &known, slow
	target.Labels = nil
	result, err := runtime.Probe(ctx, target, probe, nil)
	if err != nil || result.ResponseErr != nil || result.Unchanged || !strings.Contains(result.Response, "Mara") || result.Status == nil || !result.Status.Answered {
		t.Fatalf("slow query: unchanged %t, reply %q, status %+v, errors %v %v",
			result.Unchanged, result.Response, result.Status, result.ResponseErr, err)
	}
}
