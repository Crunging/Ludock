// Package netconsole speaks the game console protocols Ludock supports over
// the network: Source RCON, Rust WebRCON, and Telnet. The same code runs in
// the backend and inside the network console helper.
package netconsole

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
)

const (
	ConnectTimeout   = 5 * time.Second
	CommandTimeout   = 10 * time.Second
	MaxBytes         = 4 * 1024 * 1024
	maxPacket        = MaxBytes
	maxTCPReceived   = maxPacket + 64*1024
	responseQuiet    = 150 * time.Millisecond
	telnetQuiet      = 250 * time.Millisecond
	telnetCommandGap = 50 * time.Millisecond
)

// Control lets a caller reauthorize before each credential or command
// write, and cancel the command.
type Control struct {
	// Authorize, when set, is asked again before every network write.
	Authorize func() error
	// AssertAccess runs before writes as well.
	AssertAccess func() error
	// SplitAt is the packet size in bytes at which an RCON server splits its
	// replies, so a smaller packet ends one. RCON has no other end marker:
	// without it, a reply ends after a moment of silence.
	SplitAt int
}

var (
	errAccessChanged  = errors.New("console access changed")
	errCancelled      = errors.New("console command cancelled")
	errRCONTooLarge   = errors.New("RCON response is too large")
	errTelnetTooLarge = errors.New("Telnet console response is too large")
)

func (c Control) check() error {
	if c.Authorize != nil {
		if err := c.Authorize(); err != nil {
			return errAccessChanged
		}
	}
	if c.AssertAccess != nil {
		if err := c.AssertAccess(); err != nil {
			return errAccessChanged
		}
	}
	return nil
}

func Execute(ctx context.Context, transport, host string, port int, password, command string, control Control) (string, error) {
	switch transport {
	case "source-rcon":
		return SourceRCON(ctx, host, port, password, command, control)
	case "rust-webrcon":
		return RustWebRCON(ctx, host, port, password, command, control)
	case "telnet":
		return Telnet(ctx, host, port, password, command, control)
	case "palworld-rest":
		return PalworldAnnounce(ctx, host, port, password, command, control)
	}
	return "", errors.New("unsupported console transport")
}

// directClient never uses ambient proxy settings: the WebRCON password is in
// the URL path.
var directClient = &http.Client{Transport: &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: ConnectTimeout}).DialContext},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func requestID() int32 {
	n, _ := rand.Int(rand.Reader, big.NewInt(2_000_000_000))
	return int32(n.Int64()) + 1
}

type session struct {
	conn    net.Conn
	control Control
	connErr string
}

func dial(ctx context.Context, host string, port int, timeoutMessage, connectionMessage string) (net.Conn, error) {
	dialer := net.Dialer{Timeout: ConnectTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		if ctx.Err() != nil {
			return nil, errCancelled
		}
		var timeout interface{ Timeout() bool }
		if errors.As(err, &timeout) && timeout.Timeout() {
			return nil, errors.New(timeoutMessage)
		}
		return nil, errors.New(connectionMessage)
	}
	if tcp, ok := conn.(*net.TCPConn); ok {
		tcp.SetNoDelay(true)
	}
	return conn, nil
}

func (s *session) write(data []byte) error {
	if len(data) > maxPacket+4 {
		return errors.New("console command or credential is too large")
	}
	if err := s.control.check(); err != nil {
		return err
	}
	if _, err := s.conn.Write(data); err != nil {
		return errors.New(s.connErr)
	}
	return nil
}

// EncodeRCON frames one Source RCON packet.
func EncodeRCON(id, kind int32, body string) ([]byte, error) {
	if len(body) > maxPacket-10 {
		return nil, errors.New("RCON command or credential is too large")
	}
	packet := make([]byte, len(body)+14)
	binary.LittleEndian.PutUint32(packet[0:], uint32(len(body)+10))
	binary.LittleEndian.PutUint32(packet[4:], uint32(id))
	binary.LittleEndian.PutUint32(packet[8:], uint32(kind))
	copy(packet[12:], body)
	return packet, nil
}

