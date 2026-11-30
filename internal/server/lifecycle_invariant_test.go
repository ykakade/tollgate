package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ykakade/tollgate/internal/budget"
	"github.com/ykakade/tollgate/internal/limiter"
)

type settlementObserver struct {
	*limiter.Memory
	calls int
}

func (s *settlementObserver) Settle(ctx context.Context, st *limiter.Settlement) error {
	s.calls++
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.Memory.Settle(ctx, st)
}

type disconnectedWriter struct {
	*httptest.ResponseRecorder
	disconnect context.CancelFunc
}

func (w *disconnectedWriter) Write([]byte) (int, error) {
	w.disconnect()
	return 0, context.Canceled
}

func TestOneSettlementPerAdmittedRequestInvariant(t *testing.T) {
	const streamRequest = `{"model":"claude-test","max_tokens":10,"stream":true,"messages":[{"role":"user","content":"hi"}]}`
	const start = "event: message_start\n" +
		`data: {"message":{"usage":{"input_tokens":3}}}` + "\n\n"
	for _, tc := range []struct {
		name, body string
		upstream   http.Handler
		disconnect bool
	}{
		{"success", anthropicBody, fixed(nil, 200, "application/json", anthropicReply), false},
		{"provider error", anthropicBody, fixed(nil, 400, "application/json", `{"type":"error"}`), false},
		{"upstream timeout before first byte", streamRequest, stallAfter("", nil), false},
		{"early stop after input usage", streamRequest, stallAfter(start, nil), false},
		{"downstream disconnect", streamRequest, fixed(nil, 200, "text/event-stream", anthropicStream), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &settlementObserver{Memory: limiter.NewMemory()}
			events := &capture{}
			e := newEnv(t, tc.upstream, setup{
				tenant:   "    budgets: [{window: month, limit_usd: 10}]",
				prices:   testPrices,
				now:      fixedNow,
				store:    store,
				usage:    events,
				timeouts: "{connect: 1s, first_token: 200ms, idle: 200ms, total: 5s}",
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			rec := httptest.NewRecorder()
			var w http.ResponseWriter = rec
			if tc.disconnect {
				w = &disconnectedWriter{rec, cancel}
			}
			e.srv.Handler().ServeHTTP(w, e.request(ctx, "/v1/messages", tc.body))
			if store.calls != 1 {
				t.Errorf("Settle calls = %d, want 1", store.calls)
			}
			event := waitEvents(t, events, 1)[0]
			if spend := store.Value(budget.MonthKey("personal", testNow), testNow); spend != event.CostMicroUSD {
				t.Errorf("store spend = %d, emitted charge = %d", spend, event.CostMicroUSD)
			}
		})
	}
}
