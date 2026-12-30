package limiter

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// broken is a Store that always fails.
type broken struct{}

var errBroken = errors.New("broken")

func (broken) Admit(context.Context, *Request) (Decision, error) { return Decision{}, errBroken }
func (broken) Settle(context.Context, *Settlement) error         { return errBroken }
func (broken) Ping(context.Context) error                        { return errBroken }
func (broken) Claim(context.Context, string, time.Duration, time.Time) (bool, error) {
	return false, errBroken
}

func TestFailoverUsesMain(t *testing.T) {
	main := NewMemory()
	f := &Failover{Main: main, Local: NewMemory()}
	storeSuite(t, func(*testing.T) Store { return &Failover{Main: NewMemory(), Local: NewMemory()} })
	d := mustAdmit(t, f, &Request{Now: at(1), Budgets: []Budget{{Key: "b", Limit: 10, Amount: 5, Hard: true, TTL: time.Hour}}})
	if !d.Allowed || d.Local || main.Value("b", at(1)) != 5 {
		t.Errorf("decision %+v, main value %d; want the main store", d, main.Value("b", at(1)))
	}
}

func TestFailoverRatesFailOpen(t *testing.T) {
	var ops []string
	local := NewMemory()
	f := &Failover{Main: broken{}, Local: local, OnError: func(op string, err error) {
		if !errors.Is(err, errBroken) {
			t.Errorf("OnError(%q, %v), want the error of the main store", op, err)
		}
		ops = append(ops, op)
	}}
	req := &Request{Now: at(1),
		Rates:   []Rate{{Key: "r", Limit: 2, Cost: 1}},
		Budgets: []Budget{{Key: "soft", Limit: 1, Amount: 5, TTL: time.Hour}},
	}
	allowed := 0
	for range 4 {
		d := mustAdmit(t, f, req)
		if !d.Local || len(d.Spend) != 1 {
			t.Fatalf("decision = %+v, want a local decision", d)
		}
		if d.Allowed {
			allowed++
		}
	}
	if allowed != 2 {
		t.Errorf("the local limit allowed %d requests, want 2", allowed)
	}
	if local.Value("soft", at(1)) != 0 {
		t.Error("the local store has a soft budget reservation")
	}
	mustSettle(t, f, &Settlement{Now: at(2), Minute: 0, Local: true, Rates: []Adjust{{Key: "r", Delta: 1}}, Budgets: []Adjust{{Key: "soft", Delta: 5}}})
	if local.Value("soft", at(2)) != 0 {
		t.Error("a local settle changed a budget")
	}
	if err := f.Settle(t.Context(), &Settlement{Now: at(2)}); !errors.Is(err, errBroken) {
		t.Errorf("Settle() = %v, want the error of the main store", err)
	}
	if err := f.Ping(t.Context()); !errors.Is(err, errBroken) {
		t.Errorf("Ping() = %v, want the error of the main store", err)
	}
	// In the backoff time, Admit does not call the main store.
	if len(ops) != 3 || ops[0] != "admit" || ops[1] != "settle" || ops[2] != "ping" {
		t.Errorf("OnError operations = %v", ops)
	}
	mustAdmit(t, f, &Request{Now: at(1).Add(DefaultBackoff)})
	if len(ops) != 4 || ops[3] != "admit" {
		t.Errorf("after the backoff time, OnError operations = %v, want a new admit", ops)
	}
}

func TestFailoverHardBudgetFailsClosed(t *testing.T) {
	f := &Failover{Main: broken{}, Local: NewMemory(), Backoff: time.Second}
	req := &Request{Now: at(1), Budgets: []Budget{{Key: "b", Limit: 10, Amount: 1, Hard: true}}}
	_, err := f.Admit(t.Context(), req)
	if !errors.Is(err, ErrUnavailable) || !errors.Is(err, errBroken) {
		t.Errorf("Admit() error = %v, want ErrUnavailable that wraps the cause", err)
	}
	if _, err := f.Admit(t.Context(), req); !errors.Is(err, ErrUnavailable) || !errors.Is(err, errBackoff) {
		t.Errorf("Admit() in the backoff time: error = %v, want ErrUnavailable", err)
	}
}

