package notify

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/mail"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

// Each configured destination receives a test and every event type, including a player name with Markdown and an emoji.
func TestRealAlertDestinations(t *testing.T) {
	for _, d := range []Destination{Ntfy, Webhook} {
		t.Run(string(d), func(t *testing.T) {
			base := testSetting(t, "LUDOCK_TEST_NTFY")
			topic := "ludock-test-" + string(d)
			c := Config{URL: base, Topic: topic}
			if d == Webhook {
				// ntfy stores an arbitrary POST to a topic as the message body.
				c = Config{URL: base + "/" + topic}
			}
			sendRealAlerts(t, d, c, func(t *testing.T, m message, _ []byte) {
				var got struct {
					Event, Topic, Title, Message string
					Priority                     int
				}
				readServiceJSON(t, serviceRequest(t, "GET", base+"/"+topic+"/json?poll=1&since=latest", nil), &got)
				if got.Event != "message" || got.Topic != topic || (got.Priority != 0 && got.Priority != 3) {
					t.Fatal("ntfy returned the wrong event, topic or priority")
				}
				if d == Ntfy {
					if got.Title != "Ludock" || got.Message != m.text {
						t.Fatal("ntfy changed the title or message")
					}
					return
				}
				want := map[string]string{"source": "ludock", "kind": m.kind, "id": m.id, "message": m.text, "createdAt": "2026-01-02T03:04:05Z"}
				if m.alert != "" {
					want["alert"] = m.alert
				}
				var payload map[string]string
				if json.Unmarshal([]byte(got.Message), &payload) != nil || !reflect.DeepEqual(payload, want) {
					t.Fatal("webhook payload differs from the expected event")
				}
			})
		})
	}

	t.Run("gotify", func(t *testing.T) {
		base := testSetting(t, "LUDOCK_TEST_GOTIFY")
		// Basic authentication is the disposable container's initial administrator.
		create := serviceRequest(t, "POST", base+"/application", strings.NewReader(`{"name":"Ludock"}`))
		create.SetBasicAuth("admin", "admin")
		create.Header.Set("Content-Type", "application/json")
		var app struct {
			ID    int
			Token string
		}
		readServiceJSON(t, create, &app)
		if app.ID == 0 || app.Token == "" {
			t.Fatal("Gotify did not create the application")
		}
		sendRealAlerts(t, Gotify, Config{URL: base, Token: app.Token}, func(t *testing.T, m message, _ []byte) {
			req := serviceRequest(t, "GET", base+"/application/"+strconv.Itoa(app.ID)+"/message?limit=1", nil)
			req.SetBasicAuth("admin", "admin")
			var got struct {
				Messages []struct {
					Title, Message  string
					Priority, AppID int
				}
			}
			readServiceJSON(t, req, &got)
			if len(got.Messages) != 1 {
				t.Fatal("Gotify did not store the message")
			}
			last := got.Messages[0]
			if last.AppID != app.ID || last.Title != "Ludock" || last.Message != m.text || last.Priority != 5 {
				t.Fatal("Gotify returned the wrong application, title, message or priority")
			}
		})
	})

	t.Run("email", func(t *testing.T) {
		address := testSetting(t, "LUDOCK_TEST_SMTP")
		api := testSetting(t, "LUDOCK_TEST_MAILPIT")
		host, port, err := net.SplitHostPort(address)
		n, portErr := strconv.Atoi(port)
		if err != nil || portErr != nil {
			t.Fatal("LUDOCK_TEST_SMTP must specify a host and port")
		}
		c := Config{Host: host, Port: n, Security: "none", From: "Ludock <ludock@example.invalid>", To: "owner@example.invalid"}
		sendRealAlerts(t, Email, c, func(t *testing.T, m message, _ []byte) {
			var got struct {
				Subject, Text, HTML, MessageID, ReturnPath string
				From                                       mail.Address
				To, Bcc                                    []mail.Address
			}
			messageID := m.id + "@ludock.invalid"
			query := "?query=message-id:" + messageID
			readServiceJSON(t, serviceRequest(t, "GET", api+"/api/v1/message/latest"+query, nil), &got)
			if got.From.Name != "Ludock" || got.From.Address != "ludock@example.invalid" || got.ReturnPath != got.From.Address ||
				len(got.To) != 1 || got.To[0].Address != c.To || len(got.Bcc) != 0 {
				t.Fatal("Mailpit received different sender or recipient addresses")
			}
			body := strings.TrimRight(strings.ReplaceAll(got.Text, "\r\n", "\n"), "\n")
			if got.Subject != "Ludock: "+m.text || body != m.text+"\n\nSent by Ludock." || got.HTML != "" || got.MessageID != messageID {
				t.Fatal("Mailpit received a different subject, body or message ID")
			}
			var headers http.Header
			readServiceJSON(t, serviceRequest(t, "GET", api+"/api/v1/message/latest/headers"+query, nil), &headers)
			if _, err := mail.ParseDate(headers.Get("Date")); err != nil || headers.Get("MIME-Version") != "1.0" ||
				headers.Get("Content-Type") != "text/plain; charset=utf-8" || headers.Get("Content-Transfer-Encoding") != "quoted-printable" {
				t.Fatal("Mailpit received invalid date or MIME headers")
			}
		})
	})

	t.Run("discord", func(t *testing.T) {
		c := Config{URL: testSetting(t, "LUDOCK_TEST_DISCORD_WEBHOOK")}
		sendRealAlerts(t, Discord, c, func(t *testing.T, m message, receipt []byte) {
			var got struct {
				ID, Content     string
				MentionEveryone *bool `json:"mention_everyone"`
				Mentions        []json.RawMessage
				MentionRoles    []string `json:"mention_roles"`
			}
			want := m.text
			if m.alert == PlayerChanges.Name() {
				want = "```\nCI realm: @everyone `\u200b`\u200b`\u200b🙂 joined. 1 online.\n```"
			}
			if json.Unmarshal(receipt, &got) != nil || got.ID == "" || got.Content != want {
				t.Fatal("Discord did not confirm the expected message content")
			}
			if got.MentionEveryone == nil || *got.MentionEveryone || len(got.Mentions)+len(got.MentionRoles) != 0 {
				t.Fatal("Discord did not confirm a message without mentions")
			}
		})
	})

	t.Run("telegram", func(t *testing.T) {
		c := Config{Token: testSetting(t, "LUDOCK_TEST_TELEGRAM_TOKEN"), ChatID: testSetting(t, "LUDOCK_TEST_TELEGRAM_CHAT")}
		sendRealAlerts(t, Telegram, c, func(t *testing.T, m message, receipt []byte) {
			var got struct {
				OK     bool
				Result struct {
					ID   int `json:"message_id"`
					Text string
					Chat struct {
						ID       int64
						Username string
					}
					Entities []struct {
						Type           string
						Offset, Length int
					}
					Preview *struct {
						Disabled bool `json:"is_disabled"`
					} `json:"link_preview_options"`
				}
			}
			if json.Unmarshal(receipt, &got) != nil || !got.OK || got.Result.ID == 0 || got.Result.Text != m.text {
				t.Fatal("Telegram did not confirm the expected message text")
			}
			r := got.Result
			if strconv.FormatInt(r.Chat.ID, 10) != c.ChatID && !strings.EqualFold("@"+r.Chat.Username, c.ChatID) {
				t.Fatal("Telegram returned a different chat")
			}
			if r.Preview != nil && !r.Preview.Disabled {
				t.Fatal("Telegram did not confirm disabled link previews")
			}
			switch m.alert {
			case PlayerChanges.Name():
				if len(r.Entities) != 1 || r.Entities[0].Type != "code" || r.Entities[0].Offset != 0 || r.Entities[0].Length != len(utf16.Encode([]rune(m.text))) {
					t.Fatal("Telegram did not format the whole player alert as code")
				}
			case NewerImages.Name():
				// Telegram only reports preview settings for messages with a URL.
				if r.Preview == nil || len(r.Entities) != 1 || r.Entities[0].Type != "url" {
					t.Fatal("Telegram did not confirm a link with previews disabled")
				}
			default:
				if len(r.Entities) != 0 {
					t.Fatal("Telegram added unexpected entities to the message")
				}
			}
		})
	})
}

