package runaway

import (
	"encoding/json/jsontext"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ykakade/tollgate/internal/config"
	"github.com/ykakade/tollgate/internal/preflight"
)

// list is a Messages value for tests.
type list []string

func (l list) MessageCount() int    { return len(l) }
func (l list) Message(i int) []byte { return []byte(l[i]) }

// conv builds a conversation in the Anthropic or the OpenAI format.
type conv struct {
	api  config.API
	msgs list
	ids  int
}

func newConv(api config.API) *conv {
	c := &conv{api: api}
	c.user("Fix the failing test.")
	return c
}

func (c *conv) user(text string) {
	c.msgs = append(c.msgs, fmt.Sprintf(`{"role":"user","content":%s}`, quote(text)))
}

func (c *conv) answer(text string) {
	c.msgs = append(c.msgs, fmt.Sprintf(`{"role":"assistant","content":%s}`, quote(text)))
}

// tool adds one tool turn with one tool use and its result.
func (c *conv) tool(name, input, out string, failed bool) {
	c.tools([]call{{name, input, out, failed}})
}

type call struct {
	name, input, out string
	failed           bool
}

// tools adds one tool turn with parallel tool uses.
func (c *conv) tools(calls []call) {
	var uses, results []string
	for _, k := range calls {
		c.ids++
		id := fmt.Sprintf("toolu_%d", c.ids)
		if c.api == config.APIAnthropic {
			uses = append(uses, fmt.Sprintf(`{"type":"tool_use","id":%q,"name":%q,"input":%s}`, id, k.name, k.input))
			results = append(results, fmt.Sprintf(`{"type":"tool_result","tool_use_id":%q,"content":%s,"is_error":%t}`, id, quote(k.out), k.failed))
		} else {
			uses = append(uses, fmt.Sprintf(`{"id":%q,"type":"function","function":{"name":%q,"arguments":%s}}`, id, k.name, quote(k.input)))
			results = append(results, fmt.Sprintf(`{"role":"tool","tool_call_id":%q,"content":%s}`, id, quote(k.out)))
		}
	}
	if c.api == config.APIAnthropic {
		c.msgs = append(c.msgs,
			fmt.Sprintf(`{"role":"assistant","content":[{"type":"text","text":"I will run it."},%s]}`, strings.Join(uses, ",")),
			fmt.Sprintf(`{"role":"user","content":[%s]}`, strings.Join(results, ",")))
		return
	}
	c.msgs = append(c.msgs, fmt.Sprintf(`{"role":"assistant","content":null,"tool_calls":[%s]}`, strings.Join(uses, ",")))
	c.msgs = append(c.msgs, results...)
}

func quote(s string) string {
	b, err := jsontext.AppendQuote(nil, s)
	if err != nil {
		panic(err)
	}
	return string(b)
}

const (
	testCmd  = `{"command":"go test ./..."}`
	testFail = "--- FAIL: TestX (0.01s)\nFAIL\tpkg\t0.012s"
)

