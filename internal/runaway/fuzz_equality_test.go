package runaway

import (
	"fmt"
	"strings"
	"testing"

	"github.com/ykakade/tollgate/internal/config"
)

const fuzzGenLimit = 2*failScanBytes + 4096

func genTokens(data []byte, tokens []string, limit int) []byte {
	var out []byte
	for i := 0; i < len(data) && len(out) < limit; {
		sel := int(data[i])
		i++
		count := 1
		if i < len(data) {
			count = int(data[i]) + 1
			i++
		}
		tok := tokens[sel%len(tokens)]
		for range count {
			if len(out)+len(tok) > limit {
				return out
			}
			out = append(out, tok...)
		}
	}
	return out
}

func tokenIndex(tokens []string, s string) byte {
	for i, t := range tokens {
		if t == s {
			return byte(i)
		}
	}
	panic("missing token " + s)
}

func encodeRun(tokens []string, token string, count int) []byte {
	idx := tokenIndex(tokens, token)
	var out []byte
	for count > 0 {
		n := min(count, 256)
		out = append(out, idx, byte(n-1))
		count -= n
	}
	return out
}

func appendRuns(tokens []string, runs ...[2]any) []byte {
	var out []byte
	for _, r := range runs {
		out = append(out, encodeRun(tokens, r[0].(string), r[1].(int))...)
	}
	return out
}

var failedTokens = []string{
	"", " ", "\n", "\r\n", "\t", "\f",
	"x", "abc", "func f() error { return nil }",
	"Exit code: ", "Exit code: 0", "Exit code: 1", "Exit code: -1",
	"exit code: 2", "exit status 2", "exited with code 1", "process exited with code 0",
	"returncode=1", "return_code=0", "exit_code", `"exit_code": 1`, `"exit_code": 0`,
	"exit", "exited", "return", "status", "code", "with ",
	":", ":", "-", "=", "?", "*", "[", "]", "{", "}", ",", ".", "\"",
	"0", "1", "9", "123", "-1", "999999999999999999999999",
	"error", "error:", "error[E0425]:", "fatal", "fatal:", "fatal error:", "panic:", "Error:", "Exception:",
	"error TS2322", "error TS0", "main.go:3:1: error: x", "a.go:10: error: y",
	"NameError:", "java.lang.IllegalStateException:", "Traceback (most recent call last)",
	"Trac\u212Aback (most recent call last)", "Tracebac\u212Abac\u212A",
	"--- FAIL: TestX", "FAIL", "FAILED", "--- FAIL", "fail", "FAILED:", "FAIL:",
	"*** [all] Error 2", "*** [test] Error 10", "make: *** [all] Error 2",
	"npm ERR!", "npm ERR! code", "command not found", "No such file or directory",
	"No \u017fuch file or directory", "Permi\u017f\u017fion denied", "Permission denied",
	`"error":`, `"error": "boom"`, `"error": {"message":"x"}`, `"error": []`,
	`"is_error": true`, `"i\u017f_error": true`, `"is_error": false`,
	`"success": false`, `"success": true`, `"\u017fuccess": false`,
	`"ok": false`, `"o\u212a": false`, `"ok": true`,
	"\u017f", "\u212a", "\u00b5", "\u00b5s", "\xc2\xb5s", "\xff", "\xc3\x28", "\xed\xa0\x80",
	`\u0041`, `\n`, `\\`, `\"`, `{ "error" : "x" }`,
	"start", "end", "ok", "build", "done", "FAILED tests", "error handling",
	"error: boom", "build 37% done", "error: start", "exit status 3", "error: hidden",
	strings.Repeat("x", 4096),
}