type RCONPacket struct {
	ID, Type int32
	Body     []byte
}

// DecodeRCON splits complete packets from buffer and returns the rest.
func DecodeRCON(buffer []byte) ([]RCONPacket, []byte, error) {
	var packets []RCONPacket
	offset := 0
	for len(buffer)-offset >= 4 {
		size := int(int32(binary.LittleEndian.Uint32(buffer[offset:])))
		if size < 10 || size > maxPacket {
			return nil, nil, errors.New("the RCON server returned an invalid packet")
		}
		if len(buffer)-offset < size+4 {
			break
		}
		end := offset + size + 4
		packets = append(packets, RCONPacket{ID: int32(binary.LittleEndian.Uint32(buffer[offset+4:])),
			Type: int32(binary.LittleEndian.Uint32(buffer[offset+8:])), Body: buffer[offset+12 : end-2]})
		offset = end
	}
	return packets, buffer[offset:], nil
}

type readResult struct {
	data []byte
	err  error
}

// reader reads conn until it fails or done closes, so a reader with unread
// results never blocks forever.
func reader(conn net.Conn, limit int, limitErr error, done <-chan struct{}) <-chan readResult {
	results := make(chan readResult, 16)
	go func() {
		defer close(results)
		send := func(result readResult) bool {
			select {
			case results <- result:
				return true
			case <-done:
				return false
			}
		}
		buffer := make([]byte, 64*1024)
		total := 0
		for {
			n, err := conn.Read(buffer)
			if n > 0 {
				total += n
				if total > limit {
					send(readResult{err: limitErr})
					return
				}
				if !send(readResult{data: append([]byte(nil), buffer[:n]...)}) {
					return
				}
			}
			if err != nil {
				send(readResult{err: err})
				return
			}
		}
	}()
	return results
}

func SourceRCON(ctx context.Context, host string, port int, password, command string, control Control) (string, error) {
	if err := control.check(); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, CommandTimeout)
	defer cancel()
	conn, err := dial(ctx, host, port, "RCON connection timed out", "could not connect to the server's RCON endpoint")
	if err != nil {
		return "", err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	s := &session{conn: conn, control: control, connErr: "could not connect to the server's RCON endpoint"}
	authID, commandID := requestID(), requestID()
	auth, err := EncodeRCON(authID, 3, password)
	if err != nil {
		return "", err
	}
	if err := s.write(auth); err != nil {
		return "", err
	}
	results := reader(conn, maxTCPReceived, errRCONTooLarge, ctx.Done())
	var buffer []byte
	authenticated, commandSent, received, last := false, false, false, false
	var response bytes.Buffer
	quiet := time.NewTimer(time.Hour)
	quiet.Stop()
	fail := func() error {
		if ctx.Err() == context.DeadlineExceeded {
			return errors.New("RCON connection timed out")
		}
		if ctx.Err() != nil {
			return errCancelled
		}
		return nil
	}
	for {
		select {
		case <-quiet.C:
			return decodeText(response.Bytes()), nil
		case <-ctx.Done():
			return "", fail()
		case result, ok := <-results:
			if !ok || result.err != nil {
				if err := fail(); err != nil {
					return "", err
				}
				if errors.Is(result.err, errRCONTooLarge) {
					return "", result.err
				}
				switch {
				case !authenticated:
					return "", errors.New("RCON authentication did not complete")
				case !commandSent:
					return "", errors.New("RCON connection closed before the command was sent")
				case len(buffer) > 0:
					return "", errors.New("the RCON server returned an incomplete packet")
				}
				return decodeText(response.Bytes()), nil
			}
			buffer = append(buffer, result.data...)
			packets, rest, err := DecodeRCON(buffer)
			if err != nil {
				return "", err
			}
			buffer = append([]byte(nil), rest...)
			for _, packet := range packets {
				if !authenticated {
					if packet.ID == -1 {
						return "", errors.New("RCON authentication failed")
					}
					if packet.ID == authID && packet.Type == 2 {
						authenticated = true
						frame, err := EncodeRCON(commandID, 2, command)
						if err != nil {
							return "", err
						}
						if err := s.write(frame); err != nil {
							return "", err
						}
						commandSent = true
					}
					continue
				}
				// Palworld answers every command with ID 0; request IDs never are.
				if !commandSent || (packet.ID != commandID && (packet.ID != 0 || packet.Type != 0)) {
					continue
				}
				received = true
				if response.Len()+len(packet.Body) > maxPacket {
					return "", errRCONTooLarge
				}
				response.Write(packet.Body)
				last = len(packet.Body) < control.SplitAt
			}
			if last && len(buffer) == 0 {
				return decodeText(response.Bytes()), nil
			}
			quiet.Stop()
			if received && len(buffer) == 0 {
				quiet.Reset(responseQuiet)
			}
		}
	}
}

