package fakedocker

import (
	"io"
	"net"
	"net/http"
)

// Game sockets outlive a simulated Docker outage. Closing the engine ends
// the listeners and any clients still waiting on the game's protocol.
func (e *Engine) trackGameSocket(socket io.Closer) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed() {
		socket.Close()
		return net.ErrClosed
	}
	e.gameSockets[socket] = struct{}{}
	return nil
}

func (e *Engine) gameListener() (net.Listener, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	if err := e.trackGameSocket(listener); err != nil {
		return nil, err
	}
	return listener, nil
}

func (e *Engine) ServeGameHTTP(handler http.Handler) (int, error) {
	listener, err := e.gameListener()
	if err != nil {
		return 0, err
	}
	// The server owns idle clients. The listener needs its own close if
	// teardown wins the race with Serve.
	server := &http.Server{Handler: handler}
	if err := e.trackGameSocket(server); err != nil {
		return 0, err
	}
	go server.Serve(listener)
	return listener.Addr().(*net.TCPAddr).Port, nil
}

func (e *Engine) serveGameTCP(handle func(net.Conn)) (int, error) {
	listener, err := e.gameListener()
	if err != nil {
		return 0, err
	}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil || e.trackGameSocket(conn) != nil {
				return
			}
			go func() {
				handle(conn)
				conn.Close()
				e.mu.Lock()
				delete(e.gameSockets, conn)
				e.mu.Unlock()
			}()
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port, nil
}
