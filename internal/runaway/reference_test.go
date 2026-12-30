package runaway

import (
	"bytes"
	"encoding/json/v2"
	"regexp"
	"slices"
	"strconv"
	"testing"

	"github.com/ykakade/tollgate/internal/config"
)

// The reference implementations in this file are the original regexp
// implementations of Failed, maskVolatile, Scan and ScanResponses. The
// differential tests compare the optimized functions with them.

const refExitCodePattern = `(?i)\b(?:exit(?:ed)?(?:[ _-]?(?:code|status)| with (?:code|status))|return[ _-]?code)"?\s*[:=]?\s*(-?\d+)`

const refErrorTextPattern = `(?im)^\s*(?:\S+:\d+(?::\d+)?:\s*)?(?:fatal error|error|fatal|panic)(?:\[[^\]\n]*\])?:` +
	`|\berror TS\d+` +
	`|(?m)^\s*(?:[\w$]+\.)*[\w$]*(?:Error|Exception)\b:` +
	`|Traceback \(most recent call last\)` +
	`|(?m)^(?:--- )?FAIL\b|(?m)^\s*FAILED\b` +
	`|\*\*\* \[[^\]\n]*\] Error \d+` +
	`|npm ERR!|command not found|No such file or directory|Permission denied` +
	`|"error"\s*:\s*(?:"[^"]|\{\s*"|\[\s*[^\]\s])|"is_error"\s*:\s*true|"(?:success|ok)"\s*:\s*false`

var (
	refExitCode  = regexp.MustCompile(refExitCodePattern)
	refErrorText = regexp.MustCompile(refErrorTextPattern)
)

func failedRef(text []byte) bool {
	for _, part := range scanParts(text) {
		if m := refExitCode.FindSubmatch(part); m != nil {
			n, err := strconv.Atoi(string(m[1]))
			return err != nil || n != 0
		}
	}
	for _, part := range scanParts(text) {
		if refErrorText.Match(part) {
			return true
		}
	}
	return false
}

var refVolatile = []struct {
	re   *regexp.Regexp
	with []byte
}{
	{regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}(?:[T ]\d{2}:\d{2}(?::\d{2})?(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?)?`), []byte("<time>")},
	{regexp.MustCompile(`\b\d{1,2}:\d{2}:\d{2}(?:[.,]\d+)?\b`), []byte("<time>")},
	{regexp.MustCompile(`\b(?:\d+(?:\.\d+)?(?:ns|µs|us|ms|s|m|h))+\b`), []byte("<dur>")},
	{regexp.MustCompile(`(?i)\b\d+(?:\.\d+)? ?(?:milliseconds?|seconds?|secs?|minutes?|mins?|hours?)\b`), []byte("<dur>")},
	{regexp.MustCompile(`("(?:duration|elapsed|wall_time|took)[a-z_]*"\s*:\s*)\d+(?:\.\d+)?`), []byte("${1}0")},
	{regexp.MustCompile(`\b0x[0-9a-fA-F]+\b`), []byte("0x0")},
	{regexp.MustCompile(`(?i)\b(pid[ :=#]*)\d+`), []byte("${1}0")},
}

func maskVolatileRef(b []byte) []byte {
	for _, v := range refVolatile {
		b = v.re.ReplaceAll(b, v.with)
	}
	return b
}

type refResult struct {
	text   []byte
	failed bool
}

func openaiResultRef(raw []byte) refResult {
	return refResult{text: maskVolatileRef(raw), failed: failedRef(raw)}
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

func TestMaskVolatileCaseSensitive(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
	}{
		{"JSON duration", `{"duration": 5}`},
		{"JSON Duration", `"Duration": 5`},
		{"JSON DURATION_MS", `"DURATION_MS": 5`},
		{"JSON duration_Ms", `"duration_Ms": 5`},
		{"JSON Kelvin sign", "\"too\u212a\": 5"},
		{"JSON long s", "\"wall_time\u017f\": 5"},
		{"hex uppercase X", `0X1F`},
		{"compact uppercase MS", `5MS`},
		{"compact uppercase H", `5H`},
		{"date lowercase t and z", `2026-11-29t15:04:05z`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := string(maskVolatile([]byte(tc.in)))
			want := string(maskVolatileRef([]byte(tc.in)))
			if got != want {
				t.Errorf("maskVolatile(%q) = %q, reference = %q", tc.in, got, want)
			}
		})
	}
}
