package provider

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestNewTransportHTTP2Ping checks the HTTP/2 health check settings of
// NewTransport.
func TestNewTransportHTTP2Ping(t *testing.T) {
	tr := NewTransport()
	if tr.HTTP2 == nil {
		t.Fatal("NewTransport has no HTTP2 config, so the HTTP/2 health check is off")
	}
	if got, want := tr.HTTP2.SendPingTimeout, 10*time.Second; got != want {
		t.Errorf("SendPingTimeout = %s, want %s", got, want)
	}
	if got, want := tr.HTTP2.PingTimeout, 15*time.Second; got != want {
		t.Errorf("PingTimeout = %s, want %s", got, want)
	}
}

// blackholeProxy forwards TCP to target until blackholeExisting stops the
// forwarding of existing connections. It continues to read from the client,
// so the TCP peer acknowledges the bytes as a network black hole does.
type blackholeProxy struct {
	ln       net.Listener
	target   string
	accepted atomic.Int64
	active   atomic.Int64
	mu       sync.Mutex
	conns    map[*blackholePair]struct{}
}

type blackholePair struct {
	p         *blackholeProxy
	c, u      net.Conn
	blackhole atomic.Bool
	once      sync.Once
}

func newBlackholeProxy(target string) *blackholeProxy {
	lc := net.ListenConfig{}
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	p := &blackholeProxy{ln: ln, target: target, conns: make(map[*blackholePair]struct{})}
	go func() {
		d := net.Dialer{}
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			u, err := d.DialContext(context.Background(), "tcp", target)
			if err != nil {
				c.Close()
				continue
			}
			p.accepted.Add(1)
			p.active.Add(1)
			pr := &blackholePair{p: p, c: c, u: u}
			p.mu.Lock()
			p.conns[pr] = struct{}{}
			p.mu.Unlock()
			go pr.pump(c, u)
			go pr.pump(u, c)
		}
	}()
	return p
}

func (pr *blackholePair) close() {
	pr.once.Do(func() {
		pr.c.Close()
		pr.u.Close()
		pr.p.mu.Lock()
		delete(pr.p.conns, pr)
		pr.p.mu.Unlock()
		pr.p.active.Add(-1)
	})
}

func (pr *blackholePair) pump(src, dst net.Conn) {
	defer pr.close()
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 && !pr.blackhole.Load() {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (p *blackholeProxy) url() string { return "https://" + p.ln.Addr().String() }

func (p *blackholeProxy) blackholeExisting() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for pr := range p.conns {
		pr.blackhole.Store(true)
	}
}

func (p *blackholeProxy) close() {
	p.ln.Close()
	p.mu.Lock()
	ps := make([]*blackholePair, 0, len(p.conns))
	for pr := range p.conns {
		ps = append(ps, pr)
	}
	p.mu.Unlock()
	for _, pr := range ps {
		pr.close()
	}
}

// TestTransportHTTP2LostPing checks that a black-holed HTTP/2 connection is
// closed when the ping gets no answer, and that the next request succeeds on
// a new connection.
func TestTransportHTTP2LostPing(t *testing.T) {
	up := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	up.EnableHTTP2 = true
	up.StartTLS()
	defer up.Close()
	proxy := newBlackholeProxy(up.Listener.Addr().String())
	defer proxy.close()

	tr := NewTransport()
	tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} // test TLS certificate only
	if tr.HTTP2 == nil {
		t.Fatal("NewTransport has no HTTP2 config, so the HTTP/2 health check is off")
	}
	// Shorten the two values so that the test is fast.
	tr.HTTP2 = &http.HTTP2Config{
		SendPingTimeout: 100 * time.Millisecond,
		PingTimeout:     100 * time.Millisecond,
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr}

	post := func(timeout time.Duration) error {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, proxy.url()+"/v1/messages", bytes.NewReader([]byte(`{}`)))
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		if resp.ProtoMajor != 2 {
			t.Fatalf("upstream protocol HTTP/%d.%d, want HTTP/2", resp.ProtoMajor, resp.ProtoMinor)
		}
		return nil
	}
	if err := post(2 * time.Second); err != nil {
		t.Fatalf("warm request: %v", err)
	}
	proxy.blackholeExisting()

	// The ping must close the dead connection. Without the health check the
	// connection stays open until the idle timeout of 90 s.
	deadline := time.Now().Add(time.Second)
	for proxy.active.Load() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the dead HTTP/2 connection stayed open after the ping timeout")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := post(time.Second); err != nil {
		t.Fatalf("request after the ping closed the dead connection: %v", err)
	}
	if got := proxy.accepted.Load(); got < 2 {
		t.Errorf("accepted connections = %d, want at least 2", got)
	}
}
