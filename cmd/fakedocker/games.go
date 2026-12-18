package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Crunging/Ludock/internal/docker/fakedocker"
)

// fakeGame is who is online on a fake game, shared by its console and
// status query.
type fakeGame struct {
	mu                     sync.Mutex
	online                 []string
	maxPlayers             int
	outageUntil, hungUntil time.Time
	// allowed and banned are the game's lists, and seen everyone who joined.
	allowed, banned, seen []string
	// said is every message broadcast with "say".
	said        []string
	allowlistOn bool
	// publish writes files into the game's container.
	publish func(files map[string]string)
	// zeroIDs answers every console command with ID 0.
	zeroIDs bool
	// looping, when set, keeps the status query silent while the game's
	// container is in a crash loop.
	looping func() bool
}

// sample is the status with Minecraft's player sample, which a console
// outage also hides, as hide-online-players does.
func (g *fakeGame) sample() ([]string, int, int, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	ok := !time.Now().Before(g.hungUntil) && (g.looping == nil || !g.looping())
	var names []string
	if !time.Now().Before(g.outageUntil) {
		names = slices.Clone(g.online)
	}
	return names, len(g.online), g.maxPlayers, ok
}

// rcon serves an RCON console that answers the game's list command with
// format, and the game's own commands with commands, and returns its port.
func (g *fakeGame) rcon(engine *fakedocker.Engine, password, list string, format func(online []string) string,
	commands func(verb, argument string) (string, bool)) string {
	serve := engine.ServeRCON
	if g.zeroIDs {
		serve = engine.ServePalworldRCON
	}
	port, err := serve(password, func(command string) string {
		g.mu.Lock()
		defer g.mu.Unlock()
		verb, argument, _ := strings.Cut(command, " ")
		if commands != nil {
			if reply, ok := commands(verb, argument); ok {
				return reply
			}
		}
		switch verb {
		case list:
			if time.Now().Before(g.outageUntil) {
				return "An unexpected error occurred trying to execute that command"
			}
			return format(g.online)
		case "fake-said":
			return "Said: " + strings.Join(g.said, " | ")
		case "fake-join":
			if slices.Contains(g.banned, argument) {
				return argument + " is banned"
			}
			if !slices.Contains(g.online, argument) {
				g.online = append(g.online, argument)
			}
			return argument + " joined the game"
		case "fake-leave":
			g.online = slices.DeleteFunc(g.online, func(name string) bool { return name == argument })
			return argument + " left the game"
		case "fake-outage", "fake-hang":
			seconds, _ := strconv.Atoi(argument)
			g.outageUntil = time.Now().Add(time.Duration(seconds) * time.Second)
			if verb == "fake-hang" {
				g.hungUntil = g.outageUntil
				return "The game hangs for " + argument + " seconds"
			}
			return "RCON player lists fail for " + argument + " seconds"
		}
		return ""
	})
	if err != nil {
		panic(err)
	}
	return fmt.Sprint(port)
}