func TestScanAnthropic(t *testing.T) {
	tests := []struct {
		name        string
		build       func(c *conv)
		window      int
		wantOK      bool
		wantRepeats int
		wantTurns   int
	}{
		{"five failures in a row", func(c *conv) {
			for range 5 {
				c.tool("Bash", testCmd, testFail, true)
			}
		}, 10, true, 5, 5},
		{"digits do not change the key", func(c *conv) {
			for i := range 4 {
				c.tool("Bash", testCmd, fmt.Sprintf("--- FAIL: TestX (0.%02ds)\nFAIL\tpkg\t%d.5s", i+10, i*7), true)
			}
		}, 10, true, 4, 4},
		{"a different error does not match", func(c *conv) {
			c.tool("Bash", testCmd, "undefined: foo", true)
			c.tool("Bash", testCmd, "undefined: bar", true)
			c.tool("Bash", testCmd, "undefined: baz", true)
		}, 10, true, 1, 3},
		{"member order and white space do not change the key", func(c *conv) {
			c.tool("Edit", `{"path":"a.go","old":"x"}`, "no match", true)
			c.tool("Edit", `{ "old" : "x", "path" : "a.go" }`, "no match", true)
		}, 10, true, 2, 2},
		{"a different input does not match", func(c *conv) {
			c.tool("Bash", `{"command":"go test ./a"}`, testFail, true)
			c.tool("Bash", `{"command":"go test ./b"}`, testFail, true)
		}, 10, true, 1, 2},
		{"a success is not a failure", func(c *conv) {
			for range 4 {
				c.tool("Bash", testCmd, testFail, true)
			}
			c.tool("Bash", testCmd, "ok", false)
		}, 10, false, 0, 0},
		{"other tool turns between the failures", func(c *conv) {
			for range 3 {
				c.tool("Bash", testCmd, testFail, true)
				c.tool("Read", `{"path":"a.go"}`, "package a", false)
			}
			c.tool("Bash", testCmd, testFail, true)
		}, 10, true, 4, 7},
		{"the window limits the turns", func(c *conv) {
			for range 12 {
				c.tool("Bash", testCmd, testFail, true)
			}
		}, 10, true, 10, 10},
		{"a text answer ends the loop", func(c *conv) {
			for range 5 {
				c.tool("Bash", testCmd, testFail, true)
			}
			c.answer("I cannot fix it.")
			c.user("Try again.")
		}, 10, false, 0, 0},
		{"a user message after the tool turn", func(c *conv) {
			for range 3 {
				c.tool("Bash", testCmd, testFail, true)
			}
			c.user("Why does it fail?")
		}, 10, true, 3, 3},
		{"older turns before a text answer count", func(c *conv) {
			c.tool("Bash", testCmd, testFail, true)
			c.answer("It fails.")
			c.user("Try again.")
			c.tool("Bash", testCmd, testFail, true)
		}, 10, true, 2, 2},
		{"parallel uses in one turn count one time", func(c *conv) {
			c.tools([]call{{"Bash", testCmd, testFail, true}, {"Bash", testCmd, testFail, true}})
			c.tool("Bash", testCmd, testFail, true)
		}, 10, true, 2, 2},
		{"the most repeated failure of the latest turn", func(c *conv) {
			c.tool("Read", `{"path":"x"}`, "not found", true)
			c.tool("Read", `{"path":"x"}`, "not found", true)
			c.tools([]call{{"Bash", testCmd, testFail, true}, {"Read", `{"path":"x"}`, "not found", true}})
		}, 10, true, 3, 3},
		{"no tool turns", func(*conv) {}, 10, false, 0, 0},
		{"window 0", func(c *conv) { c.tool("Bash", testCmd, testFail, true) }, 0, false, 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newConv(config.APIAnthropic)
			tt.build(c)
			f, ok := Scan(config.APIAnthropic, c.msgs, tt.window)
			if ok != tt.wantOK || f.Repeats != tt.wantRepeats || f.Turns != tt.wantTurns {
				t.Fatalf("Scan = %+v, %v; want repeats %d, turns %d, %v", f, ok, tt.wantRepeats, tt.wantTurns, tt.wantOK)
			}
			if ok && (len(f.Key) != 32 || f.Tool == "") {
				t.Errorf("finding %+v has no key or tool", f)
			}
		})
	}
}

func TestScanPosition(t *testing.T) {
	c := newConv(config.APIAnthropic)
	c.tool("Bash", testCmd, testFail, true)
	c.tool("Bash", testCmd, testFail, true)
	f, ok := Scan(config.APIAnthropic, c.msgs, 10)
	// The latest tool turn is the assistant message before the last
	// message.
	if !ok || f.Position != len(c.msgs)-2 || f.Tool != "Bash" {
		t.Fatalf("Scan = %+v, %v; want position %d", f, ok, len(c.msgs)-2)
	}
	c.user("Try once more.")
	g, _ := Scan(config.APIAnthropic, c.msgs, 10)
	if g.Position != f.Position || g.Key != f.Key {
		t.Errorf("a user message changed the finding: %+v, want %+v", g, f)
	}
}