var volatileTokens = []string{
	"", " ", "\n", "\r\n", "\t", "\f", "\r", "\v",
	"x", "abc", "func f() error { return nil }",
	"0", "1", "2", "9", "10", "123", "12345", "2026", "2025", "00",
	"-", "+", ":", ".", ",", "/", "=", "#", "_", "*", "[", "]", "{", "}", "\"", "\\", "T", "Z", "T15", " ",
	"2026-11-29", "2026-11-29T15:04:05.123Z", "2026-11-29T15:04:05Z", "2026-11-29 15:04:05",
	"2026-11-29T15:04:05+02:00", "2026-11-29T15:04:05+0200", "2026-11-29T15:04:05-05:30",
	"2026-11-29T15:04:05.123+02:00", "2026-11-29T15:04:05+02", "15:04:05", "15:04:05.123",
	"1:23:45", "123:45:67", "15:04:05,999", "12:34:56.78a", "12:34:56.",
	"0.012s", "350ms", "1m30s", "2.5 seconds", "12 nanoseconds", "1ms2s", "1m", "1\xc2\xb5s", "1us", "1ns", "1h",
	"1.2 milliseconds", "3 seconds", "4 secs", "5 minutes", "6 mins", "7 hours",
	"2.5 \u017feconds", "3 \u017fec\u017f", "4 MINUTES", "5 Seconds", "1.s", "1.2.3s",
	`"duration"`, `"elapsed"`, `"wall_time"`, `"took"`, `"duration_seconds"`, `"elapsed_ms"`, `"wall_time_ns"`,
	`"took_seconds"`, `"Took"`, `"DURATION"`, `"ela\u017fped"`, `"too\u212a"`, `"duration_extra_1"`, `"duration-x"`,
	`"duration"`, `:`, `: `, `: \n`, `"duration": 1.2`, `"duration" : 12`, `"wall_time":\t3.5`,
	"\"Duration\": 5", "\"DURATION_MS\": 5", "\"duration_Ms\": 5", "\"too\u212a\": 5", "\"wall_time\u017f\": 5",
	"0X1F", "5MS", "5H", "2026-11-29t15:04:05z",
	`"duration": 1.2s`, `"duration": 1.`, `"duration": "x"`, `"duration":`, `"duration":-1`,
	"0x", "0x0", "0xdeadBEEF", "0x12g", "0x1_", "0X12", "00x12", "a0x12",
	"pid", "PID", "pid ", "pid:", "pid=", "pid#", "pid 123", "PID := 42", "pid: 0x12", "pid=abc",
	"id123", "_pid 5", "pid 12x", "pid 12345678901234567890",
	"\u017f", "\u212a", "\u00b5", "\u00b5s", "\xc2\xb5s", "\xff", "\xc3\x28", "\xed\xa0\x80",
	"ok", "error", "FAIL", "at", "line", "value", "duration", "took", "pid", "0x",
	"2026-11-29T15:04:05.123Z 0.012s pid 12345 0xc000123456",
	`{"duration_seconds": 1.2}`, "2.5 seconds 1m30s 1\u00b5s",
	"2026-11-29T15:04:05.123Z 0.012s pid 12345 0xabc 12.5 seconds \"duration_seconds\": 0.1\n",
	strings.Repeat("x", 4096),
}

func truncateForLog(s string) string {
	if len(s) <= 300 {
		return fmt.Sprintf("%q", s)
	}
	return fmt.Sprintf("len=%d prefix=%q suffix=%q", len(s), s[:150], s[len(s)-150:])
}

func FuzzFailed(f *testing.F) {
	var seeds [][]byte
	seeds = append(seeds, []byte{}, []byte{0}, []byte{1, 2, 3}, []byte{255, 255, 0, 0})
	for _, s := range []string{"error: boom", "Exit code: 1", "build 37% done", "--- FAIL: TestX"} {
		seeds = append(seeds, encodeRun(failedTokens, s, 1))
	}
	seeds = append(seeds,
		// A match that spans the start-part cut.
		appendRuns(failedTokens, [2]any{strings.Repeat("x", 4096), 15}, [2]any{"x", 4090}, [2]any{"error: boom", 1}),
		// A match that ends at the start-part cut.
		appendRuns(failedTokens, [2]any{strings.Repeat("x", 4096), 15}, [2]any{"x", 4085}, [2]any{"error: boom", 1}, [2]any{strings.Repeat("x", 4096), 16}, [2]any{"x", 1}),
		// A match that starts at the start of the last part.
		appendRuns(failedTokens, [2]any{strings.Repeat("x", 4096), 16}, [2]any{"x", 1}, [2]any{"error: boom", 1}, [2]any{strings.Repeat("x", 4096), 15}, [2]any{"x", 4085}),
		appendRuns(failedTokens, [2]any{"x", 131072}, [2]any{"--- FAIL: TestX", 1}),
		// Matches near both ends of a long text.
		append(appendRuns(failedTokens, [2]any{"error: start", 1}, [2]any{strings.Repeat("x", 4096), 31}, [2]any{"x", 4000}), encodeRun(failedTokens, "exit status 3", 1)...),
		// Long text with the string in the middle only.
		appendRuns(failedTokens, [2]any{strings.Repeat("x", 4096), 16}, [2]any{"error: hidden", 1}, [2]any{strings.Repeat("x", 4096), 16}),
	)
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		text := genTokens(data, failedTokens, fuzzGenLimit)
		got := Failed(text)
		want := failedRef(text)
		if got != want {
			t.Fatalf("Failed = %v, reference = %v for %s", got, want, truncateForLog(string(text)))
		}
	})
}

