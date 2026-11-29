package server

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ykakade/tollgate/internal/budget"
	"github.com/ykakade/tollgate/internal/fakeprovider"
	"github.com/ykakade/tollgate/internal/limiter"
	"github.com/ykakade/tollgate/internal/preflight"
)

// responsesStream is a Responses API stream with 100 input tokens, 40 of
// them cached, and 20 output tokens, 8 of them reasoning tokens.
const responsesStream = "event: response.created\n" +
	`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_1","object":"response","status":"in_progress","model":"gpt-test-2026","output":[],"usage":null}}` + "\n\n" +
	"event: response.output_text.delta\n" +
	`data: {"type":"response.output_text.delta","sequence_number":1,"item_id":"msg_1","output_index":0,"content_index":0,"delta":"Hi"}` + "\n\n" +
	"event: response.completed\n" +
	`data: {"type":"response.completed","sequence_number":2,"response":{"id":"resp_1","object":"response","status":"completed","model":"gpt-test-2026","output":[],"usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":40},"output_tokens":20,"output_tokens_details":{"reasoning_tokens":8},"total_tokens":120}}}` + "\n\n"

func TestProxyResponsesStream(t *testing.T) {
	var rec upstreamRecord
	e := newEnv(t, fixed(&rec, 200, "text/event-stream; charset=utf-8", responsesStream, "X-Request-Id", "up-r1"), setup{})
	body := `{"model":"gpt-test","stream":true,"store":false,"input":[{"role":"user","content":"hi"}]}`
	req := e.request(t.Context(), "/v1/responses", body)
	req.Header.Set("Openai-Beta", "responses=experimental")
	resp, got := e.do(req)
	if resp.StatusCode != http.StatusOK || got != responsesStream {
		t.Fatalf("status %d, body:\n%s\nwant the upstream stream unchanged", resp.StatusCode, got)
	}
	if resp.Header.Get("X-Tollgate-Provider") != "openai" || resp.Header.Get("X-Tollgate-Model") != "gpt-test" {
		t.Errorf("response headers = %v", resp.Header)
	}
	path, _, h, upBody := rec.get()
	if path != "/v1/responses" {
		t.Errorf("upstream path = %q, want /v1/responses", path)
	}
	// The Responses API refuses stream_options.include_usage, so the body
	// goes upstream without changes.
	if upBody != body {
		t.Errorf("upstream body = %s, want %s", upBody, body)
	}
	if h.Get("Authorization") != "Bearer "+openaiProviderKey || h.Get("Openai-Beta") != "responses=experimental" {
		t.Errorf("upstream headers = %v", h)
	}
	line := e.logLine(resp.Header.Get("X-Request-Id"))
	want := map[string]any{
		"path": "/v1/responses", "api": "openai", "route_model": "gpt-test", "stream": true, "status": 200.0,
		"input_tokens": 60.0, "cache_read_tokens": 40.0, "output_tokens": 20.0, "reasoning_tokens": 8.0,
		"usage_estimated": false, "upstream_request_id": "up-r1",
	}
	for k, v := range want {
		if line[k] != v {
			t.Errorf("log %s = %v, want %v", k, line[k], v)
		}
	}
}

func TestProxyResponsesNonStream(t *testing.T) {
	reply := `{"id":"resp_2","object":"response","status":"completed","model":"gpt-test","output":[],"usage":{"input_tokens":9,"input_tokens_details":{"cached_tokens":0},"output_tokens":3,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":12}}`
	var rec upstreamRecord
	e := newEnv(t, fixed(&rec, 200, "application/json", reply), setup{})
	resp, got := e.post("/v1/responses", `{"model":"gpt-test","max_output_tokens":50,"input":"hi"}`)
	if resp.StatusCode != http.StatusOK || got != reply {
		t.Fatalf("status %d, body %q", resp.StatusCode, got)
	}
	if path, _, _, _ := rec.get(); path != "/v1/responses" {
		t.Errorf("upstream path = %q", path)
	}
	line := e.logLine(resp.Header.Get("X-Request-Id"))
	if line["input_tokens"] != 9.0 || line["output_tokens"] != 3.0 || line["stream"] != false || line["usage_estimated"] != false {
		t.Errorf("log = %v", line)
	}
}