func TestScanResultBlocks(t *testing.T) {
	// The content of a tool_result can be an array of text blocks.
	turn := func(id, text string) []string {
		return []string{
			fmt.Sprintf(`{"role":"assistant","content":[{"type":"tool_use","id":%q,"name":"Bash","input":{}}]}`, id),
			fmt.Sprintf(`{"role":"user","content":[{"type":"tool_result","tool_use_id":%q,"is_error":true,"content":[{"type":"text","text":%q}]}]}`, id, text),
		}
	}
	msgs := list{`{"role":"user","content":"hi"}`}
	msgs = append(msgs, turn("a", "exit code 1")...)
	msgs = append(msgs, turn("b", "exit code 2")...)
	msgs = append(msgs, turn("c", "exit code 3")...)
	f, ok := Scan(config.APIAnthropic, msgs, 10)
	if !ok || f.Repeats != 3 {
		t.Fatalf("Scan = %+v, %v; want 3 repeats", f, ok)
	}
}

func TestScanOpenAI(t *testing.T) {
	c := newConv(config.APIOpenAI)
	for range 3 {
		c.tool("run", `{"cmd":"make","dir":"."}`, "make: *** [all] Error 2", false)
	}
	// The arguments are a JSON string, so canonicalize its content.
	c.tool("run", `{ "dir": ".", "cmd": "make" }`, "make: *** [all] Error 2", false)
	f, ok := Scan(config.APIOpenAI, c.msgs, 10)
	if !ok || f.Repeats != 4 || f.Turns != 4 || f.Tool != "run" {
		t.Fatalf("Scan = %+v, %v; want 4 repeats in 4 turns", f, ok)
	}

	// A different failure is progress, so it does not match.
	c.tool("run", `{"cmd":"make","dir":"."}`, "make: *** [test] Error 1", false)
	f, ok = Scan(config.APIOpenAI, c.msgs, 10)
	if !ok || f.Repeats != 1 {
		t.Fatalf("Scan after a new failure = %+v, %v; want 1 repeat", f, ok)
	}

	// A result without an error is not a failure (ADR 0040).
	c.tool("run", `{"cmd":"make","dir":"."}`, "ok", false)
	if f, ok := Scan(config.APIOpenAI, c.msgs, 10); ok {
		t.Fatalf("Scan after a success = %+v, want no finding", f)
	}

	c.answer("Done.")
	if f, ok := Scan(config.APIOpenAI, c.msgs, 10); ok {
		t.Errorf("Scan after a text answer = %+v, want no finding", f)
	}
}

func TestScanBadMessages(t *testing.T) {
	bad := []list{
		{`not json`},
		{`{"role":"assistant","content":[{"type":"tool_use","id":1}]}`},
		{`{"role":"user","content":[{"type":"tool_result","tool_use_id":"a","is_error":"yes"}]}`},
		{`{"role":"assistant","content":"tool_use"}`},
		{`[]`, `{}`, `null`},
		{`{"role":"assistant","tool_calls":"tool_call"}`},
	}
	for _, msgs := range bad {
		for _, api := range []config.API{config.APIAnthropic, config.APIOpenAI} {
			if f, ok := Scan(api, msgs, 10); ok {
				t.Errorf("Scan(%s, %q) = %+v, want no finding", api, msgs, f)
			}
		}
	}
}

func TestToolName(t *testing.T) {
	long := strings.Repeat("é", 100) // 200 bytes
	got := toolName(long)
	if len(got) > maxToolName || !strings.HasPrefix(long, got) {
		t.Errorf("toolName gives %d bytes %q", len(got), got)
	}
}

