package server

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ykakade/tollgate/internal/auth"
	"github.com/ykakade/tollgate/internal/budget"
	"github.com/ykakade/tollgate/internal/config"
	"github.com/ykakade/tollgate/internal/limiter"
)

// claudeCodeMaxTokens is the max_tokens that Claude Code sends.
const claudeCodeMaxTokens = 32000

// TestClaudeCodeExampleNeverOverspends checks, for random sequences of
// Claude Code requests, that the hard session budget of
// examples/claude-code/tollgate.yaml holds when each response uses all of
// its max_tokens. The max_tokens of each request is at most the 32,000 of
// Claude Code. Before fc8c12e, the example reserved the default 4,096
// output tokens, so one long response took the spend over the budget.
func TestClaudeCodeExampleNeverOverspends(t *testing.T) {
	// Each reply has the max_tokens of its request as output tokens.
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var req struct {
			MaxTokens int64 `json:"max_tokens"`
		}
		_ = json.Unmarshal(b, &req, json.RejectUnknownMembers(false))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"m","type":"message","role":"assistant","content":[],"usage":{"input_tokens":%d,"output_tokens":%d}}`, len(b)/4, req.MaxTokens)
	}))
	t.Cleanup(up.Close)
	cfg, key := bugpropClaudeCodeExample(t, up.URL)
	b, ok := cfg.Tenants[0].SessionBudget()
	if !ok || b.Mode != config.ModeHard {
		t.Fatalf("the example has no hard session budget: %+v", cfg.Tenants[0].Budgets)
	}
	limit := int64(b.LimitUSD)
	store := limiter.NewMemory()
	e := serve(t, up, cfg, key, setup{store: store, now: fixedNow, usage: &capture{}})

	r := rand.New(rand.NewPCG(0xfc8c12e, 1))
	admitted := 0
	for seq := range 8 {
		session := fmt.Sprintf("task-%d", seq)
		for n := 0; n < 40; n++ {
			maxTokens := int64(claudeCodeMaxTokens)
			if r.IntN(2) == 0 {
				maxTokens = int64(1 + r.IntN(claudeCodeMaxTokens))
			}
			model := []string{"claude-opus-5-5", "claude-sonnet-5-5"}[r.IntN(2)]
			body := fmt.Sprintf(`{"model":%q,"max_tokens":%d,"messages":[{"role":"user","content":"%s"}]}`, model, maxTokens, strings.Repeat("x", r.IntN(4000)))
			req := e.request(t.Context(), "/v1/messages", body)
			req.Header.Set("X-Tollgate-Session", session)
			resp, got := e.do(req)
			if resp.StatusCode == http.StatusPaymentRequired {
				break
			}
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("session %s request %d: status %d, body %s", session, n, resp.StatusCode, got)
			}
			admitted++
			if spend := store.Value(budget.SessionKey("personal", session), testNow); spend > limit {
				t.Fatalf("session %s: after %d requests (the last with max_tokens %d), the spend is %d micro-USD, over the hard limit %d",
					session, n+1, maxTokens, spend, limit)
			}
		}
	}
	if admitted < 20 {
		t.Fatalf("only %d requests were admitted; the test must fill the session budgets", admitted)
	}
}

// bugpropClaudeCodeExample loads examples/claude-code/tollgate.yaml with
// its provider at upURL. It adds a client key to the tenant and returns
// it.
func bugpropClaudeCodeExample(t *testing.T, upURL string) (*config.Config, string) {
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