func TestProxyResponsesRouteErrors(t *testing.T) {
	e := newEnv(t, fixed(nil, 200, "application/json", "{}"), setup{})
	// The Responses API uses the openai routes, so an anthropic route
	// model has no route here.
	resp, body := e.post("/v1/responses", `{"model":"claude-test","input":"hi"}`)
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(body, `The model \"claude-test\" has no openai route.`) || !strings.Contains(body, `"code":"not_found"`) {
		t.Errorf("status %d, body %s", resp.StatusCode, body)
	}
	resp, body = e.post("/v1/responses/resp_1/cancel", `{}`)
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(body, "POST /v1/responses.") {
		t.Errorf("status %d, body %s", resp.StatusCode, body)
	}
}

// fakeUpstream returns a new fake provider and its handler.
func fakeUpstream(t *testing.T) (*fakeprovider.Server, http.Handler) {
	t.Helper()
	fp := fakeprovider.New(fakeprovider.Config{})
	return fp, fp.Handler()
}

// TestResponsesBudget checks the reservation, the settlement and the
// refusal of a hard month budget for the Responses API, with the fake
// provider as the upstream.
func TestResponsesBudget(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint("stream=", stream), func(t *testing.T) {
			store := limiter.NewMemory()
			ev := &capture{}
			fp, up := fakeUpstream(t)
			e := newEnv(t, up, setup{
				tenant: "    budgets: [{window: month, limit_usd: 0.0002}]",
				prices: testPrices,
				now:    fixedNow,
				store:  store,
				usage:  ev,
			})
			body := fmt.Sprintf(`{"model":"gpt-test","stream":%v,"max_output_tokens":10,"input":[{"role":"user","content":"Say hello."}]}`, stream)
			// The fake provider counts 1 input token for each 4 bytes of
			// the body and sends 6 output tokens.
			wantCost := preflight.EstimateInputTokens(len(body)) + 2*6
			key := budget.MonthKey("personal", testNow)
			var spend int64
			for i := 1; ; i++ {
				resp, out := e.post("/v1/responses", body)
				if resp.StatusCode == http.StatusPaymentRequired {
					if !strings.HasPrefix(out, `{"error":{"message":"The tenant \"personal\" does not have sufficient budget for this request.`) || !strings.Contains(out, `"type":"budget_exceeded","param":null,"code":"budget_exceeded"}}`) {
						t.Errorf("402 body = %s", out)
					}
					if line := e.logLine(resp.Header.Get("X-Request-Id")); line["denied_by"] != "budget_month" {
						t.Errorf("log = %v", line)
					}
					break
				}
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("request %d: status %d, body %s", i, resp.StatusCode, out)
				}
				if stream != strings.Contains(out, "event: response.completed") {
					t.Fatalf("request %d: body %s", i, out)
				}
				spend += wantCost
				if got := store.Value(key, testNow); got != spend {
					t.Fatalf("after request %d, spend = %d, want %d", i, got, spend)
				}
				if i > 10 {
					t.Fatal("the budget did not refuse a request")
				}
			}
			// The refused request did not go upstream and did not change
			// the spend.
			if got := int64(fp.Requests()) * wantCost; got != spend || store.Value(key, testNow) != spend {
				t.Errorf("upstream requests %d, spend %d; want %d micro-USD", fp.Requests(), store.Value(key, testNow), spend)
			}
			events := waitEvents(t, ev, int(fp.Requests())+1)
			first := events[0]
			if first.RouteModel != "gpt-test" || first.Provider != "openai" || first.OutputTokens != 6 || first.UsageEstimated || first.CostMicroUSD != wantCost || first.TTFTMs == nil {
				t.Errorf("first event = %+v, want cost %d", first, wantCost)
			}
			if last := events[len(events)-1]; last.Status != http.StatusPaymentRequired || last.CostMicroUSD != 0 {
				t.Errorf("refused event = %+v", last)
			}
		})
	}
}

