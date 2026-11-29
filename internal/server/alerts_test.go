package server

import (
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/ykakade/tollgate/internal/alert"
	"github.com/ykakade/tollgate/internal/budget"
	"github.com/ykakade/tollgate/internal/limiter"
)

func TestKeyBudgets(t *testing.T) {
	for _, tt := range []struct {
		name, tenant, key string
		wantDenied        string
		wantMessage       string
	}{
		{
			name:        "key budget before tenant budget",
			tenant:      "    budgets: [{window: month, limit_usd: 10}]",
			key:         ", budgets: [{window: month, limit_usd: 0.0005}]",
			wantDenied:  "key_budget_month",
			wantMessage: `The key \"laptop\" of the tenant \"personal\" does not have sufficient budget for this request. The month budget of the key is 0.0005 USD, and the spend is 0.0006 USD. Wait for the next month, or increase the limit_usd of the month budget of the key.`,
		},
		{
			name:        "tenant budget before key budget",
			tenant:      "    budgets: [{window: month, limit_usd: 0.0005}]",
			key:         ", budgets: [{window: month, limit_usd: 10}]",
			wantDenied:  "budget_month",
			wantMessage: `The tenant \"personal\" does not have sufficient budget for this request. The month budget is 0.0005 USD, and the spend is 0.0006 USD.`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			store := limiter.NewMemory()
			var calls atomic.Int64
			e := newEnv(t, counting(&calls, fixed(nil, 200, "application/json", anthropicReply)), setup{
				tenant: tt.tenant,
				key:    tt.key,
				prices: testPrices,
				now:    fixedNow,
				store:  store,
			})
			tenantKey := budget.MonthKey("personal", testNow)
			keyKey := budget.KeyMonthKey("personal", "laptop", testNow)
			// Each response costs 200 micro-USD. Both budgets count each
			// request.
			for i, want := range []int64{200, 400, 600} {
				if resp, body := e.post("/v1/messages", anthropicBody); resp.StatusCode != http.StatusOK {
					t.Fatalf("request %d: status %d, body %s", i, resp.StatusCode, body)
				}
				if tv, kv := store.Value(tenantKey, testNow), store.Value(keyKey, testNow); tv != want || kv != want {
					t.Errorf("after request %d: tenant spend %d, key spend %d; want %d", i, tv, kv, want)
				}
			}
			resp, body := e.post("/v1/messages", anthropicBody)
			if resp.StatusCode != http.StatusPaymentRequired || !strings.Contains(body, `"type":"budget_exceeded"`) || !strings.Contains(body, tt.wantMessage) {
				t.Fatalf("fourth request: status %d, body:\n%s\nwant 402 with:\n%s", resp.StatusCode, body, tt.wantMessage)
			}
			if line := e.logLine(resp.Header.Get("X-Request-Id")); line["denied_by"] != tt.wantDenied {
				t.Errorf("denied_by = %v, want %s", line["denied_by"], tt.wantDenied)
			}
			// The refused request changed no counter.
			if calls.Load() != 3 || store.Value(tenantKey, testNow) != 600 || store.Value(keyKey, testNow) != 600 {
				t.Errorf("upstream calls %d, tenant spend %d, key spend %d; want 3, 600 and 600", calls.Load(), store.Value(tenantKey, testNow), store.Value(keyKey, testNow))
			}
		})
	}
}

