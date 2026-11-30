package relay

import (
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestStaleTimeoutCallbacksNeverCancel checks, for random sequences of
// timer operations, that a timer callback that runs late never cancels
// the attempt: after a pause, after a reset to a new timeout that has not
// passed, or after Stop. Only a timeout that passed cancels the attempt.
// M1 validation found the bug that a callback queued before a pause or a
// reset canceled the next read (docs/m1-validation.md).
func TestStaleTimeoutCallbacksNeverCancel(t *testing.T) {
	r := rand.New(rand.NewPCG(0x1518d93, 1))
	ops := []string{"pause", "arm", "fire", "fire", "stop"}
	for range 500 {
		a := Start(t.Context(), Timeouts{Connect: time.Hour, Total: time.Hour})
		var trace []string
		stopped := false
		for range 1 + r.IntN(20) {
			op := ops[r.IntN(len(ops))]
			trace = append(trace, op)
			switch op {
			case "pause":
				a.pause()
			case "arm":
				a.arm(time.Hour, ErrIdleTimeout)
			case "fire":
				a.fire()
			case "stop":
				a.Stop()
				stopped = true
			}
			if err := a.Err(); err != nil {
				t.Fatalf("after %v: Err() = %v, want nil: no timeout passed", trace, err)
			}
		}
		// A timeout that passed cancels the attempt, unless it stopped.
		a.arm(0, ErrIdleTimeout)
		a.fire()
		err := a.Err()
		if stopped && err != nil {
			t.Fatalf("after %v, arm(0) and fire: Err() = %v, want nil after Stop", trace, err)
		}
		if !stopped && !errors.Is(err, ErrIdleTimeout) {
			t.Fatalf("after %v, arm(0) and fire: Err() = %v, want ErrIdleTimeout", trace, err)
		}
		a.Stop()
	}
}

// TestTimeoutScenarios checks, for random upstream responses, that an
// attempt ends with the timeout of the phase where the upstream stalls:
// the first-token timeout before the headers and after the headers until
// the first body byte, and the idle timeout between two body parts. Without
// a stall, the copy ends with no error and all parts. M1 validation found
// the bug that the first-token timeout did not apply after the provider
// sent its headers (docs/m1-validation.md).
func TestTimeoutScenarios(t *testing.T) {
	const timeout = 150 * time.Millisecond
	// A stall is long enough to be a timeout, and a gap is short enough not
	// to be one, also on a slow machine.
	const stall, gap = 10 * timeout, timeout / 10
	to := Timeouts{Connect: time.Second, FirstToken: timeout, Idle: timeout, Total: 20 * time.Second}
	r := rand.New(rand.NewPCG(0x1518d93, 2))
	type scenario struct {
		parts int
		// stallAt is -2 for no stall, -1 before the headers, and i to
		// stall before part i. Part 0 is the first body byte.
		stallAt int
	}
	cases := []scenario{{parts: 1, stallAt: 0}, {parts: 2, stallAt: -1}, {parts: 3, stallAt: 2}, {parts: 2, stallAt: -2}}
	for range 6 {
		p := 1 + r.IntN(4)
		cases = append(cases, scenario{parts: p, stallAt: r.IntN(p+2) - 2})
	}
	for _, sc := range cases {
		t.Run(fmt.Sprintf("%d parts, stall at %d", sc.parts, sc.stallAt), func(t *testing.T) {
			t.Parallel()
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				wait := func(d time.Duration) bool {
					select {
					case <-time.After(d):
						return true
					case <-req.Context().Done():
						return false
					}
				}
				if sc.stallAt == -1 && !wait(stall) {
					return
				}
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush()
				for i := range sc.parts {
					d := gap
					if i == sc.stallAt {
						d = stall
					}
					if !wait(d) {
						return
					}
					_, _ = fmt.Fprintf(w, "data: %d\n\n", i)
					w.(http.Flusher).Flush()
				}
			}))
			defer upstream.Close()

			a, resp, err := send(t.Context(), t, http.DefaultTransport, upstream.URL, to)
			if sc.stallAt == -1 {
				if err == nil {
					resp.Body.Close()
					t.Fatal("RoundTrip err = nil, want an error")
				}
				if !errors.Is(a.Err(), ErrFirstTokenTimeout) {
					t.Fatalf("Err() = %v, want ErrFirstTokenTimeout", a.Err())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			rec := httptest.NewRecorder()
			_, err = a.Copy(rec, resp.Body, io.Discard)
			var want error
			received := sc.parts
			switch {
			case sc.stallAt == 0:
				want, received = ErrFirstTokenTimeout, 0
			case sc.stallAt > 0:
				want, received = ErrIdleTimeout, sc.stallAt
			}
			if !errors.Is(err, want) && (want != nil || err != nil) {
				t.Fatalf("Copy err = %v, want %v", err, want)
			}
			if got := strings.Count(rec.Body.String(), "data: "); got != received {
				t.Errorf("the client got %d parts, want %d", got, received)
			}
		})
	}
}
