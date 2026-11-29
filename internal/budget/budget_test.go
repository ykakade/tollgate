package budget

import (
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/ykakade/tollgate/internal/config"
	"github.com/ykakade/tollgate/internal/limiter"
	"github.com/ykakade/tollgate/internal/pricing"
	"github.com/ykakade/tollgate/internal/provider"
)

var now = time.Date(2026, 10, 24, 15, 30, 0, 0, time.UTC)

func TestKeys(t *testing.T) {
	for _, tt := range []struct{ got, want string }{
		{RequestsKey("personal"), "tg:rl:req:{personal}"},
		{TokensKey("personal"), "tg:rl:tok:{personal}"},
		{MonthKey("personal", now), "tg:bud:{personal}:month:2026-10"},
		// The month is the month in UTC.
		{MonthKey("personal", time.Date(2026, 11, 1, 0, 30, 0, 0, time.FixedZone("x", 3600))), "tg:bud:{personal}:month:2026-10"},
		{SessionKey("personal", "task-1"), "tg:bud:sess:{personal}:task-1"},
	} {
		if tt.got != tt.want {
			t.Errorf("key = %q, want %q", tt.got, tt.want)
		}
	}
}

func TestMonthTTL(t *testing.T) {
	// To 2026-11-01 00:00 UTC, then 7 days.
	want := 7*24*time.Hour + 8*time.Hour + 30*time.Minute + 7*24*time.Hour
	if got := MonthTTL(now); got != want {
		t.Errorf("MonthTTL() = %v, want %v", got, want)
	}
	dec := time.Date(2026, 12, 31, 23, 0, 0, 0, time.UTC)
	if got := MonthTTL(dec); got != time.Hour+7*24*time.Hour {
		t.Errorf("MonthTTL() in December = %v", got)
	}
}

func TestValidSession(t *testing.T) {
	for _, s := range []string{"a", "task-1", "repo/branch:42", strings.Repeat("x", 128)} {
		if !ValidSession(s) {
			t.Errorf("ValidSession(%q) = false", s)
		}
	}
	for _, s := range []string{"", "a b", "tab\t", "é", strings.Repeat("x", 129)} {
		if ValidSession(s) {
			t.Errorf("ValidSession(%q) = true", s)
		}
	}
}

