package server

import (
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/ykakade/tollgate/internal/budget"
	"github.com/ykakade/tollgate/internal/limiter"
	"github.com/ykakade/tollgate/internal/usage"
)

func TestRestartUsesAdmissionMonthInvariant(t *testing.T) {
	events := &capture{}
	before := limiter.NewMemory()
	// The request starts in the wall clock's current month. Advance the
	// admission clock through the next UTC month boundary.
	start := time.Now().UTC()
	now := time.Date(start.Year(), start.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	options := setup{
		tenant: "    budgets: [{window: month, limit_usd: 10}]",
		key:    ", budgets: [{window: month, limit_usd: 10}]",
		prices: testPrices,
		now:    func() time.Time { return now },
		store:  before,
		usage:  events,
	}
	up := fixed(nil, http.StatusOK, "application/json", anthropicReply)
	e := newEnv(t, up, options)
	if resp, body := e.post("/v1/messages", anthropicBody); resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}

	path := filepath.Join(t.TempDir(), "usage.jsonl")
	sink, err := usage.OpenJSONL(path)
	if err != nil {
		t.Fatal(err)
	}
	writeErr := sink.Write(t.Context(), events.all())
	closeErr := sink.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatalf("writing usage: %v, closing usage: %v", writeErr, closeErr)
	}
	spend, err := usage.ReadSpend(path, now, budget.SessionTTL)
	if err != nil {
		t.Fatal(err)
	}
	after := limiter.NewMemory()
	options.store, options.usage = after, nil
	restarted := newEnv(t, up, options)
	if err := restarted.srv.RestoreSpend(t.Context(), spend); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{budget.MonthKey("personal", now), budget.KeyMonthKey("personal", "laptop", now)} {
		want := before.Value(key, now)
		if want != 200 {
			t.Fatalf("live spend for %s = %d, want 200", key, want)
		}
		if got := after.Value(key, now); got != want {
			t.Errorf("replayed spend for %s = %d, live spend = %d", key, got, want)
		}
	}
}
