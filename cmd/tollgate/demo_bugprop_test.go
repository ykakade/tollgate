package main

import (
	"math/rand/v2"
	"net/http"
	"testing"
	"time"

	"github.com/ykakade/tollgate"
	"github.com/ykakade/tollgate/internal/pricing"
	"github.com/ykakade/tollgate/internal/provider"
)

// TestDemoEventsForAnyStart checks, for random demo start times, that the
// synthetic history has no event at or after the start of the demo, and
// that each successful event costs the price of its usage in the price
// table of the binary. a788fd4 fixed both bugs in the script that made the
// history before: sessions that started near the end of the history wrote
// events after the start, and the claude-haiku-5-5 prices were 10 times
// the prices in pricing.yaml. TestDemoEvents checks one start time.
func TestDemoEventsForAnyStart(t *testing.T) {
	prices, err := demoPrices()
	if err != nil {
		t.Fatal(err)
	}
	table, errs := pricing.Parse(tollgate.PriceTable())
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	r := rand.New(rand.NewPCG(0xa788fd4, 1))
	starts := []time.Time{
		time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 31, 23, 59, 59, 999_999_999, time.UTC),
		time.Date(2027, 3, 28, 1, 30, 0, 0, time.FixedZone("CET", 3600)),
	}
	for range 12 {
		starts = append(starts, time.Unix(1_700_000_000+r.Int64N(400_000_000), r.Int64N(1e9)))
	}
	for _, now := range starts {
		events := demoEvents(now, prices)
		haiku := 0
		for _, e := range events {
			if !e.TS.Before(now) || e.TS.Before(now.Add(-demoHistory)) {
				t.Fatalf("start %v: event %s at %v is outside the history", now, e.RequestID, e.TS)
			}
			if e.Status != http.StatusOK {
				continue
			}
			if e.RouteModel == demoHaiku {
				haiku++
			}
			u := provider.Usage{InputTokens: e.InputTokens, OutputTokens: e.OutputTokens, CacheReadTokens: e.CacheReadTokens, CacheWriteTokens: e.CacheWriteTokens}
			price := table.Find("", "anthropic", e.RouteModel, time.Unix(1<<40, 0))
			if price == nil {
				t.Fatalf("start %v: no embedded price for %s", now, e.RouteModel)
			}
			if want := price.Cost(u); e.CostMicroUSD != want || want <= 0 {
				t.Fatalf("start %v: event %s of %s costs %d, want %d from the price table", now, e.RequestID, e.RouteModel, e.CostMicroUSD, want)
			}
		}
		if len(events) < 1000 || haiku == 0 {
			t.Fatalf("start %v: %d events, %d of %s; want a week of traffic with both models", now, len(events), haiku, demoHaiku)
		}
	}
}
