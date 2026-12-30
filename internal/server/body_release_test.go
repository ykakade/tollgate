package server

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"weak"

	"github.com/ykakade/tollgate/internal/auth"
	"github.com/ykakade/tollgate/internal/config"
	"github.com/ykakade/tollgate/internal/provider"
	"github.com/ykakade/tollgate/internal/provider/anthropic"
)

const releaseStreamStart = "event: message_start\n" +
	`data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-upstream","content":[],"stop_reason":null,"usage":{"input_tokens":1,"output_tokens":1}}}` + "\n\n"

// captureAdapter records a weak pointer to the body of each upstream request.
type captureAdapter struct {
	inner provider.Adapter
	mu    sync.Mutex
	body  weak.Pointer[byte]
	size  int
}

func (a *captureAdapter) Send(ctx context.Context, r *provider.Request) (*http.Response, error) {
	if len(r.Body) > 0 {
		a.mu.Lock()
		a.body = weak.Make(&r.Body[0])
		a.size = len(r.Body)
		a.mu.Unlock()
	}
	return a.inner.Send(ctx, r)
}

func (a *captureAdapter) weakBody() (weak.Pointer[byte], int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.body, a.size
}

func waitWeakNil(t *testing.T, get func() weak.Pointer[byte]) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		runtime.GC()
		if get().Value() == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the request body is still referenced while the stream is open")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRequestBodyReleasedWhenStreamStarts(t *testing.T) {
	for _, tt := range []struct {
		name     string
		h2       bool
		redacted bool
		rewrite  bool
	}{
		{name: "http1_rewrite", rewrite: true},
		{name: "http1_same_model", rewrite: false},
		{name: "http1_redacted", rewrite: true, redacted: true},
		{name: "http2_rewrite", rewrite: true, h2: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			done := make(chan struct{})
			stop := make(chan struct{})
			proto := make(chan int, 1)
			up := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(done)
				select {
				case proto <- r.ProtoMajor:
				default:
				}
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, releaseStreamStart)
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
				case <-stop:
				}
			}))
			up.EnableHTTP2 = tt.h2
			if tt.h2 {
				up.StartTLS()
			} else {
				up.Start()
			}
			t.Cleanup(up.Close)

			setup := setup{timeouts: "{connect: 1s, first_token: 5s, idle: 60s, total: 120s}"}
			if tt.redacted {
				setup.tenant = "    redact: {kinds: [email]}"
			}
			e := newEnv(t, fixed(nil, 200, "application/json", "{}"), setup)
			key := routeKey{config.APIAnthropic, "claude-test"}
			target := e.srv.routes[key].all.targets[0]
			if !tt.rewrite {
				target.Model = "claude-test"
			}
			var transport http.RoundTripper
			if tt.h2 {
				transport = up.Client().Transport
			}
			inner, err := anthropic.New(up.URL, "", transport)
			if err != nil {
				t.Fatal(err)
			}
			capture := &captureAdapter{inner: inner}
			target.adapter = capture

			body := `{"model":"claude-test","max_tokens":8,"stream":true,"system":"` +
				strings.Repeat("x", 64<<10) + ` test@example.com","messages":[{"role":"user","content":"hi"}]}`
			req := e.request(t.Context(), "/v1/messages", body)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			buf := make([]byte, 1)
			if _, err := io.ReadFull(resp.Body, buf); err != nil {
				resp.Body.Close()
				t.Fatal(err)
			}
			if got := <-proto; got != map[bool]int{true: 2, false: 1}[tt.h2] {
				t.Errorf("upstream protocol major = %d", got)
			}
			wp, size := capture.weakBody()
			if wp.Value() == nil || size < 64<<10 {
				t.Fatalf("captured body = %d bytes, weak nil = %v", size, wp.Value() == nil)
			}
			// The stream is still open. The body must not be referenced.
			waitWeakNil(t, func() weak.Pointer[byte] { return wp })
			resp.Body.Close()
			close(stop)
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("the upstream stream did not stop")
			}
		})
	}
}

