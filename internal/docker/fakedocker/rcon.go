package fakedocker

import (
	"net"

	"github.com/Crunging/Ludock/internal/netconsole"
)

// ServeRCON calls respond only after the client authenticates.
func (e *Engine) ServeRCON(password string, respond func(command string) string) (int, error) {
	return e.ServeGameTCP(e.RCONHandler(password, respond, false))
}

// ServePalworldRCON is ServeRCON answering every command with ID 0, as
// Palworld does.
func (e *Engine) ServePalworldRCON(password string, respond func(command string) string) (int, error) {
	return e.ServeGameTCP(e.RCONHandler(password, respond, true))
}

func (e *Engine) RCONHandler(password string, respond func(string) string, zeroIDs bool) func(net.Conn) {
	return func(conn net.Conn) {
		e.rconConnections.Add(1)
		serveRCON(conn, password, respond, zeroIDs)
	}
}

func serveRCON(conn net.Conn, password string, respond func(string) string, zeroIDs bool) {
	var buffer []byte
	authenticated := false
	chunk := make([]byte, 4096)
	for {
		n, err := conn.Read(chunk)
		if err != nil {
			return
		}
		packets, rest, err := netconsole.DecodeRCON(append(buffer, chunk[:n]...))
		if err != nil {
			return
		}
		buffer = append([]byte(nil), rest...)
		for _, packet := range packets {
			var reply []byte
			switch {
			case packet.Type == 3 && string(packet.Body) != password:
				reply, _ = netconsole.EncodeRCON(-1, 2, "")
			case packet.Type == 3:
				authenticated = true
				reply, _ = netconsole.EncodeRCON(packet.ID, 2, "")
			case !authenticated:
				return
			case zeroIDs:
				reply, _ = netconsole.EncodeRCON(0, 0, respond(string(packet.Body)))
			default:
				reply, _ = netconsole.EncodeRCON(packet.ID, 0, respond(string(packet.Body)))
			}
			conn.Write(reply)
		}
	}
}