func TestMaskDigits(t *testing.T) {
	if got := string(maskDigits([]byte("pid 1234 took 0.53s, exit 1"))); got != "pid 0 took 0.0s, exit 0" {
		t.Errorf("maskDigits = %q", got)
	}
}

func TestGuard(t *testing.T) {
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	g := NewGuard(10, time.Hour)
	c := newConv(config.APIAnthropic)
	for range 5 {
		c.tool("Bash", testCmd, testFail, true)
	}
	f, _ := Scan(config.APIAnthropic, c.msgs, 10)

	steps := []struct {
		name string
		f    Finding
		msgs list
		at   time.Duration
		want Outcome
	}{
		{"first refusal", f, c.msgs, 0, Trip},
		{"the same request again", f, c.msgs, time.Minute, Repeat},
		{"a changed request", f, append(c.msgs[:len(c.msgs):len(c.msgs)], `{"role":"user","content":"Use make."}`), 2 * time.Minute, Resume},
		{"the refused request again", f, c.msgs, 3 * time.Minute, Repeat},
		{"a new repeat", Finding{Key: f.Key, Repeats: 6, Position: f.Position + 2}, c.msgs, 4 * time.Minute, Trip},
		{"after the TTL", Finding{Key: f.Key, Repeats: 6, Position: f.Position + 2}, c.msgs, 2 * time.Hour, Trip},
	}
	for _, s := range steps {
		if got := g.Check("k", s.f, s.msgs, now.Add(s.at)); got != s.want {
			t.Errorf("%s: Check = %d, want %d", s.name, got, s.want)
		}
	}
}

func TestGuardLimit(t *testing.T) {
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	g := NewGuard(3, time.Hour)
	msgs := list{`{"role":"user","content":"hi"}`}
	for i := range 5 {
		g.Check(fmt.Sprintf("k%d", i), Finding{Position: 1}, msgs, now.Add(time.Duration(i)*time.Minute))
	}
	if g.Len() != 3 {
		t.Fatalf("Len = %d, want 3", g.Len())
	}
	// The oldest entries went first, so k4 is still a known refusal.
	if got := g.Check("k4", Finding{Position: 1}, msgs, now.Add(5*time.Minute)); got != Repeat {
		t.Errorf("Check(k4) = %d, want Repeat", got)
	}
	if got := g.Check("k0", Finding{Position: 1}, msgs, now.Add(5*time.Minute)); got != Trip {
		t.Errorf("Check(k0) = %d, want Trip", got)
	}
	g.Check("new", Finding{Position: 1}, msgs, now.Add(2*time.Hour))
	if got := g.Len(); got != 1 {
		t.Errorf("Len after a new refusal following expiry = %d, want 1", got)
	}
}