func TestFailoverClaimUsesLocal(t *testing.T) {
	var ops []string
	f := &Failover{Main: broken{}, Local: NewMemory(), OnError: func(op string, _ error) { ops = append(ops, op) }}
	for i, want := range []bool{true, false} {
		if ok, err := f.Claim(t.Context(), "alert", time.Hour, at(1)); ok != want || err != nil {
			t.Errorf("claim %d = %v, %v; want %v from the local store", i, ok, err, want)
		}
	}
	if len(ops) != 2 || ops[0] != "claim" {
		t.Errorf("OnError operations = %v, want two claims", ops)
	}
}

// funcStore is a Store with function fields. Tests set the fields before
// they use the store.
type funcStore struct {
	admit  func(context.Context, *Request) (Decision, error)
	settle func(context.Context, *Settlement) error
	claim  func(context.Context, string, time.Duration, time.Time) (bool, error)
	ping   func(context.Context) error
}

func (s *funcStore) Admit(ctx context.Context, r *Request) (Decision, error) {
	if s.admit != nil {
		return s.admit(ctx, r)
	}
	return Decision{}, errBroken
}

func (s *funcStore) Settle(ctx context.Context, st *Settlement) error {
	if s.settle != nil {
		return s.settle(ctx, st)
	}
	return errBroken
}

func (s *funcStore) Claim(ctx context.Context, key string, ttl time.Duration, now time.Time) (bool, error) {
	if s.claim != nil {
		return s.claim(ctx, key, ttl, now)
	}
	return false, errBroken
}

func (s *funcStore) Ping(ctx context.Context) error {
	if s.ping != nil {
		return s.ping(ctx)
	}
	return errBroken
}

func TestFailoverOneProbe(t *testing.T) {
	var calls atomic.Int64
	started := make(chan struct{})
	release := make(chan struct{})
	store := &funcStore{admit: func(context.Context, *Request) (Decision, error) {
		switch calls.Add(1) {
		case 1:
			return Decision{}, errBroken
		case 2:
			close(started)
			<-release
			return Decision{}, errBroken
		default:
			return Decision{Allowed: true}, nil
		}
	}}
	f := &Failover{Main: store, Local: NewMemory(), Backoff: time.Second}
	mustAdmit(t, f, &Request{Now: at(1)})

	probe := make(chan Decision, 1)
	go func() {
		d, err := f.Admit(t.Context(), &Request{Now: at(2)})
		if err != nil {
			t.Errorf("probe Admit() error = %v", err)
		}
		probe <- d
	}()
	<-started

	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d, err := f.Admit(t.Context(), &Request{Now: at(2)})
			if err != nil || !d.Local {
				t.Errorf("Admit() during probe = %+v, %v; want a local decision", d, err)
			}
		}()
	}
	wg.Wait()
	if n := calls.Load(); n != 2 {
		t.Fatalf("Main.Admit calls = %d, want 2 (the failure and one probe)", n)
	}
	close(release)
	if d := <-probe; !d.Local {
		t.Errorf("probe decision = %+v, want a local decision", d)
	}

	if d := mustAdmit(t, f, &Request{Now: at(2.5)}); !d.Local {
		t.Errorf("Admit() in the new backoff = %+v, want a local decision", d)
	}
	if n := calls.Load(); n != 2 {
		t.Errorf("Main.Admit calls in the new backoff = %d, want 2", n)
	}
	if d := mustAdmit(t, f, &Request{Now: at(4)}); d.Local {
		t.Errorf("Admit() after the backoff = %+v, want a decision from Main", d)
	}
	if n := calls.Load(); n != 3 {
		t.Errorf("Main.Admit calls after the backoff = %d, want 3", n)
	}
}