func TestKeySessionBudget(t *testing.T) {
	store := limiter.NewMemory()
	e := newEnv(t, fixed(nil, 200, "application/json", anthropicReply), setup{
		key:    ", budgets: [{window: session, limit_usd: 0.0003}]",
		prices: testPrices,
		now:    fixedNow,
		store:  store,
	})
	send := func(session string) (response, string) {
		req := e.request(t.Context(), "/v1/messages", anthropicBody)
		req.Header.Set("X-Tollgate-Session", session)
		return e.do(req)
	}
	for _, s := range []string{"s1", "s1", "s2"} {
		if resp, body := send(s); resp.StatusCode != http.StatusOK {
			t.Fatalf("session %q: status %d, body %s", s, resp.StatusCode, body)
		}
	}
	resp, body := send("s1")
	want := `The session \"s1\" of the key \"laptop\" does not have sufficient budget for this request. The session budget of the key is 0.0003 USD, and the spend is 0.0004 USD.`
	if resp.StatusCode != http.StatusPaymentRequired || !strings.Contains(body, want) {
		t.Errorf("third request of s1: status %d, body %s", resp.StatusCode, body)
	}
	if got := store.Value(budget.KeySessionKey("personal", "laptop", "s2"), testNow); got != 200 {
		t.Errorf("key spend of s2 = %d, want 200", got)
	}
	if got := store.Value(budget.SessionKey("personal", "s1"), testNow); got != 0 {
		t.Errorf("the tenant has no session budget, but its session counter is %d", got)
	}
}

// TestNoKeyBudgetKeepsTenantCounters checks that a configuration without
// key budgets and alerts uses the same counters as before.
func TestNoKeyBudgetKeepsTenantCounters(t *testing.T) {
	store := limiter.NewMemory()
	e := newEnv(t, fixed(nil, 200, "application/json", anthropicReply), setup{
		tenant: "    budgets: [{window: month, limit_usd: 10}, {window: session, limit_usd: 1}]",
		prices: testPrices,
		now:    fixedNow,
		store:  store,
	})
	tp := e.srv.tenants["personal"]
	if len(tp.keys) != 0 || tp.alerts != nil || e.srv.alerts != nil {
		t.Errorf("key policies %v, alerts %v, sender %v; want none", tp.keys, tp.alerts, e.srv.alerts)
	}
	got, used := budget.Budgets(tp.owners("personal", "laptop"), "s1", testNow, budget.Estimate{Cost: 7})
	want := []string{budget.MonthKey("personal", testNow), budget.SessionKey("personal", "s1")}
	if len(got) != 2 || got[0].Key != want[0] || got[1].Key != want[1] || used[0].KeyID != "" || used[1].KeyID != "" {
		t.Errorf("budget counters = %+v, want %v", got, want)
	}
	req := e.request(t.Context(), "/v1/messages", anthropicBody)
	req.Header.Set("X-Tollgate-Session", "s1")
	if resp, body := e.do(req); resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d, body %s", resp.StatusCode, body)
	}
	if store.Value(want[0], testNow) != 200 || store.Value(want[1], testNow) != 200 || store.Value(budget.KeyMonthKey("personal", "laptop", testNow), testNow) != 0 {
		t.Error("the request did not use only the tenant counters")
	}
	if strings.Contains(e.logs.String(), "budget alert") {
		t.Errorf("a configuration without alerts wrote an alert:\n%s", e.logs.String())
	}
}

// hook is a test webhook that keeps the alerts that it receives.
type hook struct {
	srv  *httptest.Server
	mu   sync.Mutex
	got  []alert.Event
	bad  []string
	recv chan struct{}
}

