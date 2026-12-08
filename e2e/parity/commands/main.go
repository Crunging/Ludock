// Command commands gives the recorder Ludock's console commands and reads a
// stdin game's player list using the same parser as the panel.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/Crunging/Ludock/internal/games"
)

func main() {
	if len(os.Args) < 2 || len(os.Args) > 3 {
		fmt.Fprintln(os.Stderr, "usage: commands GAME [list-reply]")
		os.Exit(2)
	}
	game := games.Lookup(os.Args[1])
	if game == nil {
		fmt.Fprintln(os.Stderr, "unrecognized game:", os.Args[1])
		os.Exit(2)
	}
	adapter := games.ResolveAdapter(game.GameType, nil)
	if len(os.Args) == 3 {
		if os.Args[2] != "list-reply" || adapter == nil || adapter.Players == nil {
			fmt.Fprintln(os.Stderr, "no such player list")
			os.Exit(2)
		}
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			panic(err)
		}
		reply := listReply(string(data), adapter.Players)
		if reply == "" {
			os.Exit(1)
		}
		fmt.Print(reply)
		return
	}
	commands := map[string]string{"broadcast": games.BroadcastTemplate(game.GameType, nil), "stop": games.StopCommand(game.GameType, nil)}
	if adapter != nil {
		commands["transport"] = string(adapter.Transport)
		if adapter.Players != nil {
			commands["players"] = adapter.Players.Command
		}
		if adapter.Moderation != nil {
			for _, action := range []games.PlayerAction{games.Kick, games.Ban} {
				if command, ok := adapter.Moderation.Command(action, "RigAbsent"); ok {
					commands[string(action)] = command
				}
			}
		}
	}
	if err := json.NewEncoder(os.Stdout).Encode(commands); err != nil {
		panic(err)
	}
}

// A stdin game's list arrives in its ordinary log. Keep its first complete
// reply including the rows the count requires, dropping unrelated lines.
func listReply(log string, query *games.PlayerQuery) string {
	end := 0
	for line := range strings.SplitAfterSeq(log, "\n") {
		end += len(line)
		reply := log[:end]
		if _, ok := query.Parse(reply); !ok {
			continue
		}
		for {
			_, shorter, found := strings.Cut(reply, "\n")
			if !found {
				break
			}
			if _, ok := query.Parse(shorter); !ok {
				break
			}
			reply = shorter
		}
		return reply
	}
	return ""
}
