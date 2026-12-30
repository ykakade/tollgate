// Package runaway finds agents that send the same failed tool use again and
// again, so that Tollgate can stop them before they spend the budget (ADR
// 0034).
//
// Each request of an agent holds the full conversation, so the body shows
// the recent tool turns and their results. Scan reads them and needs no
// state. Guard remembers the refusals, so that a person can change the
// request and continue after a refusal.
package runaway

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"

	"github.com/ykakade/tollgate/internal/config"
)

// Messages is the messages array of a request body.
type Messages interface {
	// MessageCount returns the number of messages.
	MessageCount() int
	// Message returns the raw JSON of message i.
	Message(i int) []byte
}

// Finding is a failed tool use of the latest tool turn, and the number of
// recent tool turns that have the same failed tool use.
type Finding struct {
	// Tool is the name of the tool.
	Tool string
	// Key identifies the failed tool use: a hash of the tool name, the
	// input and the result, as 32 hex digits.
	Key string
	// Repeats is the number of the scanned tool turns that have this
	// failed tool use, the latest tool turn included.
	Repeats int
	// Turns is the number of tool turns that Scan read. It is at most the
	// window.
	Turns int
	// Position is the index of the latest tool turn in the messages array.
	// A new tool turn has a larger index, so Guard uses it to find a new
	// repeat.
	Position int
}

// use is one failed tool use of a tool turn.
type use struct {
	tool string
	key  string
}

// rawUse is a tool use before its result is judged.
type rawUse struct {
	tool   string
	input  []byte
	result *result
}

// result is the result of one tool use. Most results are never needed, so
// Scan keeps the raw JSON content and reads its text only when a failed tool
// use needs it (see outcome).
type result struct {
	// content is the raw JSON content of the result.
	content jsontext.Value
	// isError is the is_error flag of an Anthropic result.
	isError bool
	// guess is true for an OpenAI result: Failed finds the failure in the
	// text (ADR 0040).
	guess bool
	// done is true after outcome has judged the result.
	done bool
	// failed is true if the result counts as a failure.
	failed bool
	// text is the masked text of a failed result.
	text []byte
}

// outcome returns the masked text of the result and true if the result
// counts as a failure. An Anthropic result masks each run of digits (see
// maskDigits), an OpenAI result only the values that maskVolatile finds.
func (r *result) outcome() ([]byte, bool) {
	if r.done {
		return r.text, r.failed
	}
	r.done = true
	if !r.guess {
		if !r.isError {
			return nil, false
		}
		r.text = maskDigits(resultText(r.content))
		r.failed = true
		return r.text, true
	}
	text := resultText(r.content)
	if !Failed(text) {
		return nil, false
	}
	r.text = maskVolatile(text)
	r.failed = true
	return r.text, true
}

// matcher holds the failed uses of the latest tool turn and counts the
// turns that repeat each of them.
type matcher struct {
	// latest is the failed uses of the latest tool turn, in the order
	// that Scan reads them.
	latest []use
	// counts is the number of turns with a failed use of each key of the
	// latest tool turn.
	counts map[string]int
	// wanted holds the tool names and canonical inputs of the latest
	// tool turn, so that older results are judged only for matching uses.
	wanted map[string]map[string]struct{}
}

// start judges the uses of the latest tool turn.
func startMatcher(raw []rawUse) (*matcher, bool) {
	m := &matcher{
		counts: make(map[string]int),
		wanted: make(map[string]map[string]struct{}),
	}
	for _, u := range raw {
		if u.result == nil {
			continue
		}
		text, failed := u.result.outcome()
		if !failed {
			continue
		}
		in := canonicalInput(u.input)
		key := fingerprintCanonical(u.tool, in, text)
		m.latest = append(m.latest, use{tool: u.tool, key: key})
		m.counts[key] = 1
		byTool := m.wanted[u.tool]
		if byTool == nil {
			byTool = make(map[string]struct{})
			m.wanted[u.tool] = byTool
		}
		byTool[string(in)] = struct{}{}
	}
	return m, len(m.latest) > 0
}