// minecraftGame serves a Minecraft RCON console and Server List Ping, and
// returns the game and their ports. Its console kicks, bans, and keeps an
// allowlist with the vanilla server's replies, and writes both lists where
// the itzg image keeps them once the game's publish is set.
func minecraftGame(engine *fakedocker.Engine, server, password string, maxPlayers int, onSay func([]string, string), online ...string) (*fakeGame, string, string) {
	game := &fakeGame{online: online, maxPlayers: maxPlayers}
	member := func(list []string, name string) bool { return slices.Contains(list, name) }
	remove := func(list []string, name string) []string {
		return slices.DeleteFunc(list, func(listed string) bool { return listed == name })
	}
	rcon := game.rcon(engine, password, "list", func(online []string) string {
		return fmt.Sprintf("There are %d of a max of %d players online: %s", len(online), maxPlayers, strings.Join(online, ", "))
	}, func(verb, name string) (string, bool) {
		switch verb {
		case "say":
			game.said = append(game.said, name)
			if onSay != nil {
				onSay(game.online, name)
			}
			logGame(engine, server, "[Server thread/INFO]: [Not Secure] [Rcon] "+name)
			return "", true
		case "save-all":
			logGame(engine, server, "[Server thread/INFO]: [Rcon: Saved the game]")
			return "Saving the game (this may take a moment!)Saved the game", true
		case "list":
			if name != "uuids" || time.Now().Before(game.outageUntil) {
				return "", false
			}
			var accounts []string
			for _, player := range game.online {
				accounts = append(accounts, fmt.Sprintf("%s (00000000-0000-4000-8000-%012x)", player, len(player)))
			}
			return fmt.Sprintf("There are %d of a max of %d players online: %s", len(accounts), maxPlayers, strings.Join(accounts, ", ")), true
		case "kick":
			if !member(game.online, name) {
				return "No player was found", true
			}
			game.online = remove(game.online, name)
			return "Kicked " + name + ": Kicked by an operator", true
		case "ban":
			if member(game.banned, name) {
				return "Nothing changed. The player is already banned", true
			}
			game.banned, game.online = append(game.banned, name), remove(game.online, name)
		case "pardon":
			if !member(game.banned, name) {
				return "Nothing changed. The player isn't banned", true
			}
			game.banned = remove(game.banned, name)
		case "whitelist":
			change, name, _ := strings.Cut(name, " ")
			switch {
			case change == "add" && member(game.allowed, name):
				return "Player is already whitelisted", true
			case change == "add":
				game.allowed = append(game.allowed, name)
			case change == "remove" && !member(game.allowed, name):
				return "Player is not whitelisted", true
			case change == "remove":
				game.allowed = remove(game.allowed, name)
			default:
				return "Unknown or incomplete command, see below for error", true
			}
			game.publishLists()
			return map[string]string{"add": "Added ", "remove": "Removed "}[change] + name +
				map[string]string{"add": " to the whitelist", "remove": " from the whitelist"}[change], true
		default:
			return "", false
		}
		game.publishLists()
		return map[string]string{"ban": "Banned " + name + ": Banned by an operator", "pardon": "Unbanned " + name}[verb], true
	})
	game.onRCONStop(engine, rcon, "[Server thread/INFO]: Stopping server", "[Server thread/INFO]: Saving worlds")
	query, err := engine.ServeMinecraftPlayers(game.sample)
	if err != nil {
		panic(err)
	}
	return game, rcon, fmt.Sprint(query)
}

// publishLists writes the game's allowlist and ban list as the server's
// whitelist.json and banned-players.json. The caller holds g.mu.
func (g *fakeGame) publishLists() {
	if g.publish == nil {
		return
	}
	entries := func(names []string) string {
		list := []map[string]string{}
		for _, name := range names {
			list = append(list, map[string]string{"uuid": "00000000-0000-0000-0000-000000000000", "name": name})
		}
		encoded, _ := json.Marshal(list)
		return string(encoded)
	}
	g.publish(map[string]string{"/data/whitelist.json": entries(g.allowed), "/data/banned-players.json": entries(g.banned),
		"/data/server.properties": "motd=A Minecraft Server\nwhite-list=" + strconv.FormatBool(g.allowlistOn) + "\n"})
}