// longResponsesStream returns an upstream handler that sends a Responses
// API stream with n text deltas of 8 bytes. Then it waits up to 2 s for the
// client to cancel the request, before it sends the last event. It counts
// the requests that the client canceled. The wait makes the count exact,
// also if all deltas fit in the socket buffers.
func longResponsesStream(n int, canceled *atomic.Int64) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		rc := http.NewResponseController(w)
		write := func(s string) bool {
			if _, err := io.WriteString(w, s); err != nil {
				return false
			}
			return rc.Flush() == nil
		}
		write("event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\",\"model\":\"gpt-test\",\"usage\":null}}\n\n")
		for range n {
			if r.Context().Err() != nil || !write("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"item_id\":\"msg_1\",\"output_index\":0,\"content_index\":0,\"delta\":\"abcdefgh\"}\n\n") {
				canceled.Add(1)
				return
			}
		}
		select {
		case <-r.Context().Done():
			canceled.Add(1)
			return
		case <-time.After(2 * time.Second):
		}
		write("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"usage\":{\"input_tokens\":100,\"output_tokens\":" + fmt.Sprint(2*n) + "}}}\n\n")
	}
}

func TestResponsesStreamBudgetCutoff(t *testing.T) {
	var canceled atomic.Int64
	c := &capture{}
	e := newEnv(t, longResponsesStream(400, &canceled), setup{
		tenant: "    budgets: [{window: session, limit_usd: 0.0005}]",
		top:    "reservation: {output_tokens: 10}",
		prices: testPrices,
		now:    fixedNow,
		usage:  c,
	})
	req := e.request(t.Context(), "/v1/responses", `{"model":"gpt-test","stream":true,"input":"Write a long text."}`)
	req.Header.Set("X-Tollgate-Session", "s1")
	resp, out := e.do(req)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d, body %s", resp.StatusCode, out)
	}
	want := "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"object\":\"response\",\"status\":\"failed\",\"error\":{\"code\":\"server_error\",\"message\":\"The budget of the session \\\"s1\\\" is used. Tollgate stopped the response."
	if !strings.Contains(out, want) || !strings.HasSuffix(out, "\n\n") || strings.Contains(out, "response.completed") {
		t.Errorf("the stream has no response.failed event:\n%s", out[max(len(out)-400, 0):])
	}
	waitFor(t, func() bool { return canceled.Load() == 1 })
	if ev := waitEvents(t, c, 1)[0]; !ev.BudgetCutoff || !ev.UsageEstimated || ev.CostMicroUSD < 500 {
		t.Errorf("event: cutoff %v, estimated %v, cost %d", ev.BudgetCutoff, ev.UsageEstimated, ev.CostMicroUSD)
	}
}

// TestResponsesStreamFailure checks the error event after a stream fails
// in the middle, with the fake provider scenarios.
func TestResponsesStreamFailure(t *testing.T) {
	for _, scenario := range []string{"hang-after:2-tokens", "reset-after:2-tokens", "malformed-after:2-tokens"} {
		t.Run(scenario, func(t *testing.T) {
			e, a, b := failureEnv(t, "openai", "openai", scenario, "", nil)
			resp, body := e.post("/v1/responses", `{"model":"test","stream":true,"input":"hi"}`)
			if resp.StatusCode != http.StatusOK || a.Requests() != 1 || b.Requests() != 0 {
				t.Fatalf("status %d, calls %d/%d, body %s", resp.StatusCode, a.Requests(), b.Requests(), body)
			}
			if !strings.Contains(body, "\n\nevent: response.failed\ndata: {\"type\":\"response.failed\"") || !strings.Contains(body, `"code":"server_error","message":"The provider \"first\"`) && !strings.Contains(body, `"code":"server_error","message":"The connection to the provider \"first\"`) {
				t.Errorf("body has no response.failed event:\n%s", body)
			}
			if strings.Contains(body, "event: error") || strings.Contains(body, `data: {"error"`) {
				t.Errorf("body has a Chat Completions error event:\n%s", body)
			}
			line := e.logLine(resp.Header.Get("X-Request-Id"))
			if line["error"] == nil || line["input_tokens"] == nil {
				t.Fatalf("no partial usage or error: %v", line)
			}
		})
	}
	t.Run("fallback_before_first_byte", func(t *testing.T) {
		e, a, b := failureEnv(t, "openai", "openai", "status:500", "", nil)
		resp, body := e.post("/v1/responses", `{"model":"test","stream":true,"input":"hi"}`)
		if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Tollgate-Provider") != "second" || a.Requests() != 2 || b.Requests() != 1 || !strings.Contains(body, "event: response.completed") {
			t.Fatalf("status %d, headers %v, calls %d/%d, body %s", resp.StatusCode, resp.Header, a.Requests(), b.Requests(), body)
		}
	})
}