func TestRates(t *testing.T) {
	l := config.Limits{RequestsPerMinute: 10, TokensPerMinute: 1000}
	want := []limiter.Rate{
		{Key: "tg:rl:req:{p}", Limit: 10, Cost: 1},
		{Key: "tg:rl:tok:{p}", Limit: 1000, Cost: 77},
	}
	if diff := cmp.Diff(want, Rates("p", l, 77, true)); diff != "" {
		t.Errorf("Rates() differs (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(want[:1], Rates("p", l, 77, false)); diff != "" {
		t.Errorf("Rates() of a request without tokens differs (-want +got):\n%s", diff)
	}
	if got := Rates("p", config.Limits{}, 77, true); got != nil {
		t.Errorf("Rates() with no limits = %v", got)
	}
}

func TestBudgets(t *testing.T) {
	cb := []config.Budget{
		{Window: config.WindowMonth, LimitUSD: 50_000_000, Mode: config.ModeHard},
		{Window: config.WindowSession, LimitUSD: 5_000_000, Mode: config.ModeSoft},
	}
	tenant := []Owner{{Tenant: "p", Budgets: cb}}
	est := Estimate{Cost: 123, Discount: 100}
	got, used := Budgets(tenant, "s1", now, est)
	want := []limiter.Budget{
		{Key: "tg:bud:{p}:month:2026-10", Limit: 50_000_000, Amount: 123, Discount: 100, Hard: true, TTL: MonthTTL(now)},
		{Key: "tg:bud:sess:{p}:s1", Limit: 5_000_000, Amount: 123, Discount: 100, TTL: SessionTTL},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Budgets() differs (-want +got):\n%s", diff)
	}
	wantUsed := []Use{{Budget: cb[0], Period: "2026-10"}, {Budget: cb[1], Period: "s1"}}
	if diff := cmp.Diff(wantUsed, used); diff != "" {
		t.Errorf("used budgets differ (-want +got):\n%s", diff)
	}
	got, used = Budgets(tenant, "", now, est)
	if len(got) != 1 || len(used) != 1 || used[0].Window != config.WindowMonth {
		t.Errorf("Budgets() without a session = %v, %v; want the month budget only", got, used)
	}
}

func TestKeyBudgets(t *testing.T) {
	month := config.Budget{Window: config.WindowMonth, LimitUSD: 50_000_000, Mode: config.ModeHard}
	keyMonth := config.Budget{Window: config.WindowMonth, LimitUSD: 10_000_000, Mode: config.ModeHard}
	keySession := config.Budget{Window: config.WindowSession, LimitUSD: 1_000_000, Mode: config.ModeSoft}
	got, used := Budgets([]Owner{
		{Tenant: "p", Budgets: []config.Budget{month}},
		{Tenant: "p", KeyID: "laptop", Budgets: []config.Budget{keyMonth, keySession}},
	}, "s1", now, Estimate{Cost: 9})
	want := []limiter.Budget{
		{Key: "tg:bud:{p}:month:2026-10", Limit: 50_000_000, Amount: 9, Hard: true, TTL: MonthTTL(now)},
		{Key: "tg:bud:{p}:key:laptop:month:2026-10", Limit: 10_000_000, Amount: 9, Hard: true, TTL: MonthTTL(now)},
		{Key: "tg:bud:keysess:{p}:laptop:s1", Limit: 1_000_000, Amount: 9, TTL: SessionTTL},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Budgets() differs (-want +got):\n%s", diff)
	}
	if used[0].Owner() != OwnerTenant || used[1].Owner() != OwnerKey || used[2].KeyID != "laptop" || used[2].Period != "s1" {
		t.Errorf("used budgets = %+v", used)
	}
	if KeyMonthKey("p", "laptop", now) == MonthKey("p", now) || KeySessionKey("p", "laptop", "s1") == SessionKey("p", "laptop:s1") {
		t.Error("a key budget counter has the key of a tenant budget counter")
	}
}

func TestAlertKey(t *testing.T) {
	if got := AlertKey(MonthKey("p", now), 0.8); got != "tg:alert:tg:bud:{p}:month:2026-10:0.8" {
		t.Errorf("AlertKey() = %q", got)
	}
	if AlertKey("k", 1) == AlertKey("k", 0.1) {
		t.Error("two ratios have the same alert key")
	}
}

func TestEstimateAndCharge(t *testing.T) {
	price := &pricing.Entry{Prices: pricing.Prices{Input: 2_000_000, Output: 10_000_000}}
	for _, tt := range []struct {
		name               string
		maxTokens, reserve int64
		wantOut, wantCost  int64
	}{
		{"max_tokens below the cap", 100, 4096, 100, 2000 + 1000},
		{"max_tokens above the cap", 64000, 4096, 4096, 2000 + 40960},
		{"no max_tokens", 0, 4096, 4096, 2000 + 40960},
	} {
		e := NewEstimate(price, 1000, tt.maxTokens, tt.reserve)
		if e.InputTokens != 1000 || e.OutputTokens != tt.wantOut || e.Cost != tt.wantCost || e.Tokens() != 1000+tt.wantOut {
			t.Errorf("%s: NewEstimate() = %+v, want output %d, cost %d", tt.name, e, tt.wantOut, tt.wantCost)
		}
	}
	if e := NewEstimate(nil, 1000, 10, 4096); e.Cost != 0 || e.Tokens() != 1010 {
		t.Errorf("NewEstimate() with no price = %+v", e)
	}

	u := provider.Usage{InputTokens: 10, OutputTokens: 10}
	// The estimate reserves 5,000 micro-USD: 2,000 of input and 3,000 of
	// output (300 tokens).
	est := Estimate{InputTokens: 1000, OutputTokens: 300, Cost: 5000}
	if got := Charge(price, u, Complete, est, 0); got != 120 {
		t.Errorf("Charge() of reported usage = %d, want 120", got)
	}
	if got := Charge(price, u, Estimated, est, 0); got != 5000 {
		t.Errorf("Charge() of estimated usage = %d, want the reservation 5000", got)
	}
	if got := Charge(price, provider.Usage{InputTokens: 10_000}, Estimated, est, 0); got != 20000 {
		t.Errorf("Charge() of a large estimate = %d, want 20000", got)
	}
	if got := Charge(nil, u, Complete, est, 0); got != 0 {
		t.Errorf("Charge() with no price = %d", got)
	}
}

func TestChargeInputOnly(t *testing.T) {
	price := &pricing.Entry{Prices: pricing.Prices{Input: 2_000_000, Output: 10_000_000, CacheRead: 200_000, CacheWrite: 2_500_000}}
	// A reservation at the full input price: 150,000 input tokens and
	// 4,096 output tokens.
	est := NewEstimate(price, 150_000, 32_000, 4096)
	// The message_start event of a stream that stopped early: the cache
	// read most of the prompt.
	u := provider.Usage{InputTokens: 20, CacheReadTokens: 149_900, CacheWriteTokens: 100, OutputTokens: 1}
	want := price.Cost(provider.Usage{InputTokens: 20, CacheReadTokens: 149_900, CacheWriteTokens: 100, OutputTokens: 4096})
	if got := Charge(price, u, InputOnly, est, 0); got != want {
		t.Errorf("Charge() of an early stop = %d, want %d: the exact input and the reserved output", got, want)
	}
	if want >= est.Cost/4 {
		t.Errorf("the charge %d is not much below the reservation %d", want, est.Cost)
	}
	// More output than the reservation: the received output.
	u.OutputTokens = 10_000
	want = price.Cost(u)
	if got := Charge(price, u, InputOnly, est, 0); got != want {
		t.Errorf("Charge() with more output than reserved = %d, want %d", got, want)
	}
	// The cache ratio does not change an exact input.
	if got := Charge(price, u, InputOnly, est, 1000); got != want {
		t.Errorf("Charge() at ratio 1000 = %d, want %d", got, want)
	}
}

func TestEstimateCacheRatio(t *testing.T) {
	price := &pricing.Entry{Prices: pricing.Prices{Input: 2_000_000, Output: 10_000_000, CacheRead: 200_000}}
	// 10,000 input tokens: 20,000 uncached or 2,000 as cache reads; 1,000
	// output tokens: 10,000.
	e := NewEstimate(price, 10_000, 1000, 4096)
	if e.Cost != 30_000 || e.Discount != 18_000 {
		t.Fatalf("NewEstimate() = %+v, want cost 30000 and discount 18000", e)
	}
	for ratio, want := range map[int64]int64{0: 30_000, 500: 21_000, 1000: 12_000, 2000: 12_000, -1: 30_000} {
		if got := e.At(ratio); got != want {
			t.Errorf("At(%d) = %d, want %d", ratio, got, want)
		}
	}
	if got := e.Split(900); got != (provider.Usage{InputTokens: 1000, CacheReadTokens: 9000}) {
		t.Errorf("Split(900) = %+v", got)
	}
	// The cost of the split usage is the reservation at the same ratio,
	// with the output.
	u := e.Split(900)
	u.OutputTokens = e.OutputTokens
	if got := price.Cost(u); got != e.At(900) {
		t.Errorf("cost of Split(900) = %d, want At(900) = %d", got, e.At(900))
	}
	// No price: no cost and no discount.
	if e := NewEstimate(nil, 10_000, 1000, 4096); e.Cost != 0 || e.Discount != 0 || e.At(1000) != 0 {
		t.Errorf("NewEstimate() with no price = %+v", e)
	}
	// A price with no cache_read price makes cache reads free.
	free := &pricing.Entry{Prices: pricing.Prices{Input: 2_000_000, Output: 10_000_000}}
	if e := NewEstimate(free, 10_000, 1000, 4096); e.Discount != 20_000 {
		t.Errorf("discount with free cache reads = %d, want 20000", e.Discount)
	}
}

func TestCover(t *testing.T) {
	// a is expensive with a cheap cache, b is cheaper without a cache
	// price, c is cheap.
	a := Estimate{InputTokens: 100, OutputTokens: 10, Cost: 1000, Discount: 900}
	b := Estimate{InputTokens: 100, OutputTokens: 10, Cost: 600, Discount: 0}
	c := Estimate{InputTokens: 100, OutputTokens: 10, Cost: 300, Discount: 200}
	got := Cover([]Estimate{b, a, c})
	if got.Cost != 1000 || got.Discount != 400 || got.InputTokens != 100 || got.OutputTokens != 10 {
		t.Fatalf("Cover() = %+v, want cost 1000 and discount 400", got)
	}
	for ratio := int64(0); ratio <= 1000; ratio += 50 {
		for _, e := range []Estimate{a, b, c} {
			if got.At(ratio) < e.At(ratio) {
				t.Errorf("at ratio %d, the cover reserves %d, less than %d of %+v", ratio, got.At(ratio), e.At(ratio), e)
			}
		}
	}
	if got := Cover([]Estimate{a}); got != a {
		t.Errorf("Cover() of one estimate = %+v, want %+v", got, a)
	}
}

func TestCacheRatioOfUsage(t *testing.T) {
	for _, tt := range []struct {
		u    provider.Usage
		want int64
		ok   bool
	}{
		{provider.Usage{InputTokens: 10, CacheReadTokens: 990, OutputTokens: 50}, 990, true},
		{provider.Usage{InputTokens: 100, CacheWriteTokens: 900}, 0, true},
		{provider.Usage{CacheReadTokens: 500, CacheWriteTokens: 500}, 500, true},
		{provider.Usage{OutputTokens: 5}, 0, false},
		{provider.Usage{}, 0, false},
	} {
		got, ok := CacheRatio(tt.u)
		if got != tt.want || ok != tt.ok {
			t.Errorf("CacheRatio(%+v) = %d, %v; want %d, %v", tt.u, got, ok, tt.want, tt.ok)
		}
	}
}