// palworldGame serves a Palworld RCON console and REST API and returns their
// ports. Each player keeps the Steam ID they first joined with. Like
// Palworld, RCON's Broadcast sends only the first word, and the REST API's
// announce the whole message; fake-said lists both.
func palworldGame(engine *fakedocker.Engine, password string) (string, string) {
	// Like Palworld 1.0, it answers with ID 0 and takes IDs only as steam_<ID>.
	game := &fakeGame{zeroIDs: true}
	rest, err := engine.ServeGameHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, given, ok := r.BasicAuth()
		var body struct{ Message string }
		switch {
		case !ok || user != "admin" || given != password:
			w.WriteHeader(http.StatusUnauthorized)
		case r.Method != http.MethodPost || r.URL.Path != "/v1/api/announce" || json.NewDecoder(r.Body).Decode(&body) != nil:
			w.WriteHeader(http.StatusBadRequest)
		default:
			game.mu.Lock()
			game.said = append(game.said, body.Message)
			game.mu.Unlock()
			w.Write([]byte("OK"))
		}
	}))
	if err != nil {
		panic(err)
	}
	steamID := func(name string) string {
		index := slices.Index(game.seen, name)
		if index < 0 {
			game.seen, index = append(game.seen, name), len(game.seen)
		}
		return fmt.Sprintf("7656119800000%04d", index)
	}
	return game.rcon(engine, password, "ShowPlayers", func(online []string) string {
		list := "name,playeruid,steamid\n"
		for index, name := range online {
			list += fmt.Sprintf("%s,%d,%s\n", name, 1000000+index, steamID(name))
		}
		return list
	}, func(verb, id string) (string, bool) {
		if verb == "Broadcast" {
			word, _, _ := strings.Cut(id, " ")
			game.said = append(game.said, word)
			return "Broadcasted: " + word, true
		}
		if verb != "KickPlayer" && verb != "BanPlayer" {
			return "", false
		}
		for _, name := range game.online {
			if "steam_"+steamID(name) == id {
				game.online = slices.DeleteFunc(game.online, func(listed string) bool { return listed == name })
				if verb == "BanPlayer" {
					game.banned = append(game.banned, name)
					return "Baned: " + id, true
				}
				return "Kicked: " + name, true
			}
		}
		return map[string]string{"KickPlayer": "Failed to Kick: ", "BanPlayer": "Failed to Ban: "}[verb] + id, true
	}), fmt.Sprint(rest)
}

// terrariaGame adds a running Terraria server like hexlo/terraria-server-docker's,
// and returns its ID and its console, which writes the real server's replies
// to its log. Like the real image, it never gets Docker's stop signal and
// quits only on exit. fake-join NAME and fake-leave NAME change who is
// online, as players connecting would.
func terrariaGame(engine *fakedocker.Engine, options fakedocker.GameOptions, onSay func([]string, string)) (string, func(string)) {
	gameData(options.Mounts[0].Source, map[string]string{"world.wld": "terraria world"})
	id := engine.AddContainer(options)
	engine.Update(id, func(c *fakedocker.Container) {
		c.IgnoresStop = true
		c.Logs = []string{"Terraria Server v1.4.5.8", "", "Listening on port 7777", "Type 'help' for a list of commands.", "",
			"\x1b]0;Terraria Server: " + options.Name + "\x07: \x1b[6nServer started"}
	})
	var mu sync.Mutex
	var online []string
	var run uint64
	gameStops.Store(id, func(string) {
		mu.Lock()
		run++
		online = nil
		mu.Unlock()
	})
	address := func(player string) string { return fmt.Sprintf("172.18.0.1:%d", 40000+len(player)) }
	return id, func(line string) {
		mu.Lock()
		verb, player, _ := strings.Cut(line, " ")
		// The real server's replies, behind its prompt and cursor query.
		var reply []string
		switch {
		case verb == "playing":
			for _, player := range online {
				reply = append(reply, player+" ("+address(player)+")")
			}
			reply = append(reply, map[int]string{0: "No players connected.", 1: "1 player connected."}[len(online)])
			if len(online) > 1 {
				reply[len(reply)-1] = fmt.Sprintf("%d players connected.", len(online))
			}
		case (verb == "kick" || verb == "ban") && slices.Contains(online, player):
			reason := map[string]string{"kick": "Kicked from server.", "ban": "Banned from server."}[verb]
			reply = []string{address(player) + " was booted: " + reason}
			// Like the real server, it lists the player until they have left.
			kickedRun := run
			time.AfterFunc(time.Second, func() {
				mu.Lock()
				defer mu.Unlock()
				if run != kickedRun {
					return
				}
				online = slices.DeleteFunc(online, func(listed string) bool { return listed == player })
				engine.Update(id, func(c *fakedocker.Container) { c.Logs = append(c.Logs, ": \x1b[6n"+player+" has left.") })
			})
		case verb == "fake-join" && !slices.Contains(online, player):
			online = append(online, player)
			reply = []string{address(player) + " is connecting...", player + " has joined."}
		case verb == "fake-leave":
			online = slices.DeleteFunc(online, func(listed string) bool { return listed == player })
			reply = []string{player + " has left."}
		case verb == "say":
			if onSay != nil {
				onSay(online, player)
			}
			reply = []string{"<Server> " + player}
		case line == "save":
			reply = []string{"Saving world data: 100%", "Validating world save: 100%", "Backing up world file"}
		case line == "exit":
			reply = []string{"Saving before exit...", "Saving world data: 100%", "Validating world save: 100%", "Backing up world file"}
		case line == "version":
			reply = []string{"Terraria Server v1.4.5.8"}
		}
		engine.Update(id, func(c *fakedocker.Container) {
			c.Logs = append(c.Logs, append([]string{": \x1b[6n" + line}, reply...)...)
		})
		mu.Unlock()
		if line == "exit" {
			engine.Exit(id, 0)
		}
	}
}

