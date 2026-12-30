package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ykakade/tollgate/internal/config"
	"github.com/ykakade/tollgate/internal/router"
)

// TestTimeoutsOpenBreakerAtLowTraffic checks that two timeouts from a target
// with a fallback open its breaker before breaker.min_requests is reached.
func TestTimeoutsOpenBreakerAtLowTraffic(t *testing.T) {
	clock := newClock(testNow)
	e, a, b := failureEnv(t, "anthropic", "anthropic", "hang-before-headers", "", clock.now)
	key := router.Key{Provider: "first", Model: "upstream-a"}
	for i := 1; i <= 2; i++ {
		resp, body := e.post("/v1/messages", failureBody)
		if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Tollgate-Provider") != "second" || a.Requests() != uint64(i) || b.Requests() != uint64(i) {
			t.Fatalf("request %d: status %d, body %s, calls %d/%d", i, resp.StatusCode, body, a.Requests(), b.Requests())
		}
		want := router.Closed
		if i == 2 {
			want = router.Open
		}
		if got := e.srv.router.State(key); got != want {
			t.Fatalf("after %d timeouts the breaker is %v, want %v", i, got, want)
		}
	}
	if !strings.Contains(e.logs.String(), `"msg":"circuit breaker changed"`) || !strings.Contains(e.logs.String(), `"to":"open"`) {
		t.Fatalf("the breaker log does not show the state change to open: %s", e.logs.String())
	}
	w := httptest.NewRecorder()
	e.srv.metrics.Handler().ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	if !strings.Contains(w.Body.String(), `tollgate_breaker_state{model="upstream-a",provider="first",region=""} 2`) {
		t.Fatalf("the breaker metric does not show the open state")
	}
	// The third request skips the open breaker without an upstream request.
	resp, body := e.post("/v1/messages", failureBody)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Tollgate-Provider") != "second" || resp.Header.Get("X-Tollgate-Attempts") != "1" || a.Requests() != 2 || b.Requests() != 3 {
		t.Fatalf("after open: status %d, body %s, attempts %q, calls %d/%d", resp.StatusCode, body, resp.Header.Get("X-Tollgate-Attempts"), a.Requests(), b.Requests())
	}
	// After open_for one test request closes the breaker on success.
	clock.set(testNow.Add(30 * time.Second))
	if err := a.SetScenario("ok"); err != nil {
		t.Fatal(err)
	}
	resp, body = e.post("/v1/messages", failureBody)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Tollgate-Provider") != "first" || a.Requests() != 3 {
		t.Fatalf("after recovery: status %d, body %s, calls %d", resp.StatusCode, body, a.Requests())
	}
	if got := e.srv.router.State(key); got != router.Closed {
		t.Fatalf("after a successful test the breaker is %v, want closed", got)
	}
}

// TestOneTargetTimeoutDoesNotOpenBreaker checks that a route without a
// fallback keeps its old behavior and tries the target after timeouts.
func TestOneTargetTimeoutDoesNotOpenBreaker(t *testing.T) {
	var calls atomic.Int32
	up := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	})
	e := newEnv(t, up, setup{timeouts: "{connect: 1s, first_token: 50ms, idle: 100ms, total: 1s}"})
	key := router.Key{Provider: "anthropic", Model: "claude-upstream"}
	for i := 1; i <= 2; i++ {
		resp, body := e.post("/v1/messages", anthropicBody)
		if resp.StatusCode != http.StatusBadGateway || !strings.Contains(body, "first_token timeout") {
			t.Fatalf("request %d: status %d, body %s", i, resp.StatusCode, body)
		}
		if got := e.srv.router.State(key); got != router.Closed {
			t.Fatalf("after %d timeouts with one target the breaker is %v, want closed", i, got)
		}
	}
	resp, body := e.post("/v1/messages", anthropicBody)
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(body, "first_token timeout") || calls.Load() != 3 {
		t.Fatalf("third request: status %d, body %s, calls %d; want a third attempt and a timeout 502", resp.StatusCode, body, calls.Load())
	}
}