func newHook(t *testing.T) *hook {
	h := &hook{recv: make(chan struct{}, 100)}
	h.srv = httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		defer h.mu.Unlock()
		ts, sig := r.Header.Get(alert.TimestampHeader), r.Header.Get(alert.SignatureHeader)
		var e alert.Event
		switch {
		case !alert.Verify([]byte(alertSecret), ts, body, sig):
			h.bad = append(h.bad, "signature does not verify: "+string(body))
		case json.Unmarshal(body, &e) != nil:
			h.bad = append(h.bad, "body is not an event: "+string(body))
		default:
			h.got = append(h.got, e)
		}
		h.recv <- struct{}{}
	}))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *hook) wait(t *testing.T, n int) []alert.Event {
	t.Helper()
	for range n {
		select {
		case <-h.recv:
		case <-time.After(5 * time.Second):
			t.Fatalf("the webhook got fewer than %d alerts", n)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, b := range h.bad {
		t.Error(b)
	}
	return append([]alert.Event(nil), h.got...)
}

func TestAlertsFireOncePerThreshold(t *testing.T) {
	h := newHook(t)
	e := newEnv(t, fixed(nil, 200, "application/json", anthropicReply), setup{
		tenant: fmt.Sprintf(`    budgets: [{window: month, limit_usd: 0.001}]
    alerts:
      at_ratios: [1, 0.2, 0.5]
      webhook: {url: %q, secret: env:ALERT_SECRET}`, h.srv.URL+"/hook"),
		prices: testPrices,
		now:    fixedNow,
	})
	// Each response costs 200 micro-USD of the 1,000. The spend after each
	// request is 200, 400, 600, 800 and 1,000. Then the budget refuses.
	var statuses []int
	for range 8 {
		resp, _ := e.post("/v1/messages", anthropicBody)
		statuses = append(statuses, resp.StatusCode)
	}
	if want := "[200 200 200 200 200 402 402 402]"; fmt.Sprint(statuses) != want {
		t.Fatalf("statuses = %v, want %s", statuses, want)
	}
	got := h.wait(t, 3)
	select {
	case <-h.recv:
		t.Error("the webhook got a fourth alert")
	case <-time.After(100 * time.Millisecond):
	}
	if len(got) != 3 {
		t.Fatalf("the webhook got %d alerts, want 3", len(got))
	}
	thresholds := map[float64]int64{}
	for _, a := range got {
		if a.TenantID != "personal" || a.KeyID != "" || a.Budget != "tenant" || a.Window != "month" || a.Period != "2026-11" || a.LimitMicroUSD != 1000 || a.Mode != "hard" || a.ID == "" {
			t.Errorf("alert = %+v", a)
		}
		thresholds[a.Threshold] = a.SpendMicroUSD
	}
	if want := map[float64]int64{0.2: 200, 0.5: 600, 1: 1000}; fmt.Sprint(thresholds) != fmt.Sprint(want) {
		t.Errorf("threshold and spend of the alerts = %v, want %v", thresholds, want)
	}
	if n := strings.Count(e.logs.String(), `"msg":"budget alert"`); n != 3 {
		t.Errorf("%d budget alert log lines, want 3:\n%s", n, e.logs.String())
	}
	if !strings.Contains(e.logs.String(), `"budget":"tenant","window":"month","period":"2026-11","mode":"hard","threshold":0.5,"limit_micro_usd":1000,"spend_micro_usd":600`) {
		t.Errorf("logs have no alert for 0.5:\n%s", e.logs.String())
	}
	wantMetrics := `
# HELP tollgate_budget_alerts_total Spend alerts that this copy fired, by tenant, key (empty for a tenant budget), budget window and threshold.
# TYPE tollgate_budget_alerts_total counter
tollgate_budget_alerts_total{key="",tenant="personal",threshold="0.2",window="month"} 1
tollgate_budget_alerts_total{key="",tenant="personal",threshold="0.5",window="month"} 1
tollgate_budget_alerts_total{key="",tenant="personal",threshold="1",window="month"} 1
# HELP tollgate_budget_limit_micro_usd Limit of each month budget in micro-USD. The key label is empty for a tenant budget.
# TYPE tollgate_budget_limit_micro_usd gauge
tollgate_budget_limit_micro_usd{key="",tenant="personal",window="month"} 1000
# HELP tollgate_budget_spend_micro_usd Spend of each month budget in micro-USD, with the open reservations, at the last request that this copy saw. The key label is empty for a tenant budget.
# TYPE tollgate_budget_spend_micro_usd gauge
tollgate_budget_spend_micro_usd{key="",tenant="personal",window="month"} 1000
`
	waitFor(t, func() bool {
		n, _ := testutil.GatherAndCount(e.srv.metrics.Gatherer(), "tollgate_alert_webhooks_total")
		return n == 1
	})
	wantMetrics += `# HELP tollgate_alert_webhooks_total Spend alerts for a webhook, by result: sent, failed or dropped.
# TYPE tollgate_alert_webhooks_total counter
tollgate_alert_webhooks_total{result="sent"} 3
`
	if err := testutil.GatherAndCompare(e.srv.metrics.Gatherer(), strings.NewReader(wantMetrics),
		"tollgate_budget_alerts_total", "tollgate_budget_limit_micro_usd", "tollgate_budget_spend_micro_usd", "tollgate_alert_webhooks_total"); err != nil {
		t.Error(err)
	}
}

func TestKeyAlerts(t *testing.T) {
	h := newHook(t)
	e := newEnv(t, fixed(nil, 200, "application/json", anthropicReply), setup{
		tenant: "    budgets: [{window: month, limit_usd: 10}]",
		key:    fmt.Sprintf(", budgets: [{window: month, limit_usd: 0.0004, mode: soft}], alerts: {at_ratios: [0.5, 1.5], webhook: {url: %q, secret: env:ALERT_SECRET}}", h.srv.URL),
		prices: testPrices,
		now:    fixedNow,
	})
	for range 3 {
		if resp, body := e.post("/v1/messages", anthropicBody); resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d, body %s", resp.StatusCode, body)
		}
	}
	// The soft key budget goes over its limit: 200, 400, then 600, which
	// is 1.5 of 400. The tenant has no alerts.
	got := h.wait(t, 2)
	for _, a := range got {
		if a.KeyID != "laptop" || a.Budget != "key" || a.Mode != "soft" || a.LimitMicroUSD != 400 || a.LimitUSD != "0.0004" {
			t.Errorf("alert = %+v", a)
		}
	}
	if len(got) != 2 || got[0].Threshold != 0.5 || got[0].SpendMicroUSD != 200 || got[1].Threshold != 1.5 || got[1].SpendMicroUSD != 600 {
		t.Errorf("alerts = %+v", got)
	}
	want := `
# HELP tollgate_budget_spend_micro_usd Spend of each month budget in micro-USD, with the open reservations, at the last request that this copy saw. The key label is empty for a tenant budget.
# TYPE tollgate_budget_spend_micro_usd gauge
tollgate_budget_spend_micro_usd{key="",tenant="personal",window="month"} 600
tollgate_budget_spend_micro_usd{key="laptop",tenant="personal",window="month"} 600
`
	if err := testutil.GatherAndCompare(e.srv.metrics.Gatherer(), strings.NewReader(want), "tollgate_budget_spend_micro_usd"); err != nil {
		t.Error(err)
	}
}

// TestRefusalFiresFullAlert checks that a hard budget that refuses a
// request fires the alert at 1, also when the spend is below the limit.
func TestRefusalFiresFullAlert(t *testing.T) {
	e := newEnv(t, fixed(nil, 200, "application/json", anthropicReply), setup{
		tenant: "    budgets: [{window: month, limit_usd: 0.0005}]\n    alerts: {at_ratios: [0.9, 1]}",
		prices: testPrices,
		now:    fixedNow,
	})
	if resp, body := e.post("/v1/messages", anthropicBody); resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d, body %s", resp.StatusCode, body)
	}
	// This request reserves 400 micro-USD of output: 200 + 400 > 500.
	big := strings.Replace(anthropicBody, `"max_tokens":10`, `"max_tokens":200`, 1)
	for range 2 {
		if resp, _ := e.post("/v1/messages", big); resp.StatusCode != http.StatusPaymentRequired {
			t.Fatalf("status %d, want 402", resp.StatusCode)
		}
	}
	waitFor(t, func() bool { return strings.Count(e.logs.String(), `"msg":"budget alert"`) == 2 })
	for _, r := range []string{"0.9", "1"} {
		if !strings.Contains(e.logs.String(), `"threshold":`+r+`,"limit_micro_usd":500,"spend_micro_usd":200`) {
			t.Errorf("no alert at %s with the spend 200:\n%s", r, e.logs.String())
		}
	}
}