func TestFailoverProbeRecovers(t *testing.T) {
	var calls atomic.Int64
	started := make(chan struct{})
	release := make(chan struct{})
	store := &funcStore{admit: func(context.Context, *Request) (Decision, error) {
		switch calls.Add(1) {
		case 1:
			return Decision{}, errBroken
		case 2:
			close(started)
			<-release
			return Decision{Allowed: true}, nil
		default:
			return Decision{Allowed: true}, nil
		}
	}}
	f := &Failover{Main: store, Local: NewMemory(), Backoff: time.Second}
	mustAdmit(t, f, &Request{Now: at(1)})

	probe := make(chan struct{})
	go func() {
		defer close(probe)
		if d, err := f.Admit(t.Context(), &Request{Now: at(2)}); err != nil || d.Local {
			t.Errorf("probe Admit() = %+v, %v; want a decision from Main", d, err)
		}
	}()
	<-started
	if d, err := f.Admit(t.Context(), &Request{Now: at(2)}); err != nil || !d.Local {
		t.Errorf("Admit() during probe = %+v, %v; want a local decision", d, err)
	}
	close(release)
	<-probe

	for range 3 {
		if d, err := f.Admit(t.Context(), &Request{Now: at(2)}); err != nil || d.Local {
			t.Errorf("Admit() after recovery = %+v, %v; want a decision from Main", d, err)
		}
	}
	if n := calls.Load(); n != 5 {
		t.Errorf("Main.Admit calls = %d, want 5", n)
	}
}

func TestFailoverFailedProbeBackoffFromFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int64
		store := &funcStore{admit: func(context.Context, *Request) (Decision, error) {
			switch calls.Add(1) {
			case 1:
				return Decision{}, errBroken
			case 2:
				time.Sleep(500 * time.Millisecond)
				return Decision{}, errBroken
			default:
				return Decision{Allowed: true}, nil
			}
		}}
		f := &Failover{Main: store, Local: NewMemory(), Backoff: time.Second}
		mustAdmit(t, f, &Request{Now: at(1)})

		// The probe starts at at(2) and fails 500 ms later, so the new
		// backoff ends at at(3.5), not at at(3).
		if d := mustAdmit(t, f, &Request{Now: at(2)}); !d.Local {
			t.Errorf("failed probe Admit() = %+v, want a local decision", d)
		}
		if d := mustAdmit(t, f, &Request{Now: at(3.4)}); !d.Local {
			t.Errorf("Admit() before the new backoff ends = %+v, want a local decision", d)
		}
		if n := calls.Load(); n != 2 {
			t.Errorf("Main.Admit calls in the new backoff = %d, want 2", n)
		}
		if d := mustAdmit(t, f, &Request{Now: at(3.5)}); d.Local {
			t.Errorf("Admit() after the new backoff = %+v, want a decision from Main", d)
		}
		if n := calls.Load(); n != 3 {
			t.Errorf("Main.Admit calls after the new backoff = %d, want 3", n)
		}
	})
}

