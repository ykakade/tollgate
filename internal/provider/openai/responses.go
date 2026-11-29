package openai

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"

	"github.com/ykakade/tollgate/internal/provider"
	"github.com/ykakade/tollgate/internal/sse"
)

// responsesUsage holds the usage fields of the Responses API.
type responsesUsage struct {
	InputTokens        int64 `json:"input_tokens"`
	OutputTokens       int64 `json:"output_tokens"`
	InputTokensDetails *struct {
		CachedTokens int64 `json:"cached_tokens"`
	} `json:"input_tokens_details"`
	OutputTokensDetails *struct {
		ReasoningTokens int64 `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
}

// value returns the usage in Tollgate terms. The Responses API counts
// cached tokens as part of input_tokens, so InputTokens is input_tokens
// minus the cached tokens.
func (u *responsesUsage) value() provider.Usage {
	var cached, reasoning int64
	if u.InputTokensDetails != nil {
		cached = u.InputTokensDetails.CachedTokens
	}
	if u.OutputTokensDetails != nil {
		reasoning = u.OutputTokensDetails.ReasoningTokens
	}
	return provider.Usage{
		InputTokens:     max(u.InputTokens-cached, 0),
		OutputTokens:    u.OutputTokens,
		CacheReadTokens: cached,
		ReasoningTokens: reasoning,
	}
}

// responseObject holds the fields of a Responses API response object that
// the meters read.
type responseObject struct {
	Model string          `json:"model"`
	Usage *responsesUsage `json:"usage"`
}

// ResponsesStreamMeter reads the usage of a Responses API event stream.
// The last event, response.completed, response.incomplete or
// response.failed, has the response object with its usage.
type ResponsesStreamMeter struct {
	parser *sse.Parser
	u      provider.Usage
	seen   bool
	model  string
	err    error
	// track is true if the meter counts the bytes of the output deltas,
	// and outBytes is that count.
	track    bool
	outBytes int64
}

// NewResponsesStreamMeter returns a new ResponsesStreamMeter.
func NewResponsesStreamMeter() *ResponsesStreamMeter {
	return &ResponsesStreamMeter{parser: sse.NewParser(maxEventBytes)}
}

// Write implements provider.Meter. An event that is too large, or an
// event with data that is not JSON, is an error that wraps
// provider.ErrMalformed.
func (m *ResponsesStreamMeter) Write(p []byte) (int, error) {
	if m.err == nil {
		if err := m.parser.Feed(p, m.event); err != nil && m.err == nil {
			m.err = fmt.Errorf("%w: %w", provider.ErrMalformed, err)
		}
	}
	if m.err != nil {
		return 0, m.err
	}
	return len(p), nil
}

// responseKey is in the data of each event that has a response object.
var responseKey = []byte(`"response"`)

func (m *ResponsesStreamMeter) event(e sse.Event) {
	if m.err != nil {
		return
	}
	// The Responses API sends no [DONE] event, but some servers that copy
	// the Chat Completions format do.
	if bytes.Equal(e.Data, done) {
		return
	}
	if !jsontext.Value(e.Data).IsValid() {
		m.err = fmt.Errorf("%w: the data of an event is not JSON", provider.ErrMalformed)
		return
	}
	if m.track && bytes.Contains(e.Data, deltaKey) {
		// The output_text, refusal, reasoning, reasoning summary, function
		// call and custom tool call delta events all have a string delta.
		var v struct {
			Delta string `json:"delta"`
		}
		if json.Unmarshal(e.Data, &v) == nil {
			m.outBytes += int64(len(v.Delta))
		}
	}
	if !bytes.Contains(e.Data, responseKey) {
		return
	}
	var v struct {
		Type     string          `json:"type"`
		Response *responseObject `json:"response"`
	}
	if json.Unmarshal(e.Data, &v) != nil || v.Response == nil {
		return
	}
	if v.Response.Model != "" {
		m.model = v.Response.Model
	}
	if v.Response.Usage != nil {
		m.u = v.Response.Usage.value()
		m.seen = true
	}
}

// TrackOutput makes the meter count the output of the stream, for Running.
// Call it before the first Write.
func (m *ResponsesStreamMeter) TrackOutput() { m.track = true }

// Running returns the usage of the stream so far. Before the last event,
// the output tokens are an estimate from the bytes of the output deltas,
// with the ratio of provider.BytesPerToken. The bool is true if the last
// event arrived, so the input usage is known.
func (m *ResponsesStreamMeter) Running() (provider.Usage, bool) {
	u := m.u
	u.OutputTokens = max(u.OutputTokens, provider.TokensForBytes(m.outBytes))
	return u, m.seen
}

// Model returns the model of the response object in the stream, or "".
func (m *ResponsesStreamMeter) Model() string {
	return m.model
}

// Usage implements provider.Meter.
func (m *ResponsesStreamMeter) Usage() (provider.Usage, bool) {
	return m.u, m.seen
}

// AtBoundary reports whether the stream so far ends between two events.
func (m *ResponsesStreamMeter) AtBoundary() bool {
	return m.parser.AtBoundary()
}

// NewResponsesBodyMeter returns a meter for a Responses API response that
// is not a stream.
func NewResponsesBodyMeter() *provider.BodyMeter {
	return provider.NewBodyMeter(maxBodyBytes, parseResponsesBody)
}

func parseResponsesBody(b []byte) (provider.Usage, bool) {
	var v responseObject
	if json.Unmarshal(b, &v) != nil || v.Usage == nil {
		return provider.Usage{}, false
	}
	return v.Usage.value(), true
}
