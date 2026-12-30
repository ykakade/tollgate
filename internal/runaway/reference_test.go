package runaway

import (
	"bytes"
	"encoding/json/v2"
	"slices"

	"github.com/ykakade/tollgate/internal/config"
)

// The reference implementations in this file are the original Scan and
// ScanResponses. The differential test compares the lazy scan with them.

type refResult struct {
	text   []byte
	failed bool
}

func openaiResultRef(raw []byte) refResult {
	return refResult{text: maskVolatile(raw), failed: Failed(raw)}
}

func anthropicMessageRef(raw []byte, results map[string]refResult) ([]use, messageKind) {
	var m anthropicMsg
	if json.Unmarshal(raw, &m) != nil {
		return nil, other
	}
	var blocks []anthropicBlock
	if m.Content.Kind() == '[' {
		_ = json.Unmarshal(m.Content, &blocks)
	}
	switch m.Role {
	case "user":
		for _, b := range blocks {
			if b.Type == "tool_result" && b.ToolUseID != "" {
				results[b.ToolUseID] = refResult{text: maskDigits(resultText(b.Content)), failed: b.IsError}
			}
		}
		return nil, other
	case "assistant":
		var uses []use
		tools := 0
		for _, b := range blocks {
			if b.Type != "tool_use" {
				continue
			}
			tools++
			if r, ok := results[b.ID]; ok && r.failed {
				uses = append(uses, use{tool: b.Name, key: fingerprint(b.Name, b.Input, r.text)})
			}
		}
		if tools == 0 {
			return nil, assistantText
		}
		return uses, toolTurn
	}
	return nil, other
}

func openaiMessageRef(raw []byte, results map[string]refResult) ([]use, messageKind) {
	var m openaiMsg
	if json.Unmarshal(raw, &m) != nil {
		return nil, other
	}
	switch m.Role {
	case "tool":
		if m.ToolCallID != "" {
			results[m.ToolCallID] = openaiResultRef(resultText(m.Content))
		}
		return nil, other
	case "assistant":
		if len(m.ToolCalls) == 0 {
			return nil, assistantText
		}
		var uses []use
		for _, c := range m.ToolCalls {
			if r, ok := results[c.ID]; ok && r.failed {
				uses = append(uses, use{tool: c.Function.Name, key: fingerprint(c.Function.Name, []byte(c.Function.Arguments), r.text)})
			}
		}
		return uses, toolTurn
	}
	return nil, other
}

func scanRef(api config.API, msgs Messages, window int) (Finding, bool) {
	if window <= 0 {
		return Finding{}, false
	}
	marker, parse := anthropicMarker, anthropicMessageRef
	if api == config.APIOpenAI {
		marker, parse = openaiMarker, openaiMessageRef
	}
	results := make(map[string]refResult)
	var turns [][]use
	latest := -1
	for i := msgs.MessageCount() - 1; i >= 0 && len(turns) < window; i-- {
		raw := msgs.Message(i)
		if !bytes.Contains(raw, marker) {
			if latest < 0 && isAssistant(raw) {
				return Finding{}, false
			}
			continue
		}
		uses, kind := parse(raw, results)
		switch kind {
		case toolTurn:
			if latest < 0 {
				latest = i
			}
			turns = append(turns, uses)
		case assistantText:
			if latest < 0 {
				return Finding{}, false
			}
		}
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

func scanResponsesRef(items Messages, window int) (Finding, bool) {
	if window <= 0 {
		return Finding{}, false
	}
	results := make(map[string]refResult)
	var turns [][]use
	latest := -1
	var (
		inTurn, hasCall, hasText bool
		uses                     []use
		last                     int
	)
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
				results[it.CallID] = openaiResultRef(resultText(it.Output))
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
