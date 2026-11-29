package sdk_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/openai/openai-go/v3"
	ooption "github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/responses"

	"github.com/ykakade/tollgate/internal/fakeprovider"
)

func responsesParams() responses.ResponseNewParams {
	return responses.ResponseNewParams{
		Model: "gpt-test",
		Input: responses.ResponseNewParamsInputUnion{OfString: openai.String("Say hello.")},
	}
}

func checkResponse(t *testing.T, r *responses.Response) {
	t.Helper()
	if got := r.OutputText(); got != fakeprovider.Reply {
		t.Errorf("output text = %q, want %q", got, fakeprovider.Reply)
	}
	if r.Status != responses.ResponseStatusCompleted || r.ID == "" || r.Model != "gpt-test" {
		t.Errorf("status %q, id %q, model %q", r.Status, r.ID, r.Model)
	}
	if r.Usage.InputTokens <= 0 || r.Usage.OutputTokens != replyTokens || r.Usage.TotalTokens != r.Usage.InputTokens+r.Usage.OutputTokens {
		t.Errorf("usage = %+v, want %d output tokens", r.Usage, replyTokens)
	}
}

// streamResponse reads a Responses API stream and returns the text of the
// deltas and the response of the last event.
func streamResponse(t *testing.T, client openai.Client) (string, *responses.Response) {
	t.Helper()
	stream := client.Responses.NewStreaming(t.Context(), responsesParams())
	var text strings.Builder
	var last *responses.Response
	for stream.Next() {
		ev := stream.Current()
		switch ev.Type {
		case "response.output_text.delta":
			text.WriteString(ev.Delta)
		case "response.completed":
			r := ev.AsResponseCompleted().Response
			last = &r
		}
	}
	if err := stream.Err(); err != nil {
		t.Fatalf("stream: %v", err)
	}
	if last == nil {
		t.Fatal("the stream has no response.completed event")
	}
	return text.String(), last
}

func TestOpenAIResponse(t *testing.T) {
	client := newOpenAI(t)
	r, err := client.Responses.New(t.Context(), responsesParams())
	if err != nil {
		t.Fatalf("Responses.New: %v", err)
	}
	checkResponse(t, r)
}

func TestOpenAIResponseStream(t *testing.T) {
	text, r := streamResponse(t, newOpenAI(t))
	if text != fakeprovider.Reply {
		t.Errorf("delta text = %q, want %q", text, fakeprovider.Reply)
	}
	checkResponse(t, r)
}

func TestGatewayOpenAIResponses(t *testing.T) {
	client := gatewayOpenAI(t, newFakeProvider(t).URL)
	r, err := client.Responses.New(t.Context(), responsesParams())
	if err != nil {
		t.Fatalf("Responses.New: %v", err)
	}
	checkResponse(t, r)

	text, last := streamResponse(t, client)
	if text != fakeprovider.Reply {
		t.Errorf("delta text = %q, want %q", text, fakeprovider.Reply)
	}
	checkResponse(t, last)
}

// TestGatewayResponsesBudgetErrorNotRetried checks that the SDK reads the
// 402 error of the Responses API and does not send the request again.
func TestGatewayResponsesBudgetErrorNotRetried(t *testing.T) {
	url, key, hits := newGatewayWith(t, newFakeProvider(t).URL, "    budgets: [{window: month, limit_usd: 0.000001}]")
	o := openai.NewClient(ooption.WithBaseURL(url+"/v1"), ooption.WithAPIKey(key))
	_, err := o.Responses.New(t.Context(), responsesParams())
	if apiErr, ok := errors.AsType[*openai.Error](err); !ok || apiErr.StatusCode != http.StatusPaymentRequired || apiErr.Code != "budget_exceeded" || !strings.Contains(apiErr.Message, "does not have sufficient budget") {
		t.Errorf("openai error = %v, want a 402 with code budget_exceeded", err)
	}
	if n := hits.Load(); n != 1 {
		t.Errorf("the OpenAI SDK sent %d requests, want 1", n)
	}
	stream := o.Responses.NewStreaming(t.Context(), responsesParams())
	for stream.Next() {
	}
	if apiErr, ok := errors.AsType[*openai.Error](stream.Err()); !ok || apiErr.StatusCode != http.StatusPaymentRequired {
		t.Errorf("stream error = %v, want a 402", stream.Err())
	}
}

func TestGatewayResponsesStreamErrorEvent(t *testing.T) {
	up := stall("event: response.created\n" +
		`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_1","object":"response","status":"in_progress","model":"gpt-test","output":[],"usage":null}}` + "\n\n")
	t.Cleanup(up.Close)
	client := gatewayOpenAI(t, up.URL)
	stream := client.Responses.NewStreaming(t.Context(), responsesParams())
	var failed *responses.ResponseFailedEvent
	for stream.Next() {
		if ev := stream.Current(); ev.Type == "response.failed" {
			f := ev.AsResponseFailed()
			failed = &f
		}
	}
	if err := stream.Err(); err != nil {
		t.Fatalf("stream error = %v, want a response.failed event", err)
	}
	if failed == nil || failed.Response.Status != responses.ResponseStatusFailed || failed.Response.Error.Code != "server_error" || !strings.Contains(failed.Response.Error.Message, "idle timeout") {
		t.Errorf("response.failed event = %+v, want the idle timeout message", failed)
	}
}
