package runaway

import (
	"fmt"
	"testing"
)

// FuzzFailedExitCode checks that a reported exit code decides whether an
// OpenAI tool result is a failure, whatever output follows it (ADR 0040).
// Before b911fb4, each Chat Completions tool result was a failure, also
// one with "Exit code: 0".
func FuzzFailedExitCode(f *testing.F) {
	// The polls of the bug report, and outputs with error text after a
	// successful exit code.
	f.Add("build 37% done", int8(0))
	f.Add("build 82% done", int8(0))
	f.Add("--- FAIL: TestX (0.01s)\nFAIL", int8(1))
	f.Add("error: no such target\nTraceback (most recent call last)", int8(0))
	f.Add(`{"error":"boom","success":false}`, int8(-1))
	f.Add("", int8(2))
	f.Fuzz(func(t *testing.T, out string, code int8) {
		text := fmt.Sprintf("Exit code: %d\nWall time: 0.4 seconds\nOutput:\n%s", code, out)
		if got, want := Failed([]byte(text)), code != 0; got != want {
			t.Fatalf("Failed(%q) = %v, want %v", text, got, want)
		}
	})
}