func FuzzMaskVolatile(f *testing.F) {
	var seeds [][]byte
	seeds = append(seeds, []byte{}, []byte{0}, []byte{1, 2, 3, 255, 0})
	for _, s := range []string{
		"2026-11-29T15:04:05.123Z 0.012s pid 12345 0xc000123456",
		`{"duration_seconds": 1.2}`,
		"2.5 seconds 1m30s 1\u00b5s",
	} {
		seeds = append(seeds, encodeRun(volatileTokens, s, 1))
	}
	logLine := "2026-11-29T15:04:05.123Z 0.012s pid 12345 0xabc 12.5 seconds \"duration_seconds\": 0.1\n"
	seeds = append(seeds,
		appendRuns(volatileTokens, [2]any{logLine, 1600}),
		appendRuns(volatileTokens, [2]any{strings.Repeat("x", 4096), 32}, [2]any{logLine, 1}),
	)
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		text := genTokens(data, volatileTokens, fuzzGenLimit)
		got := maskVolatile(text)
		want := maskVolatileRef(text)
		if string(got) != string(want) {
			diff := -1
			for i := 0; i < len(got) && i < len(want); i++ {
				if got[i] != want[i] {
					diff = i
					break
				}
			}
			if diff < 0 {
				diff = min(len(got), len(want))
			}
			lo := max(diff-80, 0)
			gotEnd := min(len(got), diff+160)
			wantEnd := min(len(want), diff+160)
			t.Fatalf("maskVolatile mismatch at byte %d (got len %d, want len %d)\ngot:  %q\nwant: %q\ninput: %s",
				diff, len(got), len(want), got[lo:gotEnd], want[lo:wantEnd], truncateForLog(string(text)))
		}
	})
}

// tape returns bytes from data in order and cycles when it reaches the end.
type tape struct {
	data []byte
	i    int
}

func (p *tape) next() byte {
	if len(p.data) == 0 {
		return 0
	}
	b := p.data[p.i%len(p.data)]
	p.i++
	return b
}

func (p *tape) intN(n int) int {
	if n <= 0 {
		return 0
	}
	return int(p.next()) % n
}

func (p *tape) bool(chance int) bool {
	return p.intN(chance) == 0
}

func (p *tape) pick(list []string) string {
	return list[p.intN(len(list))]
}

var fuzzToolNames = []string{"Bash", "Read", "run", "shell", "apply_patch", "custom"}
var fuzzInputs = []string{
	`{"command":"go test ./..."}`,
	`{ "command" : "go test ./..." }`,
	`{"command":"make"}`,
	`{"cmd":"make","dir":"."}`,
	`{ "dir" : ".", "cmd" : "make" }`,
	`"not json"`,
	`{}`,
	`[]`,
	`{"path":"a.go"}`,
}
var fuzzOutputs = []string{
	"ok",
	"build 37% done",
	"build 82% done",
	"Exit code: 0\nWall time: 0.5 seconds\nOutput:\nerror: log line",
	`{"error":null}`,
	"--- FAIL: TestX (0.01s)\nFAIL\tpkg\t0.012s",
	"FAIL",
	"FAILED tests/test_a.py",
	"Exit code: 1\nWall time: 0.5 seconds\nOutput:\nFAIL",
	"error: cannot find module",
	"main.go:3:1: error: expected",
	"error TS2322: type",
	"NameError: name 'x' is not defined",
	"Traceback (most recent call last)\n  File a.py",
	"make: *** [all] Error 2",
	"fatal: not a git repository",
	`{"error":{"message":"boom"}}`,
	`{"is_error": true}`,
	`{"success": false}`,
	`"error": "x"`,
	"Permission denied",
	"No such file or directory",
	"command not found",
	"exit status 2",
	"returncode=1",
	`{"exit_code": 1}`,
	`{"exit_code": 0}`,
	"",
}

type fuzzCall struct {
	id, name, input, output string
	hasResult               bool
}

func fuzzCallID(p *tape, nextID *int, seen *[]string) string {
	if len(*seen) > 0 && p.bool(3) {
		return (*seen)[p.intN(len(*seen))]
	}
	id := fmt.Sprintf("id_%d", *nextID)
	*nextID++
	*seen = append(*seen, id)
	return id
}

