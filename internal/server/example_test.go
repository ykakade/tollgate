package server

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ykakade/tollgate/internal/auth"
	"github.com/ykakade/tollgate/internal/budget"
	"github.com/ykakade/tollgate/internal/config"
	"github.com/ykakade/tollgate/internal/limiter"
)

// claudeCodeBody is a request with the max_tokens of Claude Code. It is not
// a stream, so only the reservation keeps the spend in the budget.
const claudeCodeBody = `{"model":"claude-opus-5-5","max_tokens":32000,"messages":[{"role":"user","content":"Fix the bug."}]}`

// claudeCodeReply uses all of the max_tokens of claudeCodeBody.
const claudeCodeReply = `{"id":"m","type":"message","role":"assistant","content":[],"usage":{"input_tokens":10,"output_tokens":32000}}`

// TestClaudeCodeExampleHoldsSessionBudget sends large Claude Code requests
// through examples/claude-code/tollgate.yaml until its session budget
// refuses them. Each response uses its full max_tokens. With the output
// reservation of the example, the spend stays in the hard budget. With the
// default reservation, the last admitted request goes over the budget.
func TestClaudeCodeExampleHoldsSessionBudget(t *testing.T) {
	for _, tt := range []struct {
		name string
		// reserve, if not 0, replaces reservation.output_tokens.
		reserve   int64
		admitted  int
		overLimit bool
	}{
		{name: "example", admitted: 7},
		{name: "default reservation", reserve: config.DefaultReserveOutputTokens, admitted: 8, overLimit: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			up := httptest.NewServer(fixed(nil, http.StatusOK, "application/json", claudeCodeReply))
			t.Cleanup(up.Close)
			cfg, key := loadClaudeCodeExample(t, up.URL)
			if tt.reserve != 0 {
				cfg.Reservation.OutputTokens = tt.reserve
			}
			limit := sessionLimit(t, cfg)
			store := limiter.NewMemory()
			e := serve(t, up, cfg, key, setup{store: store, now: fixedNow, usage: &capture{}})

			admitted := 0
			for range 20 {
				req := e.request(t.Context(), "/v1/messages", claudeCodeBody)
				req.Header.Set("X-Tollgate-Session", "my-task")
				resp, body := e.do(req)
				if resp.StatusCode == http.StatusPaymentRequired {
					break
				}
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("request %d: status %d, body %s", admitted, resp.StatusCode, body)
				}
				admitted++
			}
			spend := store.Value(budget.SessionKey("personal", "my-task"), testNow)
			if admitted != tt.admitted {
				t.Errorf("admitted %d requests, want %d (spend %d micro-USD, limit %d)", admitted, tt.admitted, spend, limit)
			}
			if got := spend > limit; got != tt.overLimit {
				t.Errorf("spend %d micro-USD, limit %d: over the limit = %v, want %v", spend, limit, got, tt.overLimit)
			}
		})
	}
}

// TestClaudeCodeExampleParallelCachedTurns sends parallel turns of one
// Claude Code session with a cached context of about 150,000 tokens, as
// subagents do, through examples/claude-code/tollgate.yaml. The turns stay
// open until all of them are admitted or refused, so each holds its
// reservation. With the cache ratio of the session (ADR 0038), a turn
// reserves about 0.67 USD (0.03 USD of cache reads and 0.64 USD of output)
// instead of 1.24 USD, and the 5 USD session budget admits 7 parallel
// turns instead of 3.
func TestClaudeCodeExampleParallelCachedTurns(t *testing.T) {
	const parallel = 12
	body := `{"model":"claude-opus-5-5","max_tokens":32000,"stream":false,"messages":[{"role":"user","content":"` + strings.Repeat("x ", 300_000) + `"}]}`
	const reply = `{"id":"m","type":"message","role":"assistant","content":[],"usage":{"input_tokens":10,"cache_read_input_tokens":150000,"output_tokens":500}}`
	release := make(chan struct{})
	var open atomic.Int64
	var calls atomic.Int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) > 1 {
			open.Add(1)
			<-release
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(reply))
	}))
	t.Cleanup(up.Close)
	cfg, key := loadClaudeCodeExample(t, up.URL)
	cfg.Server.MaxBodyBytes = 4 << 20
	e := serve(t, up, cfg, key, setup{store: limiter.NewMemory(), now: fixedNow, usage: &capture{}})
	send := func() int {
		req := e.request(t.Context(), "/v1/messages", body)
		req.Header.Set("X-Tollgate-Session", "my-task")
		resp, got := e.do(req)
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPaymentRequired {
			t.Errorf("status %d, body %s", resp.StatusCode, got)
		}
		return resp.StatusCode
	}
	// The first turn reads the cache and sets the cache ratio.
	if code := send(); code != http.StatusOK {
		t.Fatalf("first turn: status %d", code)
	}
	var refused atomic.Int64
	var wg sync.WaitGroup
	for range parallel {
		wg.Go(func() {
			if send() == http.StatusPaymentRequired {
				refused.Add(1)
			}
		})
	}
	waitFor(t, func() bool { return open.Load()+refused.Load() == parallel })
	close(release)
	wg.Wait()
	if got := open.Load(); got != 7 {
		t.Errorf("admitted %d parallel turns, want 7 (refused %d)", got, refused.Load())
	}
}

// loadClaudeCodeExample loads examples/claude-code/tollgate.yaml with its
// provider at upURL. It adds a client key to the tenant and returns it.
func loadClaudeCodeExample(t *testing.T, upURL string) (*config.Config, string) {
	t.Helper()
	cfg, err := config.Load(filepath.Join("..", "..", "examples", "claude-code", "tollgate.yaml"), config.Env{
		LookupEnv: func(k string) (string, bool) { return anthropicProviderKey, k == "ANTHROPIC_API_KEY" },
		ReadFile:  func(string) ([]byte, error) { return nil, errors.New("no files in this test") },
	})
	if err != nil {
		t.Fatal(err)
	}
	p := cfg.Providers["anthropic"]
	p.BaseURL = upURL
	cfg.Providers["anthropic"] = p
	key, err := auth.NewRandomKey()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Tenants[0].Keys = append(cfg.Tenants[0].Keys, config.Key{ID: "laptop", Hash: auth.Hash(key)})
	return cfg, key
}

// sessionLimit returns the session budget of the first tenant of cfg, in
// micro-USD.
func sessionLimit(t *testing.T, cfg *config.Config) int64 {
	t.Helper()
	b, ok := cfg.Tenants[0].SessionBudget()
	if !ok || b.Mode != config.ModeHard {
		t.Fatalf("the example has no hard session budget: %+v", cfg.Tenants[0].Budgets)
	}
	return int64(b.LimitUSD)
}
