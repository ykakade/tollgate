package limiter

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultBackoff is the time that a Failover store uses only Local after
// Main fails.
const DefaultBackoff = 5 * time.Second

// failoverState is the slow-path state of a Failover store.
type failoverState struct {
	down    bool
	until   time.Time
	probing bool
	gen     uint64
}

// Failover is a Store that uses Main, and Local when Main fails (ADR
// 0006):
//
//   - If Main fails and the request has a hard budget, Admit returns an
//     error that wraps ErrUnavailable. The request fails closed.
//   - Else Admit checks only the rate limits, in Local. Each Tollgate copy
//     then has its own local limits. Soft budgets record no spend.
//
// After Main fails in Admit, Failover does not call Main from Admit for
// the Backoff time, so that requests do not wait for the timeouts of Main
// during an outage. After the backoff time, one request at a time tests
// Main. A successful test opens Main for all requests. Other requests act
// as they do in the backoff time until the test succeeds. Claim uses Local
// while Main is down or a test runs.
type Failover struct {
	Main  Store
	Local *Memory
	// Backoff is the time to use only Local after Main fails. If it is 0,
	// Failover uses DefaultBackoff.
	Backoff time.Duration
	// OnError, if not nil, gets each error of Main, with the operation:
	// "admit", "settle", "claim" or "ping".
	OnError func(op string, err error)

	// state is the current slow-path state. The healthy path reads it
	// one time and does not wait for mu.
	state atomic.Pointer[failoverState]
	// mu protects changes to state. It is not held during calls to Main,
	// Local or OnError.
	mu sync.Mutex
}

func (f *Failover) report(op string, err error) {
	if f.OnError != nil {
		f.OnError(op, err)
	}
}

func (f *Failover) backoff() time.Duration {
	if f.Backoff == 0 {
		return DefaultBackoff
	}
	return f.Backoff
}

// update changes state under mu and publishes the result.
func (f *Failover) update(change func(*failoverState)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := failoverState{}
	if old := f.state.Load(); old != nil {
		s = *old
	}
	change(&s)
	f.state.Store(&s)
}

// markDown starts a backoff unless the generation changed or Main is down.
func (f *Failover) markDown(gen uint64, failedAt time.Time) {
	f.update(func(s *failoverState) {
		if s.gen != gen || s.down {
			return
		}
		s.down = true
		s.until = failedAt.Add(f.backoff())
	})
}

// startProbe claims the probe slot if the backoff time has ended.
func (f *Failover) startProbe(now time.Time) bool {
	ok := false
	f.update(func(s *failoverState) {
		if s.down && !s.probing && !now.Before(s.until) {
			s.probing = true
			ok = true
		}
	})
	return ok
}

// probe calls Main once with the probe slot held. It releases the slot if
// the call panics or returns.
func (f *Failover) probe(ctx context.Context, r *Request) (Decision, error) {
	start := time.Now()
	released := false
	defer func() {
		if !released {
			f.update(func(s *failoverState) { s.probing = false })
		}
	}()
	d, err := f.Main.Admit(ctx, r)
	elapsed := time.Since(start)
	if err == nil {
		f.update(func(s *failoverState) {
			s.down, s.probing, s.until = false, false, time.Time{}
			s.gen++
		})
	} else {
		f.report("admit", err)
		failed := ctx.Err() == nil
		f.update(func(s *failoverState) {
			s.probing = false
			if failed {
				s.until = r.Now.Add(elapsed).Add(f.backoff())
			}
		})
	}
	released = true
	if err != nil {
		return Decision{}, err
	}
	return d, nil
}

// Admit implements Store.
func (f *Failover) Admit(ctx context.Context, r *Request) (Decision, error) {
	err := errBackoff
	s := f.state.Load()
	if s == nil || !s.down {
		var gen uint64
		if s != nil {
			gen = s.gen
		}
		d, merr := f.Main.Admit(ctx, r)
		if merr == nil {
			return d, nil
		}
		f.report("admit", merr)
		err = merr
		if ctx.Err() == nil {
			f.markDown(gen, r.Now)
		}
	} else if f.startProbe(r.Now) {
		d, merr := f.probe(ctx, r)
		if merr == nil {
			return d, nil
		}
		err = merr
	}
	for _, b := range r.Budgets {
		if b.Hard {
			return Decision{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
		}
	}
	local := &Request{Now: r.Now, Rates: r.Rates, Sticky: r.Sticky}
	d, err := f.Local.Admit(ctx, local)
	if err != nil {
		return Decision{}, fmt.Errorf("local admit: %w", err)
	}
	d.Spend = make([]int64, len(r.Budgets))
	d.Local = true
	return d, nil
}

// errBackoff is the cause of ErrUnavailable in the Backoff time.
var errBackoff = errors.New("the store failed a short time ago")

// Settle implements Store.
func (f *Failover) Settle(ctx context.Context, s *Settlement) error {
	if s.Local {
		local := *s
		local.Budgets = nil
		return f.Local.Settle(ctx, &local)
	}
	if err := f.Main.Settle(ctx, s); err != nil {
		f.report("settle", err)
		return err
	}
	return nil
}

// Claim implements Store. If Main fails or is down, Claim uses Local, so
// the claim holds only for this Tollgate copy.
func (f *Failover) Claim(ctx context.Context, key string, ttl time.Duration, now time.Time) (bool, error) {
	s := f.state.Load()
	if s == nil || !s.down {
		ok, err := f.Main.Claim(ctx, key, ttl, now)
		if err == nil {
			return ok, nil
		}
		f.report("claim", err)
	}
	return f.Local.Claim(ctx, key, ttl, now)
}

// Ping implements Store. It reports the state of Main.
func (f *Failover) Ping(ctx context.Context) error {
	if err := f.Main.Ping(ctx); err != nil {
		f.report("ping", err)
		return err
	}
	return nil
}
