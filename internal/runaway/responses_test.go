package runaway

import (
	"fmt"
	"testing"
)

// responses builds the input items of a Responses API conversation, as
// Codex CLI sends them.
type responses struct {
	items list
	ids   int
}

func newResponses() *responses {
	r := &responses{}
	r.user("Fix the failing test.")
	return r
}

func (r *responses) user(text string) {
	r.items = append(r.items, fmt.Sprintf(`{"type":"message","role":"user","content":[{"type":"input_text","text":%s}]}`, quote(text)))
}

func (r *responses) answer(text string) {
	r.items = append(r.items, fmt.Sprintf(`{"type":"message","role":"assistant","content":[{"type":"output_text","text":%s}]}`, quote(text)))
}

// call adds one model turn with a reasoning item, a function call and its
// output.
func (r *responses) call(name, args, out string) {
	r.calls([][2]string{{args, out}}, name)
}

// calls adds one model turn with parallel function calls of one tool.
func (r *responses) calls(calls [][2]string, name string) {
	r.items = append(r.items, `{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"gAAAA"}`)
	var outs list
	for _, c := range calls {
		r.ids++
		id := fmt.Sprintf("call_%d", r.ids)
		r.items = append(r.items, fmt.Sprintf(`{"type":"function_call","call_id":%q,"name":%q,"arguments":%s}`, id, name, quote(c[0])))
		outs = append(outs, fmt.Sprintf(`{"type":"function_call_output","call_id":%q,"output":%s}`, id, quote(c[1])))
	}
	r.items = append(r.items, outs...)
}

const (
	shellArgs = `{"command":["bash","-lc","go test ./..."],"workdir":"/src"}`
)

func shellOut(code int, secs, out string) string {
	return fmt.Sprintf("Exit code: %d\nWall time: %s seconds\nOutput:\n%s", code, secs, out)
}

func TestScanResponses(t *testing.T) {
	r := newResponses()
	for i := range 4 {
		r.call("shell", shellArgs, shellOut(1, fmt.Sprintf("0.%d", i+1), "--- FAIL: TestX (0.0"+fmt.Sprint(i)+"s)\nFAIL"))
	}
	// The same arguments in another order and with other white space.
	r.call("shell", `{ "workdir": "/src", "command": ["bash", "-lc", "go test ./..."] }`, shellOut(1, "2.5", "--- FAIL: TestX (0.09s)\nFAIL"))
	f, ok := ScanResponses(r.items, 10)
	if !ok || f.Repeats != 5 || f.Turns != 5 || f.Tool != "shell" || f.Position != len(r.items)-2 {
		t.Fatalf("ScanResponses = %+v, %v; want 5 repeats in 5 turns", f, ok)
	}
	// The window limits the turns.
	if f, ok := ScanResponses(r.items, 3); !ok || f.Repeats != 3 || f.Turns != 3 {
		t.Errorf("ScanResponses with a window of 3 = %+v, %v", f, ok)
	}

	// A new message from a person does not end the finding: the guard
	// lets the changed request continue.
	r.user("Run only TestX.")
	if f, ok := ScanResponses(r.items, 10); !ok || f.Repeats != 5 {
		t.Errorf("ScanResponses after a user message = %+v, %v; want 5 repeats", f, ok)
	}

	// A success is not a failure.
	r.call("shell", shellArgs, shellOut(0, "1.0", "ok\tpkg\t0.012s"))
	if f, ok := ScanResponses(r.items, 10); ok {
		t.Errorf("ScanResponses after a success = %+v, want no finding", f)
	}
	r.call("shell", shellArgs, shellOut(1, "1.0", "--- FAIL: TestX (0.01s)\nFAIL"))
	if f, ok := ScanResponses(r.items, 10); !ok || f.Repeats != 6 || f.Turns != 7 {
		t.Errorf("ScanResponses after one more failure = %+v, %v; want 6 repeats in 7 turns", f, ok)
	}

	// The latest answer of the model is text.
	r.answer("I cannot fix the test.")
	if f, ok := ScanResponses(r.items, 10); ok {
		t.Errorf("ScanResponses after a text answer = %+v, want no finding", f)
	}
}