func TestFailoverCanceledContext(t *testing.T) {
	t.Run("healthy", func(t *testing.T) {
		var calls atomic.Int64
		var ops []string
		started := make(chan struct{})
		ctx, cancel := context.WithCancel(t.Context())
		store := &funcStore{admit: func(ctx context.Context, _ *Request) (Decision, error) {
			if calls.Add(1) == 1 {
				close(started)
				<-ctx.Done()
				return Decision{}, ctx.Err()
			}
			return Decision{Allowed: true}, nil
		}}
		f := &Failover{Main: store, Local: NewMemory(), OnError: func(op string, err error) {
			if op != "admit" || !errors.Is(err, context.Canceled) {
				t.Errorf("OnError(%q, %v), want an admit canceled error", op, err)
			}
			ops = append(ops, op)
		}}
		go func() {
			<-started
			cancel()
		}()
		if d, err := f.Admit(ctx, &Request{Now: at(1)}); err != nil || !d.Local {
			t.Errorf("canceled Admit() = %+v, %v; want a local decision", d, err)
		}
		if d, err := f.Admit(t.Context(), &Request{Now: at(1)}); err != nil || d.Local {
			t.Errorf("next Admit() = %+v, %v; want a decision from Main", d, err)
		}
		if calls.Load() != 2 || len(ops) != 1 {
			t.Errorf("Main calls = %d, OnError operations = %v; want 2 and one admit error", calls.Load(), ops)
		}
	})

	t.Run("probe", func(t *testing.T) {
		var calls atomic.Int64
		var ops atomic.Int64
		started := make(chan struct{})
		ctx, cancel := context.WithCancel(t.Context())
		store := &funcStore{admit: func(ctx context.Context, _ *Request) (Decision, error) {
			switch calls.Add(1) {
			case 1:
				return Decision{}, errBroken
			case 2:
				close(started)
				<-ctx.Done()
				return Decision{}, ctx.Err()
			default:
				return Decision{Allowed: true}, nil
			}
		}}
		f := &Failover{Main: store, Local: NewMemory(), Backoff: time.Second, OnError: func(string, error) {
			ops.Add(1)
		}}
		mustAdmit(t, f, &Request{Now: at(1)})
		go func() {
			<-started
			cancel()
		}()
		if d, err := f.Admit(ctx, &Request{Now: at(2)}); err != nil || !d.Local {
			t.Errorf("canceled probe Admit() = %+v, %v; want a local decision", d, err)
		}
		// The canceled probe does not start a new backoff and releases the slot.
		if d, err := f.Admit(t.Context(), &Request{Now: at(2)}); err != nil || d.Local {
			t.Errorf("next Admit() = %+v, %v; want a decision from Main", d, err)
		}
		if calls.Load() != 3 || ops.Load() != 2 {
			t.Errorf("Main calls = %d, OnError calls = %d; want 3 and 2", calls.Load(), ops.Load())
		}
	})
}

func TestFailoverHardBudgetDuringProbe(t *testing.T) {
	var calls atomic.Int64
	started := make(chan struct{})
	release := make(chan struct{})
	store := &funcStore{admit: func(context.Context, *Request) (Decision, error) {
		if calls.Add(1) == 1 {
			return Decision{}, errBroken
		}
		close(started)
		<-release
		return Decision{Allowed: true}, nil
	}}
	f := &Failover{Main: store, Local: NewMemory(), Backoff: time.Second}
	mustAdmit(t, f, &Request{Now: at(1)})

	probe := make(chan struct{})
	go func() {
		defer close(probe)
		if _, err := f.Admit(t.Context(), &Request{Now: at(2)}); err != nil {
			t.Errorf("probe Admit() error = %v", err)
		}
	}()
	<-started
	req := &Request{Now: at(2), Budgets: []Budget{{Key: "b", Limit: 10, Amount: 1, Hard: true}}}
	if _, err := f.Admit(t.Context(), req); !errors.Is(err, ErrUnavailable) || !errors.Is(err, errBackoff) {
		t.Errorf("Admit() during probe error = %v, want ErrUnavailable that wraps errBackoff", err)
	}
	if n := calls.Load(); n != 2 {
		t.Errorf("Main.Admit calls = %d, want 2", n)
	}
	close(release)
	<-probe
}

