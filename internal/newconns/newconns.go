// Package newconns closes the HTTP connections that have sent no request,
// so that they do not delay shutdown.
package newconns

import (
	"net"
	"net/http"
	"sync"
)

// Tracker holds the connections in [http.StateNew]. Use it as the
// [http.Server.ConnState] hook of a server.
type Tracker struct {
	mu      sync.Mutex
	conns   map[net.Conn]struct{}
	closing bool
}

// State records the new state of c. Set it as [http.Server.ConnState].
func (t *Tracker) State(c net.Conn, state http.ConnState) {
	if state != http.StateNew {
		t.mu.Lock()
		delete(t.conns, c)
		t.mu.Unlock()
		return
	}
	t.mu.Lock()
	if t.closing {
		t.mu.Unlock()
		_ = c.Close()
		return
	}
	if t.conns == nil {
		t.conns = make(map[net.Conn]struct{})
	}
	t.conns[c] = struct{}{}
	t.mu.Unlock()
}

// CloseNew closes the connections in [http.StateNew]. It also closes each
// connection that reaches that state after this call. It does not close a
// connection in any other state.
func (t *Tracker) CloseNew() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closing = true
	for c := range t.conns {
		_ = c.Close()
		delete(t.conns, c)
	}
}
