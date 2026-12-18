package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/Crunging/Ludock/internal/api"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

type frame struct {
	Type string `json:"type"`
	Data string `json:"data"`
}

func (c *command) stream() (object, error) {
	server, err := c.server(c.args[0])
	if err != nil {
		return nil, err
	}
	mode := strings.TrimPrefix(c.name, "console ")
	one := c.flags.Has("command")
	if one && strings.TrimSpace(c.flags.Get("command")) == "" {
		return nil, usage("expected a nonempty command")
	}
	interactive := mode != "logs" && !one && terminal(os.Stdin)
	q := url.Values{"mode": {mode}}
	if c.flags.Has("tail") {
		q.Set("tail", c.flags.Get("tail"))
	}
	if c.flags.Has("follow") {
		q.Set("follow", "1")
	}
	if c.flags.Has("with-logs") || interactive {
		q.Set("logs", "1")
	}
	target := c.Origin + api.Prefix + "/ws/console/" + api.Segment(field(server, "id")) + "?" + q.Encode()
	dial, cancel := context.WithTimeout(c.ctx, 30*time.Second)
	ws, resp, err := websocket.Dial(dial, target, &websocket.DialOptions{HTTPClient: c.http, HTTPHeader: c.headers()})
	cancel()
	if err != nil {
		if resp != nil {
			defer resp.Body.Close()
			return nil, readFailure(resp)
		}
		return nil, errors.New("cannot connect to the console")
	}
	defer ws.CloseNow()
	ws.SetReadLimit(1 << 20)
	ctx, stop := context.WithCancel(c.ctx)
	defer stop()
	incoming := make(chan frame)
	ended := make(chan error, 1)
	go func() {
		for {
			var f frame
			if err := wsjson.Read(ctx, ws, &f); err != nil {
				ended <- err
				return
			}
			select {
			case incoming <- f:
			case <-ctx.Done():
				return
			}
		}
	}()
	var input chan string
	inputErr := make(chan error, 1)
	if mode != "logs" {
		input = make(chan string, 1)
		if one {
			input <- c.flags.Get("command")
			inputErr <- nil
			close(input)
		} else {
			go func() {
				sc := bufio.NewScanner(c.in)
				for sc.Scan() {
					if strings.TrimSpace(sc.Text()) == "" {
						continue
					}
					select {
					case input <- sc.Text():
					case <-ctx.Done():
						return
					}
				}
				inputErr <- sc.Err()
				close(input)
			}()
		}
	}
	var next <-chan string
	connected := false
	var failed error
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case err := <-ended:
			if failed != nil {
				return nil, failed
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, fmt.Errorf("console disconnected: %w", err)
		case line, open := <-next:
			if !open {
				if err := <-inputErr; err != nil {
					return nil, err
				}
				return nil, failed
			}
			next = nil
			if err := wsjson.Write(ctx, ws, frame{"input", line}); err != nil {
				return nil, err
			}
		case msg := <-incoming:
			if err := c.outputFrame(msg, interactive); err != nil {
				return nil, err
			}
			switch msg.Type {
			case "system":
				if !connected {
					connected = true
					next = input
				}
			case "error":
				failed = &failure{Code: "CONSOLE_ERROR", Message: msg.Data}
				if !connected || mode == "logs" {
					return nil, failed
				}
			case "complete":
				if msg.Data != "succeeded" && failed == nil {
					failed = &failure{Code: "COMMAND_FAILED", Message: "command failed"}
				}
				if mode == "logs" || one || failed != nil && !interactive {
					return nil, failed
				}
				next = input
				failed = nil
			}
			if interactive && next != nil && (msg.Type == "system" || msg.Type == "complete") {
				fmt.Fprint(os.Stderr, "> ")
			}
		}
	}
}

func (c *command) outputFrame(f frame, interactive bool) error {
	if c.json {
		return json.NewEncoder(os.Stdout).Encode(f)
	}
	text := clean(strings.ReplaceAll(f.Data, "\r\n", "\n"))
	var err error
	switch f.Type {
	case "stdout":
		_, err = fmt.Fprint(os.Stdout, text)
	case "stderr":
		_, err = fmt.Fprint(os.Stderr, text)
	case "system":
		if interactive || strings.HasPrefix(text, "Exited with code ") {
			_, err = fmt.Fprintln(os.Stderr, text)
		}
	case "error":
		if interactive {
			_, err = fmt.Fprintln(os.Stderr, text)
		}
	}
	return err
}
