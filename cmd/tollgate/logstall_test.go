//go:build unix

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ykakade/tollgate/internal/auth"
)

// gateWriter blocks each Write until release is closed.
type gateWriter struct {
	release chan struct{}
	mu      sync.Mutex
	buf     bytes.Buffer
}

func (g *gateWriter) Write(p []byte) (int, error) {
	<-g.release
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.buf.Write(p)
}

func (g *gateWriter) String() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.buf.String()
}

func freeListenAddr(t *testing.T) string {
	t.Helper()
	ln, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

// TestServeAnswersWhenLogReaderStops checks that keep-alive requests still
// complete when the process that reads the log stops.
func TestServeAnswersWhenLogReaderStops(t *testing.T) {
	t.Setenv("TEST_PROVIDER_KEY", "sk-test")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"m","usage":{"input_tokens":3,"output_tokens":4}}`)
	}))
	defer upstream.Close()

	key, err := auth.NewRandomKey()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "tollgate.yaml")
	listen := freeListenAddr(t)
	cfg := fmt.Sprintf(`version: 1
server:
  listen: %q
  admin_listen: %q
providers:
  anthropic: {kind: anthropic, base_url: %s, api_key: env:TEST_PROVIDER_KEY}
routes:
  - {model: claude-test, api: anthropic, targets: [{provider: anthropic}]}
tenants:
  - {id: t, keys: [{id: k, hash: %s}], models: [claude-test]}
`, listen, freeListenAddr(t), upstream.URL, auth.Hash(key))
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	base := "http://" + listen

	stderr := &gateWriter{release: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- runServe(ctx, []string{"-config", path}, stderr) }()

	client := &http.Client{
		Timeout: 2 * time.Second,
		Transport: &http.Transport{
			MaxIdleConns:        64,
			MaxIdleConnsPerHost: 64,
		},
	}
	ready := false
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, base+"/readyz", nil)
		resp, err := client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				ready = true
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !ready {
		close(stderr.release)
		cancel()
		<-done
		t.Fatalf("the server did not become ready. Log:\n%s", stderr)
	}

	const (
		concurrency = 16
		perWorker   = 4
	)
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		reqErr error
	)
	for range concurrency {
		wg.Go(func() {
			for range perWorker {
				req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, base+"/v1/messages",
					strings.NewReader(`{"model":"claude-test","max_tokens":5,"messages":[]}`))
				req.Header.Set("X-Api-Key", key)
				resp, err := client.Do(req)
				if err == nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
					if resp.StatusCode != http.StatusOK {
						err = fmt.Errorf("status %d", resp.StatusCode)
					}
				}
				if err != nil {
					mu.Lock()
					if reqErr == nil {
						reqErr = err
					}
					mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	if reqErr != nil {
		close(stderr.release)
		cancel()
		<-done
		t.Fatalf("a request failed while the log reader was stopped: %v", reqErr)
	}

	client.CloseIdleConnections()
	close(stderr.release)
	cancel()
	select {
	case code := <-done:
		if code != exitOK {
			t.Errorf("runServe = %d, want %d. Log:\n%s", code, exitOK, stderr)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("runServe did not stop")
	}
	out := stderr.String()
	if n := strings.Count(out, `"msg":"request done"`); n != concurrency*perWorker {
		t.Errorf("got %d request done lines, want %d:\n%s", n, concurrency*perWorker, out)
	}
	if !strings.Contains(out, `"msg":"server started"`) {
		t.Errorf("the log has no server started line:\n%s", out)
	}
}
