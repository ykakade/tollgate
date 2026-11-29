package server

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/ykakade/tollgate/internal/budget"
	"github.com/ykakade/tollgate/internal/config"
	"github.com/ykakade/tollgate/internal/limiter"
	"github.com/ykakade/tollgate/internal/preflight"
)

// downgradePrices adds a cheap model to testPrices: 0.1 micro-USD for each
// input token and 0.2 micro-USD for each output token. anthropicReply costs
// 20 micro-USD with it.
const downgradePrices = testPrices + `- provider: anthropic
  model: claude-cheap-upstream
  effective_from: 2026-01-01
  micro_usd_per_mtok: {input: 100000, output: 200000}
`

// cheapRoute is the route of the cheaper model.
const cheapRoute = `  - model: claude-cheap
    api: anthropic
    targets: [{provider: anthropic, model: claude-cheap-upstream}]
`

// downgradeEnv starts a server whose tenant downgrades claude-test to
// claude-cheap. The tenant YAML has the budgets and the downgrade.
func downgradeEnv(t *testing.T, rec *upstreamRecord, store limiter.Store, ev Emitter, tenant string) *env {
	t.Helper()
	return newEnv(t, fixed(rec, 200, "application/json", anthropicReply), setup{
		extraRoutes: cheapRoute,
		models:      "[claude-test, claude-cheap, gpt-test]",
		tenant:      tenant,
		prices:      downgradePrices,
		now:         fixedNow,
		store:       store,
		usage:       ev,
	})
}

// upstreamModel returns the model of the last request to the upstream.
func upstreamModel(t *testing.T, rec *upstreamRecord) string {
	t.Helper()
	_, _, _, body := rec.get()
	pre, err := preflight.Decode([]byte(body))
	if err != nil {
		t.Fatalf("upstream body %q: %v", body, err)
	}
	return pre.Model
}

func TestDowngradeNearLimit(t *testing.T) {
	store := limiter.NewMemory()
	rec := &upstreamRecord{}
	ev := &capture{}
	// The downgrade starts when the spend, with the reservation, is at
	// 300 micro-USD. Each request to claude-upstream costs 200.
	e := downgradeEnv(t, rec, store, ev, `    budgets: [{window: month, limit_usd: 0.001}]
    downgrade:
      at_ratio: 0.3
      models: {claude-test: claude-cheap}`)
	key := budget.MonthKey("personal", testNow)
	for i, want := range []struct {
		model, downgraded string
		spend             int64
	}{
		{"claude-upstream", "", 200},
		{"claude-upstream", "", 400},
		{"claude-cheap-upstream", "claude-cheap", 420},
		{"claude-cheap-upstream", "claude-cheap", 440},
	} {
		resp, body := e.post("/v1/messages", anthropicBody)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("request %d: status %d, body %s", i, resp.StatusCode, body)
		}
		e.done.wait(t, resp.Header.Get("X-Request-Id"))
		if got := upstreamModel(t, rec); got != want.model {
			t.Errorf("request %d: upstream model %q, want %q", i, got, want.model)
		}
		if got := resp.Header.Get("X-Tollgate-Downgraded-To"); got != want.downgraded {
			t.Errorf("request %d: x-tollgate-downgraded-to = %q, want %q", i, got, want.downgraded)
		}
		if got := resp.Header.Get("X-Tollgate-Model"); got != want.model {
			t.Errorf("request %d: x-tollgate-model = %q, want %q", i, got, want.model)
		}
		if got := store.Value(key, testNow); got != want.spend {
			t.Errorf("request %d: spend = %d, want %d", i, got, want.spend)
		}
	}

	events := waitEvents(t, ev, 4)
	if got := events[2]; got.RouteModel != "claude-test" || got.DowngradedTo != "claude-cheap" || got.ProviderModel != "claude-cheap-upstream" || got.CostMicroUSD != 20 {
		t.Errorf("event of the downgraded request = %+v", got)
	}
	if events[0].DowngradedTo != "" {
		t.Errorf("event of the first request has downgraded_to %q", events[0].DowngradedTo)
	}
	if line := e.logLine(events[2].RequestID); line["downgraded_to"] != "claude-cheap" || line["route_model"] != "claude-test" {
		t.Errorf("access log line = %v", line)
	}
	logs := e.logs.String()
	if n := strings.Count(logs, `"msg":"budget downgrade"`); n != 2 {
		t.Errorf("%d budget downgrade lines, want 2:\n%s", n, logs)
	}
	if !strings.Contains(logs, `"route_model":"claude-test","downgraded_to":"claude-cheap","reason":"near_limit","window":"month","limit_micro_usd":1000,"spend_micro_usd":`) {
		t.Errorf("logs:\n%s", logs)
	}
	want := `
# HELP tollgate_budget_downgrades_total Requests that Tollgate sent to a cheaper route because a budget was near its limit, by requested route, new route and budget window.
# TYPE tollgate_budget_downgrades_total counter
tollgate_budget_downgrades_total{route="claude-test",to="claude-cheap",window="month"} 2
`
	if err := testutil.GatherAndCompare(e.srv.metrics.Gatherer(), strings.NewReader(want), "tollgate_budget_downgrades_total"); err != nil {
		t.Error(err)
	}
}