func TestResponsesDerivedSession(t *testing.T) {
	c := &capture{}
	reply := `{"id":"r","object":"response","usage":{"input_tokens":1,"output_tokens":1}}`
	e := newEnv(t, fixed(nil, 200, "application/json", reply), setup{usage: c})
	for _, body := range []string{
		`{"model":"gpt-test","prompt_cache_key":"conv-1","input":[{"role":"user","content":"one"}]}`,
		`{"model":"gpt-test","prompt_cache_key":"conv-1","input":[{"role":"user","content":"one"},{"role":"assistant","content":"two"}]}`,
		`{"model":"gpt-test","prompt_cache_key":"conv-2","input":[{"role":"user","content":"one"}]}`,
	} {
		if resp, b := e.post("/v1/responses", body); resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d, body %s", resp.StatusCode, b)
		}
	}
	ev := waitEvents(t, c, 3)
	if !strings.HasPrefix(ev[0].SessionID, "auto-") || !ev[0].SessionDerived || ev[1].SessionID != ev[0].SessionID || ev[2].SessionID == ev[0].SessionID {
		t.Errorf("sessions %q %q %q", ev[0].SessionID, ev[1].SessionID, ev[2].SessionID)
	}
}

func TestResponsesRedaction(t *testing.T) {
	var rec upstreamRecord
	upstream := "event: response.output_text.delta\n" +
		`data: {"type":"response.output_text.delta","item_id":"m","output_index":0,"content_index":0,"delta":"Mail [EMAIL"}` + "\n\n" +
		"event: response.output_text.delta\n" +
		`data: {"type":"response.output_text.delta","item_id":"m","output_index":0,"content_index":0,"delta":"_1] now."}` + "\n\n" +
		"event: response.completed\n" +
		`data: {"type":"response.completed","response":{"usage":{"input_tokens":5,"output_tokens":4}}}` + "\n\n"
	e := newEnv(t, fixed(&rec, 200, "text/event-stream", upstream), setup{tenant: "    redact: {kinds: [email]}"})
	resp, out := e.post("/v1/responses", `{"model":"gpt-test","stream":true,"input":"Write to ann@example.com."}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d, body %s", resp.StatusCode, out)
	}
	if _, _, _, upBody := rec.get(); strings.Contains(upBody, "ann@example.com") || !strings.Contains(upBody, "[EMAIL_1]") {
		t.Errorf("upstream body = %s", upBody)
	}
	if !strings.Contains(out, `"delta":"Mail "`) || !strings.Contains(out, `"delta":"ann@example.com now."`) || strings.Contains(out, "[EMAIL") {
		t.Errorf("client stream:\n%s", out)
	}
	if line := e.logLine(resp.Header.Get("X-Request-Id")); line["input_tokens"] != 5.0 || line["redacted"] != 1.0 {
		t.Errorf("log = %v", line)
	}
}

// TestResponsesThroughFakeProvider sends a fake provider stream through
// Tollgate.
func TestResponsesThroughFakeProvider(t *testing.T) {
	_, up := fakeUpstream(t)
	e := newEnv(t, up, setup{})
	resp, got := e.post("/v1/responses", `{"model":"gpt-test","stream":true,"input":"hi"}`)
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(got, "event: response.created\n") || !strings.HasSuffix(got, "\n\n") || strings.Count(got, "event: response.output_text.delta\n") != 6 {
		t.Fatalf("status %d, body %s", resp.StatusCode, got)
	}
	line := e.logLine(resp.Header.Get("X-Request-Id"))
	if line["output_tokens"] != 6.0 || line["usage_estimated"] != false {
		t.Errorf("log = %v", line)
	}
}