func TestFailoverClaimDuringProbe(t *testing.T) {
	var admitCalls, claimCalls atomic.Int64
	started := make(chan struct{})
	release := make(chan struct{})
	store := &funcStore{
		admit: func(context.Context, *Request) (Decision, error) {
			switch admitCalls.Add(1) {
			case 1:
				return Decision{}, errBroken
			case 2:
				close(started)
				<-release
			}
			return Decision{Allowed: true}, nil
		},
		claim: func(context.Context, string, time.Duration, time.Time) (bool, error) {
			claimCalls.Add(1)
			return true, nil
		},
	}
	f := &Failover{Main: store, Local: NewMemory(), Backoff: time.Second}
	mustAdmit(t, f, &Request{Now: at(1)})

	// Claim does not probe after the backoff time.
	if ok, err := f.Claim(t.Context(), "alert", time.Hour, at(2.5)); !ok || err != nil {
		t.Errorf("Claim() while down = %v, %v; want true from Local", ok, err)
	}
	if n := claimCalls.Load(); n != 0 {
		t.Errorf("Main.Claim calls while down = %d, want 0", n)
	}

	probe := make(chan struct{})
	go func() {
		defer close(probe)
		if _, err := f.Admit(t.Context(), &Request{Now: at(2.5)}); err != nil {
			t.Errorf("probe Admit() error = %v", err)
		}
	}()
	<-started
	for i, want := range []bool{false, false} {
		if ok, err := f.Claim(t.Context(), "alert", time.Hour, at(2.5)); ok != want || err != nil {
			t.Errorf("Claim() %d during probe = %v, %v; want %v from Local", i, ok, err, want)
		}
	}
	if n := claimCalls.Load(); n != 0 {
		t.Errorf("Main.Claim calls during probe = %d, want 0", n)
	}
	close(release)
	<-probe
	if ok, err := f.Claim(t.Context(), "alert", time.Hour, at(2.5)); !ok || err != nil {
		t.Errorf("Claim() after recovery = %v, %v; want true from Main", ok, err)
	}
	if n := claimCalls.Load(); n != 1 {
		t.Errorf("Main.Claim calls after recovery = %d, want 1", n)
	}
}

func TestFailoverProbePanicReleasesSlot(t *testing.T) {
	var calls atomic.Int64
	store := &funcStore{admit: func(context.Context, *Request) (Decision, error) {
		switch calls.Add(1) {
		case 1:
			return Decision{}, errBroken
		case 2:
			panic("probe failed")
		default:
			return Decision{Allowed: true}, nil
		}
	}}
	f := &Failover{Main: store, Local: NewMemory(), Backoff: time.Second}
	mustAdmit(t, f, &Request{Now: at(1)})
	func() {
		defer func() {
			if recover() == nil {
				t.Error("Admit() did not panic")
			}
		}()
		_, _ = f.Admit(t.Context(), &Request{Now: at(2)})
	}()
	if d, err := f.Admit(t.Context(), &Request{Now: at(2)}); err != nil || d.Local {
		t.Errorf("Admit() after a probe panic = %+v, %v; want a decision from Main", d, err)
	}
	if n := calls.Load(); n != 3 {
		t.Errorf("Main.Admit calls = %d, want 3", n)
	}
}

func TestFailoverLateFailureIgnored(t *testing.T) {
	var calls atomic.Int64
	lateStarted := make(chan struct{})
	lateRelease := make(chan struct{})
	store := &funcStore{admit: func(context.Context, *Request) (Decision, error) {
		switch calls.Add(1) {
		case 1:
			close(lateStarted)
			<-lateRelease
			return Decision{}, errBroken
		case 2:
			return Decision{}, errBroken
		default:
			return Decision{Allowed: true}, nil
		}
	}}
	f := &Failover{Main: store, Local: NewMemory(), Backoff: time.Second}
	late := make(chan struct{})
	go func() {
		defer close(late)
		if _, err := f.Admit(t.Context(), &Request{Now: at(1)}); err != nil {
			t.Errorf("late Admit() error = %v", err)
		}
	}()
	<-lateStarted
	if d := mustAdmit(t, f, &Request{Now: at(1)}); !d.Local {
		t.Errorf("Admit() after the first failure = %+v, want a local decision", d)
	}
	if d := mustAdmit(t, f, &Request{Now: at(2)}); d.Local {
		t.Errorf("probe Admit() = %+v, want a decision from Main", d)
	}
	close(lateRelease)
	<-late
	if d := mustAdmit(t, f, &Request{Now: at(2)}); d.Local {
		t.Errorf("Admit() after a late failure = %+v, want a decision from Main", d)
	}
	if n := calls.Load(); n != 4 {
		t.Errorf("Main.Admit calls = %d, want 4", n)
	}
}