// TestDowngradeInsteadOf402 checks that a request that a hard budget
// refuses for the requested model goes to the cheaper model if the budget
// has money for it, and gets status 402 only when it has not.
func TestDowngradeInsteadOf402(t *testing.T) {
	store := limiter.NewMemory()
	rec := &upstreamRecord{}
	// After two requests (400 micro-USD), the reservation of claude-test
	// does not fit, but the reservation of claude-cheap does.
	limit := config.USD(400 + reservation() - 1)
	e := downgradeEnv(t, rec, store, nil, fmt.Sprintf(`    budgets: [{window: month, limit_usd: %s}]
    downgrade:
      at_ratio: 1
      models: {claude-test: claude-cheap}`, limit))
	for i := range 2 {
		if resp, body := e.post("/v1/messages", anthropicBody); resp.StatusCode != http.StatusOK || resp.Header.Get("X-Tollgate-Downgraded-To") != "" {
			t.Fatalf("request %d: status %d, headers %v, body %s", i, resp.StatusCode, resp.Header, body)
		}
	}
	resp, body := e.post("/v1/messages", anthropicBody)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Tollgate-Downgraded-To") != "claude-cheap" {
		t.Fatalf("third request: status %d, headers %v, body %s; want a downgrade", resp.StatusCode, resp.Header, body)
	}
	e.done.wait(t, resp.Header.Get("X-Request-Id"))
	if got := upstreamModel(t, rec); got != "claude-cheap-upstream" {
		t.Errorf("third request: upstream model %q", got)
	}
	if !strings.Contains(e.logs.String(), `"reason":"no_budget","window":"month","limit_micro_usd":`+fmt.Sprint(int64(limit))+`,"spend_micro_usd":400,`) {
		t.Errorf("logs:\n%s", e.logs.String())
	}
	// Each downgraded request costs 20 micro-USD. When the budget has no
	// money for the cheaper model too, the status is 402.
	for i := range 10 {
		resp, body = e.post("/v1/messages", anthropicBody)
		if resp.StatusCode != http.StatusOK {
			break
		}
		if i == 9 {
			t.Fatal("the budget did not refuse a request")
		}
	}
	if resp.StatusCode != http.StatusPaymentRequired || !strings.Contains(body, "does not have sufficient budget") || resp.Header.Get("X-Tollgate-Downgraded-To") != "" {
		t.Errorf("status %d, headers %v, body %s; want 402", resp.StatusCode, resp.Header, body)
	}
	if got := store.Value(budget.MonthKey("personal", testNow), testNow); got > int64(limit) {
		t.Errorf("spend %d is more than the limit %d", got, limit)
	}
}

