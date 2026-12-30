package server

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// readNotifyListener sends the remote address of a connection on reads
// when the server first reads from it.
type readNotifyListener struct {
	net.Listener
	reads chan net.Addr
}

func newReadNotifyListener(t *testing.T, addr string) *readNotifyListener {
	t.Helper()
	ln, err := new(net.ListenConfig).Listen(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	return &readNotifyListener{Listener: ln, reads: make(chan net.Addr, 4096)}
}

func (l *readNotifyListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &readNotifyConn{Conn: c, reads: l.reads}, nil
}

type readNotifyConn struct {
	net.Conn
	once  sync.Once
	reads chan net.Addr
}

func (c *readNotifyConn) Read(p []byte) (int, error) {
	c.once.Do(func() { c.reads <- c.RemoteAddr() })
	return c.Conn.Read(p)
}

// waitReads waits until the server has called Read on each connection.
// The HTTP server calls Read only after the ConnState hook sees StateNew.
func (l *readNotifyListener) waitReads(t *testing.T, conns ...net.Conn) {
	t.Helper()
	want := make(map[string]bool, len(conns))
	for _, c := range conns {
		want[c.LocalAddr().String()] = true
	}
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for len(want) > 0 {
		select {
		case a := <-l.reads:
			delete(want, a.String())
		case <-timer.C:
			t.Fatalf("%d connections did not reach the server", len(want))
		}
	}
}

// startDrainServer starts e.srv.Serve on a new listener. The returned stop
// function starts the drain. The server is stopped at test cleanup.
func startDrainServer(t *testing.T, e *env) (*readNotifyListener, context.CancelFunc, <-chan error) {
	t.Helper()
	l := newReadNotifyListener(t, "127.0.0.1:0")
	ctx, stop := context.WithCancel(t.Context())
	served := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		err := e.srv.Serve(ctx, l, nil)
		served <- err
		close(done)
	}()
	t.Cleanup(func() {
		stop()
		select {
		case <-done:
		case <-time.After(6 * time.Second):
			t.Error("Serve did not return after the test")
		}
	})
	e.url = "http://" + l.Addr().String()
	return l, stop, served
}

// waitServe waits until Serve returns and fails if it takes longer than
// limit or returns an error.
func dialTest(t *testing.T, addr string) net.Conn {
	t.Helper()
	c, err := new(net.Dialer).DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func waitServe(t *testing.T, served <-chan error, limit time.Duration) {
	t.Helper()
	select {
	case err := <-served:
		if err != nil {
			t.Errorf("Serve = %v", err)
		}
	case <-time.After(limit):
		t.Fatalf("Serve did not return in %s", limit)
	}
}

func TestShutdownClosesNewConnections(t *testing.T) {
	for _, tt := range []struct {
		name  string
		data  string
		count int
	}{
		{"silent", "", 1},
		{"half header", "GET /healthz HTTP/1.1\r\nHost: test\r\n", 1},
		{"100 silent", "", 100},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, fixed(nil, 200, "application/json", anthropicReply), setup{drain: "10s"})
			l, stop, served := startDrainServer(t, e)
			conns := make([]net.Conn, 0, tt.count)
			for range tt.count {
				c := dialTest(t, l.Addr().String())
				conns = append(conns, c)
				t.Cleanup(func() { c.Close() })
				if tt.data != "" {
					if _, err := io.WriteString(c, tt.data); err != nil {
						t.Fatal(err)
					}
				}
			}
			l.waitReads(t, conns...)
			start := time.Now()
			stop()
			waitServe(t, served, 3*time.Second)
			if d := time.Since(start); d > 3*time.Second {
				t.Errorf("Serve took %v after the stop, want less than 3 s", d)
			}
		})
	}
}