// factorioGame adds a running Factorio server like factoriotools/factorio's,
// whose RCON password is only in the file the image generates. Its console
// answers with Factorio 2's replies, and text that isn't a command is chat,
// which fake-said lists.
func factorioGame(engine *fakedocker.Engine, options fakedocker.GameOptions) {
	gameData(options.Mounts[0].Source, map[string]string{"saves/_autosave1.zip": "factorio save", "config/rconpw": "dev-factorio-secret\n"})
	game := &fakeGame{}
	member := func(list []string, name string) bool {
		return slices.ContainsFunc(list, func(listed string) bool { return strings.EqualFold(listed, name) })
	}
	rcon := game.rcon(engine, "dev-factorio-secret", "/players", func(online []string) string {
		return fmt.Sprintf("Players (%d):\n", len(online))
	}, func(verb, argument string) (string, bool) {
		name, _, _ := strings.Cut(argument, " ")
		switch {
		case verb == "/players" && argument == "online":
			list := fmt.Sprintf("Online players (%d):\n", len(game.online))
			for _, player := range game.online {
				list += "  " + player + " (online)\n"
			}
			return list, true
		case verb == "/server-save":
			logGame(engine, options.Name, "Info AppManagerStates.cpp:2131: Saving finished")
			return "Saving the map\n", true
		case verb == "/kick" && !member(game.online, name):
			return "Player " + name + " doesn't exist.\n", true
		case verb == "/kick":
			game.online = slices.DeleteFunc(game.online, func(listed string) bool { return listed == name })
			return "", true
		case verb == "/ban" && member(game.banned, name):
			return name + " is already banned.\n", true
		case verb == "/ban":
			game.banned = append(game.banned, name)
			game.online = slices.DeleteFunc(game.online, func(listed string) bool { return listed == name })
			return "Added " + name + " to the banlist.\n", true
		case !strings.HasPrefix(verb, "/") && !strings.HasPrefix(verb, "fake-"):
			game.said = append(game.said, strings.TrimSpace(verb+" "+argument))
			return "", true
		}
		return "", false
	})
	game.onRCONStop(engine, rcon, "Received SIGTERM, shutting down", "Info MainLoop.cpp:447: Saving map as /factorio/saves/_autosave1.zip")
	options.Env = append(options.Env, "PORT=34197", "RCON_PORT="+rcon, "CONFIG=/factorio/config")
	id := engine.AddContainer(options)
	engine.Update(id, func(c *fakedocker.Container) {
		c.Files = map[string]string{"/factorio/config/rconpw": "dev-factorio-secret\n"}
		// Like the real image's, its health check asks the game over RCON.
		c.ExtraConfig = map[string]any{"Healthcheck": map[string]any{"Test": []any{"CMD-SHELL", "rcon-health"}}}
	})
}

