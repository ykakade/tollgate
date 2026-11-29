package runaway

import (
	"strings"
	"testing"
)

func TestFailed(t *testing.T) {
	for _, tt := range []struct {
		text string
		want bool
	}{
		// Exit codes decide.
		{"Exit code: 1\nWall time: 0.5 seconds\nOutput:\nok", true},
		{"Exit code: 0\nWall time: 0.5 seconds\nOutput:\nerror: this is in a log", false},
		{`{"output":"","metadata":{"exit_code":2,"duration_seconds":0.1}}`, true},
		{`{"output":"FAIL","metadata":{"exit_code":0,"duration_seconds":0.1}}`, false},
		{"exit status 2", true},
		{"Process exited with code 127", true},
		{"returncode=1", true},
		{"exit code -1", true},
		// Error output.
		{"--- FAIL: TestX (0.01s)\nFAIL\tpkg\t0.012s", true},
		{"main.go:3:1: error: expected ';'", true},
		{"error[E0425]: cannot find value `x` in this scope", true},
		{"src/a.ts(3,5): error TS2322: Type 'string' is not assignable", true},
		{"Traceback (most recent call last):\n  File \"a.py\", line 1\nNameError: name 'x' is not defined", true},
		{"java.lang.IllegalStateException: closed", true},
		{"fatal: not a git repository (or any of the parent directories): .git", true},
		{"panic: runtime error: index out of range [3] with length 3", true},
		{"make: *** [all] Error 2", true},
		{"npm ERR! code ELIFECYCLE", true},
		{"bash: rg: command not found", true},
		{"cat: x.txt: No such file or directory", true},
		{"FAILED tests/test_a.py::test_x - assert 1 == 2", true},
		{`{"error":{"message":"rate limited"}}`, true},
		{`{"error":"not found"}`, true},
		{`{"success":false}`, true},
		// Not failures.
		{"ok\tpkg\t0.012s", false},
		{"build 37% done", false},
		{"Wrote 3 files.", false},
		{`{"error":null,"result":"done"}`, false},
		{`{"error":"","ok":true}`, false},
		{"// The function returns an error handling value.\nfunc f() error { return nil }", false},
		{"Error handling is described in docs/errors.md", false},
		{"", false},
	} {
		if got := Failed([]byte(tt.text)); got != tt.want {
			t.Errorf("Failed(%q) = %v, want %v", tt.text, got, tt.want)
		}
	}
	// A long result: the error at the end counts, and the middle is not
	// read.
	long := strings.Repeat("x", 3*failScanBytes)
	if !Failed([]byte(long + "\n--- FAIL: TestX")) {
		t.Error("Failed() of a long result with an error at the end = false")
	}
	if Failed([]byte(long[:failScanBytes+10] + "\nerror: hidden\n" + long)) {
		t.Error("Failed() read the middle of a long result")
	}
}

func TestMaskVolatile(t *testing.T) {
	for _, tt := range []struct{ a, b string }{
		{"--- FAIL: TestX (0.01s)\nFAIL\tpkg\t0.012s", "--- FAIL: TestX (0.53s)\nFAIL\tpkg\t1.412s"},
		{"Exit code: 1\nWall time: 0.5 seconds\nOutput:\nFAIL", "Exit code: 1\nWall time: 12 seconds\nOutput:\nFAIL"},
		{`{"metadata":{"exit_code":1,"duration_seconds":0.1}}`, `{"metadata":{"exit_code":1,"duration_seconds":2.75}}`},
		{"2026-11-29T15:04:05.123Z ERROR boom", "2026-11-30T01:02:03Z ERROR boom"},
		{"at 15:04:05 pid 1234 crashed at 0xc000123456", "at 16:00:01 pid 99 crashed at 0xc000999999"},
		{"took 350ms", "took 1m30s"},
	} {
		if got, want := string(maskVolatile([]byte(tt.a))), string(maskVolatile([]byte(tt.b))); got != want {
			t.Errorf("maskVolatile(%q) = %q, but maskVolatile(%q) = %q; want the same", tt.a, got, tt.b, want)
		}
	}
	for _, tt := range []struct{ a, b string }{
		{"build 37% done", "build 82% done"},
		{"FAIL: 3 of 10 tests failed", "FAIL: 4 of 10 tests failed"},
		{"main.go:10: error: x", "main.go:12: error: x"},
		{"exit code 1", "exit code 2"},
	} {
		if got, other := string(maskVolatile([]byte(tt.a))), string(maskVolatile([]byte(tt.b))); got == other {
			t.Errorf("maskVolatile(%q) = maskVolatile(%q) = %q; want different", tt.a, tt.b, got)
		}
	}
}