func TestFallbackSendsFullBody(t *testing.T) {
	for _, tt := range []struct {
		name     string
		api      string
		path     string
		model    string
		body     string
		reply    string
		first    string
		redacted bool
	}{
		{
			name:  "anthropic_retry",
			api:   "anthropic",
			path:  "/v1/messages",
			model: "test",
			body: `{"model":"test","max_tokens":8,"stream":true,"system":"` +
				strings.Repeat("a", 64<<10) + ` tail-anthropic","messages":[{"role":"user","content":"hi"}]}`,
			reply: anthropicStream,
			first: "status",
		},
		{
			name:  "anthropic_headers_timeout",
			api:   "anthropic",
			path:  "/v1/messages",
			model: "test",
			body: `{"model":"test","max_tokens":8,"stream":true,"system":"` +
				strings.Repeat("b", 64<<10) + ` tail-headers","messages":[{"role":"user","content":"hi"}]}`,
			reply: anthropicStream,
			first: "headers",
		},
		{
			name:  "openai_retry",
			api:   "openai",
			path:  "/v1/chat/completions",
			model: "test",
			body: `{"model":"test","stream":true,"messages":[{"role":"user","content":"` +
				strings.Repeat("c", 64<<10) + ` tail-openai"}]}`,
			reply: "data: {\"choices\":[]}\n\ndata: [DONE]\n\n",
			first: "status",
		},
		{
			name:     "anthropic_redacted",
			api:      "anthropic",
			path:     "/v1/messages",
			model:    "test",
			body:     `{"model":"test","max_tokens":8,"stream":true,"system":"` + strings.Repeat("d", 64<<10) + ` tail-redacted ann@example.com","messages":[{"role":"user","content":"hi"}]}`,
			reply:    anthropicStream,
			first:    "status",
			redacted: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var mu sync.Mutex
			var bodies [][]byte
			record := func(r *http.Request) []byte {
				b, _ := io.ReadAll(r.Body)
				mu.Lock()
				bodies = append(bodies, b)
				mu.Unlock()
				return b
			}
			first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				record(r)
				if tt.first == "headers" {
					w.Header().Set("Content-Type", "text/event-stream")
					w.WriteHeader(http.StatusOK)
					w.(http.Flusher).Flush()
					<-r.Context().Done()
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(529)
				_, _ = io.WriteString(w, `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`)
			}))
			defer first.Close()
			second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				record(r)
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, tt.reply)
			}))
			defer second.Close()

			key, err := auth.NewRandomKey()
			if err != nil {
				t.Fatal(err)
			}
			tenant := ""
			if tt.redacted {
				tenant = "    redact: {kinds: [email]}\n"
			}
			yaml := "version: 1\n" +
				"providers:\n" +
				"  first:\n    kind: " + tt.api + "\n    base_url: " + first.URL + "\n" +
				"  second:\n    kind: " + tt.api + "\n    base_url: " + second.URL + "\n" +
				"routes:\n" +
				"  - model: test\n    api: " + tt.api + "\n" +
				"    targets: [{provider: first, model: upstream}, {provider: second, model: upstream}]\n" +
				"    timeouts: {connect: 1s, first_token: 100ms, idle: 1s, total: 3s}\n" +
				"tenants:\n" +
				"  - id: personal\n" +
				"    keys: [{id: test, hash: " + auth.Hash(key) + "}]\n" +
				"    models: [test]\n" + tenant +
				"sessions: {sticky: false}\n"
			cfg, err := config.Parse("fallback.yaml", []byte(yaml), config.Env{})
			if err != nil {
				t.Fatal(err)
			}
			e := serve(t, first, cfg, key, setup{})
			resp, out := e.post(tt.path, tt.body)
			if resp.StatusCode != http.StatusOK || !strings.Contains(out, `"usage"`) && !strings.Contains(out, "[DONE]") {
				t.Fatalf("response %d %q", resp.StatusCode, out)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(bodies) != 2 {
				t.Fatalf("upstream requests = %d, want 2", len(bodies))
			}
			if !bytes.Equal(bodies[0], bodies[1]) {
				t.Fatalf("fallback body differs: %d and %d bytes", len(bodies[0]), len(bodies[1]))
			}
			if len(bodies[1]) < 64<<10 || !bytes.Contains(bodies[1], []byte("tail-")) {
				t.Fatalf("fallback body is short: %d bytes", len(bodies[1]))
			}
			if tt.redacted {
				if bytes.Contains(bodies[1], []byte("ann@example.com")) || !bytes.Contains(bodies[1], []byte("[EMAIL_1]")) {
					t.Fatal("fallback body is not the masked request")
				}
			}
		})
	}
}