func fuzzCalls(p *tape, nextID *int, seen *[]string) []fuzzCall {
	n := 1 + p.intN(3)
	calls := make([]fuzzCall, n)
	for i := range calls {
		calls[i] = fuzzCall{
			id:        fuzzCallID(p, nextID, seen),
			name:      p.pick(fuzzToolNames),
			input:     p.pick(fuzzInputs),
			output:    p.pick(fuzzOutputs),
			hasResult: !p.bool(6),
		}
	}
	return calls
}

func buildAnthropicConv(p *tape) []string {
	msgs := []string{`{"role":"user","content":"Fix the failing test."}`}
	nextID := 0
	var seen []string
	turns := 1 + p.intN(12)
	for range turns {
		if p.bool(5) {
			msgs = append(msgs,
				`{"role":"assistant","content":"I will look."}`,
				fmt.Sprintf(`{"role":"user","content":%s}`, quote(p.pick([]string{"Try again.", "Run only TestX.", ""}))))
		}
		calls := fuzzCalls(p, &nextID, &seen)
		var blocks []string
		if p.bool(3) {
			blocks = append(blocks, `{"type":"text","text":"Running."}`)
		}
		for _, c := range calls {
			blocks = append(blocks, fmt.Sprintf(`{"type":"tool_use","id":%q,"name":%q,"input":%s}`, c.id, c.name, c.input))
		}
		msgs = append(msgs, `{"role":"assistant","content":[`+strings.Join(blocks, ",")+`]}`)
		var results []string
		for _, c := range calls {
			if c.hasResult {
				results = append(results, fmt.Sprintf(`{"type":"tool_result","tool_use_id":%q,"is_error":%t,"content":%s}`,
					c.id, p.bool(2), quote(c.output)))
			}
		}
		if len(seen) > 0 && p.bool(4) {
			results = append(results, fmt.Sprintf(`{"type":"tool_result","tool_use_id":%q,"is_error":%t,"content":%s}`,
				seen[p.intN(len(seen))], p.bool(2), quote(p.pick(fuzzOutputs))))
		}
		if len(results) > 0 {
			if p.bool(8) {
				msgs = append(msgs, `{"role":"user","content":[`+strings.Join(results, ",")+`]}`)
			} else {
				msgs = append(msgs, `{"role":"user","content":`+quote("plain user message")+`}`)
			}
		}
		if p.bool(12) {
			msgs = append(msgs, `{"role":"assistant","content":`+quote(p.pick(fuzzOutputs))+`}`)
		}
	}
	if p.bool(4) {
		msgs = append(msgs, `{"role":"user","content":`+quote("Why does it fail?")+`}`)
	}
	if p.bool(15) {
		msgs = append(msgs, `{"role":"assistant","content":[{"type":"tool_use"}]}`)
	}
	return msgs
}

func buildOpenAIConv(p *tape) []string {
	msgs := []string{`{"role":"user","content":"Fix the failing test."}`}
	nextID := 0
	var seen []string
	turns := 1 + p.intN(12)
	for range turns {
		if p.bool(5) {
			msgs = append(msgs,
				`{"role":"assistant","content":"I will look."}`,
				fmt.Sprintf(`{"role":"user","content":%s}`, quote(p.pick([]string{"Try again.", "Run only TestX.", ""}))))
		}
		calls := fuzzCalls(p, &nextID, &seen)
		var toolCalls []string
		for _, c := range calls {
			toolCalls = append(toolCalls, fmt.Sprintf(`{"id":%q,"type":"function","function":{"name":%q,"arguments":%s}}`,
				c.id, c.name, quote(c.input)))
		}
		msgs = append(msgs, `{"role":"assistant","content":null,"tool_calls":[`+strings.Join(toolCalls, ",")+`]}`)
		for _, c := range calls {
			if c.hasResult {
				msgs = append(msgs, fmt.Sprintf(`{"role":"tool","tool_call_id":%q,"content":%s}`, c.id, quote(c.output)))
			}
		}
		if len(seen) > 0 && p.bool(4) {
			msgs = append(msgs, fmt.Sprintf(`{"role":"tool","tool_call_id":%q,"content":%s}`,
				seen[p.intN(len(seen))], quote(p.pick(fuzzOutputs))))
		}
		if p.bool(12) {
			msgs = append(msgs, `{"role":"assistant","content":`+quote(p.pick(fuzzOutputs))+`}`)
		}
	}
	if p.bool(4) {
		msgs = append(msgs, `{"role":"user","content":`+quote("Why does it fail?")+`}`)
	}
	if p.bool(15) {
		msgs = append(msgs, `{"role":"assistant","content":"tool_call"}`)
	}
	return msgs
}

