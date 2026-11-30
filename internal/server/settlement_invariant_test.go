package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ykakade/tollgate/internal/budget"
	"github.com/ykakade/tollgate/internal/limiter"
)

type settlementPanicWriter struct {
	*httptest.ResponseRecorder
	pending func() bool
}

func (w *settlementPanicWriter) Header() http.Header {
	if w.pending() {
		panic("after reservation")
	}
	return w.ResponseRecorder.Header()
}

func TestPanicAfterAdmissionReleasesBudgetInvariant(t *testing.T) {
	store := limiter.NewMemory()
	e := newEnv(t, http.NotFoundHandler(), setup{
		tenant: "    budgets: [{window: month, limit_usd: 10}]\n    limits: {requests_per_minute: 10}",
		prices: testPrices,
		now:    fixedNow,
		store:  store,
	})
	key := budget.MonthKey("personal", testNow)
	w := &settlementPanicWriter{
		ResponseRecorder: httptest.NewRecorder(),
		pending:          func() bool { return store.Value(key, testNow) > 0 },
	}
	req := e.request(t.Context(), "/v1/messages", anthropicBody)
	func() {
		defer func() {
			if got := recover(); got != "after reservation" {
				t.Errorf("handler panic = %v, want a panic with a reservation pending", got)
			}
		}()
		e.srv.Handler().ServeHTTP(w, req)
	}()
	if got := store.Value(key, testNow); got != 0 {
		t.Errorf("spend after panic = %d, want 0", got)
	}
}

func TestInputOnlyStreamChargeAtEOFInvariant(t *testing.T) {
	stream := "event: message_start\n" +
		`data: {"type":"message_start","message":{"usage":{"input_tokens":3,"cache_read_input_tokens":40,"output_tokens":1}}}` + "\n\n"
	body := `{"model":"claude-cached","max_tokens":10,"stream":true,"messages":[{"role":"user","content":"hi"}]}`
	store := limiter.NewMemory()
	events := &capture{}
	e := newEnv(t, fixed(nil, http.StatusOK, "text/event-stream", stream), setup{
		extraRoutes: cachedRoute,
		models:      "[claude-cached]",
		tenant:      "    budgets: [{window: month, limit_usd: 10}]",
		prices:      testPrices,
		now:         fixedNow,
		store:       store,
		usage:       events,
	})
	if resp, got := e.post("/v1/messages", body); resp.StatusCode != http.StatusOK || got != stream {
		t.Fatalf("status %d, body %q", resp.StatusCode, got)
	}
	const want = 3 + 4 + 2*10 // Exact input and cache reads, plus reserved output.
	if got := store.Value(budget.MonthKey("personal", testNow), testNow); got != want {
		t.Errorf("settled spend = %d, want %d", got, want)
	}
	if resp, _ := e.post("/v1/messages", body); resp.Header.Get("X-Tollgate-Cache") != "miss" {
		t.Errorf("second request cache = %q, want miss for a truncated stream", resp.Header.Get("X-Tollgate-Cache"))
	}
	if got := waitEvents(t, events, 2)[0]; got.CostMicroUSD != want || got.InputTokens != 3 || got.OutputTokens != 1 {
		t.Errorf("usage = %+v, want charge %d with the reported tokens", got, want)
	}
}
