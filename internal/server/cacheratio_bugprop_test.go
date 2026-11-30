package server

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ykakade/tollgate/internal/budget"
	"github.com/ykakade/tollgate/internal/config"
	"github.com/ykakade/tollgate/internal/preflight"
	"github.com/ykakade/tollgate/internal/pricing"
	"github.com/ykakade/tollgate/internal/provider"
)

// bugpropMicroUSD returns the micro-USD of a USD string such as "1.5".
func bugpropMicroUSD(t *testing.T, s string) int64 {
	t.Helper()
	whole, frac, _ := strings.Cut(s, ".")
	if len(frac) > 6 {
		t.Fatalf("bad USD %q", s)
	}
	w, err1 := strconv.ParseInt(whole, 10, 64)
	f, err2 := strconv.ParseInt((frac + "000000")[:6], 10, 64)
	if err1 != nil || err2 != nil {
		t.Fatalf("bad USD %q", s)
	}
	return w*1_000_000 + f
}

// TestReservationUsesSessionCacheRatio checks, for random prompts, cache
// usage and output limits, that a hard session budget admits the next turn
// of a session when the budget has the money for that turn at the cache
// ratio of the previous turn, and that the turn reserves no more than that.
// Before 0e8a7d5, each reservation priced the whole input estimate at the
// input price, so a session with most of its money left refused warm turns
// with status 402.
func TestReservationUsesSessionCacheRatio(t *testing.T) {
	// The prices of testPrices for claude-upstream.
	price := &pricing.Entry{Prices: pricing.Prices{Input: 1_000_000, Output: 2_000_000, CacheRead: 100_000, CacheWrite: 1_250_000}}
	type turn struct {
		textLen                 int
		maxTokens               int64
		input, read, write, out int64
	}
	// The first case has the numbers of TestCacheAwareReservation.
	cases := []turn{
		{textLen: 4000, maxTokens: 10, input: 10, read: 990, out: 5},
		{textLen: 4000, maxTokens: 10, input: 1000, out: 5},
		{textLen: 4000, maxTokens: 10, read: 1000, out: 5},
	}
	r := rand.New(rand.NewPCG(0x0e8a7d5, 1))
	for range 40 {
		tc := turn{textLen: 1000 + r.IntN(300_000), maxTokens: int64(1 + r.IntN(8000))}
		tc.read = int64(r.IntN(200_000))
		tc.input = int64(1 + r.IntN(3000))
		tc.write = int64(r.IntN(3000))
		tc.out = int64(1 + r.IntN(int(min(tc.maxTokens, 2000))))
		cases = append(cases, tc)
	}
	checked := 0
	for i, tc := range cases {
		reply := fmt.Sprintf(`{"id":"m","type":"message","role":"assistant","content":[],"usage":{"input_tokens":%d,"cache_read_input_tokens":%d,"cache_creation_input_tokens":%d,"output_tokens":%d}}`,
			tc.input, tc.read, tc.write, tc.out)
		// The first turn is small, so that its reservation fits. Its reply
		// sets the cache ratio of the session.
		warm := `{"model":"claude-test","max_tokens":1,"messages":[{"role":"user","content":"hi"}]}`
		body := fmt.Sprintf(`{"model":"claude-test","max_tokens":%d,"messages":[{"role":"user","content":"%s"}]}`, tc.maxTokens, strings.Repeat("x", tc.textLen))
		upBody := strings.Replace(body, "claude-test", "claude-upstream", 1)

		first := price.Cost(provider.Usage{InputTokens: tc.input, CacheReadTokens: tc.read, CacheWriteTokens: tc.write, OutputTokens: tc.out})
		est := budget.NewEstimate(price, preflight.EstimateInputTokens(len(upBody)), tc.maxTokens, config.DefaultReserveOutputTokens)
		ratio := tc.read * 1000 / (tc.input + tc.read + tc.write)
		// The reservation is the full estimate less the cache discount
		// prorated by the previous turn's read ratio (ADR 0038).
		allCached := price.Cost(provider.Usage{CacheReadTokens: est.InputTokens, OutputTokens: est.OutputTokens})
		atRatio := est.Cost - (est.Cost-allCached)*ratio/1000
		limit := first + atRatio
		warmEst := budget.NewEstimate(price, preflight.EstimateInputTokens(len(warm)), 1, config.DefaultReserveOutputTokens)
		if warmEst.Cost > limit {
			continue
		}
		checked++

		e := newEnv(t, fixed(nil, http.StatusOK, "application/json", reply), setup{
			tenant: fmt.Sprintf("    budgets: [{window: session, limit_usd: %s}]", config.USD(limit)),
			prices: testPrices,
			now:    fixedNow,
		})
		session := fmt.Sprintf("s%d", i)
		if resp, got := e.postSession("/v1/messages", session, warm); resp.StatusCode != http.StatusOK {
			t.Fatalf("case %+v: first turn: status %d, body %s", tc, resp.StatusCode, got)
		}
		resp, got := e.postSession("/v1/messages", session, body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("case %+v: the second turn reserves at most %d micro-USD at the cache ratio %d‰ and the session has %d left: status %d, body %s; want 200 (the full price reservation is %d)",
				tc, atRatio, ratio, limit-first, resp.StatusCode, got, est.Cost)
		}
		reserved := limit - first - bugpropMicroUSD(t, resp.Header.Get("X-Tollgate-Session-Remaining-Usd"))
		if reserved != atRatio {
			t.Fatalf("case %+v: the second turn reserved %d micro-USD, want %d (cache ratio %d‰)", tc, reserved, atRatio, ratio)
		}
	}
	if checked < len(cases)/2 {
		t.Fatalf("only %d of %d cases ran", checked, len(cases))
	}
}