func TestDrainAnswersOnSilentConnection(t *testing.T) {
	release := make(chan struct{})
	first := "event: message_start\ndata: {}\n\n"
	rest := "event: message_stop\ndata: {}\n\n"
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, first)
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, rest)
	})
	e := newEnv(t, upstream, setup{drain: "10s", timeouts: "{connect: 1s, first_token: 5s, idle: 30s, total: 60s}"})
	l, stop, served := startDrainServer(t, e)

	silent := dialTest(t, l.Addr().String())
	defer silent.Close()
	l.waitReads(t, silent)

	resp, err := http.DefaultClient.Do(e.request(t.Context(), "/v1/messages", `{"model":"claude-test","max_tokens":5,"stream":true,"messages":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf := make([]byte, len(first))
	if _, err := io.ReadFull(resp.Body, buf); err != nil {
		t.Fatal(err)
	}

	stop()
	waitFor(t, func() bool { return e.srv.tracker.isDraining() })

	body := `{"model":"claude-test","max_tokens":5,"messages":[]}`
	_ = silent.SetDeadline(time.Now().Add(3 * time.Second))
	_, err = fmt.Fprintf(silent, "POST /v1/messages HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nX-Api-Key: %s\r\nAnthropic-Version: 2023-06-01\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", l.Addr(), e.key, len(body), body)
	if err != nil {
		t.Fatal(err)
	}
	got, err := http.ReadResponse(bufio.NewReader(silent), &http.Request{Method: http.MethodPost})
	if err != nil {
		t.Fatalf("request on the silent connection: %v", err)
	}
	errBody, _ := io.ReadAll(got.Body)
	got.Body.Close()
	if got.StatusCode != http.StatusServiceUnavailable || got.Header.Get("Retry-After") == "" || !strings.Contains(string(errBody), "Tollgate is stopping") {
		t.Errorf("status %d, retry-after %q, body %s; want 503 with retry-after", got.StatusCode, got.Header.Get("Retry-After"), errBody)
	}

	close(release)
	restGot, err := io.ReadAll(resp.Body)
	if err != nil || string(restGot) != rest {
		t.Errorf("rest of the open stream = %q, err %v; want %q", restGot, err, rest)
	}
	waitServe(t, served, 3*time.Second)
}

func TestDrainKeepsRequestWithSlowBody(t *testing.T) {
	e := newEnv(t, fixed(nil, 200, "application/json", anthropicReply), setup{drain: "10s"})
	l, stop, served := startDrainServer(t, e)

	conn := dialTest(t, l.Addr().String())
	defer conn.Close()
	const full = `{"model":"claude-test","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`
	half := len(full) / 2
	_, err := fmt.Fprintf(conn, "POST /v1/messages HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nX-Api-Key: %s\r\nAnthropic-Version: 2023-06-01\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", l.Addr(), e.key, len(full), full[:half])
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return e.srv.tracker.active() == 1 })

	stop()
	waitFor(t, func() bool { return e.srv.tracker.isDraining() })
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.WriteString(conn, full[half:]); err != nil {
		t.Fatalf("write the rest of the body: %v", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodPost})
	if err != nil {
		t.Fatalf("read the response: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != anthropicReply {
		t.Errorf("status %d, body %s; want 200 with the upstream reply", resp.StatusCode, body)
	}
	waitServe(t, served, 3*time.Second)
}

func TestShutdownWithManyNewConnections(t *testing.T) {
	release := make(chan struct{})
	first := "event: message_start\ndata: {}\n\n"
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, first)
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	e := newEnv(t, upstream, setup{drain: "10s", timeouts: "{connect: 1s, first_token: 5s, idle: 30s, total: 60s}"})
	l, stop, served := startDrainServer(t, e)

	resp, err := http.DefaultClient.Do(e.request(t.Context(), "/v1/messages", `{"model":"claude-test","max_tokens":5,"stream":true,"messages":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf := make([]byte, len(first))
	if _, err := io.ReadFull(resp.Body, buf); err != nil {
		t.Fatal(err)
	}

	stop()
	waitFor(t, func() bool { return e.srv.tracker.isDraining() })

	var mu sync.Mutex
	var open []net.Conn
	keep := func(c net.Conn) {
		mu.Lock()
		open = append(open, c)
		mu.Unlock()
	}
	var during []net.Conn
	for range 20 {
		c := dialTest(t, l.Addr().String())
		during = append(during, c)
		keep(c)
	}
	l.waitReads(t, during...)

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			d := &net.Dialer{Timeout: 100 * time.Millisecond}
			for range 25 {
				c, err := d.DialContext(t.Context(), "tcp", l.Addr().String())
				if err != nil {
					continue
				}
				keep(c)
				time.Sleep(time.Millisecond)
			}
		})
	}

	close(release)
	start := time.Now()
	waitServe(t, served, 3*time.Second)
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("Serve took %v after the stream ended, want less than 3 s", d)
	}
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	for _, c := range open {
		c.Close()
	}
}
