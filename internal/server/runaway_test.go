package server

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/ykakade/tollgate/internal/budget"
	"github.com/ykakade/tollgate/internal/limiter"
)

// loopBody returns a request body of an agent that ran the same failing
// test command in each of its last n tool turns. The extra messages go at
// the end.
func loopBody(api string, n int, extra ...string) string {
	msgs := []string{`{"role":"user","content":"Fix the failing test."}`}
	for i := range n {
		id := fmt.Sprintf("toolu_%d", i)
		out := fmt.Sprintf(`"--- FAIL: TestX (0.%02ds)"`, i)
		if api == "anthropic" {
			msgs = append(msgs,
				`{"role":"assistant","content":[{"type":"tool_use","id":"`+id+`","name":"Bash","input":{"command":"go test ./..."}}]}`,
				`{"role":"user","content":[{"type":"tool_result","tool_use_id":"`+id+`","is_error":true,"content":`+out+`}]}`)
		} else {
			msgs = append(msgs,
				`{"role":"assistant","content":null,"tool_calls":[{"id":"`+id+`","type":"function","function":{"name":"run","arguments":"{\"cmd\":\"go test ./...\"}"}}]}`,
				`{"role":"tool","tool_call_id":"`+id+`","content":`+out+`}`)
		}
	}
	msgs = append(msgs, extra...)
	model := "claude-test"
	if api == "openai" {
		model = "gpt-test"
	}
	return `{"model":"` + model + `","max_tokens":10,"messages":[` + strings.Join(msgs, ",") + `]}`
}

// postSession sends a request with the x-tollgate-session header.
func (e *env) postSession(path, session, body string) (response, string) {
	e.t.Helper()
	req := e.request(e.t.Context(), path, body)
	req.Header.Set("X-Tollgate-Session", session)
	return e.do(req)
}

func TestRunawayStopsAgent(t *testing.T) {
	store := limiter.NewMemory()
	var calls atomic.Int64
	e := newEnv(t, counting(&calls, fixed(nil, 200, "application/json", anthropicReply)), setup{
		tenant: "    budgets: [{window: month, limit_usd: 1}]",
		prices: testPrices,
		now:    fixedNow,
		store:  store,
	})
	monthKey := budget.MonthKey("personal", testNow)

	// The default is 5 repeats: the first 4 failures go to the provider.
	for n := 1; n <= 4; n++ {
		if resp, body := e.postSession("/v1/messages", "fix-tests", loopBody("anthropic", n)); resp.StatusCode != http.StatusOK {
			t.Fatalf("%d failures: status %d, body %s", n, resp.StatusCode, body)
		}
	}
	spend := store.Value(monthKey, testNow)

	resp, body := e.postSession("/v1/messages", "fix-tests", loopBody("anthropic", 5))
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("5 failures: status %d, body %s; want 422", resp.StatusCode, body)
	}
	want := `{"type":"error","error":{"type":"runaway_detected","message":"The agent of the session \"fix-tests\" repeats a failed tool use, so Tollgate stopped the request. The tool \"Bash\" failed with the same input and the same result in 5 of the last 5 tool turns.`
	if !strings.HasPrefix(body, want) || resp.Header.Get("Retry-After") != "" {
		t.Errorf("422 body:\n%s\nwant prefix:\n%s", body, want)
	}
	if calls.Load() != 4 {
		t.Errorf("upstream calls = %d, want 4", calls.Load())
	}
	// The refused request reserved nothing.
	if got := store.Value(monthKey, testNow); got != spend {
		t.Errorf("spend after the refusal = %d, want %d", got, spend)
	}
	line := e.logLine(resp.Header.Get("X-Request-Id"))
	if line["denied_by"] != "runaway" || line["status"] != float64(422) {
		t.Errorf("access log: %v", line)
	}
	if !strings.Contains(e.logs.String(), `"msg":"runaway agent detected"`) || !strings.Contains(e.logs.String(), `"tool":"Bash","repeats":5,"turns":5,"mode":"hard"`) {
		t.Errorf("no runaway warning in the logs:\n%s", e.logs.String())
	}

	// The same request again, for example a retry of the client.
	if resp, _ := e.postSession("/v1/messages", "fix-tests", loopBody("anthropic", 5)); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("the refused request again: status %d, want 422", resp.StatusCode)
	}
	// A person tells the agent what to do. The changed request continues.
	resumed := loopBody("anthropic", 5, `{"role":"user","content":"Run only TestX with -v."}`)
	if resp, body := e.postSession("/v1/messages", "fix-tests", resumed); resp.StatusCode != http.StatusOK {
		t.Errorf("the changed request: status %d, body %s; want 200", resp.StatusCode, body)
	}
	// The agent repeats the failed tool use again: Tollgate stops it again.
	if resp, _ := e.postSession("/v1/messages", "fix-tests", loopBody("anthropic", 6)); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("a new repeat: status %d, want 422", resp.StatusCode)
	}
	// Another session of the tenant has its own refusals.
	if resp, _ := e.postSession("/v1/messages", "other-task", loopBody("anthropic", 6)); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("another session: status %d, want 422", resp.StatusCode)
	}
	if calls.Load() != 5 {
		t.Errorf("upstream calls = %d, want 5", calls.Load())
	}

	wantMetric := `
# HELP tollgate_limit_rejections_total Requests that a rate limit, a hard budget or runaway agent detection refused, by kind: requests, tokens, budget or runaway.
# TYPE tollgate_limit_rejections_total counter
tollgate_limit_rejections_total{kind="budget"} 0
tollgate_limit_rejections_total{kind="requests"} 0
tollgate_limit_rejections_total{kind="runaway"} 4
tollgate_limit_rejections_total{kind="tokens"} 0
`
	if err := testutil.GatherAndCompare(e.srv.metrics.Gatherer(), strings.NewReader(wantMetric), "tollgate_limit_rejections_total"); err != nil {
		t.Error(err)
	}
}