func TestAlertWebhookFailureDoesNotAffectRequests(t *testing.T) {
	release := make(chan struct{})
	var hits atomic.Int64
	stuck := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		select {
		case <-release:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(stuck.Close)
	e := newEnv(t, fixed(nil, 200, "application/json", anthropicReply), setup{
		tenant: fmt.Sprintf("    budgets: [{window: month, limit_usd: 10, mode: soft}]\n    alerts: {at_ratios: [0.00001, 0.00002, 0.00003], webhook: {url: %q, secret: env:ALERT_SECRET}}", stuck.URL),
		prices: testPrices,
		now:    fixedNow,
	})
	// Cleanups run in the reverse order: the webhook returns before the
	// server closes the alert sender.
	t.Cleanup(func() { close(release) })
	start := time.Now()
	for i := range 3 {
		resp, body := e.post("/v1/messages", anthropicBody)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("request %d: status %d, body %s", i, resp.StatusCode, body)
		}
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("3 requests took %v while the webhook did not answer", d)
	}
	waitFor(t, func() bool { return hits.Load() == 3 })
	if n := strings.Count(e.logs.String(), `"msg":"budget alert"`); n != 3 {
		t.Errorf("%d alert log lines, want 3", n)
	}
}

// TestAlertFiresOnceAcrossCopies checks that three Tollgate copies that
// share one store fire each alert one time.
func TestAlertFiresOnceAcrossCopies(t *testing.T) {
	for name, newStore := range sharedStores(t) {
		t.Run(name, func(t *testing.T) {
			clk := newClock(randomMinute(t).Add(30 * time.Second))
			h := newHook(t)
			cs := copies(t, 3, fixed(nil, 200, "application/json", anthropicReply), setup{
				tenant: "    budgets: [{window: month, limit_usd: 0.01}]",
				key:    fmt.Sprintf(", budgets: [{window: month, limit_usd: 0.004}], alerts: {at_ratios: [0.25, 0.5], webhook: {url: %q, secret: env:ALERT_SECRET}}", h.srv.URL),
				prices: testPrices,
				store:  newStore(t),
				now:    clk.now,
			})
			var wg sync.WaitGroup
			for i := range 60 {
				wg.Go(func() { statusOf(t, cs[i%3], anthropicBody) })
			}
			wg.Wait()
			got := h.wait(t, 2)
			select {
			case <-h.recv:
				t.Error("the webhook got a third alert")
			case <-time.After(200 * time.Millisecond):
			}
			if len(got) != 2 || got[0].ID == got[1].ID {
				t.Errorf("alerts = %+v, want one at 0.25 and one at 0.5", got)
			}
			lines := 0
			for _, c := range cs {
				lines += strings.Count(c.logs.String(), `"msg":"budget alert"`)
			}
			if lines != 2 {
				t.Errorf("the copies wrote %d alert log lines, want 2", lines)
			}
		})
	}
}

// TestKeyBudgetCutoff checks that a stream stops when the hard month
// budget of its key has no money left, and that the error event names the
// key.
func TestKeyBudgetCutoff(t *testing.T) {
	var canceled atomic.Int64
	e := newEnv(t, longStream(2000, &canceled), setup{
		tenant: "    budgets: [{window: month, limit_usd: 10}]",
		key:    ", budgets: [{window: month, limit_usd: 0.0005}]",
		top:    "reservation: {output_tokens: 10}",
		prices: testPrices,
		now:    fixedNow,
	})
	body := `{"model":"claude-test","max_tokens":100000,"stream":true,"messages":[{"role":"user","content":"Write a long text."}]}`
	resp, out := e.post("/v1/messages", body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d, body %s", resp.StatusCode, out)
	}
	if !strings.Contains(out, "event: error\n") || !strings.Contains(out, `The month budget of the key \"laptop\" of the tenant \"personal\" is used. Tollgate stopped the response.`) {
		t.Errorf("the stream has no key budget error event:\n%s", out[max(len(out)-400, 0):])
	}
	waitFor(t, func() bool { return canceled.Load() == 1 })
}
