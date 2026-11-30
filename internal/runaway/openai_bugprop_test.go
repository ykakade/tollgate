package runaway

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/ykakade/tollgate/internal/config"
)

// The tests in this file are property tests for the bugs that b911fb4
// fixed. Before that commit, each Chat Completions tool result counted as
// a failure, and all digits were masked, so an OpenAI agent that polled a
// tool and made progress got status 422.

// bugpropSuccess returns the text of a random successful tool result: words,
// numbers, paths and, sometimes, a reported exit code 0. It has none of the
// error output that Failed looks for.
func bugpropSuccess(r *rand.Rand) string {
	words := []string{"ok", "build", "done", "compiled", "tests", "passed", "PASS", "wrote", "files", "lines",
		"listening", "on", "port", "ready", "status", "warning", "skipped", "cached", "main.go", "./src", "100%"}
	var b strings.Builder
	if r.IntN(3) == 0 {
		fmt.Fprintf(&b, "Exit code: 0\nWall time: %d.%d seconds\nOutput:\n", r.IntN(9), r.IntN(10))
	}
	for i := range 1 + r.IntN(12) {
		if i > 0 {
			b.WriteString([]string{" ", " ", "\n", "\t"}[r.IntN(4)])
		}
		if r.IntN(4) == 0 {
			fmt.Fprint(&b, r.IntN(100000))
		} else {
			b.WriteString(words[r.IntN(len(words))])
		}
	}
	return b.String()
}

// TestSuccessfulOpenAIPollIsNotRunaway checks that an OpenAI agent that
// sends the same tool call again and again, with the same successful
// result, is never a runaway: a successful result is not a failure. Before
// b911fb4, each Chat Completions tool result counted as a failure, so the
// agent got status 422 after 5 polls.
func TestSuccessfulOpenAIPollIsNotRunaway(t *testing.T) {
	r := rand.New(rand.NewPCG(0xb911fb4, 1))
	cases := []string{"build 37% done"} // The poll of the bug report.
	for range 300 {
		cases = append(cases, bugpropSuccess(r))
	}
	for _, out := range cases {
		n := 5 + r.IntN(10)
		c := newConv(config.APIOpenAI)
		for range n {
			c.tool("run", `{"cmd":"make status"}`, out, false)
		}
		if f, ok := Scan(config.APIOpenAI, c.msgs, 10); ok {
			t.Fatalf("%d polls with the successful result %q: Scan = %+v, want no finding", n, out, f)
		}
	}
}

// TestOpenAIProgressNumbersDoNotMatch checks that two failed OpenAI tool
// results that differ in a number that is not a time, a duration, a date,
// an address or a process ID are different results. So Repeats counts
// only the turns with the same number as the latest turn. Before b911fb4,
// all digits were masked, so each turn matched.
//
// It also checks the other direction: results that differ only in those
// volatile values still match.
func TestOpenAIProgressNumbersDoNotMatch(t *testing.T) {
	c := newConv(config.APIOpenAI)
	for _, progress := range []int{37, 82} {
		c.tool("run", `{"cmd":"make"}`, fmt.Sprintf("error: build %d%% done", progress), false)
	}
	if f, ok := Scan(config.APIOpenAI, c.msgs, 10); !ok || f.Repeats != 1 {
		t.Fatalf("build progress changed from 37%% to 82%%: Scan = %+v, %v; want 1 repeat", f, ok)
	}

	r := rand.New(rand.NewPCG(0xb911fb4, 2))
	templates := []string{
		"error: build %d%% done, then the linker failed",
		"--- FAIL: TestSync (%d of 40 files copied)",
		`{"error":"quota","remaining":%d}`,
		"npm ERR! %d packages could not be installed",
		"fatal: %d conflicts in the merge",
	}
	for range 300 {
		tmpl := templates[r.IntN(len(templates))]
		n := 2 + r.IntN(9)
		values := make([]int, n)
		// Few distinct values, so that some turns repeat.
		distinct := 1 + r.IntN(4)
		base := r.IntN(1000)
		c := newConv(config.APIOpenAI)
		for i := range n {
			values[i] = base + r.IntN(distinct)
			out := fmt.Sprintf(tmpl, values[i])
			// Volatile values that must not make two results differ.
			out += fmt.Sprintf("\nfinished at 2026-11-%02dT%02d:%02d:%02dZ in %dms (pid %d, at 0x%x)",
				1+r.IntN(28), r.IntN(24), r.IntN(60), r.IntN(60), r.IntN(5000), 1+r.IntN(99999), r.Uint32())
			c.tool("run", `{"cmd":"make"}`, out, false)
		}
		want := 0
		for _, v := range values {
			if v == values[n-1] {
				want++
			}
		}
		want = min(want, 10)
		f, ok := Scan(config.APIOpenAI, c.msgs, 10)
		if !ok || f.Repeats != want {
			t.Fatalf("template %q with the values %v: Scan = %+v, %v; want %d repeats", tmpl, values, f, ok, want)
		}
	}
}