func TestRunawayOpenAIFormat(t *testing.T) {
	e := newEnv(t, fixed(nil, 200, "application/json", `{"id":"c","object":"chat.completion","choices":[]}`), setup{
		top: "runaway: {repeats: 3, turns: 6}\nsessions: {derive: false}",
	})
	if resp, body := e.post("/v1/chat/completions", loopBody("openai", 2)); resp.StatusCode != http.StatusOK {
		t.Fatalf("2 repeats: status %d, body %s", resp.StatusCode, body)
	}
	resp, body := e.post("/v1/chat/completions", loopBody("openai", 3))
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, `"type":"runaway_detected","param":null,"code":"runaway_detected"}}`) {
		t.Errorf("3 repeats: status %d, body %s", resp.StatusCode, body)
	}
	// Without a session ID, the message names no session.
	if !strings.HasPrefix(body, `{"error":{"message":"The agent repeats a failed tool use`) || !strings.Contains(body, `in 3 of the last 3 tool turns`) {
		t.Errorf("message: %s", body)
	}
}

func TestRunawaySoftMode(t *testing.T) {
	var calls atomic.Int64
	e := newEnv(t, counting(&calls, fixed(nil, 200, "application/json", anthropicReply)), setup{
		top: "runaway: {mode: soft}",
	})
	for range 2 {
		if resp, body := e.post("/v1/messages", loopBody("anthropic", 7)); resp.StatusCode != http.StatusOK {
			t.Fatalf("soft mode: status %d, body %s", resp.StatusCode, body)
		}
	}
	// The same state of the conversation gives one warning.
	if n := strings.Count(e.logs.String(), `"msg":"runaway agent detected"`); n != 1 {
		t.Errorf("%d runaway warnings, want 1:\n%s", n, e.logs.String())
	}
	if calls.Load() != 2 {
		t.Errorf("upstream calls = %d, want 2", calls.Load())
	}
}

func TestRunawayOff(t *testing.T) {
	e := newEnv(t, fixed(nil, 200, "application/json", anthropicReply), setup{
		top: "runaway: {mode: off}",
	})
	if e.srv.runaway != nil {
		t.Fatal("mode off made a guard")
	}
	if resp, body := e.post("/v1/messages", loopBody("anthropic", 20)); resp.StatusCode != http.StatusOK {
		t.Errorf("mode off: status %d, body %s", resp.StatusCode, body)
	}
}

func TestRunawayIgnoresCountTokens(t *testing.T) {
	e := newEnv(t, fixed(nil, 200, "application/json", `{"input_tokens":5}`), setup{})
	// The token count has no cost, so the detection does not apply.
	if resp, body := e.post(countTokensPath, loopBody("anthropic", 20)); resp.StatusCode != http.StatusOK {
		t.Errorf("count_tokens: status %d, body %s", resp.StatusCode, body)
	}
}

