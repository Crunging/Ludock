package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Crunging/Ludock/internal/docker"
	"github.com/Crunging/Ludock/internal/docker/fakedocker"
)

// The rig supplies its Compose service and publishes its ports on loopback.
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
	name, s := spec.Name, spec.Service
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
		if !strings.Contains(port, "/") {
			port += "/tcp"
		}
		options.Ports[port] = []docker.PortBinding{{HostIP: "127.0.0.1", HostPort: host}}
	}
	var id string
	var command func(string)
	switch name {
	case "minecraft":
		minecraftServer(engine, options, 20, onSay)
	case "terraria":
		id, command = terrariaGame(engine, options, onSay)
	case "factorio":
		factorioGame(engine, options)
	case "minecraft-bedrock", "vintage-story":
		id, command = stdinServer(engine, options, onSay)
	default:
		panic("missing fake game for " + name)
	}
	if command != nil {
		stdinGames.Store(id, command)
	}
	if s.Tty {
		engine.Update(engine.Container(name).ID, func(c *fakedocker.Container) { c.Config.Tty = true })
	}
}
