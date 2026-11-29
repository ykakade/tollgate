package fakeprovider

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// responsesRequest holds the fields of a Responses API request that the
// fake provider reads.
type responsesRequest struct {
	Model           string         `json:"model"`
	Stream          bool           `json:"stream"`
	MaxOutputTokens int            `json:"max_output_tokens"`
	Input           jsontext.Value `json:"input"`
}

type responsesUsage struct {
	InputTokens         int                    `json:"input_tokens"`
	InputTokensDetails  responsesInputDetails  `json:"input_tokens_details"`
	OutputTokens        int                    `json:"output_tokens"`
	OutputTokensDetails responsesOutputDetails `json:"output_tokens_details"`
	TotalTokens         int                    `json:"total_tokens"`
}

type responsesInputDetails struct {
	CachedTokens int `json:"cached_tokens"`
}

type responsesOutputDetails struct {
	ReasoningTokens int `json:"reasoning_tokens"`
}

type responsesText struct {
	Type        string     `json:"type"`
	Text        string     `json:"text"`
	Annotations []struct{} `json:"annotations"`
}

type responsesMessage struct {
	Type    string          `json:"type"`
	ID      string          `json:"id"`
	Status  string          `json:"status"`
	Role    string          `json:"role"`
	Content []responsesText `json:"content"`
}

type responsesIncomplete struct {
	Reason string `json:"reason"`
}

// responseObject is a Responses API response. Usage is nil, and so null,
// before the response is complete.
type responseObject struct {
	ID                string               `json:"id"`
	Object            string               `json:"object"`
	CreatedAt         int64                `json:"created_at"`
	Status            string               `json:"status"`
	Error             *struct{}            `json:"error"`
	IncompleteDetails *responsesIncomplete `json:"incomplete_details"`
	Model             string               `json:"model"`
	Output            []responsesMessage   `json:"output"`
	Usage             *responsesUsage      `json:"usage"`
}

type responsesResponseEvent struct {
	Type           string         `json:"type"`
	SequenceNumber int            `json:"sequence_number"`
	Response       responseObject `json:"response"`
}

type responsesItemEvent struct {
	Type           string           `json:"type"`
	SequenceNumber int              `json:"sequence_number"`
	OutputIndex    int              `json:"output_index"`
	Item           responsesMessage `json:"item"`
}

type responsesPartEvent struct {
	Type           string        `json:"type"`
	SequenceNumber int           `json:"sequence_number"`
	ItemID         string        `json:"item_id"`
	OutputIndex    int           `json:"output_index"`
	ContentIndex   int           `json:"content_index"`
	Part           responsesText `json:"part"`
}

type responsesDeltaEvent struct {
	Type           string     `json:"type"`
	SequenceNumber int        `json:"sequence_number"`
	ItemID         string     `json:"item_id"`
	OutputIndex    int        `json:"output_index"`
	ContentIndex   int        `json:"content_index"`
	Delta          string     `json:"delta"`
	Logprobs       []struct{} `json:"logprobs"`
}

type responsesTextDoneEvent struct {
	Type           string     `json:"type"`
	SequenceNumber int        `json:"sequence_number"`
	ItemID         string     `json:"item_id"`
	OutputIndex    int        `json:"output_index"`
	ContentIndex   int        `json:"content_index"`
	Text           string     `json:"text"`
	Logprobs       []struct{} `json:"logprobs"`
}

