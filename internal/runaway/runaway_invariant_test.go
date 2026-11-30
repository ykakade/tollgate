package runaway

import (
	"testing"

	"github.com/ykakade/tollgate/internal/config"
)

func TestRunawayRepeatWindowInvariant(t *testing.T) {
	const (
		failedRead = iota
		failedWrite
		success
		answer
	)
	const turns = 5
	for sequence := 0; sequence < 1<<(2*turns); sequence++ {
		c := newConv(config.APIAnthropic)
		n := sequence
		var history []int
		latest := answer
		for i := range turns {
			latest = n % 4
			n /= 4
			switch latest {
			case failedRead:
				// The failure is the same after masking the varying digit.
				c.tool("read", `{"path":"same"}`, "failed step "+string(rune('0'+i)), true)
			case failedWrite:
				c.tool("write", `{"path":"same"}`, "failed", true)
			case success:
				c.tool("read", `{"path":"same"}`, "ok", false)
			case answer:
				c.answer("done")
				continue
			}
			history = append(history, latest)
		}
		for window := 1; window <= turns; window++ {
			got, ok := Scan(config.APIAnthropic, c.msgs, window)
			want := latest == failedRead || latest == failedWrite
			if ok != want {
				t.Fatalf("sequence %d, window %d: finding %+v, %v, want found = %v", sequence, window, got, ok, want)
			}
			if !want {
				continue
			}
			count := min(window, len(history))
			repeats := 0
			for _, previous := range history[len(history)-count:] {
				if previous == latest {
					repeats++
				}
			}
			if got.Turns != count || got.Repeats != repeats {
				t.Fatalf("sequence %d, window %d: finding %+v, want %d repeats of %d turns", sequence, window, got, repeats, count)
			}
		}
	}
}