func TestScanPreflightMessages(t *testing.T) {
	c := newConv(config.APIAnthropic)
	for range 3 {
		c.tool("Bash", testCmd, testFail, true)
	}
	body := `{"model":"m","max_tokens":10,"messages":[` + strings.Join(c.msgs, ",\n ") + `]}`
	pre, err := preflight.Decode([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	f, ok := Scan(config.APIAnthropic, pre, 10)
	if !ok || f.Repeats != 3 {
		t.Fatalf("Scan of a decoded body = %+v, %v; want 3 repeats", f, ok)
	}
}

func FuzzScan(f *testing.F) {
	for _, api := range []config.API{config.APIAnthropic, config.APIOpenAI} {
		c := newConv(api)
		c.tool("Bash", testCmd, testFail, true)
		c.tool("Bash", testCmd, testFail, true)
		f.Add(`{"model":"m","messages":[` + strings.Join(c.msgs, ",") + `]}`)
	}
	f.Add(`{"model":"m","messages":[{"role":"assistant","content":[{"type":"tool_use"}]}]}`)
	r := newResponses()
	r.call("shell", `{"command":["go","test"]}`, "Exit code: 1\nWall time: 0.5 seconds\nOutput:\nFAIL")
	r.call("shell", `{"command":["go","test"]}`, "Exit code: 1\nWall time: 0.7 seconds\nOutput:\nFAIL")
	f.Add(`{"model":"m","input":[` + strings.Join(r.items, ",") + `]}`)
	f.Fuzz(func(t *testing.T, body string) {
		pre, err := preflight.Decode([]byte(body))
		if err != nil {
			return
		}
		for _, api := range []config.API{config.APIAnthropic, config.APIOpenAI} {
			fd, ok := Scan(api, pre, 10)
			if ok && (fd.Repeats < 1 || fd.Repeats > fd.Turns || fd.Turns > 10 || fd.Position >= pre.MessageCount()) {
				t.Fatalf("Scan(%s) = %+v for %q", api, fd, body)
			}
			Digest(pre)
		}
		items := pre.InputItems()
		if fd, ok := ScanResponses(items, 10); ok && (fd.Repeats < 1 || fd.Repeats > fd.Turns || fd.Turns > 10 || fd.Position >= items.MessageCount()) {
			t.Fatalf("ScanResponses = %+v for %q", fd, body)
		}
		Digest(items)
	})
}

// BenchmarkScan scans a conversation of 200 tool turns with 4 KiB results,
// about 1 MiB, that ends with 5 failures of the same tool use.
func BenchmarkScan(b *testing.B) {
	c := newConv(config.APIAnthropic)
	out := strings.Repeat("x", 4096)
	for i := range 195 {
		c.tool("Read", fmt.Sprintf(`{"path":"f%d.go"}`, i), out, false)
	}
	for range 5 {
		c.tool("Bash", testCmd, testFail+out, true)
	}
	body := []byte(`{"model":"m","messages":[` + strings.Join(c.msgs, ",") + `]}`)
	// The server decodes each body before the scan, so time only Scan.
	pre, err := preflight.Decode(body)
	if err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for b.Loop() {
		if f, ok := Scan(config.APIAnthropic, pre, 10); !ok || f.Repeats != 5 {
			b.Fatalf("Scan = %+v, %v", f, ok)
		}
	}
}

// TestScanResponsesPreflight checks that ScanResponses reads the input
// items that Decode found in a Responses API body.
func TestScanResponsesPreflight(t *testing.T) {
	items := []string{`{"role":"user","content":"Fix the failing test."}`}
	for i := range 6 {
		id := fmt.Sprintf("call_%d", i)
		items = append(items,
			`{"type":"function_call","call_id":"`+id+`","name":"shell","arguments":"{\"cmd\":\"go test ./...\"}"}`,
			`{"type":"function_call_output","call_id":"`+id+`","output":"--- FAIL: TestX"}`)
	}
	body := `{"model":"gpt-test","max_output_tokens":10,"input":[` + strings.Join(items, ",") + `]}`
	pre, err := preflight.Decode([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if pre.MessageCount() != 0 || pre.InputItems().MessageCount() != len(items) {
		t.Errorf("MessageCount() = %d, input items %d; want 0 and %d", pre.MessageCount(), pre.InputItems().MessageCount(), len(items))
	}
	// The messages of a Responses body are empty.
	if f, ok := Scan(config.APIOpenAI, pre, 10); ok {
		t.Errorf("Scan = %+v, want no finding", f)
	}
	f, ok := ScanResponses(pre.InputItems(), 10)
	if !ok || f.Repeats != 6 || f.Turns != 6 || f.Tool != "shell" || f.Position != len(items)-2 {
		t.Errorf("ScanResponses = %+v, %v; want 6 repeats in 6 turns at %d", f, ok, len(items)-2)
	}
}

// Len returns the number of entries, expired entries included.
func (g *Guard) Len() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.entries)
}
