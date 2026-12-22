package helper

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/Crunging/Ludock/internal/gamequery"
	"github.com/Crunging/Ludock/internal/netconsole"
)

// NetworkConsoleRequest is the first record the backend sends. No request
// data is put in Docker configuration or diagnostics.
type NetworkConsoleRequest struct {
	Transport string `json:"transport"`
	Port      int    `json:"port"`
	Password  string `json:"password"`
	Command   string `json:"command"`
	// SplitAt is netconsole.Control's.
	SplitAt int `json:"splitAt,omitempty"`
	// Query asks the game's status query beside the command, or alone when
	// Transport is empty.
	Query *StatusRequest `json:"query,omitempty"`
	// Known is the player list the command last returned. With it the query
	// starts first, and the command is skipped when the game's status,
	// answered within a second, lists exactly these players, since every
	// console connection can write to the game's log.
	Known *[]string `json:"known,omitempty"`
}

type StatusRequest struct {
	Protocol string `json:"protocol"`
	Port     int    `json:"port"`
}

// StatusResult is a status query's outcome; Answered is false for silence
// and for any reply that isn't a valid status.
type StatusResult struct {
	Answered bool `json:"answered"`
	gamequery.Status
}

const (
	combinedCommandTimeout = 7 * time.Second
	queryHeadStart         = time.Second
	// ConsoleLimit ends a console helper whose request takes longer.
	ConsoleLimit = 15 * time.Second
)

// RunNetworkConsole runs inside the game's network namespace. The backend
// authorizes each network write over the private attached stdin channel.
// Errors are never printed: WebSocket diagnostics can contain the password.
//
// It waits waitMs for its request, for a helper started before there is one.
func RunNetworkConsole(waitMs string, stdin io.Reader, stdout io.Writer) int {
	wait := ConsoleLimit
	if ms, err := strconv.Atoi(waitMs); err == nil && ms > 0 {
		wait = time.Duration(ms) * time.Millisecond
	}
	// Independent of the parent connection, including a crash before stdin opens.
	timer := time.AfterFunc(wait, func() { os.Exit(1) })
	defer timer.Stop()
	reader := bufio.NewReaderSize(stdin, 64*1024)
	send := func(record any) {
		encoded, _ := json.Marshal(record)
		stdout.Write(append(encoded, '\n'))
	}
	readRecord := func(target any) error {
		line, err := reader.ReadSlice('\n')
		if err != nil {
			return errors.New("console parent disconnected")
		}
		return json.Unmarshal(line, target)
	}
	var request NetworkConsoleRequest
	if err := readRecord(&request); err != nil {
		send(map[string]string{"type": "error"})
		return 1
	}
	timer.Reset(ConsoleLimit)
	console := request.Transport != ""
	validPort := func(port int) bool { return port >= 1 && port <= 65535 }
	if (console && (!slices.Contains([]string{"source-rcon", "rust-webrcon", "telnet", "palworld-rest"}, request.Transport) || !validPort(request.Port))) ||
		(request.Query != nil && (!slices.Contains([]string{string(gamequery.MinecraftPing), string(gamequery.ValveA2S)}, request.Query.Protocol) ||
			!validPort(request.Query.Port))) || (!console && request.Query == nil) {
		send(map[string]string{"type": "error"})
		return 1
	}
	// Only authorization writes to stdout while the query and command run
	// together. Keep each request and its reply under the same lock.
	var authorizeMu sync.Mutex
	authorize := func() error {
		authorizeMu.Lock()
		defer authorizeMu.Unlock()
		send(map[string]string{"type": "authorize"})
		var reply struct{ Type string }
		if err := readRecord(&reply); err != nil || reply.Type != "authorized" {
			return errors.New("console access changed")
		}
		return nil
	}
	query := func() *StatusResult {
		denied := false
		reply, err := gamequery.Query(context.Background(), gamequery.Protocol(request.Query.Protocol), "127.0.0.1", request.Query.Port,
			func() error {
				err := authorize()
				denied = denied || err != nil
				return err
			})
		// A query that never ran says nothing about the game.
		if denied {
			return nil
		}
		return &StatusResult{Answered: err == nil, Status: reply}
	}
	command := func(ctx context.Context) *string {
		// WebRCON sends its credential during the handshake.
		if authorize() != nil {
			return nil
		}
		text, err := netconsole.Execute(ctx, request.Transport, "127.0.0.1", request.Port, request.Password,
			request.Command, netconsole.Control{Authorize: authorize, SplitAt: request.SplitAt})
		if err != nil {
			return nil
		}
		return &text
	}
	var response *string
	var status *StatusResult
	switch {
	case !console:
		status = query()
	case request.Query == nil:
		response = command(context.Background())
	default:
		response, status = combinedProbe(request.Known, query, command)
	}
	if response == nil && status == nil {
		send(map[string]string{"type": "error"})
		return 1
	}
	send(map[string]any{"type": "result", "response": response, "status": status})
	return 0
}

func combinedProbe(known *[]string, query func() *StatusResult, command func(context.Context) *string) (*string, *StatusResult) {
	// Include the query's head start in the command budget so even a stalled
	// console leaves time to return the status within the backend's ten seconds.
	ctx, cancel := context.WithTimeout(context.Background(), combinedCommandTimeout)
	defer cancel()
	result := make(chan *StatusResult, 1)
	go func() { result <- query() }()
	if known != nil {
		select {
		case status := <-result:
			if status != nil && status.Answered && status.Lists(*known) {
				return nil, status
			}
			return command(ctx), status
		case <-time.After(queryHeadStart):
		}
	}
	response := command(ctx)
	return response, <-result
}
