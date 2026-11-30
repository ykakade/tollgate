package budget

import (
	"testing"
	"time"

	"github.com/ykakade/tollgate/internal/config"
	"github.com/ykakade/tollgate/internal/pricing"
	"github.com/ykakade/tollgate/internal/provider"
)

func TestMonthRolloverInvariant(t *testing.T) {
	owners := []Owner{
		{Tenant: "team", Budgets: []config.Budget{{Window: config.WindowMonth}, {Window: config.WindowSession}}},
		{Tenant: "team", KeyID: "key", Budgets: []config.Budget{{Window: config.WindowMonth}, {Window: config.WindowSession}}},
	}
	for _, name := range []string{"UTC", "America/New_York", "Europe/Berlin", "Pacific/Auckland", "Asia/Kathmandu"} {
		zone, err := time.LoadLocation(name)
		if err != nil {
			t.Fatal(err)
		}
		// Cover a leap year and a non-leap year. Step across each UTC
		// boundary in hours, including the instants just before and at it.
		for month := 1; month <= 24; month++ {
			boundary := time.Date(2024, time.Month(month), 1, 0, 0, 0, 0, time.UTC)
			prior := boundary.Add(-time.Nanosecond)
			next := boundary.AddDate(0, 1, 0)
			for offset := -24 * time.Hour; offset <= 24*time.Hour; offset += time.Hour {
				for _, ns := range []time.Duration{-time.Nanosecond, 0} {
					at := boundary.Add(offset + ns).In(zone)
					wantMonth, end := boundary.Format("2006-01"), next
					if at.Before(boundary) {
						wantMonth, end = prior.Format("2006-01"), boundary
					}
					counters, uses := Budgets(owners, "session", at, Estimate{})
					for _, i := range []int{0, 2} {
						if got := at.Add(counters[i].TTL); uses[i].Period != wantMonth || !got.Equal(end.Add(7*24*time.Hour)) {
							t.Fatalf("%s at %v: period %q, expiry %v", name, at, uses[i].Period, got)
						}
					}
					for _, i := range []int{1, 3} {
						if uses[i].Period != "session" || !at.Add(counters[i].TTL).Equal(at.Add(24*time.Hour)) {
							t.Fatalf("%s at %v: session counter %+v", name, at, counters[i])
						}
					}
				}
			}
		}
	}
}

func TestChargeRulesInvariant(t *testing.T) {
	const unit = 1_000_000
	price := &pricing.Entry{Prices: pricing.Prices{Input: 3 * unit, Output: 5 * unit, CacheRead: unit, CacheWrite: 4 * unit, CacheWrite1h: 7 * unit}}
	for input := int64(0); input <= 3; input++ {
		for read := int64(0); read <= 3; read++ {
			for write := int64(0); write <= 3; write++ {
				for hour := int64(0); hour <= write; hour++ {
					for output := int64(0); output <= 4; output++ {
						for reserve := int64(0); reserve <= 4; reserve++ {
							u := provider.Usage{InputTokens: input, CacheReadTokens: read, CacheWriteTokens: write, CacheWrite1hTokens: hour, OutputTokens: output}
							est := NewEstimate(price, 4, 0, reserve)
							base := 3*input + read + 4*(write-hour) + 7*hour
							for _, ratio := range []int64{0, 500, 1000} {
								reservation := 12 + 5*reserve - 8*ratio/1000
								want := map[Report]int64{
									Complete:  base + 5*output,
									InputOnly: base + 5*max(output, reserve),
									Estimated: max(base+5*output, reservation),
								}
								for report, cost := range want {
									if got := Charge(price, u, report, est, ratio); got != cost {
										t.Fatalf("usage %+v, reserve %d, ratio %d, report %d: charge = %d, want %d", u, reserve, ratio, report, got, cost)
									}
								}
							}
						}
					}
				}
			}
		}
	}
}

func TestReservationCoversTargetsInvariant(t *testing.T) {
	var estimates []Estimate
	for full := int64(0); full <= 8; full++ {
		for cached := int64(0); cached <= full; cached++ {
			estimates = append(estimates, Estimate{Cost: full, Discount: full - cached})
		}
	}
	for _, a := range estimates {
		for _, b := range estimates {
			cover := Cover([]Estimate{a, b})
			for ratio := int64(0); ratio <= 1000; ratio++ {
				if got, want := cover.At(ratio), max(a.At(ratio), b.At(ratio)); got < want {
					t.Fatalf("targets %+v and %+v, ratio %d: cover %d < %d", a, b, ratio, got, want)
				}
			}
		}
	}
}
