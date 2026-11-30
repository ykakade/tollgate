// Package openai is the adapter and the usage meters for the OpenAI Chat
// Completions API and the OpenAI Responses API. Ollama also uses the Chat
// Completions format.
package openai

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"

	"github.com/ykakade/tollgate/internal/provider"
	"github.com/ykakade/tollgate/internal/sse"
)

// Limits of the meters. A response that is larger still goes to the client,
// but its usage is not read.
const (
	maxEventBytes = 4 << 20
	maxBodyBytes  = 8 << 20
)

// New returns an adapter for an OpenAI provider at baseURL. If apiKey is not
// empty, the adapter sends it as a bearer token.
func New(baseURL, apiKey string, rt http.RoundTripper) (*provider.HTTPAdapter, error) {
	return provider.NewHTTPAdapter(baseURL, func(h http.Header) {
		if apiKey != "" {
			h.Set("Authorization", "Bearer "+apiKey)
		}
	}, rt)
}

type usage struct {
	PromptTokens            int64          `json:"prompt_tokens"`
	CompletionTokens        int64          `json:"completion_tokens"`
	PromptTokensDetails     *inputDetails  `json:"prompt_tokens_details"`
	CompletionTokensDetails *outputDetails `json:"completion_tokens_details"`
}

func (u *usage) value() provider.Usage {
	return normalizeUsage(u.PromptTokens, u.CompletionTokens, u.PromptTokensDetails, u.CompletionTokensDetails)
}

type inputDetails struct {
	CachedTokens int64 `json:"cached_tokens"`
}

type outputDetails struct {
	ReasoningTokens int64 `json:"reasoning_tokens"`
}

// normalizeUsage subtracts cached tokens from the input total in both APIs.
func normalizeUsage(input, output int64, in *inputDetails, out *outputDetails) provider.Usage {
	var cached, reasoning int64
	if in != nil {
		cached = in.CachedTokens
	}
	if out != nil {
		reasoning = out.ReasoningTokens
	}
	return provider.Usage{
		InputTokens:     max(input-cached, 0),
		OutputTokens:    output,
		CacheReadTokens: cached,
		ReasoningTokens: reasoning,
	}
}

// streamState is the state and the methods that StreamMeter and
// ResponsesStreamMeter share.
type streamState struct {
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

// write feeds p to the parser, which calls event for each event. An event
// that is too large is an error that wraps provider.ErrMalformed.
func (m *streamState) write(p []byte, event func(sse.Event)) (int, error) {
	if m.err == nil {
		if err := m.parser.Feed(p, event); err != nil && m.err == nil {
			m.err = fmt.Errorf("%w: %w", provider.ErrMalformed, err)
		}
	}
	if m.err != nil {
		return 0, m.err
	}
	return len(p), nil
}

// TrackOutput makes the meter count the output of the stream, for Running.
// Call it before the first Write.
func (m *streamState) TrackOutput() { m.track = true }

// Running returns the usage of the stream so far. Before the usage
// arrives, the output tokens are an estimate from the bytes of the output
// deltas, with the ratio of provider.BytesPerToken. The bool is true if
// the usage arrived, so the input usage is known.
func (m *streamState) Running() (provider.Usage, bool) {
	u := m.u
	u.OutputTokens = max(u.OutputTokens, provider.TokensForBytes(m.outBytes))
	return u, m.seen
}

// Model returns the model that the stream names, or "".
func (m *streamState) Model() string {
	return m.model
}

// Usage implements provider.Meter.
func (m *streamState) Usage() (provider.Usage, bool) {
	return m.u, m.seen
}

// AtBoundary reports whether the stream so far ends between two events.
func (m *streamState) AtBoundary() bool {
	return m.parser.AtBoundary()
}

// StreamMeter reads the usage of a Chat Completions stream. With
// stream_options.include_usage, the last chunk before [DONE] has the usage.
type StreamMeter struct{ streamState }

// NewStreamMeter returns a new StreamMeter.
func NewStreamMeter() *StreamMeter {
	return &StreamMeter{streamState{parser: sse.NewParser(maxEventBytes)}}
}

// Write implements provider.Meter. An event that is too large, or an
// event with data that is not JSON, is an error that wraps
// provider.ErrMalformed.
func (m *StreamMeter) Write(p []byte) (int, error) { return m.write(p, m.event) }

var (
	usageKey = []byte(`"usage"`)
	deltaKey = []byte(`"delta"`)
)

var done = []byte("[DONE]")

// accepts skips [DONE], including on Responses-compatible servers that send it.
func (m *streamState) accepts(data []byte) bool {
	if m.err != nil || bytes.Equal(data, done) {
		return false
	}
	if !jsontext.Value(data).IsValid() {
		m.err = fmt.Errorf("%w: the data of an event is not JSON", provider.ErrMalformed)
		return false
	}
	return true
}

func (m *StreamMeter) event(e sse.Event) {
	if !m.accepts(e.Data) {
		return
	}
	if m.track && bytes.Contains(e.Data, deltaKey) {
		var v struct {
			Choices []struct {
				Delta struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
					ToolCalls        []struct {
						Function struct {
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if json.Unmarshal(e.Data, &v) == nil {
			for _, c := range v.Choices {
				m.outBytes += int64(len(c.Delta.Content) + len(c.Delta.ReasoningContent))
				for _, tc := range c.Delta.ToolCalls {
					m.outBytes += int64(len(tc.Function.Arguments))
				}
			}
		}
	}
	// Most chunks have no usage or "usage":null. Do not decode a chunk that
	// cannot have usage.
	if !bytes.Contains(e.Data, usageKey) {
		return
	}
	var v struct {
		Model string `json:"model"`
		Usage *usage `json:"usage"`
	}
	if json.Unmarshal(e.Data, &v) == nil && v.Usage != nil {
		m.u = v.Usage.value()
		m.seen = true
		m.model = v.Model
	}
}

// NewBodyMeter returns a meter for a Chat Completions response that is not
// a stream.
func NewBodyMeter() *provider.BodyMeter {
	return provider.NewBodyMeter(maxBodyBytes, parseBody)
}

func parseBody(b []byte) (provider.Usage, bool) {
	var v struct {
		Usage *usage `json:"usage"`
	}
	if json.Unmarshal(b, &v) != nil || v.Usage == nil {
		return provider.Usage{}, false
	}
	return v.Usage.value(), true
}
