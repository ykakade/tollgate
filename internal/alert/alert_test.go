package alert

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var testTime = time.Date(2026, 11, 3, 10, 20, 30, 0, time.UTC)

func testEvent() Event {
	return Event{
		ID: "a1", Time: testTime, TenantID: "team", KeyID: "laptop", Budget: "key",
		Window: "month", Period: "2026-11", Mode: "hard", Threshold: 0.8,
		SpendMicroUSD: 40_000_000, LimitMicroUSD: 50_000_000, SpendUSD: "40.00", LimitUSD: "50.00",
	}
}

// results counts the results of a Sender.
type results struct {
	mu sync.Mutex
	n  map[string]int
	ch chan string
}

func newResults() *results { return &results{n: make(map[string]int), ch: make(chan string, 100)} }

func (r *results) add(s string) {
	r.mu.Lock()
	r.n[s]++
	r.mu.Unlock()
	r.ch <- s
}

func (r *results) next(t *testing.T) string {
	t.Helper()
	select {
	case s := <-r.ch:
		return s
	case <-time.After(5 * time.Second):
		t.Fatal("no delivery result")
		return ""
	}
}

func TestSendSignsTheBody(t *testing.T) {
	secret := []byte("s3cret")
	type got struct {
		header http.Header
		body   []byte
	}
	reqs := make(chan got, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		reqs <- got{r.Header.Clone(), b}
	}))
	defer srv.Close()
	res := newResults()
	s := NewSender(Options{OnResult: res.add, Now: func() time.Time { return testTime }})
	defer s.Close(t.Context())

	if !s.Send(&Webhook{URL: srv.URL, Secret: secret}, testEvent()) {
		t.Fatal("Send() = false")
	}
	if r := res.next(t); r != ResultSent {
		t.Fatalf("result = %q, want sent", r)
	}
	g := <-reqs
	ts := g.header.Get(TimestampHeader)
	if ts != "1793701230" || g.header.Get("Content-Type") != "application/json" {
		t.Errorf("headers = %v", g.header)
	}
	sig := g.header.Get(SignatureHeader)
	if !Verify(secret, ts, g.body, sig) || !strings.HasPrefix(sig, "sha256=") {
		t.Errorf("signature %q does not verify", sig)
	}
	if Verify([]byte("other"), ts, g.body, sig) || Verify(secret, "1793701231", g.body, sig) || Verify(secret, ts, append(g.body, ' '), sig) {
		t.Error("the signature verifies with a different secret, timestamp or body")
	}
	// The signature is HMAC-SHA256 of "timestamp.body", so a receiver can
	// check it with any HMAC library.
	if want := Sign(secret, ts, g.body); sig != want {
		t.Errorf("signature = %q, want %q", sig, want)
	}
	var e Event
	if err := json.Unmarshal(g.body, &e); err != nil || e != testEvent() {
		t.Errorf("body = %s (%v), want the event", g.body, err)
	}
	for _, field := range []string{`"tenant_id":"team"`, `"key_id":"laptop"`, `"threshold":0.8`, `"spend_micro_usd":40000000`, `"limit_micro_usd":50000000`, `"window":"month"`} {
		if !bytes.Contains(g.body, []byte(field)) {
			t.Errorf("body %s has no %s", g.body, field)
		}
	}
}

func TestSignKnownValue(t *testing.T) {
	// printf '%s' '1700000000.{}' | openssl dgst -sha256 -hmac key
	const want = "sha256=9d713ed406bb7076d4123f0dc2c39d2df5c654ed4b0cd56b52c8b4c940bd63ae"
	if got := Sign([]byte("key"), "1700000000", []byte("{}")); got != want {
		t.Errorf("Sign() = %q, want %q", got, want)
	}
}

func TestSendRetries(t *testing.T) {
	for _, tt := range []struct {
		name      string
		statuses  []int
		wantCalls int64
		want      string
	}{
		{"server error then success", []int{500, 503, 200}, 3, ResultSent},
		{"rate limited then success", []int{429, 204}, 2, ResultSent},
		{"all attempts fail", []int{500, 500, 500, 500}, 3, ResultFailed},
		{"client error does not retry", []int{400, 200}, 1, ResultFailed},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				n := calls.Add(1)
				w.WriteHeader(tt.statuses[n-1])
			}))
			defer srv.Close()
			res := newResults()
			s := NewSender(Options{OnResult: res.add, Backoff: time.Millisecond})
			defer s.Close(t.Context())
			s.Send(&Webhook{URL: srv.URL, Secret: []byte("k")}, testEvent())
			if r := res.next(t); r != tt.want {
				t.Errorf("result = %q, want %q", r, tt.want)
			}
			if calls.Load() != tt.wantCalls {
				t.Errorf("the webhook got %d requests, want %d", calls.Load(), tt.wantCalls)
			}
		})
	}
}

func TestSendTimeout(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer srv.Close()
	defer close(release)
	res := newResults()
	logs := &bytes.Buffer{}
	var mu sync.Mutex
	logger := slog.New(slog.NewJSONHandler(lockedWriter{&mu, logs}, nil))
	s := NewSender(Options{OnResult: res.add, Timeout: 20 * time.Millisecond, Attempts: 2, Backoff: time.Millisecond, Logger: logger})
	defer s.Close(t.Context())
	start := time.Now()
	s.Send(&Webhook{URL: srv.URL + "/hook?token=secret-token", Secret: []byte("k")}, testEvent())
	if r := res.next(t); r != ResultFailed {
		t.Errorf("result = %q, want failed", r)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("the delivery took %v, want about 2 timeouts", d)
	}
	mu.Lock()
	out := logs.String()
	mu.Unlock()
	if !strings.Contains(out, `"msg":"alert webhook failed"`) || strings.Contains(out, "secret-token") {
		t.Errorf("logs = %s, want a warning without the URL", out)
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func TestSendDoesNotBlock(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer srv.Close()
	res := newResults()
	s := NewSender(Options{OnResult: res.add, QueueSize: 1, Workers: 1, Timeout: time.Minute})
	hook := &Webhook{URL: srv.URL, Secret: []byte("k")}
	start := time.Now()
	sent := 0
	for range 10 {
		if s.Send(hook, testEvent()) {
			sent++
		}
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("10 Send() calls took %v with a stuck webhook", d)
	}
	// One alert is at the worker, one is in the queue, the others drop.
	if sent > 2 || sent < 1 {
		t.Errorf("%d alerts queued, want 1 or 2", sent)
	}
	res.mu.Lock()
	dropped := res.n[ResultDropped]
	res.mu.Unlock()
	if dropped != 10-sent {
		t.Errorf("%d alerts dropped, want %d", dropped, 10-sent)
	}
	close(release)
	if err := s.Close(t.Context()); err != nil {
		t.Error(err)
	}
	if s.Send(hook, testEvent()) {
		t.Error("Send() after Close() = true")
	}
	if err := s.Close(t.Context()); err != nil {
		t.Errorf("second Close() = %v", err)
	}
}

func TestCloseCancelsAtDeadline(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	s := NewSender(Options{Timeout: time.Minute})
	s.Send(&Webhook{URL: srv.URL, Secret: []byte("k")}, testEvent())
	time.Sleep(20 * time.Millisecond)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := s.Close(ctx); err == nil {
		t.Error("Close() with a stuck delivery returned no error")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("Close() took %v", d)
	}
}