func (s *Server) handleResponses(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	body, sc, ok := s.prelude(w, r, start, writeOpenAIError)
	if !ok {
		return
	}
	var req responsesRequest
	if err := json.Unmarshal(body, &req); err != nil {
		s.logRequest(r, start, http.StatusBadRequest, false, writeOpenAIError(w, http.StatusBadRequest, "The request body is not valid JSON."))
		return
	}
	if msg := validateResponses(req); msg != "" {
		s.logRequest(r, start, http.StatusBadRequest, false, writeOpenAIError(w, http.StatusBadRequest, msg))
		return
	}

	chunks, cut := s.reply(req.MaxOutputTokens)
	// The Responses API counts cached tokens as part of input_tokens.
	input, read, write := s.promptUsage(body)
	prompt := input + read + write
	usage := &responsesUsage{
		InputTokens:        prompt,
		InputTokensDetails: responsesInputDetails{CachedTokens: read},
		OutputTokens:       len(chunks),
		TotalTokens:        prompt + len(chunks),
	}
	if sc.kind == kindNoUsage {
		usage = nil
	}
	n := s.nextID()
	text := strings.Join(chunks, "")
	msg := responsesMessage{
		Type:    "message",
		ID:      fmt.Sprintf("msg_fake_%06d", n),
		Status:  "completed",
		Role:    "assistant",
		Content: []responsesText{{Type: "output_text", Text: text, Annotations: []struct{}{}}},
	}
	resp := responseObject{
		ID:        fmt.Sprintf("resp_fake_%06d", n),
		Object:    "response",
		CreatedAt: s.now().Unix(),
		Status:    "completed",
		Model:     req.Model,
		Output:    []responsesMessage{msg},
		Usage:     usage,
	}
	if cut {
		resp.Status = "incomplete"
		resp.IncompleteDetails = &responsesIncomplete{Reason: "max_output_tokens"}
		msg.Status = "incomplete"
		resp.Output = []responsesMessage{msg}
	}

	if req.Stream {
		err := s.startStream(w, sc).writeAll(r.Context(), responsesEvents(resp, chunks))
		s.logRequest(r, start, http.StatusOK, true, err)
		return
	}
	if err := sleep(r.Context(), s.bodyDelay(len(chunks))); err != nil {
		s.logRequest(r, start, 0, false, err)
		return
	}
	s.logRequest(r, start, http.StatusOK, false, writeBody(w, r, sc, resp))
}

// validateResponses returns a message for the client if req is not valid,
// or an empty string if it is valid.
func validateResponses(req responsesRequest) string {
	switch {
	case req.Model == "":
		return "The model field is missing. Add the model field and send the request again."
	case len(req.Input) == 0 || string(req.Input) == "null" || string(req.Input) == "[]" || string(req.Input) == `""`:
		return "The input field is missing or empty. Add the input text or one input item or more."
	}
	return ""
}

// responsesEvents returns the events of a Responses API stream for the
// final response resp, with one output_text.delta event for each chunk.
func responsesEvents(resp responseObject, chunks []string) []sseEvent {
	var events []sseEvent
	add := func(name string, v any, token bool) {
		events = append(events, sseEvent{name: name, v: v, token: token})
	}
	seq := func() int { return len(events) }

	started := resp
	started.Status, started.IncompleteDetails, started.Output, started.Usage = "in_progress", nil, []responsesMessage{}, nil
	add("response.created", responsesResponseEvent{Type: "response.created", SequenceNumber: seq(), Response: started}, false)
	add("response.in_progress", responsesResponseEvent{Type: "response.in_progress", SequenceNumber: seq(), Response: started}, false)

	final := resp.Output[0]
	item := final
	item.Status, item.Content = "in_progress", []responsesText{}
	add("response.output_item.added", responsesItemEvent{Type: "response.output_item.added", SequenceNumber: seq(), Item: item}, false)
	empty := responsesText{Type: "output_text", Text: "", Annotations: []struct{}{}}
	add("response.content_part.added", responsesPartEvent{Type: "response.content_part.added", SequenceNumber: seq(), ItemID: item.ID, Part: empty}, false)
	for _, c := range chunks {
		add("response.output_text.delta", responsesDeltaEvent{Type: "response.output_text.delta", SequenceNumber: seq(), ItemID: item.ID, Delta: c, Logprobs: []struct{}{}}, true)
	}
	text := final.Content[0]
	add("response.output_text.done", responsesTextDoneEvent{Type: "response.output_text.done", SequenceNumber: seq(), ItemID: item.ID, Text: text.Text, Logprobs: []struct{}{}}, false)
	add("response.content_part.done", responsesPartEvent{Type: "response.content_part.done", SequenceNumber: seq(), ItemID: item.ID, Part: text}, false)
	add("response.output_item.done", responsesItemEvent{Type: "response.output_item.done", SequenceNumber: seq(), Item: final}, false)

	last := "response.completed"
	if resp.Status == "incomplete" {
		last = "response.incomplete"
	}
	add(last, responsesResponseEvent{Type: last, SequenceNumber: seq(), Response: resp}, false)
	return events
}