// TestSlowButHealthyKeepsBreakerClosed checks that a target that answers
// within first_token does not open the breaker, even after several slow
// successes.
func TestSlowButHealthyKeepsBreakerClosed(t *testing.T) {
	up := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		time.Sleep(100 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, anthropicReply)
	})
	e := newEnv(t, up, setup{timeouts: "{connect: 1s, first_token: 300ms, idle: 1s, total: 5s}"})
	key := router.Key{Provider: "anthropic", Model: "claude-upstream"}
	for range 3 {
		resp, body := e.post("/v1/messages", anthropicBody)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d, body %s", resp.StatusCode, body)
		}
	}
	if got := e.srv.router.State(key); got != router.Closed {
		t.Errorf("state after slow successes = %v, want closed", got)
	}
}

const nonStreamFailureBody = `{"model":"test","stream":false,"max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`

// TestNonStreamTimeoutKeepsRatioRule checks that a first-token timeout of
// a non-stream request does not open the breaker by the timeout rule.
func TestNonStreamTimeoutKeepsRatioRule(t *testing.T) {
	clock := newClock(testNow)
	e, a, b := failureEnv(t, "anthropic", "anthropic", "hang-before-headers", "", clock.now)
	key := router.Key{Provider: "first", Model: "upstream-a"}
	for i := 1; i <= 3; i++ {
		resp, body := e.post("/v1/messages", nonStreamFailureBody)
		if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Tollgate-Provider") != "second" || a.Requests() != uint64(i) || b.Requests() != uint64(i) {
			t.Fatalf("request %d: status %d, body %s, calls %d/%d", i, resp.StatusCode, body, a.Requests(), b.Requests())
		}
		if got := e.srv.router.State(key); got != router.Closed {
			t.Fatalf("after %d non-stream timeouts the breaker is %v, want closed", i, got)
		}
	}
}

// TestTotalTimeoutKeepsRatioRule checks that a total timeout counts as a
// failure for the ratio rule, not as a timeout outcome.
func TestTotalTimeoutKeepsRatioRule(t *testing.T) {
	clock := newClock(testNow)
	e, a, b := failureEnv(t, "anthropic", "anthropic", "hang-before-headers", "", clock.now)
	rt := e.srv.routes[routeKey{config.APIAnthropic, "test"}]
	rt.timeouts.FirstToken = 5 * time.Second
	rt.timeouts.Total = 60 * time.Millisecond
	key := router.Key{Provider: "first", Model: "upstream-a"}
	for i := 1; i <= 3; i++ {
		resp, body := e.post("/v1/messages", failureBody)
		if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Tollgate-Provider") != "second" || a.Requests() != uint64(i) || b.Requests() != uint64(i) {
			t.Fatalf("request %d: status %d, body %s, calls %d/%d", i, resp.StatusCode, body, a.Requests(), b.Requests())
		}
		if got := e.srv.router.State(key); got != router.Closed {
			t.Fatalf("after %d total timeouts the breaker is %v, want closed", i, got)
		}
	}
}

// TestConnectTimeoutCountsForNonStream checks that a connect timeout counts
// for the timeout rule also for a non-stream request.
func TestConnectTimeoutCountsForNonStream(t *testing.T) {
	clock := newClock(testNow)
	e, _, b := failureEnv(t, "anthropic", "anthropic", "ok", "", clock.now)
	rt := e.srv.routes[routeKey{config.APIAnthropic, "test"}]
	rt.timeouts.Connect = 50 * time.Millisecond
	rt.all.targets[0].adapter = waitingAdapter{}
	key := router.Key{Provider: "first", Model: "upstream-a"}
	for i := 1; i <= 2; i++ {
		resp, body := e.post("/v1/messages", nonStreamFailureBody)
		if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Tollgate-Provider") != "second" || resp.Header.Get("X-Tollgate-Attempts") != "2" || b.Requests() != uint64(i) {
			t.Fatalf("request %d: status %d, body %s, calls %d", i, resp.StatusCode, body, b.Requests())
		}
		want := router.Closed
		if i == 2 {
			want = router.Open
		}
		if got := e.srv.router.State(key); got != want {
			t.Fatalf("after %d connect timeouts the breaker is %v, want %v", i, got, want)
		}
	}
	resp, body := e.post("/v1/messages", nonStreamFailureBody)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Tollgate-Provider") != "second" || resp.Header.Get("X-Tollgate-Attempts") != "1" || b.Requests() != 3 {
		t.Fatalf("after open: status %d, body %s, attempts %q, calls %d", resp.StatusCode, body, resp.Header.Get("X-Tollgate-Attempts"), b.Requests())
	}
}