func TestScanResponsesPolling(t *testing.T) {
	// A poll with a changing result is progress.
	r := newResponses()
	for i := range 6 {
		r.call("shell", `{"command":["gh","run","view"]}`, shellOut(1, "0.2", fmt.Sprintf("build %d%% done", 10+15*i)))
	}
	if f, ok := ScanResponses(r.items, 10); ok && f.Repeats > 1 {
		t.Errorf("ScanResponses of a changing poll = %+v, want at most 1 repeat", f)
	}
	// A poll that succeeds with the same result is not a failure.
	r = newResponses()
	for range 6 {
		r.call("shell", `{"command":["gh","run","view"]}`, shellOut(0, "0.2", "build queued"))
	}
	if f, ok := ScanResponses(r.items, 10); ok {
		t.Errorf("ScanResponses of a successful poll = %+v, want no finding", f)
	}
}

func TestScanResponsesItems(t *testing.T) {
	// Parallel calls in one turn, a custom tool, a local shell call and a
	// call without its output.
	r := newResponses()
	for range 3 {
		r.calls([][2]string{{`{"path":"a.go"}`, "package a"}, {shellArgs, shellOut(2, "0.1", "error: build failed")}}, "shell")
		r.items = append(r.items,
			`{"type":"custom_tool_call","call_id":"p1","name":"apply_patch","input":"*** Begin Patch\n*** End Patch"}`,
			`{"type":"custom_tool_call_output","call_id":"p1","output":"error: patch does not apply"}`)
	}
	f, ok := ScanResponses(r.items, 10)
	// Each loop adds two model turns: the parallel calls, and the patch.
	if !ok || f.Tool != "apply_patch" || f.Repeats != 3 || f.Turns != 6 {
		t.Fatalf("ScanResponses = %+v, %v; want apply_patch with 3 repeats in 6 turns", f, ok)
	}
	r.items = append(r.items,
		`{"type":"local_shell_call","call_id":"l1","status":"completed","action":{"type":"exec","command":["make"]}}`,
		`{"type":"local_shell_call_output","call_id":"l1","output":"make: *** [all] Error 2"}`,
		`{"type":"local_shell_call","call_id":"l2","status":"completed","action":{"command":["make"],"type":"exec"}}`,
		`{"type":"local_shell_call_output","call_id":"l2","output":"make: *** [all] Error 2"}`)
	if f, ok := ScanResponses(r.items, 10); !ok || f.Tool != "local_shell" || f.Repeats != 2 {
		t.Errorf("ScanResponses of local shell calls = %+v, %v; want 2 repeats", f, ok)
	}
	// A call without output is not a failure.
	r.items = append(r.items, `{"type":"function_call","call_id":"x","name":"shell","arguments":"{}"}`)
	if f, ok := ScanResponses(r.items, 10); ok {
		t.Errorf("ScanResponses with a pending call = %+v, want no finding", f)
	}
}

func TestScanResponsesBadItems(t *testing.T) {
	bad := []list{
		{`not json`},
		{`{"type":"function_call","call_id":1}`},
		{`{"type":"function_call_output","call_id":"a","output":{"x":1}}`},
		{`[]`, `{}`, `null`, `"text"`},
		{`{"type":"function_call","call_id":"a","name":"x","arguments":"{"}`, `{"type":"function_call_output","call_id":"a","output":"error: x"}`},
	}
	for _, items := range bad {
		if f, ok := ScanResponses(items, 10); ok && (f.Repeats < 1 || f.Repeats > f.Turns) {
			t.Errorf("ScanResponses(%q) = %+v", items, f)
		}
	}
	if _, ok := ScanResponses(list{}, 0); ok {
		t.Error("ScanResponses with a window of 0 found a runaway")
	}
}