func decodeText(data []byte) string {
	if utf8.Valid(data) {
		return string(data)
	}
	return strings.ToValidUTF8(string(data), "�")
}

func formatHost(host string) string {
	if strings.Contains(host, ":") {
		return "[" + host + "]"
	}
	return host
}

// RustWebRCON runs a Rust WebRCON command. The password is part of the URL,
// so connection errors are never passed on.
func RustWebRCON(ctx context.Context, host string, port int, password, command string, control Control) (string, error) {
	if err := control.check(); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, CommandTimeout)
	defer cancel()
	handshake, cancelHandshake := context.WithTimeout(ctx, ConnectTimeout)
	defer cancelHandshake()
	address := "ws://" + formatHost(host) + ":" + strconv.Itoa(port) + "/" + url.PathEscape(password)
	conn, _, err := websocket.Dial(handshake, address, &websocket.DialOptions{HTTPClient: directClient})
	if err != nil {
		if ctx.Err() != nil && ctx.Err() != context.DeadlineExceeded {
			return "", errCancelled
		}
		if handshake.Err() == context.DeadlineExceeded {
			return "", errors.New("WebRCON connection timed out")
		}
		return "", errors.New("could not connect or authenticate with Rust WebRCON")
	}
	defer conn.CloseNow()
	conn.SetReadLimit(maxPacket)
	if err := control.check(); err != nil {
		return "", err
	}
	identifier := requestID()
	message, _ := json.Marshal(map[string]any{"Identifier": identifier, "Message": command, "Name": "Ludock"})
	if err := conn.Write(ctx, websocket.MessageText, message); err != nil {
		return "", errors.New("could not connect or authenticate with Rust WebRCON")
	}
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			if ctx.Err() == context.DeadlineExceeded {
				return "", errors.New("WebRCON command timed out")
			}
			if ctx.Err() != nil {
				return "", errCancelled
			}
			var closeErr websocket.CloseError
			if errors.As(err, &closeErr) {
				return "", errors.New("WebRCON connection closed before the command response")
			}
			if strings.Contains(err.Error(), "read limited") {
				return "", errors.New("WebRCON response is too large")
			}
			return "", errors.New("WebRCON connection closed before the command response")
		}
		var reply struct {
			Identifier json.RawMessage `json:"Identifier"`
			Message    json.RawMessage `json:"Message"`
		}
		if json.Unmarshal(data, &reply) != nil {
			return "", errors.New("the WebRCON server returned an invalid response")
		}
		var id float64
		if json.Unmarshal(reply.Identifier, &id) != nil || int32(id) != identifier || id != float64(identifier) {
			continue
		}
		var text string
		if json.Unmarshal(reply.Message, &text) == nil {
			return text, nil
		}
		if len(reply.Message) == 0 || string(reply.Message) == "null" {
			return `""`, nil
		}
		return string(reply.Message), nil
	}
}