func buildResponsesItems(p *tape) []string {
	items := []string{`{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix the failing test."}]}`}
	nextID := 0
	var seen []string
	turns := 1 + p.intN(12)
	for range turns {
		if p.bool(5) {
			items = append(items,
				`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"I will look."}]}`,
				fmt.Sprintf(`{"type":"message","role":"user","content":[{"type":"input_text","text":%s}]}`, quote(p.pick([]string{"Try again.", "Run only TestX.", ""}))))
		}
		calls := fuzzCalls(p, &nextID, &seen)
		if p.bool(2) {
			items = append(items, `{"type":"reasoning","id":"rs_1","summary":[]}`)
		}
		if p.bool(8) {
			items = append(items, `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Running."}]}`)
		}
		for _, c := range calls {
			switch p.intN(3) {
			case 0:
				items = append(items, fmt.Sprintf(`{"type":"function_call","call_id":%q,"name":%q,"arguments":%s}`,
					c.id, c.name, quote(c.input)))
			case 1:
				items = append(items, fmt.Sprintf(`{"type":"custom_tool_call","call_id":%q,"name":%q,"input":%s}`,
					c.id, c.name, quote(c.input)))
			default:
				items = append(items, fmt.Sprintf(`{"type":"local_shell_call","call_id":%q,"status":"completed","action":%s}`,
					c.id, p.pick([]string{`{"type":"exec","command":["make"]}`, `{"command":["make"],"type":"exec"}`, c.input})))
			}
		}
		for _, c := range calls {
			if !c.hasResult {
				continue
			}
			out := quote(c.output)
			if p.bool(10) {
				out = fmt.Sprintf(`[{"type":"output_text","text":%s}]`, quote(c.output))
			} else if p.bool(15) {
				out = `{"x":1}`
			}
			switch p.intN(3) {
			case 0:
				items = append(items, fmt.Sprintf(`{"type":"function_call_output","call_id":%q,"output":%s}`, c.id, out))
			case 1:
				items = append(items, fmt.Sprintf(`{"type":"custom_tool_call_output","call_id":%q,"output":%s}`, c.id, out))
			default:
				items = append(items, fmt.Sprintf(`{"type":"local_shell_call_output","call_id":%q,"output":%s}`, c.id, out))
			}
		}
		if len(seen) > 0 && p.bool(4) {
			items = append(items, fmt.Sprintf(`{"type":"function_call_output","call_id":%q,"output":%s}`,
				seen[p.intN(len(seen))], quote(p.pick(fuzzOutputs))))
		}
		if p.bool(12) {
			items = append(items, `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Done."}]}`)
		}
	}
	if p.bool(4) {
		items = append(items, `{"type":"message","role":"user","content":[{"type":"input_text","text":"Why does it fail?"}]}`)
	}
	if p.bool(15) {
		items = append(items, `{"type":"message","role":"user","content":"call"}`)
	}
	return items
}

func FuzzScanEquality(f *testing.F) {
	f.Add([]byte{})
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7})
	for i := range 32 {
		f.Add([]byte{byte(i), byte(i * 7), byte(i * 13), byte(i * 3), byte(i), 255})
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		window := 1
		if len(data) > 0 {
			window = 1 + int(data[0]%12)
		}
		anth := buildAnthropicConv(&tape{data: data})
		oai := buildOpenAIConv(&tape{data: data, i: len(data) / 3})
		resp := buildResponsesItems(&tape{data: data, i: 2 * len(data) / 3})

		for _, c := range []struct {
			name string
			api  config.API
			msgs list
		}{
			{"anthropic", config.APIAnthropic, anth},
			{"openai", config.APIOpenAI, oai},
		} {
			got, ok := Scan(c.api, c.msgs, window)
			want, wantOK := scanRef(c.api, c.msgs, window)
			if got != want || ok != wantOK {
				t.Fatalf("Scan(%s, window=%d) = %+v, %v; reference = %+v, %v; messages=%q",
					c.name, window, got, ok, want, wantOK, c.msgs)
			}
		}
		items := list(resp)
		got, ok := ScanResponses(items, window)
		want, wantOK := scanResponsesRef(items, window)
		if got != want || ok != wantOK {
			t.Fatalf("ScanResponses(window=%d) = %+v, %v; reference = %+v, %v; items=%q",
				window, got, ok, want, wantOK, resp)
		}
	})
}