// addTurn judges the matching uses of an older tool turn and counts the
// keys it repeats.
func (m *matcher) addTurn(raw []rawUse) {
	var seen map[string]struct{}
	for _, u := range raw {
		if u.result == nil {
			continue
		}
		byTool := m.wanted[u.tool]
		if byTool == nil {
			continue
		}
		in := canonicalInput(u.input)
		if _, ok := byTool[string(in)]; !ok {
			continue
		}
		text, failed := u.result.outcome()
		if !failed {
			continue
		}
		key := fingerprintCanonical(u.tool, in, text)
		if _, tracked := m.counts[key]; !tracked {
			continue
		}
		if seen == nil {
			seen = make(map[string]struct{})
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		m.counts[key]++
	}
}

// finding returns the failed use of the latest tool turn with the most
// repeats. The first use wins a tie.
func (m *matcher) finding(turns, latest int) (Finding, bool) {
	var best Finding
	for _, u := range m.latest {
		if n := m.counts[u.key]; n > best.Repeats {
			best = Finding{Tool: toolName(u.tool), Key: u.key, Repeats: n}
		}
	}
	if best.Repeats == 0 {
		return Finding{}, false
	}
	best.Turns, best.Position = turns, latest
	return best, true
}

// Markers that a message must contain to be a tool turn or to hold a tool
// result. Scan skips other messages without a decode.
var (
	anthropicMarker = []byte("tool_use")  // "tool_use" blocks and "tool_use_id"
	openaiMarker    = []byte("tool_call") // "tool_calls" and "tool_call_id"
)

// Scan reads the last window tool turns of msgs and returns the failed tool
// use of the latest tool turn that is in the most of these turns.
//
// A tool turn is an assistant message with one or more tool uses. For the
// Anthropic API, a tool use failed if its tool_result has is_error set to
// true. The OpenAI API has no such flag, so Failed guesses the failure from
// the text of the result (ADR 0040). Two failed tool uses match if they
// have the same tool name, the same input after JSON canonicalization, and
// the same result after masking: for the Anthropic API each run of digits,
// for the OpenAI API only durations, times, dates, addresses and process
// IDs (see maskVolatile).
//
// The bool is false if the latest assistant message has no tool use, or if
// no tool use of the latest tool turn failed.
func Scan(api config.API, msgs Messages, window int) (Finding, bool) {
	if window <= 0 {
		return Finding{}, false
	}
	marker, parse := anthropicMarker, anthropicMessage
	if api == config.APIOpenAI {
		marker, parse = openaiMarker, openaiMessage
	}
	results := make(map[string]*result)
	var m *matcher
	turns, latest := 0, -1
	for i := msgs.MessageCount() - 1; i >= 0 && turns < window; i-- {
		raw := msgs.Message(i)
		if !bytes.Contains(raw, marker) {
			if latest < 0 && isAssistant(raw) {
				// The latest answer of the model used no tool, so the
				// agent does not repeat a tool use now.
				return Finding{}, false
			}
			continue
		}
		rawUses, kind := parse(raw, results)
		switch kind {
		case toolTurn:
			if latest < 0 {
				latest = i
				var ok bool
				m, ok = startMatcher(rawUses)
				if !ok {
					return Finding{}, false
				}
			} else {
				m.addTurn(rawUses)
			}
			turns++
		case assistantText:
			if latest < 0 {
				return Finding{}, false
			}
		}
	}
	if m == nil {
		return Finding{}, false
	}
	return m.finding(turns, latest)
}

// maxToolName is the longest tool name in a Finding, in bytes. The name
// comes from the client and goes into logs and error messages.
const maxToolName = 128

// toolName returns the tool name for a Finding: valid UTF-8, with at most
// maxToolName bytes.
func toolName(s string) string {
	if len(s) > maxToolName {
		s = s[:maxToolName]
	}
	return strings.ToValidUTF8(s, "")
}

// messageKind is the kind of a message for Scan.
type messageKind int

const (
	// other is a message with no tool use, for example a user message
	// with tool results.
	other messageKind = iota
	// toolTurn is an assistant message with one or more tool uses.
	toolTurn
	// assistantText is an assistant message with no tool use.
	assistantText
)

// isAssistant reports whether the raw message has the role "assistant". It
// reads only the role member.
func isAssistant(raw []byte) bool {
	dec := jsontext.NewDecoder(bytes.NewBuffer(raw))
	if tok, err := dec.ReadToken(); err != nil || tok.Kind() != '{' {
		return false
	}
	for dec.PeekKind() == '"' {
		tok, err := dec.ReadToken()
		if err != nil {
			return false
		}
		if tok.String() == "role" {
			v, err := dec.ReadValue()
			return err == nil && string(v) == `"assistant"`
		}
		if err := dec.SkipValue(); err != nil {
			return false
		}
	}
	return false
}

type anthropicMsg struct {
	Role    string         `json:"role"`
	Content jsontext.Value `json:"content"`
}

type anthropicBlock struct {
	Type      string         `json:"type"`
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Input     jsontext.Value `json:"input"`
	ToolUseID string         `json:"tool_use_id"`
	Content   jsontext.Value `json:"content"`
	IsError   bool           `json:"is_error"`
}

// anthropicMessage reads one message of the Anthropic API. It adds the
// tool results of a user message to results, and returns the tool uses of
// an assistant message.
func anthropicMessage(raw []byte, results map[string]*result) ([]rawUse, messageKind) {
	var m anthropicMsg
	if json.Unmarshal(raw, &m) != nil {
		return nil, other
	}
	var blocks []anthropicBlock
	if m.Content.Kind() == '[' {
		// A block that is not valid makes the message count as text.
		_ = json.Unmarshal(m.Content, &blocks)
	}
	switch m.Role {
	case "user":
		for _, b := range blocks {
			if b.Type == "tool_result" && b.ToolUseID != "" {
				results[b.ToolUseID] = &result{content: b.Content, isError: b.IsError}
			}
		}
		return nil, other
	case "assistant":
		var uses []rawUse
		tools := 0
		for _, b := range blocks {
			if b.Type != "tool_use" {
				continue
			}
			tools++
			if r, ok := results[b.ID]; ok {
				uses = append(uses, rawUse{tool: b.Name, input: b.Input, result: r})
			}
		}
		if tools == 0 {
			return nil, assistantText
		}
		return uses, toolTurn
	}
	return nil, other
}

type openaiMsg struct {
	Role       string         `json:"role"`
	Content    jsontext.Value `json:"content"`
	ToolCallID string         `json:"tool_call_id"`
	ToolCalls  []openaiCall   `json:"tool_calls"`
}

type openaiCall struct {
	ID       string `json:"id"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// openaiMessage reads one message of the OpenAI API. It adds the result of
// a tool message to results, and returns the tool uses of an assistant
// message.
func openaiMessage(raw []byte, results map[string]*result) ([]rawUse, messageKind) {
	var m openaiMsg
	if json.Unmarshal(raw, &m) != nil {
		return nil, other
	}
	switch m.Role {
	case "tool":
		if m.ToolCallID != "" {
			results[m.ToolCallID] = &result{content: m.Content, guess: true}
		}
		return nil, other
	case "assistant":
		if len(m.ToolCalls) == 0 {
			return nil, assistantText
		}
		var uses []rawUse
		for _, c := range m.ToolCalls {
			if r, ok := results[c.ID]; ok {
				uses = append(uses, rawUse{tool: c.Function.Name, input: []byte(c.Function.Arguments), result: r})
			}
		}
		return uses, toolTurn
	}
	return nil, other
}

// canonicalInput returns the canonical JSON of input if input is valid
// JSON, so that the order of the members and white space do not change the
// key. Otherwise it returns input.
func canonicalInput(input []byte) []byte {
	in := jsontext.Value(slices.Clone(input))
	if in.Canonicalize() != nil {
		return input
	}
	return in
}

// fingerprint returns the key of a failed tool use. The input is
// canonicalized if it is valid JSON, so the order of the members and white
// space do not change the key.
func fingerprint(tool string, input, text []byte) string {
	return fingerprintCanonical(tool, canonicalInput(input), text)
}

// fingerprintCanonical returns the key of a failed tool use from its
// canonical input.
func fingerprintCanonical(tool string, input, text []byte) string {
	h := sha256.New()
	for _, part := range [][]byte{[]byte(tool), input, text} {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(part)))
		h.Write(n[:])
		h.Write(part)
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// resultText returns the text of a tool result: a JSON string, or the text
// parts of an array of content blocks. A text part has the type "text",
// "input_text" or "output_text". Other parts, such as images, add their raw
// JSON.
func resultText(v jsontext.Value) []byte {
	switch v.Kind() {
	case '"':
		s, err := jsontext.AppendUnquote(nil, v)
		if err != nil {
			return v
		}
		return s
	case '[':
		var parts []jsontext.Value
		if json.Unmarshal(v, &parts) != nil {
			return v
		}
		var out []byte
		for i, p := range parts {
			if i > 0 {
				out = append(out, '\n')
			}
			var t struct {
				Type string `json:"type"`
				Text string `json:"text"`
			}
			if json.Unmarshal(p, &t) == nil && (t.Type == "text" || t.Type == "input_text" || t.Type == "output_text") {
				out = append(out, t.Text...)
			} else {
				out = append(out, p...)
			}
		}
		return out
	}
	return nil
}

// maskDigits returns b with each run of ASCII digits replaced by one "0".
// Time stamps, durations and process IDs then do not make two errors
// different.
func maskDigits(b []byte) []byte {
	out := make([]byte, 0, len(b))
	digits := false
	for _, c := range b {
		if c >= '0' && c <= '9' {
			if !digits {
				out = append(out, '0')
			}
			digits = true
			continue
		}
		digits = false
		out = append(out, c)
	}
	return out
}
