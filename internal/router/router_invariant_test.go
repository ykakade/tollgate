package router

import (
	"errors"
	"testing"
	"time"
)

func TestStickyFailoverOrderInvariant(t *testing.T) {
	keys := []Key{keyA, keyB, keyC}
	for sticky := -1; sticky <= len(keys); sticky++ {
		for unavailable := 0; unavailable < 1<<len(keys); unavailable++ {
			for maxAttempts := 1; maxAttempts <= 6; maxAttempts++ {
				// Enumerate every sequence of Done, RetrySame and NextTarget,
				// long enough to consume the entire attempt cap.
				for sequence := 0; sequence < 729; sequence++ {
					r := newRouter(newClock(), Settings{MinRequests: 100})
					var allowed []int
					for i, key := range keys {
						switch {
						case unavailable&(1<<i) != 0:
							r.CoolDown(key, time.Minute)
						case i == sticky:
							allowed = append([]int{i}, allowed...)
						default:
							allowed = append(allowed, i)
						}
					}
					p := r.PlanFrom(keys, maxAttempts, sticky)
					got, ok := p.First()
					if ok != (len(allowed) != 0) {
						t.Fatalf("sticky %d, unavailable %03b: First = %d, %v", sticky, unavailable, got, ok)
					}
					pos := 0
					repeated := false
					n := sequence
					for attempt := 1; ok; attempt++ {
						if pos >= len(allowed) || got != allowed[pos] || p.Attempts() != attempt {
							t.Fatalf("sticky %d, unavailable %03b, cap %d, sequence %d: attempt %d took %d, order %v at %d", sticky, unavailable, maxAttempts, sequence, attempt, got, allowed, pos)
						}
						action := Action(n % 3)
						n /= 3
						p.Report(Neutral)
						var stop Stop
						got, stop, ok = p.Next(action)
						switch {
						case action == Done:
							if ok || stop != NoTarget {
								t.Fatalf("continued after Done: %d, %v", got, stop)
							}
						case attempt == maxAttempts:
							if ok || stop != MaxAttempts {
								t.Fatalf("continued after attempt cap: %d, %v", got, stop)
							}
						default:
							if action == RetrySame && !repeated {
								repeated = true
							} else {
								pos++
								repeated = false
							}
							if ok != (pos < len(allowed)) || stop != NoTarget {
								t.Fatalf("attempt %d, order %v at %d: Next = %d, %v, %v", attempt, allowed, pos, got, stop, ok)
							}
						}
					}
				}
			}
		}
	}
}

func TestCommittedAndCanceledAttemptsNeverRetryInvariant(t *testing.T) {
	for status := 0; status <= 599; status++ {
		for _, err := range []error{nil, errors.New("upstream failed")} {
			for _, r := range []Result{
				{Status: status, Err: err, Started: true},
				{Status: status, Err: err, ClientGone: true},
				{Status: status, Err: err, Started: true, ClientGone: true},
			} {
				action, outcome := Classify(r)
				if action != Done || (r.ClientGone && outcome != Neutral) {
					t.Fatalf("classify %+v = %v, %v", r, action, outcome)
				}
			}
		}
	}
}