// PalworldAnnounce sends a message to every player through Palworld's REST
// API, which keeps its spaces; RCON's Broadcast sends only the first word.
// The API takes the admin password as the password of the user "admin".
func PalworldAnnounce(ctx context.Context, host string, port int, password, message string, control Control) (string, error) {
	if err := control.check(); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, CommandTimeout)
	defer cancel()
	body, _ := json.Marshal(map[string]string{"message": message})
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+formatHost(host)+":"+strconv.Itoa(port)+"/v1/api/announce",
		bytes.NewReader(body))
	if err != nil {
		return "", errors.New("could not reach Palworld's REST API")
	}
	request.Header.Set("Content-Type", "application/json")
	request.SetBasicAuth("admin", password)
	response, err := directClient.Do(request)
	if err != nil {
		if ctx.Err() != nil && ctx.Err() != context.DeadlineExceeded {
			return "", errCancelled
		}
		return "", errors.New("could not reach Palworld's REST API")
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusOK:
		return "Announced to every player", nil
	case http.StatusUnauthorized:
		return "", errors.New("the Palworld REST API refused the admin password")
	}
	return "", errors.New("the Palworld REST API refused the message")
}

var (
	passwordPrompt = regexp.MustCompile(`(?i)password\s*[:>]?`)
	endsSession    = regexp.MustCompile(`(?i)'exit' to end (the )?session`)
	// 7 Days to Die's prompt is a line of its own, unlike banner text such
	// as a game's name.
	promptLine = regexp.MustCompile(`(?im)^\s*(please\s+)?enter\s+(the\s+)?password\s*:\s*$`)
	// authFailed is a console's own rejection reply, which starts its line;
	// streamed chat or log lines that mention one do not.
	authFailed = regexp.MustCompile(`(?im)^\s*(password\s+(is\s+)?incorrect|incorrect\s+password|invalid\s+password|authentication\s+failed|login\s+failed)`)
)

type telnetDecoder struct {
	state   int
	command byte
}

// decode strips Telnet commands and returns refusal replies for options.
func (d *telnetDecoder) decode(chunk []byte) ([]byte, []byte) {
	var output, replies []byte
	for _, b := range chunk {
		switch d.state {
		case 0:
			if b == 255 {
				d.state = 1
			} else {
				output = append(output, b)
			}
		case 1:
			switch {
			case b == 255:
				output = append(output, b)
				d.state = 0
			case b >= 251 && b <= 254:
				d.command, d.state = b, 2
			case b == 250:
				d.state = 3
			default:
				d.state = 0
			}
		case 2:
			reply := byte(252)
			if d.command <= 252 {
				reply = 254
			}
			replies = append(replies, 255, reply, b)
			d.state = 0
		case 3:
			if b == 255 {
				d.state = 4
			}
		case 4:
			if b == 240 {
				d.state = 0
			} else {
				d.state = 3
			}
		}
	}
	return output, replies
}

// CleanTelnet removes the echoed command from the output that followed it.
func CleanTelnet(output, command string) string {
	echo := regexp.MustCompile(`(?i)^\s*` + regexp.QuoteMeta(command) + `\s*`)
	return strings.TrimSpace(echo.ReplaceAllString(output, ""))
}

