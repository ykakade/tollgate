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
