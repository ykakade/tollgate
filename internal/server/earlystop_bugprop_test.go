package server

import (
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
	"testing"

	"github.com/ykakade/tollgate/internal/budget"
	"github.com/ykakade/tollgate/internal/config"
	"github.com/ykakade/tollgate/internal/limiter"
	"github.com/ykakade/tollgate/internal/pricing"
	"github.com/ykakade/tollgate/internal/provider"
)

// abortAfter returns an upstream handler that sends a Messages API stream
// that starts with first and then breaks the connection, as a stream does
// when a person stops Claude Code with Esc.
func abortAfter(first string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, first)
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	}
}

// TestEarlyStopChargesReportedInput checks, for random prompts, cache usage
// and received output, the charge of a Messages API stream that stops
// after message_start (ADR 0039): the input and cache usage that the
// provider reported, and output tokens from the larger of the reserved
// output and the received output. Before 48f88cd, the stream cost at least
// its full reservation, with the whole input estimate at the input price.
func TestEarlyStopChargesReportedInput(t *testing.T) {
	price := &pricing.Entry{Prices: pricing.Prices{Input: 1_000_000, Output: 2_000_000, CacheRead: 100_000, CacheWrite: 1_250_000}}
	type stream struct {
		textLen            int
		maxTokens          int64
		input, read, write int64
		// deltas is the number of 8-byte text deltas after message_start.
		deltas int
	}
	// The first case is the stopped turn of a large cached context.
	cases := []stream{
		{textLen: 600_000, maxTokens: 32000, input: 10, read: 150_000},
		{textLen: 4000, maxTokens: 10, input: 3, read: 40, deltas: 15},
	}
	r := rand.New(rand.NewPCG(0x48f88cd, 1))
	for range 20 {
		s := stream{textLen: 4000 + r.IntN(400_000), maxTokens: int64(1 + r.IntN(6000))}
		// Most of the prompt is a cache read, as in an agent session.
		prompt := int64(s.textLen / 4)
		s.read = prompt * int64(50+r.IntN(50)) / 100
		s.input = int64(1 + r.IntN(50))
		s.write = int64(r.IntN(int(prompt-s.read) + 1))
		s.deltas = r.IntN(300)
		cases = append(cases, s)
	}
	for i, s := range cases {
		var b strings.Builder
		fmt.Fprintf(&b, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-upstream\",\"usage\":{\"input_tokens\":%d,\"cache_read_input_tokens\":%d,\"cache_creation_input_tokens\":%d,\"output_tokens\":1}}}\n\n",
			s.input, s.read, s.write)
		for range s.deltas {
			b.WriteString("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"abcdefgh\"}}\n\n")
		}
		store := limiter.NewMemory()
		ev := &capture{}
		e := newEnv(t, abortAfter(b.String()), setup{
			tenant:  "    budgets: [{window: month, limit_usd: 1000}]",
			prices:  testPrices,
			now:     fixedNow,
			store:   store,
			usage:   ev,
			maxBody: "2MiB",
		})
		body := fmt.Sprintf(`{"model":"claude-test","max_tokens":%d,"stream":true,"messages":[{"role":"user","content":"%s"}]}`, s.maxTokens, strings.Repeat("x", s.textLen))
		resp, got := e.post("/v1/messages", body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("case %d %+v: status %d, body %.300s", i, s, resp.StatusCode, got)
		}
		reservedOut := min(s.maxTokens, config.DefaultReserveOutputTokens)
		// Each 8-byte delta adds two output tokens. The start event reports
		// one token, which matters when there are no deltas.
		out := max(reservedOut, 1, int64(2*s.deltas))
		want := price.Cost(provider.Usage{InputTokens: s.input, CacheReadTokens: s.read, CacheWriteTokens: s.write, OutputTokens: out})
		events := waitEvents(t, ev, 1)
		cost := events[0].CostMicroUSD
		if cost != want {
			t.Fatalf("case %d %+v: stopped stream cost %d micro-USD, want %d", i, s, cost, want)
		}
		if events[0].InputTokens != s.input || events[0].CacheReadTokens != s.read || events[0].CacheWriteTokens != s.write {
			t.Fatalf("case %d %+v: usage event %+v, want the reported input usage", i, s, events[0])
		}
		if spend := store.Value(budget.MonthKey("personal", testNow), testNow); spend != cost {
			t.Fatalf("case %d %+v: month spend %d, want the charge %d", i, s, spend, cost)
		}
	}
}

// Chat Completions sends exact usage in its final chunk. When a stream
// stops before that chunk, charge estimated input and at least the larger
// of the reserved output or the output received (ADR 0039).
func TestEarlyStopWithoutUsageChargesOutput(t *testing.T) {
	r := rand.New(rand.NewPCG(0x48f88cd, 2))
	for i := range 24 {
		output, reserved := 50, 10 // Original stopped stream fixture.
		if i > 0 {
			output, reserved = 1+r.IntN(500), 1+r.IntN(250)
		}
		chunk := fmt.Sprintf("data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":%q}}]}\n\n", strings.Repeat("abcd", output))
		events := &capture{}
		e := newEnv(t, abortAfter(chunk), setup{
			tenant: "    budgets: [{window: month, limit_usd: 10}]",
			prices: testPrices,
			now:    fixedNow,
			usage:  events,
		})
		body := fmt.Sprintf(`{"model":"gpt-test","max_tokens":%d,"stream":true,"messages":[{"role":"user","content":"hi"}]}`, reserved)
		resp, got := e.post("/v1/chat/completions", body)
		if resp.StatusCode != http.StatusOK || !strings.Contains(got, chunk) {
			t.Fatalf("case %d: status %d, body %.300q; want the partial stream", i, resp.StatusCode, got)
		}
		upLen := len(body) + len(`"stream_options":{"include_usage":true},`)
		input := int64((upLen + 3) / 4)
		want := input + int64(2*max(output, reserved))
		event := waitEvents(t, events, 1)[0]
		if !event.UsageEstimated || event.OutputTokens != int64(output) || event.CostMicroUSD != want {
			t.Fatalf("case %d, output %d, reserved %d: got %+v, want estimated usage costing %d", i, output, reserved, event, want)
		}
	}
}
