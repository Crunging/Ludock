package helper

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Crunging/Ludock/internal/gamequery"
)

func TestNetworkConsoleHelperProtocol(t *testing.T) {
	// The helper asks for authorization before each write; a refusal stops it.
	stdinReader, stdinWriter := io.Pipe()
	stdoutReader, stdoutWriter := io.Pipe()
	done := make(chan int, 1)
	go func() { done <- RunNetworkConsole("", stdinReader, stdoutWriter); stdoutWriter.Close() }()
	request, _ := json.Marshal(NetworkConsoleRequest{Transport: "source-rcon", Port: 1, Password: "p", Command: "c"})
	stdinWriter.Write(append(request, '\n'))
	lines := bufio.NewReader(stdoutReader)
	first, _ := lines.ReadString('\n')
	if strings.TrimSpace(first) != `{"type":"authorize"}` {
		t.Fatal(first)
	}
	stdinWriter.Write([]byte("{\"type\":\"denied\"}\n"))
	last, _ := lines.ReadString('\n')
	if strings.TrimSpace(last) != `{"type":"error"}` || <-done != 1 {
		t.Fatal(last)
	}
}

func TestStalledConsoleKeepsStatus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		known := []string{"Mara"}
		online := &StatusResult{Answered: true, Status: gamequery.Status{Counted: true, Online: 1, Listed: true, Names: known}}
		query := func() *StatusResult {
			time.Sleep(2 * time.Second)
			return online
		}
		stalled := func(ctx context.Context) *string {
			if delay := time.Since(started); delay != time.Second {
				t.Errorf("waited %v before asking the console", delay)
			}
			<-ctx.Done()
			return nil
		}
		response, status := combinedProbe(&known, query, stalled)
		if elapsed := time.Since(started); elapsed != 7*time.Second || response != nil || status == nil || !status.Answered || !status.Lists(known) {
			t.Fatalf("after %v: response %v, status %+v", elapsed, response, status)
		}
	})
}
