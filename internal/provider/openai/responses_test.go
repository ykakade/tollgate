package openai

import (
	"errors"
	"strings"
	"testing"

	"github.com/ykakade/tollgate/internal/provider"
)

const responsesStream = "event: response.created\n" +
	`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_1","object":"response","status":"in_progress","model":"gpt-x-2026","output":[],"usage":null}}` + "\n\n" +
	"event: response.output_text.delta\n" +
	`data: {"type":"response.output_text.delta","sequence_number":1,"item_id":"msg_1","output_index":0,"content_index":0,"delta":"the usage"}` + "\n\n" +
	"event: response.completed\n" +
	`data: {"type":"response.completed","sequence_number":2,"response":{"id":"resp_1","object":"response","status":"completed","model":"gpt-x-2026","output":[],"usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":64},"output_tokens":20,"output_tokens_details":{"reasoning_tokens":8},"total_tokens":120}}}` + "\n\n"

func TestResponsesStreamMeter(t *testing.T) {
	m := NewResponsesStreamMeter()
	for i := 0; i < len(responsesStream); i += 7 {
		if _, err := m.Write([]byte(responsesStream[i:min(i+7, len(responsesStream))])); err != nil {
			t.Fatal(err)
		}
	}
	got, ok := m.Usage()
	want := provider.Usage{InputTokens: 36, OutputTokens: 20, CacheReadTokens: 64, ReasoningTokens: 8}
	if !ok || got != want {
		t.Errorf("Usage() = %+v, %v, want %+v", got, ok, want)
	}
	if m.Model() != "gpt-x-2026" {
		t.Errorf("Model() = %q, want gpt-x-2026", m.Model())
	}
	if !m.AtBoundary() {
		t.Error("AtBoundary() = false after the last event")
	}
}

func TestResponsesStreamMeterIncompleteAndFailed(t *testing.T) {
	for _, typ := range []string{"response.incomplete", "response.failed"} {
		m := NewResponsesStreamMeter()
		stream := "event: " + typ + "\n" +
			`data: {"type":"` + typ + `","response":{"status":"x","usage":{"input_tokens":5,"output_tokens":2}}}` + "\n\n"
		if _, err := m.Write([]byte(stream)); err != nil {
			t.Fatal(err)
		}
		if got, ok := m.Usage(); !ok || got != (provider.Usage{InputTokens: 5, OutputTokens: 2}) {
			t.Errorf("%s: Usage() = %+v, %v", typ, got, ok)
		}
	}
}

func TestResponsesStreamMeterNoUsage(t *testing.T) {
	m := NewResponsesStreamMeter()
	stream := `data: {"type":"response.created","response":{"usage":null}}` + "\n\n" +
		`data: {"type":"response.queued","response":null}` + "\n\n" +
		`data: {"type":"response.output_text.delta","delta":"x"}` + "\n\ndata: [DONE]\n\n"
	if _, err := m.Write([]byte(stream)); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Usage(); ok {
		t.Error("Usage() ok = true, want false")
	}
}

func TestResponsesStreamMeterMalformed(t *testing.T) {
	for _, tt := range []struct{ name, stream string }{
		{"data not json", "event: response.created\ndata: {\"type\":\n\ndata: {\n\n"},
		{"event too large", "data: " + strings.Repeat("x", maxEventBytes+1)},
	} {
		m := NewResponsesStreamMeter()
		if _, err := m.Write([]byte(tt.stream)); !errors.Is(err, provider.ErrMalformed) {
			t.Errorf("%s: Write error = %v, want ErrMalformed", tt.name, err)
		}
	}
}

func TestResponsesStreamMeterRunning(t *testing.T) {
	m := NewResponsesStreamMeter()
	m.TrackOutput()
	stream := `data: {"type":"response.output_text.delta","delta":"01234567"}` + "\n\n" +
		`data: {"type":"response.function_call_arguments.delta","delta":"{\"x\":2}"}` + "\n\n" +
		`data: {"type":"response.reasoning_summary_text.delta","delta":"abc"}` + "\n\n"
	if _, err := m.Write([]byte(stream)); err != nil {
		t.Fatal(err)
	}
	if u, ok := m.Running(); ok || u.OutputTokens != 5 {
		t.Errorf("Running = %+v, %v; want output 5 (18 bytes / 4) and no input usage", u, ok)
	}
	if _, err := m.Write([]byte(`data: {"type":"response.completed","response":{"usage":{"input_tokens":7,"output_tokens":30}}}` + "\n\n")); err != nil {
		t.Fatal(err)
	}
	if u, ok := m.Running(); !ok || u.InputTokens != 7 || u.OutputTokens != 30 {
		t.Errorf("Running = %+v, %v after the last event", u, ok)
	}
}

func TestResponsesBodyMeter(t *testing.T) {
	m := NewResponsesBodyMeter()
	_, _ = m.Write([]byte(`{"id":"resp_1","object":"response","model":"gpt-x","output":[],"usage":{"input_tokens":9,"input_tokens_details":{"cached_tokens":4},"output_tokens":3,"output_tokens_details":{"reasoning_tokens":1},"total_tokens":12}}`))
	got, ok := m.Usage()
	if want := (provider.Usage{InputTokens: 5, OutputTokens: 3, CacheReadTokens: 4, ReasoningTokens: 1}); !ok || got != want {
		t.Errorf("Usage() = %+v, %v, want %+v", got, ok, want)
	}
	if m.Model() != "gpt-x" {
		t.Errorf("Model() = %q", m.Model())
	}
	empty := NewResponsesBodyMeter()
	_, _ = empty.Write([]byte(`{"id":"resp_2","status":"queued","usage":null}`))
	if _, ok := empty.Usage(); ok {
		t.Error("a response with usage null has usage")
	}
}
