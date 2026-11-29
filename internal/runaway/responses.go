package runaway

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
)

// The kinds of Responses API input items for ScanResponses.
type itemKind int

const (
	// itemOther is an item that ends a model turn, for example a user
	// message.
	itemOther itemKind = iota
	// itemModel is an output item of the model that is not a tool call,
	// for example a reasoning item.
	itemModel
	// itemText is an assistant message.
	itemText
	// itemCall is a tool call of the model.
	itemCall
	// itemOutput is the result of a tool call.
	itemOutput
)

// callMarker is in each tool call item and each tool result item: in the
// type and in the call_id member. ScanResponses decodes only the "type"
// and "role" members of other items.
var callMarker = []byte("call")

type responsesItem struct {
	Type      string         `json:"type"`
	Role      string         `json:"role"`
	CallID    string         `json:"call_id"`
	Name      string         `json:"name"`
	Arguments string         `json:"arguments"`
	Input     jsontext.Value `json:"input"`
	Action    jsontext.Value `json:"action"`
	Output    jsontext.Value `json:"output"`
}

// ScanResponses is Scan for the input items of a Responses API request,
// for example from Codex CLI (ADR 0040).
//
// A tool turn is a run of model output items, with no user message or tool
// result between them, that has one or more tool calls: function_call,
// custom_tool_call or local_shell_call items. A tool result is a
// function_call_output, custom_tool_call_output or local_shell_call_output
// item with the same call_id. Failed guesses the failure from the text of
// the result, and the result is compared after maskVolatile, as for the
// Chat Completions API.
//
// The bool is false if the latest model turn has no tool call, or if no
// tool call of the latest tool turn failed.
func ScanResponses(items Messages, window int) (Finding, bool) {
	if window <= 0 {
		return Finding{}, false
	}
	results := make(map[string]result)
	var turns [][]use
	latest := -1
	// The model turn that the loop is in, from its last item.
	var (
		inTurn, hasCall, hasText bool
		uses                     []use
		last                     int
	)
	// end finishes the current model turn. It returns false if the latest
	// model turn has no tool call.
	end := func() bool {
		if !inTurn {
			return true
		}
		inTurn = false
		if hasCall {
			if latest < 0 {
				latest = last
			}
			turns = append(turns, uses)
		} else if hasText && latest < 0 {
			return false
		}
		hasCall, hasText, uses = false, false, nil
		return true
	}
	for i := items.MessageCount() - 1; i >= 0 && len(turns) < window; i-- {
		raw := items.Message(i)
		kind, it := parseItem(raw)
		switch kind {
		case itemOutput:
			if !end() {
				return Finding{}, false
			}
			if it.CallID != "" {
				results[it.CallID] = openaiResult(resultText(it.Output))
			}
		case itemOther:
			if !end() {
				return Finding{}, false
			}
		default:
			if !inTurn {
				inTurn, last = true, i
			}
			switch kind {
			case itemText:
				hasText = true
			case itemCall:
				hasCall = true
				if r, ok := results[it.CallID]; ok && it.CallID != "" && r.failed {
					uses = append(uses, use{tool: callName(it), key: fingerprint(callName(it), callInput(it), r.text)})
				}
			}
		}
	}
	if len(turns) < window && !end() {
		return Finding{}, false
	}
	if len(turns) == 0 {
		return Finding{}, false
	}
	var best Finding
	for _, u := range turns[0] {
		n := 0
		for _, t := range turns {
			if slices.ContainsFunc(t, func(v use) bool { return v.key == u.key }) {
				n++
			}
		}
		if n > best.Repeats {
			best = Finding{Tool: toolName(u.tool), Key: u.key, Repeats: n}
		}
	}
	if best.Repeats == 0 {
		return Finding{}, false
	}
	best.Turns, best.Position = len(turns), latest
	return best, true
}

// parseItem returns the kind of a Responses API input item. It decodes the
// full item only for a tool call or a tool result.
func parseItem(raw []byte) (itemKind, responsesItem) {
	var it responsesItem
	if bytes.Contains(raw, callMarker) {
		if json.Unmarshal(raw, &it) != nil {
			return itemOther, it
		}
	} else if !itemHead(raw, &it) {
		return itemOther, it
	}
	switch it.Type {
	case "function_call", "custom_tool_call", "local_shell_call":
		return itemCall, it
	case "function_call_output", "custom_tool_call_output", "local_shell_call_output":
		return itemOutput, it
	case "reasoning":
		return itemModel, it
	case "message", "":
		if it.Role == "assistant" {
			return itemText, it
		}
	}
	return itemOther, it
}

// itemHead reads only the type and role members of an item.
func itemHead(raw []byte, it *responsesItem) bool {
	dec := jsontext.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.ReadToken(); err != nil || tok.Kind() != '{' {
		return false
	}
	for dec.PeekKind() == '"' {
		tok, err := dec.ReadToken()
		if err != nil {
			return false
		}
		name := tok.String()
		if (name == "type" || name == "role") && dec.PeekKind() == '"' {
			v, err := dec.ReadToken()
			if err != nil {
				return false
			}
			if name == "type" {
				it.Type = v.String()
			} else {
				it.Role = v.String()
			}
			continue
		}
		if err := dec.SkipValue(); err != nil {
			return false
		}
	}
	return true
}

// callName returns the tool name of a tool call item.
func callName(it responsesItem) string {
	if it.Type == "local_shell_call" {
		return "local_shell"
	}
	return it.Name
}

// callInput returns the input of a tool call item: the arguments of a
// function call, the input of a custom tool call, or the action of a local
// shell call.
func callInput(it responsesItem) []byte {
	switch it.Type {
	case "custom_tool_call":
		if it.Input.Kind() == '"' {
			if s, err := jsontext.AppendUnquote(nil, it.Input); err == nil {
				return s
			}
		}
		return it.Input
	case "local_shell_call":
		return it.Action
	default:
		return []byte(it.Arguments)
	}
}