func testSetting(t *testing.T, name string) string {
	t.Helper()
	value := os.Getenv(name)
	if value == "" {
		t.Skipf("%s is unset", name)
	}
	return value
}

var realClient = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func sendRealAlerts(t *testing.T, d Destination, c Config, check func(*testing.T, message, []byte)) {
	t.Helper()
	c.Enabled = true
	c, err := d.normalize(c)
	if err != nil {
		t.Fatal("invalid destination configuration")
	}
	texts := map[Alert]string{
		0:              "Ludock test notification: " + d.Label() + " delivery is working.",
		ServerProblems: "CI realm is unavailable.",
		FailedWork:     "CI realm backup failed.",
		Results:        "CI realm was restored.",
		NewerImages:    "CI realm has a newer image available. https://example.com/",
		PlayerChanges:  "CI realm: @everyone ```🙂 joined. 1 online.",
	}
	for _, alert := range append([]Alert{0}, AlertTypes...) {
		name := alert.Name()
		kind := "event"
		if alert == 0 {
			name, kind = "test", "test"
		}
		t.Run(name, func(t *testing.T) {
			m := message{id: "ludock-test-" + name, kind: kind, alert: alert.Name(), text: texts[alert], createdAt: 1767323045000}
			if m.text == "" {
				t.Fatal("missing fixed text for this alert type")
			}
			var receipt []byte
			if d == Discord || d == Telegram {
				receipt = acceptedMessage(t, d, c, m)
			} else if code := (&Service{}).send(t.Context(), realClient, d, c, m); code != "" {
				t.Fatalf("delivery failed (%s)", code)
			}
			check(t, m, receipt)
		})
	}
}

