package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Crunging/Ludock/internal/docker"
	"github.com/Crunging/Ludock/internal/docker/fakedocker"
)

// The rig supplies its Compose layout. Existing journey games keep their own
// mounts, ports and credentials so differences from the image remain visible.
func seedFixture(engine *fakedocker.Engine, dir, file string, stdinGames *sync.Map) {
	var spec struct {
		Name, Data string
		Service    struct {
			Image       string
			Environment map[string]string
			Ports       []string
			Stdin       bool `json:"stdin_open"`
			Tty         bool
		}
	}
	b, err := os.ReadFile(file)
	if err != nil {
		panic(err)
	}
	if err := json.Unmarshal(b, &spec); err != nil {
		panic(err)
	}
	onSay := func(online []string, message string) {
		file, err := os.OpenFile(filepath.Join(dir, "chat.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			panic(err)
		}
		defer file.Close()
		for _, who := range online {
			if err := json.NewEncoder(file).Encode([2]string{who, message}); err != nil {
				panic(err)
			}
		}
	}
	name := spec.Name
	switch name {
	case "minecraft":
		game := minecraftServer(engine, dir, name, spec.Service.Image, nil, nil, nil)
		game.mu.Lock()
		game.onSay = onSay
		game.mu.Unlock()
		return
	case "terraria":
		id, command := terrariaGame(engine, dir, name, onSay)
		stdinGames.Store(id, command)
		return
	case "factorio":
		factorioGame(engine, dir, name)
		return
	case "minecraft-bedrock", "vintage-story":
	default:
		panic("missing fake game for " + name)
	}

	s := spec.Service
	source := filepath.Join(dir, "data", name)
	if err := os.MkdirAll(source, 0755); err != nil {
		panic(err)
	}
	options := fakedocker.GameOptions{Name: name, Image: s.Image, Running: true, OpenStdin: s.Stdin,
		Mounts: []docker.MountPoint{{Type: "bind", Source: source, Destination: spec.Data, RW: true}}, Ports: map[string][]docker.PortBinding{}}
	for key, value := range s.Environment {
		options.Env = append(options.Env, key+"="+value)
	}
	for _, binding := range s.Ports {
		host, port, _ := strings.Cut(binding, ":")
		options.Ports[port] = []docker.PortBinding{{HostIP: "127.0.0.1", HostPort: host}}
	}
	id := engine.AddContainer(options)
	kick, say := "kick", "say"
	if name == "vintage-story" {
		kick, say = "/kick", "/announce"
	}
	var mu sync.Mutex
	var online []string
	stdinGames.Store(id, func(command string) {
		mu.Lock()
		defer mu.Unlock()
		verb, argument, _ := strings.Cut(command, " ")
		reply := []string{command}
		switch {
		case verb == "fake-join" && !slices.Contains(online, argument):
			online = append(online, argument)
		case verb == "fake-leave" || verb == kick:
			online = slices.DeleteFunc(online, func(who string) bool { return who == argument })
		case verb == say:
			onSay(online, argument)
		case name == "minecraft-bedrock" && command == "list":
			reply = []string{fmt.Sprintf("There are %d/10 players online:", len(online))}
			if len(online) > 0 {
				reply = append(reply, strings.Join(online, ", "))
			}
		case name == "vintage-story" && command == "/list clients":
			reply = []string{time.Now().Format("02.01.2006 15:04:05") + " [Server Notification] List of online Players"}
			for i, who := range online {
				reply = append(reply, fmt.Sprintf(" [%d] %s 127.0.0.1:%d (0ms) (0s inactive)", i+1, who, 45000+i))
			}
			reply = append(reply, "")
		case name == "vintage-story" && command == "/autosavenow":
			reply = []string{command, "World saved"}
		}
		engine.Update(id, func(c *fakedocker.Container) { c.Logs = append(c.Logs, reply...) })
	})
	engine.Update(id, func(c *fakedocker.Container) {
		c.Config.Tty = s.Tty
		c.ExtraConfig = map[string]any{"Healthcheck": map[string]any{"Test": []any{"CMD", "true"}}}
	})
	engine.OnStop = func(stopped *fakedocker.Container) {
		if stopped.ID == id {
			mu.Lock()
			online = nil
			mu.Unlock()
			engine.Update(id, func(c *fakedocker.Container) { c.Logs = append(c.Logs, "World saved") })
		}
	}
}
