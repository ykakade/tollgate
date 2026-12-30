package runaway

import (
	"fmt"
	"strings"
	"testing"

	"github.com/ykakade/tollgate/internal/config"
)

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
