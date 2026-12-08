package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Crunging/Ludock/internal/docker"
	"github.com/Crunging/Ludock/internal/docker/fakedocker"
	"github.com/Crunging/Ludock/internal/helper"
	"github.com/Crunging/Ludock/internal/launch"
	"github.com/Crunging/Ludock/internal/selfupdate/fake"
)

// RCON ports follow a game through a container replacement. Stdin games
// are attached to a single container by ID.
var gameStops sync.Map

func (g *fakeGame) onRCONStop(engine *fakedocker.Engine, port string, shutdown ...string) {
	gameStops.Store("RCON_PORT="+port, func(id string) {
		g.mu.Lock()
		g.online = nil
		g.mu.Unlock()
		engine.Update(id, func(c *fakedocker.Container) {
			if c.State.ExitCode == 0 {
				c.Logs = append(c.Logs, shutdown...)
			}
		})
	})
}

func logGame(engine *fakedocker.Engine, name, line string) {
	if c := engine.Container(name); c != nil {
		engine.Update(c.ID, func(c *fakedocker.Container) { c.Logs = append(c.Logs, line) })
	}
}

// seed adds a few game servers whose data lives under dir.
func seed(engine *fakedocker.Engine, dir, self, backups, data string, demo bool, fixture string) {
	helper.HostRoot = "/"
	image := "ghcr.io/crunging/ludock@sha256:" + strings.Repeat("ab", 32)
	engine.AddImage(image)
	engine.OnStop = func(c *fakedocker.Container) {
		key := c.ID
		for _, env := range c.Config.Env {
			if strings.HasPrefix(env, "RCON_PORT=") {
				key = env
				break
			}
		}
		if stop, ok := gameStops.Load(key); ok {
			stop.(func(string))(c.ID)
		}
	}
	var stdinGames sync.Map
	if fixture != "" {
		seedFixture(engine, dir, fixture, &stdinGames)
	} else if demo {
		seedDemo(engine, dir)
	} else {
		seedDev(engine, dir)
	}
	var selfMounts []docker.MountPoint
	for _, root := range strings.Split(backups, ":") {
		if root != "" {
			os.MkdirAll(root, 0o755)
			selfMounts = append(selfMounts, docker.MountPoint{Type: "bind", Source: root, Destination: root, RW: true})
		}
	}
	// Mounted as compose.yaml mounts them, with the image's health check,
	// so Ludock can update itself: its helpers run in this process.
	selfMounts = append(selfMounts, docker.MountPoint{Type: "bind", Source: engine.Socket, Destination: engine.Socket})
	if data != "" {
		selfMounts = append(selfMounts, docker.MountPoint{Type: "bind", Source: data, Destination: data, RW: true})
	}
	engine.AddContainer(fakedocker.GameOptions{ID: self, Name: self, Image: image, Running: true, Mounts: selfMounts,
		Env: []string{"LUDOCK_DATA_DIR=" + data, "LUDOCK_DOCKER_SOCKET=" + engine.Socket}})
	healthcheck := map[string]any{"Healthcheck": map[string]any{"Test": []any{"CMD", "/usr/local/bin/ludock", "healthcheck"}}}
	engine.SetImageConfig("sha256:"+strings.Repeat("a", 64), healthcheck)
	engine.Update(self, func(c *fakedocker.Container) {
		c.Image, c.ExtraConfig = "sha256:"+strings.Repeat("a", 64), healthcheck
	})
	fake.Run(engine, fake.Dev())
	// Console helpers run for real, so commands reach the fake game consoles
	// on 127.0.0.1. A game with a stdin console reads its commands.
	engine.Attach = func(c *fakedocker.Container, stdin *bufio.Reader, stdout, _ func([]byte)) {
		if c.CreateRequest.Labels[launch.InternalLabel] == launch.ConsoleHelper {
			helper.RunNetworkConsole(stdin, writer(stdout))
		}
		if game, ok := stdinGames.Load(c.ID); ok {
			for {
				line, err := stdin.ReadString('\n')
				if line = strings.TrimRight(line, "\r\n"); line != "" {
					game.(func(string))(line)
				}
				if err != nil {
					return
				}
			}
		}
	}
	engine.AddGame = func(game, name string) bool {
		if !regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`).MatchString(name) {
			return false
		}
		switch game {
		case "terraria":
			options := devGame(dir, name, "hexlo/terraria-server-docker:latest", "7777/tcp")
			options.OpenStdin = true
			id, command := terrariaGame(engine, options, nil)
			stdinGames.Store(id, command)
		case "factorio":
			factorioGame(engine, devGame(dir, name, "factoriotools/factorio:stable", "27015/tcp", "34197/udp"))
		case "minecraft", "minecraft-compose":
			// A tag of its own keeps the game's updates apart from Survival's.
			options := devGame(dir, name, "itzg/minecraft-server:"+name, "25565/tcp")
			options.Env = []string{"EULA=TRUE"}
			options.Labels = map[string]string{"ludock.name": "Realm " + name}
			if game == "minecraft-compose" {
				project, rest, _ := strings.Cut(name, "-")
				service, number, found := cutLast(rest, "-")
				if !found || service == "" {
					return false
				}
				options.Labels = map[string]string{"com.docker.compose.project": project,
					"com.docker.compose.service": service, "com.docker.compose.container-number": number}
			}
			minecraftServer(engine, options, 10, nil)
		default:
			return false
		}
		return true
	}
	engine.RunHelpers(func(c *fakedocker.Container, cmd, args []string, _ *bufio.Reader, stdout, stderr func([]byte)) (int, bool) {
		// Journeys set disk figures with POST /fake/disk.
		var request helper.FileRequest
		if len(args) > 1 && args[0] == "file" && json.Unmarshal([]byte(args[1]), &request) == nil && request.Operation == "space" {
			if result, ok := engine.Disk(request.Root); ok {
				if result == "" {
					stderr([]byte(helper.FileFailure))
					return 1, true
				}
				stdout([]byte(result))
				return 0, true
			}
		}
		if args != nil {
			return 0, false
		}
		// Shell commands behind the bounded wrapper: timeout -k 5 60 /bin/sh -c command.
		// Like sh, a command exits with its own status.
		if len(cmd) > 7 && cmd[3] == "ludock-console" {
			command := cmd[len(cmd)-1]
			if text, ok := strings.CutPrefix(command, "echo "); ok {
				stdout([]byte(text + "\n"))
			}
			if code, ok := strings.CutPrefix(command, "exit "); ok {
				status, _ := strconv.Atoi(code)
				return status, true
			}
			return 0, true
		}
		switch strings.Join(cmd, " ") {
		case "/bin/sh -c mc-health", "/bin/sh -c rcon-health", "/usr/local/bin/ludock healthcheck":
			return 0, true
		}
		return 0, false
	})
}

type writer func([]byte)

func (w writer) Write(data []byte) (int, error) {
	w(data)
	return len(data), nil
}

func devGame(dir, name, image string, ports ...string) fakedocker.GameOptions {
	data := filepath.Join(dir, "data", name)
	options := fakedocker.GameOptions{Name: name, Image: image, Running: true,
		Mounts: []docker.MountPoint{{Type: "bind", Source: data, Destination: data, RW: true}},
		Ports:  map[string][]docker.PortBinding{}}
	for _, port := range ports {
		number, _, _ := strings.Cut(port, "/")
		options.Ports[port] = []docker.PortBinding{{HostIP: "0.0.0.0", HostPort: number}}
	}
	return options
}

func gameData(path string, files map[string]string) {
	for file, content := range files {
		os.MkdirAll(filepath.Dir(filepath.Join(path, file)), 0o755)
		os.WriteFile(filepath.Join(path, file), []byte(content), 0o644)
	}
}

func devData(path, name string, maxPlayers int) {
	gameData(path, map[string]string{
		"server.properties": fmt.Sprintf("motd=Hello from %s\nmax-players=%d\n", name, maxPlayers),
		"world/level.dat":   string([]byte{0x1f, 0x8b, 0, 1, 2, 3}),
	})
}

func minecraftServer(engine *fakedocker.Engine, options fakedocker.GameOptions, maxPlayers int, onSay func([]string, string), logs ...string) {
	devData(options.Mounts[0].Source, options.Name, maxPlayers)
	game, rcon, query := minecraftGame(engine, options.Name, "dev-rcon-secret", maxPlayers, onSay)
	if options.Labels == nil {
		options.Labels = map[string]string{}
	}
	options.Labels["ludock.query.port"] = query
	options.Env = append(options.Env, "RCON_PORT="+rcon)
	id := engine.AddContainer(options)
	// Both versions of the Minecraft image probe the game.
	healthcheck := map[string]any{"Healthcheck": map[string]any{"Test": []any{"CMD-SHELL", "mc-health"}}}
	for _, version := range []string{"0", "1"} {
		engine.SetImageConfig("sha256:"+strings.Repeat(version, 64), healthcheck)
	}
	engine.Update(id, func(c *fakedocker.Container) {
		c.ExtraConfig = healthcheck
		// A quarter of one core of four, and 1.5 GiB of a 4 GiB limit once
		// 0.5 GiB of reclaimable file cache is left out.
		c.Stats.CPUStats.CPUUsage.TotalUsage, c.Stats.CPUStats.SystemCPUUsage, c.Stats.CPUStats.OnlineCPUs = 125e6, 2e9, 4
		c.Stats.MemoryStats.Usage, c.Stats.MemoryStats.Limit, c.Host.Memory = 2*(1<<30), 4*(1<<30), 4*(1<<30)
		c.Stats.MemoryStats.Stats = map[string]float64{"inactive_file": 0.5 * (1 << 30)}
		// Like the real image, which generates a password when given none.
		c.Files = map[string]string{"/data/.rcon-cli.env": "password=dev-rcon-secret\n",
			"/data/server.properties": "motd=A Minecraft Server\nwhite-list=false\n"}
		game.publish = func(files map[string]string) {
			engine.Update(id, func(c *fakedocker.Container) { maps.Copy(c.Files, files) })
		}
		game.looping = func() bool {
			c := engine.Container(options.Name)
			return c != nil && (c.State.Restarting || c.RestartCount > 0 && c.State.Health != nil && c.State.Health.Status == "starting")
		}
		c.Logs = append(append([]string{"[Server thread/INFO]: Starting minecraft server version 1.21"}, logs...),
			"[Server thread/INFO]: Done (3.2s)! For help, type \"help\"")
	})
}

// seedDev adds the servers the journeys and local development use.
func seedDev(engine *fakedocker.Engine, dir string) {
	options := devGame(dir, "minecraft", "itzg/minecraft-server:java21", "25565/tcp")
	options.Labels = map[string]string{"ludock.name": "Survival", "com.docker.compose.project": "games",
		"com.docker.compose.service": "minecraft", "com.docker.compose.container-number": "1"}
	options.Env = []string{"EULA=TRUE", "DB_PASS=dev-db-secret", "STATS_URL=postgres://stats:dev-url-secret@db/stats"}
	minecraftServer(engine, options, 10, nil, "[Server thread/INFO]: Stats plugin using dev-db-secret for postgres://stats:dev-url-secret@db/stats")
	valheim := filepath.Join(dir, "data", "valheim")
	devData(valheim, "valheim", 10)
	// Valheim has no console; its status query says two of ten are online,
	// and goes silent while a file named fake-silent is in its data folder.
	// A file named fake-hang silences it only until the container starts
	// again, as a hang that a restart cures.
	var valheimID atomic.Value
	valheimQuery, err := fakedocker.ServeA2S("Valheim", func() (int, int, bool) {
		if _, err := os.Stat(filepath.Join(valheim, "fake-silent")); err == nil {
			return 2, 10, false
		}
		if hang, err := os.Stat(filepath.Join(valheim, "fake-hang")); err == nil {
			id, _ := valheimID.Load().(string)
			if c := engine.Container(id); c != nil {
				started, _ := time.Parse(time.RFC3339Nano, c.State.StartedAt)
				return 2, 10, hang.ModTime().Before(started)
			}
		}
		return 2, 10, true
	})
	if err != nil {
		panic(err)
	}
	// Like the image's README, the server it downloads is mounted too.
	valheimServer := filepath.Join(dir, "data", "valheim-server")
	gameData(valheimServer, map[string]string{"valheim_server.x86_64": "server"})
	valheimContainer := engine.AddContainer(fakedocker.GameOptions{Name: "valheim", Image: "lloesche/valheim-server", Running: false,
		Labels: map[string]string{"ludock.query.port": fmt.Sprint(valheimQuery)},
		Mounts: []docker.MountPoint{{Type: "bind", Source: valheim, Destination: valheim, RW: true},
			{Type: "bind", Source: valheimServer, Destination: "/opt/valheim", RW: true}},
		Ports: map[string][]docker.PortBinding{"2456/udp": {{HostIP: "0.0.0.0", HostPort: "2456"}}}})
	valheimID.Store(valheimContainer)
	// 1 GiB of a 2 GiB limit.
	engine.Update(valheimContainer, func(c *fakedocker.Container) {
		c.Stats.MemoryStats.Usage, c.Stats.MemoryStats.Limit, c.Host.Memory = 1<<30, 2*(1<<30), 2*(1<<30)
	})
	// The image turns the REST API on in its own environment.
	palworldRCON, palworldREST := palworldGame("dev-palworld-secret")
	engine.AddContainer(fakedocker.GameOptions{Name: "palworld", Image: "thijsvanloef/palworld-server-docker", Running: false,
		Env: []string{"RCON_ENABLED=true", "RCON_PORT=" + palworldRCON, "ADMIN_PASSWORD=dev-palworld-secret",
			"REST_API_ENABLED=true", "REST_API_PORT=" + palworldREST},
		Ports: map[string][]docker.PortBinding{"8211/udp": {{HostIP: "0.0.0.0", HostPort: "8211"}}}})
	engine.AddContainer(fakedocker.GameOptions{Name: "enshrouded", Image: "sknnr/enshrouded-dedicated-server:latest",
		Ports: map[string][]docker.PortBinding{"15636/udp": {{HostIP: "0.0.0.0", HostPort: "15636"}},
			"15637/udp": {{HostIP: "0.0.0.0", HostPort: "15637"}}}})
	// Containers Ludock doesn't manage by itself: a game on an image it
	// doesn't recognize, one its owner opted out, a tool that controls
	// Docker, and a game that does too.
	engine.AddContainer(fakedocker.GameOptions{Name: "satisfactory", Image: "ich777/steamcmd:satisfactory",
		Ports: map[string][]docker.PortBinding{"7777/udp": {{HostIP: "0.0.0.0", HostPort: "7777"}}}})
	engine.AddContainer(fakedocker.GameOptions{Name: "valheim-old", Image: "ich777/steamcmd:valheim",
		Labels: map[string]string{"ludock.enable": "false"}})
	engine.AddContainer(fakedocker.GameOptions{Name: "portainer", Image: "portainer/portainer-ce:2.21.4", Running: true,
		Mounts: []docker.MountPoint{{Type: "bind", Source: "/var/run/docker.sock", Destination: "/var/run/docker.sock", RW: true}}})
	engine.AddContainer(fakedocker.GameOptions{Name: "factorio", Image: "factoriotools/factorio:stable",
		Mounts: []docker.MountPoint{{Type: "bind", Source: "/var/run/docker.sock", Destination: "/var/run/docker.sock", RW: true}},
		Ports:  map[string][]docker.PortBinding{"34197/udp": {{HostIP: "0.0.0.0", HostPort: "34197"}}}})
}

// seedExtra adds a running Minecraft server with its own console, status
// query, and data folder, for runs that need many servers.
func seedExtra(engine *fakedocker.Engine, dir string, index int) {
	name := fmt.Sprintf("minecraft-%d", index)
	path := filepath.Join(dir, "data", name)
	os.MkdirAll(filepath.Join(path, "world"), 0o755)
	os.WriteFile(filepath.Join(path, "server.properties"), []byte("motd=Hello from "+name+"\n"), 0o644)
	os.WriteFile(filepath.Join(path, "world", "level.dat"), []byte{0x1f, 0x8b, 0, 1, 2, 3}, 0o644)
	game, rcon, query := minecraftGame(engine, name, "extra-rcon-secret", 10, nil)
	id := engine.AddContainer(fakedocker.GameOptions{Name: name, Image: "itzg/minecraft-server:java21", Running: true,
		Labels: map[string]string{"ludock.name": fmt.Sprintf("World %d", index), "ludock.query.port": query},
		Env:    []string{"RCON_PORT=" + rcon, "RCON_PASSWORD=extra-rcon-secret", "EULA=TRUE"},
		Mounts: []docker.MountPoint{{Type: "bind", Source: path, Destination: path, RW: true}}})
	engine.Update(id, func(c *fakedocker.Container) {
		c.Files = map[string]string{}
		game.publish = func(files map[string]string) {
			engine.Update(id, func(c *fakedocker.Container) { maps.Copy(c.Files, files) })
		}
		c.Logs = []string{"[Server thread/INFO]: Done (3.2s)! For help, type \"help\""}
	})
}

// seedDemo adds the servers shown in the README screenshots, with files and
// start times that look like a few days of real use.
func seedDemo(engine *fakedocker.Engine, dir string) {
	now := time.Now()
	ago := func(d time.Duration) time.Time { return now.Add(-d).Truncate(time.Minute) }
	write := func(root, name, content string, modified time.Time) {
		path := filepath.Join(root, name)
		os.MkdirAll(filepath.Dir(path), 0o755)
		os.WriteFile(path, []byte(content), 0o644)
		os.Chtimes(path, modified, modified)
	}
	touchDirs := func(root string, modified time.Time, names ...string) {
		for _, name := range names {
			path := filepath.Join(root, name)
			os.MkdirAll(path, 0o755)
			os.Chtimes(path, modified, modified)
		}
	}
	server := func(name, title, image, port string, running bool, since time.Duration) (string, string) {
		root := filepath.Join(dir, "data", name)
		os.MkdirAll(root, 0o755)
		labels := map[string]string{"ludock.name": title, "com.docker.compose.project": "games",
			"com.docker.compose.service": name, "com.docker.compose.container-number": "1"}
		id := engine.AddContainer(fakedocker.GameOptions{Name: name, Image: image, Running: running, Labels: labels,
			Mounts: []docker.MountPoint{{Type: "bind", Source: root, Destination: root, RW: true}},
			Ports:  map[string][]docker.PortBinding{port: {{HostIP: "0.0.0.0", HostPort: strings.Split(port, "/")[0]}}}})
		engine.Update(id, func(c *fakedocker.Container) {
			at := ago(since).UTC().Format(time.RFC3339Nano)
			if running {
				c.State.StartedAt = at
			} else {
				c.State.StartedAt, c.State.FinishedAt = ago(since+72*time.Hour).UTC().Format(time.RFC3339Nano), at
			}
		})
		return id, root
	}

	id, minecraft := server("minecraft", "Friends\u2019 survival world", "itzg/minecraft-server:java21", "25565/tcp", true, 3*time.Hour)
	engine.Update(id, func(c *fakedocker.Container) {
		game, rcon, query := minecraftGame(engine, "minecraft", "demo-rcon-secret", 10, nil, "Mara", "Theo")
		game.allowed, game.allowlistOn, c.Files = []string{"Mara", "Theo", "Juno", "Rafi"}, true, map[string]string{}
		game.publish = func(files map[string]string) {
			engine.Update(id, func(c *fakedocker.Container) { maps.Copy(c.Files, files) })
		}
		go func() {
			game.mu.Lock()
			defer game.mu.Unlock()
			game.publishLists()
		}()
		c.Config.Labels["ludock.query.port"] = query
		c.Config.Env = []string{"EULA=TRUE", "RCON_PASSWORD=demo-rcon-secret", "RCON_PORT=" + rcon}
		c.Logs = []string{"[Server thread/INFO]: Starting minecraft server version 1.21.4",
			"[Server thread/INFO]: Preparing level \"world\"", "[Server thread/INFO]: Done (4.1s)! For help, type \"help\"",
			"[Server thread/INFO]: Mara joined the game", "[Server thread/INFO]: Theo joined the game"}
	})
	touchDirs(minecraft, ago(2*time.Hour), "logs", "plugins", "world", "world_nether", "world_the_end")
	write(minecraft, "eula.txt", "eula=true\n", ago(9*24*time.Hour))
	write(minecraft, "server.properties", "motd=Friends' survival world\ndifficulty=normal\nmax-players=12\nview-distance=12\nwhite-list=true\n"+
		strings.Repeat("# tuned for a small group of friends\n", 30), ago(26*time.Hour))
	write(minecraft, "whitelist.json", `[{"name":"Mara"},{"name":"Theo"},{"name":"Juno"},{"name":"Rafi"}]`+"\n", ago(26*time.Hour))
	write(minecraft, "ops.json", `[{"name":"Mara","level":4}]`+"\n", ago(8*24*time.Hour))
	write(minecraft, "world/level.dat", string([]byte{0x1f, 0x8b, 0, 1, 2, 3}), ago(2*time.Hour))
	os.Chtimes(filepath.Join(minecraft, "world"), ago(2*time.Hour), ago(2*time.Hour))

	_, factorio := server("factorio", "Factorio weekend", "factoriotools/factorio:stable", "34197/udp", false, 20*time.Hour)
	touchDirs(factorio, ago(20*time.Hour), "config", "mods", "saves")
	write(factorio, "config/server-settings.json", `{"name":"Factorio weekend","max_players":8}`+"\n", ago(5*24*time.Hour))

	_, valheim := server("valheim", "Valheim co-op", "lloesche/valheim-server", "2456/udp", true, 27*time.Hour)
	touchDirs(valheim, ago(4*time.Hour), "config", "worlds_local")
	write(valheim, "config/adminlist.txt", "// Steam IDs of admins\n", ago(6*24*time.Hour))
}

func cutLast(value, separator string) (string, string, bool) {
	index := strings.LastIndex(value, separator)
	if index < 0 {
		return value, "", false
	}
	return value[:index], value[index+len(separator):], true
}