// Bedrock writes milliseconds after a colon in its log prefix.
func bedrockPrefix(level string) string {
	stamp := strings.Replace(time.Now().Format("2006-01-02 15:04:05.000"), ".", ":", 1)
	return "[" + stamp + " " + level + "] "
}

func vintageLog(level, message string) string {
	return time.Now().Format("2.1.2006 15:04:05") + " [Server " + level + "] " + message
}

func stdinServer(engine *fakedocker.Engine, options fakedocker.GameOptions, onSay func([]string, string)) (string, func(string)) {
	name := options.Name
	id := engine.AddContainer(options)
	kick, say := "kick", "say"
	if name == "vintage-story" {
		kick, say = "/kick", "/announce"
	}
	var mu sync.Mutex
	var online []string
	command := func(command string) {
		mu.Lock()
		defer mu.Unlock()
		verb, argument, _ := strings.Cut(command, " ")
		reply := []string{command}
		switch {
		case verb == "fake-join" && !slices.Contains(online, argument):
			online = append(online, argument)
		case name == "minecraft-bedrock" && verb == kick && !slices.Contains(online, argument):
			reply = append(reply, bedrockPrefix("ERROR")+"No targets matched selector", "Could not find player "+argument)
		case name == "vintage-story" && verb == kick && !slices.Contains(online, argument):
			// The game's terminal can echo the player name on its own line.
			reply = []string{verb, argument, vintageLog("Notification", "Error in argument 1 (player name): No player with name or uid '"+argument+"' exists")}
		case verb == "fake-leave" || verb == kick:
			online = slices.DeleteFunc(online, func(who string) bool { return who == argument })
		case verb == say:
			onSay(online, argument)
			if name == "vintage-story" {
				reply = append(reply, vintageLog("Event", "Console Admin announced: "+argument+"."),
					vintageLog("Notification", `Message to all in group 0: <strong><font color="orange">`+argument+"</font></strong>"))
			}
		case name == "minecraft-bedrock" && command == "list":
			reply = append(reply, bedrockPrefix("INFO")+fmt.Sprintf("There are %d/10 players online:", len(online)), strings.Join(online, ", "))
		case name == "vintage-story" && command == "/list clients":
			reply = []string{vintageLog("Notification", "List of online Players")}
			for i, who := range online {
				reply = append(reply, fmt.Sprintf(" [%d] %s 127.0.0.1:%d (0ms) (0s inactive)", i+1, who, 45000+i))
			}
			reply = append(reply, "")
		case name == "vintage-story" && command == "/autosavenow":
			reply = append(reply, vintageLog("Event", "World saved! Saved 0 chunks, 0 mapchunks, 16 mapregions."))
		}
		engine.Update(id, func(c *fakedocker.Container) { c.Logs = append(c.Logs, reply...) })
	}
	engine.Update(id, func(c *fakedocker.Container) {
		c.ExtraConfig = map[string]any{"Healthcheck": map[string]any{"Test": []any{"CMD", "true"}}}
	})
	gameStops.Store(id, func(stopped string) {
		mu.Lock()
		online = nil
		mu.Unlock()
		engine.Update(stopped, func(c *fakedocker.Container) {
			if c.State.ExitCode != 0 {
				return
			}
			if name == "minecraft-bedrock" {
				c.Logs = append(c.Logs, bedrockPrefix("INFO")+"Stopping server...")
				return
			}
			c.Logs = append(c.Logs,
				vintageLog("Notification", "Server termination event SIGTERM received. Shutting down server"),
				vintageLog("Event", "World saved! Saved 9 chunks, 0 mapchunks, 16 mapregions."),
				vintageLog("Event", "Shutting down 10 server threads..."))
		})
	})
	return id, command
}
