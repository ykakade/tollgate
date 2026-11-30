package openai

import (
	"bytes"
	"encoding/json/v2"

	"github.com/ykakade/tollgate/internal/provider"
	"github.com/ykakade/tollgate/internal/sse"
)

// responsesUsage holds the usage fields of the Responses API.
type responsesUsage struct {
	InputTokens         int64          `json:"input_tokens"`
	OutputTokens        int64          `json:"output_tokens"`
	InputTokensDetails  *inputDetails  `json:"input_tokens_details"`
	OutputTokensDetails *outputDetails `json:"output_tokens_details"`
}

func (u *responsesUsage) value() provider.Usage {
	return normalizeUsage(u.InputTokens, u.OutputTokens, u.InputTokensDetails, u.OutputTokensDetails)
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
type ResponsesStreamMeter struct{ streamState }

// NewResponsesStreamMeter returns a new ResponsesStreamMeter.
func NewResponsesStreamMeter() *ResponsesStreamMeter {
	return &ResponsesStreamMeter{streamState{parser: sse.NewParser(maxEventBytes)}}
}

// Write implements provider.Meter. An event that is too large, or an
// event with data that is not JSON, is an error that wraps
// provider.ErrMalformed.
func (m *ResponsesStreamMeter) Write(p []byte) (int, error) { return m.write(p, m.event) }

// responseKey is in the data of each event that has a response object.
var responseKey = []byte(`"response"`)

func (m *ResponsesStreamMeter) event(e sse.Event) {
	if !m.accepts(e.Data) {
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