// responsesLoopBody returns a Responses API body of an agent, such as Codex
// CLI, that ran the same failing test command in each of its last n tool
// turns. The extra items go at the end.
func responsesLoopBody(n int, extra ...string) string {
	items := []string{`{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix the failing test."}]}`}
	for i := range n {
		id := fmt.Sprintf("call_%d", i)
		out := fmt.Sprintf(`"Exit code: 1\nWall time: 0.%d seconds\nOutput:\n--- FAIL: TestX (0.0%ds)"`, i, i)
		items = append(items,
			`{"type":"reasoning","id":"rs_`+id+`","summary":[]}`,
			`{"type":"function_call","call_id":"`+id+`","name":"shell","arguments":"{\"command\":[\"go\",\"test\",\"./...\"]}"}`,
			`{"type":"function_call_output","call_id":"`+id+`","output":`+out+`}`)
	}
	items = append(items, extra...)
	return `{"model":"gpt-test","max_output_tokens":10,"stream":false,"prompt_cache_key":"conv-1","input":[` + strings.Join(items, ",") + `]}`
}

func TestRunawayResponses(t *testing.T) {
	var calls atomic.Int64
	e := newEnv(t, counting(&calls, fixed(nil, 200, "application/json", `{"id":"resp_1","object":"response","status":"completed","output":[],"usage":{"input_tokens":5,"output_tokens":2}}`)), setup{
		top: "runaway: {repeats: 3, turns: 6}",
	})
	if resp, body := e.post("/v1/responses", responsesLoopBody(2)); resp.StatusCode != http.StatusOK {
		t.Fatalf("2 repeats: status %d, body %s", resp.StatusCode, body)
	}
	resp, body := e.post("/v1/responses", responsesLoopBody(3))
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, `"code":"runaway_detected"`) || !strings.Contains(body, `The tool \"shell\" failed with the same input and the same result in 3 of the last 3 tool turns.`) {
		t.Errorf("3 repeats: status %d, body %s", resp.StatusCode, body)
	}
	// The same request is refused again, and a changed request with a new
	// message from a person continues.
	if resp, _ := e.post("/v1/responses", responsesLoopBody(3)); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("same request: status %d, want 422", resp.StatusCode)
	}
	changed := responsesLoopBody(3, `{"type":"message","role":"user","content":[{"type":"input_text","text":"Run only TestX."}]}`)
	if resp, body := e.post("/v1/responses", changed); resp.StatusCode != http.StatusOK {
		t.Errorf("changed request: status %d, body %s", resp.StatusCode, body)
	}
	if calls.Load() != 2 {
		t.Errorf("upstream calls = %d, want 2", calls.Load())
	}
}

// TestRunawayOpenAIProgress checks that Chat Completions tool results
// without an error, and a poll with a changing result, do not trip the
// detection (ADR 0040).
func TestRunawayOpenAIProgress(t *testing.T) {
	e := newEnv(t, fixed(nil, 200, "application/json", `{"id":"c","object":"chat.completion","choices":[]}`), setup{
		top: "runaway: {repeats: 3, turns: 6}",
	})
	poll := func(outs ...string) string {
		msgs := []string{`{"role":"user","content":"Wait for the build."}`}
		for i, out := range outs {
			id := fmt.Sprintf("call_%d", i)
			msgs = append(msgs,
				`{"role":"assistant","content":null,"tool_calls":[{"id":"`+id+`","type":"function","function":{"name":"run","arguments":"{\"cmd\":\"gh run view\"}"}}]}`,
				`{"role":"tool","tool_call_id":"`+id+`","content":"`+out+`"}`)
		}
		return `{"model":"gpt-test","max_tokens":10,"messages":[` + strings.Join(msgs, ",") + `]}`
	}
	for name, body := range map[string]string{
		"same successful result": poll("build queued", "build queued", "build queued", "build queued"),
		"changing progress":      poll("build 37% done", "build 52% done", "build 82% done", "build 97% done"),
	} {
		if resp, got := e.post("/v1/chat/completions", body); resp.StatusCode != http.StatusOK {
			t.Errorf("%s: status %d, body %s", name, resp.StatusCode, got)
		}
	}
}
