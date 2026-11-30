package server

import (
	"fmt"
	"math/rand/v2"
	"testing"
)

// TestEmptyResponsesPassThrough checks, for random statuses, APIs, stream
// flags and content types, that an empty upstream response reaches the
// client with its status and its empty body, and that the request has an
// access log line. M1 validation found a bug with empty responses
// (docs/m1-validation.md). TestProxyEmptyResponse checks three statuses of
// one API.
func TestEmptyResponsesPassThrough(t *testing.T) {
	statuses := []int{200, 201, 202, 204, 400, 401, 403, 404, 409, 413, 422, 429}
	contentTypes := []string{"application/json", "text/event-stream", ""}
	type tc struct {
		status      int
		api         string
		stream      bool
		contentType string
	}
	cases := []tc{
		{200, "anthropic", false, "application/json"},
		{204, "anthropic", false, "application/json"},
		{429, "anthropic", false, "application/json"},
	}
	r := rand.New(rand.NewPCG(0x1518d93, 3))
	for range 60 {
		cases = append(cases, tc{
			status:      statuses[r.IntN(len(statuses))],
			api:         []string{"anthropic", "openai"}[r.IntN(2)],
			stream:      r.IntN(2) == 0,
			contentType: contentTypes[r.IntN(len(contentTypes))],
		})
	}
	for _, c := range cases {
		e := newEnv(t, fixed(nil, c.status, c.contentType, "", "Request-Id", "empty-response"), setup{})
		path, body := "/v1/messages", fmt.Sprintf(`{"model":"claude-test","max_tokens":5,"stream":%t,"messages":[]}`, c.stream)
		if c.api == "openai" {
			path, body = "/v1/chat/completions", fmt.Sprintf(`{"model":"gpt-test","max_tokens":5,"stream":%t,"messages":[]}`, c.stream)
		}
		resp, got := e.post(path, body)
		if resp.StatusCode != c.status || got != "" || resp.Header.Get("Request-Id") != "empty-response" {
			t.Fatalf("%+v: status %d, Request-Id %q, body %q; want the status and an empty body",
				c, resp.StatusCode, resp.Header.Get("Request-Id"), got)
		}
		if line := e.logLine(resp.Header.Get("X-Request-Id")); line["status"] != float64(c.status) {
			t.Fatalf("%+v: access log %v, want the status %d", c, line, c.status)
		}
	}
}