// TestParallelWarmTurnsFitSessionBudget checks, for random parallel turn
// counts, that a hard session budget with the money for n warm turns at
// the cache ratio of the session admits n parallel turns. Before 0e8a7d5,
// each turn reserved its whole input at the input price, so the budget
// refused most of them.
func TestParallelWarmTurnsFitSessionBudget(t *testing.T) {
	price := &pricing.Entry{Prices: pricing.Prices{Input: 1_000_000, Output: 2_000_000, CacheRead: 100_000, CacheWrite: 1_250_000}}
	r := rand.New(rand.NewPCG(0x0e8a7d5, 2))
	for range 6 {
		parallel := 2 + r.IntN(6)
		textLen := 40_000 + r.IntN(200_000)
		body := fmt.Sprintf(`{"model":"claude-test","max_tokens":100,"messages":[{"role":"user","content":"%s"}]}`, strings.Repeat("x", textLen))
		upBody := strings.Replace(body, "claude-test", "claude-upstream", 1)
		est := budget.NewEstimate(price, preflight.EstimateInputTokens(len(upBody)), 100, config.DefaultReserveOutputTokens)
		// The replies read 99% of the prompt from the cache.
		read := est.InputTokens * 99 / 100
		reply := fmt.Sprintf(`{"id":"m","type":"message","role":"assistant","content":[],"usage":{"input_tokens":%d,"cache_read_input_tokens":%d,"output_tokens":10}}`, est.InputTokens-read, read)
		first := price.Cost(provider.Usage{InputTokens: est.InputTokens - read, CacheReadTokens: read, OutputTokens: 10})
		ratio := read * 1000 / est.InputTokens
		split := est.InputTokens * ratio / 1000
		atRatio := price.Cost(provider.Usage{InputTokens: est.InputTokens - split, CacheReadTokens: split, OutputTokens: est.OutputTokens}) + 2
		// The first turn must fit at the full price.
		limit := max(first+int64(parallel)*atRatio, est.Cost)

		release := make(chan struct{})
		releaseTurns := sync.OnceFunc(func() { close(release) })
		var calls, open atomic.Int64
		up := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if calls.Add(1) > 1 {
				open.Add(1)
				<-release
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(reply))
		})
		e := newEnv(t, up, setup{
			tenant: fmt.Sprintf("    budgets: [{window: session, limit_usd: %s}]", config.USD(limit)),
			prices: testPrices,
			now:    fixedNow,
		})
		t.Cleanup(releaseTurns)
		if resp, got := e.postSession("/v1/messages", "agent", body); resp.StatusCode != http.StatusOK {
			t.Fatalf("first turn: status %d, body %s", resp.StatusCode, got)
		}
		type result struct {
			status int
			err    error
		}
		done := make(chan result, parallel)
		for range parallel {
			go func() {
				req := e.request(t.Context(), "/v1/messages", body)
				req.Header.Set("X-Tollgate-Session", "agent")
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					done <- result{err: err}
					return
				}
				_ = resp.Body.Close()
				done <- result{status: resp.StatusCode}
			}()
		}
		// Hold admitted requests at the upstream until every turn is
		// either in flight or has returned, so reservations overlap.
		waitFor(t, func() bool { return open.Load()+int64(len(done)) >= int64(parallel) })
		releaseTurns()
		refused := 0
		for range parallel {
			got := <-done
			if got.status == http.StatusPaymentRequired {
				refused++
			} else if got.status != http.StatusOK {
				t.Errorf("warm turn: status %d, error %v; want 200", got.status, got.err)
			}
		}
		if refused != 0 {
			t.Fatalf("%d parallel warm turns of %d micro-USD each at the cache ratio, budget %d with %d spent: %d refused, want 0 (the full price reservation is %d)",
				parallel, atRatio, limit, first, refused, est.Cost)
		}
	}
}