// Delivery discards the body. Use its request builder to inspect the accepted message.
func acceptedMessage(t *testing.T, d Destination, c Config, m message) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	for {
		req, err := d.request(ctx, c, m)
		if err != nil {
			t.Fatal("could not build the alert request")
		}
		status, body := serviceResponse(t, req)
		switch status {
		case http.StatusOK:
			return body
		case http.StatusTooManyRequests:
			waitForRateLimit(t, ctx, body)
		default:
			t.Fatalf("service rejected the message (HTTP %d)", status)
		}
	}
}

func waitForRateLimit(t *testing.T, ctx context.Context, body []byte) {
	t.Helper()
	var limit struct {
		After      float64 `json:"retry_after"`
		Parameters struct {
			After int `json:"retry_after"`
		}
	}
	if json.Unmarshal(body, &limit) != nil {
		t.Fatal("invalid rate-limit response")
	}
	delay := time.Duration(max(limit.After, float64(limit.Parameters.After)) * float64(time.Second))
	if delay <= 0 {
		t.Fatal("rate-limit response omitted the retry interval")
	}
	select {
	case <-ctx.Done():
		t.Fatal("rate limit outlasted the delivery deadline")
	case <-time.After(delay):
	}
}

func serviceRequest(t *testing.T, method, target string, body io.Reader) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, target, body)
	if err != nil {
		t.Fatal("could not build service API request")
	}
	return req
}

// Transport errors contain the request URL, and even a service error body can echo a token.
func serviceResponse(t *testing.T, req *http.Request) (int, []byte) {
	t.Helper()
	res, err := realClient.Do(req)
	if err != nil {
		t.Fatal("service request failed")
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		t.Fatal("could not read the service response")
	}
	return res.StatusCode, body
}

func readServiceJSON(t *testing.T, req *http.Request, out any) {
	t.Helper()
	status, body := serviceResponse(t, req)
	if status != http.StatusOK {
		t.Fatalf("service API returned HTTP %d", status)
	}
	if json.Unmarshal(body, out) != nil {
		t.Fatal("invalid JSON in service response")
	}
}