func TestDowngradeSessionBudget(t *testing.T) {
	rec := &upstreamRecord{}
	e := downgradeEnv(t, rec, nil, nil, `    budgets: [{window: session, limit_usd: 0.00025}]
    downgrade:
      models: {claude-test: claude-cheap}`)
	send := func(session string) response {
		req := e.request(t.Context(), "/v1/messages", anthropicBody)
		req.Header.Set("X-Tollgate-Session", session)
		resp, body := e.do(req)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("session %q: status %d, body %s", session, resp.StatusCode, body)
		}
		e.done.wait(t, resp.Header.Get("X-Request-Id"))
		return resp
	}
	// The default at_ratio is 0.9: 225 micro-USD. The first request costs
	// 200, so the reservation of the second request reaches it.
	if resp := send("s1"); resp.Header.Get("X-Tollgate-Downgraded-To") != "" {
		t.Errorf("first request of s1 was downgraded")
	}
	if resp := send("s1"); resp.Header.Get("X-Tollgate-Downgraded-To") != "claude-cheap" || upstreamModel(t, rec) != "claude-cheap-upstream" {
		t.Errorf("second request of s1: headers %v, upstream model %q; want a downgrade", resp.Header, upstreamModel(t, rec))
	}
	if resp := send("s2"); resp.Header.Get("X-Tollgate-Downgraded-To") != "" || upstreamModel(t, rec) != "claude-upstream" {
		t.Errorf("a new session was downgraded")
	}
}

func TestNoDowngrade(t *testing.T) {
	t.Run("model without a downgrade", func(t *testing.T) {
		e := downgradeEnv(t, nil, nil, nil, `    budgets: [{window: month, limit_usd: 0.000001}]
    downgrade:
      models: {claude-test: claude-cheap}`)
		resp, body := e.post("/v1/chat/completions", `{"model":"gpt-test","max_tokens":10,"messages":[]}`)
		if resp.StatusCode != http.StatusPaymentRequired || resp.Header.Get("X-Tollgate-Downgraded-To") != "" {
			t.Errorf("status %d, headers %v, body %s; want 402", resp.StatusCode, resp.Header, body)
		}
	})
	t.Run("rate limit", func(t *testing.T) {
		e := downgradeEnv(t, nil, nil, nil, `    limits: {requests_per_minute: 1}
    budgets: [{window: month, limit_usd: 10}]
    downgrade:
      models: {claude-test: claude-cheap}`)
		e.post("/v1/messages", anthropicBody)
		resp, body := e.post("/v1/messages", anthropicBody)
		if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("X-Tollgate-Downgraded-To") != "" {
			t.Errorf("status %d, headers %v, body %s; want 429", resp.StatusCode, resp.Header, body)
		}
	})
	t.Run("budget far from its limit", func(t *testing.T) {
		rec := &upstreamRecord{}
		e := downgradeEnv(t, rec, nil, nil, `    budgets: [{window: month, limit_usd: 10}]
    downgrade:
      models: {claude-test: claude-cheap}`)
		resp, _ := e.post("/v1/messages", anthropicBody)
		if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Tollgate-Downgraded-To") != "" || upstreamModel(t, rec) != "claude-upstream" {
			t.Errorf("status %d, headers %v; want no downgrade", resp.StatusCode, resp.Header)
		}
	})
}

func TestNearLimit(t *testing.T) {
	used := []budget.Use{{Budget: config.Budget{Window: config.WindowMonth, LimitUSD: 1000}}, {Budget: config.Budget{Window: config.WindowSession, LimitUSD: 100}}}
	for _, tt := range []struct {
		spend []int64
		local bool
		want  int
	}{
		{[]int64{0, 0}, false, -1},
		{[]int64{899, 89}, false, -1},
		{[]int64{900, 0}, false, 0},
		{[]int64{0, 90}, false, 1},
		{[]int64{2000, 200}, false, 0},
		{[]int64{2000, 200}, true, -1},
	} {
		a := &admission{used: used, decision: limiter.Decision{Spend: tt.spend, Local: tt.local}}
		if got := nearLimit(a, 0.9); got != tt.want {
			t.Errorf("nearLimit(spend %v, local %v) = %d, want %d", tt.spend, tt.local, got, tt.want)
		}
	}
}