// Telnet runs a command on a Telnet console. Without a password it expects
// no prompt and sends the command once the banner starts, as 7 Days to Die
// takes it on a console that listens only inside its container.
func Telnet(ctx context.Context, host string, port int, password, command string, control Control) (string, error) {
	if err := control.check(); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, CommandTimeout)
	defer cancel()
	conn, err := dial(ctx, host, port, "Telnet console connection timed out", "could not connect to the server's Telnet console")
	if err != nil {
		return "", err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	s := &session{conn: conn, control: control, connErr: "could not connect to the server's Telnet console"}
	results := reader(conn, maxTCPReceived, errTelnetTooLarge, ctx.Done())
	var decoder telnetDecoder
	var raw []byte
	passwordSent, commandSent, commandArmed := password == "", false, false
	quiet := time.NewTimer(time.Hour)
	quiet.Stop()
	commandTimer := time.NewTimer(time.Hour)
	commandTimer.Stop()
	// Only text after the command is its response, and only the reply to the
	// password can report a failed sign-in: game servers such as 7 Days to
	// Die stream their log, including player chat, to every Telnet client.
	passwordAt, commandAt := 0, 0
	errSignIn := errors.New("Telnet console authentication failed")
	// The reply to the password can follow streamed log lines, or arrive
	// after the command was sent, ahead of its echo or response. Later lines
	// are the command's own output, which may start like a rejection.
	rejected := func() bool {
		if !commandSent {
			return authFailed.MatchString(decodeText(raw[passwordAt:]))
		}
		if authFailed.MatchString(decodeText(raw[passwordAt:commandAt])) {
			return true
		}
		first, _, _ := strings.Cut(strings.TrimLeft(decodeText(raw[commandAt:]), " \t\r\n"), "\n")
		return authFailed.MatchString(first)
	}
	finish := func() (string, error) {
		if rejected() {
			return "", errSignIn
		}
		return CleanTelnet(decodeText(raw[commandAt:]), command), nil
	}
	for {
		select {
		case <-quiet.C:
			response, err := finish()
			// Hanging up under the streamed log makes 7 Days to Die log a
			// failed write; after exit, which its banner offers, it hangs up
			// itself.
			if err == nil && endsSession.MatchString(decodeText(raw[:commandAt])) && s.write([]byte("exit\n")) == nil {
				closed := time.NewTimer(time.Second)
				defer closed.Stop()
				for open := true; open; {
					select {
					case result, ok := <-results:
						open = ok && result.err == nil
					case <-closed.C:
						open = false
					}
				}
			}
			return response, err
		case <-commandTimer.C:
			commandAt = len(raw)
			if err := s.write([]byte(command + "\n")); err != nil {
				return "", err
			}
			commandSent = true
			quiet.Reset(telnetQuiet)
		case <-ctx.Done():
			if ctx.Err() == context.DeadlineExceeded {
				return "", errors.New("Telnet console command timed out")
			}
			return "", errCancelled
		case result, ok := <-results:
			if !ok || result.err != nil {
				if ctx.Err() == context.DeadlineExceeded {
					return "", errors.New("Telnet console command timed out")
				}
				if errors.Is(result.err, errTelnetTooLarge) {
					return "", result.err
				}
				if commandSent {
					return finish()
				}
				return "", errors.New("Telnet console closed before the command was sent")
			}
			text, replies := decoder.decode(result.data)
			if len(replies) > 0 {
				// Like exit, a denied option reply after the command can't
				// undo it. The game's response still decides the result.
				if err := s.write(replies); err != nil && !(commandSent && errors.Is(err, errAccessChanged)) {
					return "", err
				}
			}
			raw = append(raw, text...)
			output := decodeText(raw)
			if password == "" && !commandSent {
				if promptLine.MatchString(output) {
					return "", errors.New("Telnet console asks for a password")
				}
				// The command waits for the banner's end, so the exit it
				// offers is known, or for a banner that never offers one.
				if endsSession.MatchString(output) {
					commandTimer.Reset(telnetCommandGap)
				} else if !commandArmed {
					commandTimer.Reset(telnetQuiet)
				}
				commandArmed = true
				continue
			}
			if !passwordSent && passwordPrompt.MatchString(output) {
				passwordSent, passwordAt = true, len(raw)
				if err := s.write([]byte(password + "\n")); err != nil {
					return "", err
				}
				commandTimer.Reset(telnetCommandGap)
				continue
			}
			if passwordSent && !commandSent && rejected() {
				return "", errSignIn
			}
			if commandSent {
				quiet.Reset(telnetQuiet)
			}
		}
	}
}
