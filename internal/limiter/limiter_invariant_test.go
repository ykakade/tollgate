package limiter

// Invariant checks of the limit store (docs/adr/0041-invariants.md).
//
//   - TestMemoryMatchesModelInvariant and TestRedisMatchesModelInvariant
//     run random operation sequences against a small reference model of
//     the Store contract. The model is the specification: a counter
//     changes, and gets a new lifetime, only when its value changes or
//     when Admit adds a reservation to it.
//   - TestReservationInterleavingsInvariant checks all orderings of
//     admit, settle, release and crash of up to three concurrent requests.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

// refItem is one key of the reference model.
type refItem struct {
	v   int64
	exp time.Time
	// ttl is the lifetime that the last change of the key gave it.
	ttl time.Duration
}

// refStore is the reference model of the Store contract.
type refStore struct{ items map[string]refItem }

func newRefStore() *refStore { return &refStore{items: map[string]refItem{}} }

func (m *refStore) get(k string, now time.Time) int64 {
	it, ok := m.items[k]
	if !ok || !now.Before(it.exp) {
		return 0
	}
	return it.v
}

func (m *refStore) alive(k string, now time.Time) bool {
	it, ok := m.items[k]
	return ok && now.Before(it.exp)
}

func (m *refStore) set(k string, v int64, ttl time.Duration, now time.Time) {
	m.items[k] = refItem{v: v, exp: now.Add(ttl), ttl: ttl}
}

// reserve is the reservation formula of ADR 0038, written out again.
func refReserve(amount, discount, ratio int64) int64 {
	if amount < 0 {
		return amount
	}
	d := min(max(discount, 0), amount)
	return amount - d*min(max(ratio, 0), 1000)/1000
}

func refRatio(sticky int64) int64 {
	if sticky <= 0 {
		return 0
	}
	return min((sticky>>40)%1024, 1000)
}

func (m *refStore) admit(r *Request) Decision {
	const w = int64(60_000)
	ms := r.Now.UnixMilli()
	n, el := ms/w, ms%w
	d := Decision{Allowed: true, DeniedRate: -1, DeniedBudget: -1, Minute: n}
	if r.Sticky != "" {
		d.Sticky = m.get(r.Sticky, r.Now)
	}
	ratio := refRatio(d.Sticky)
	cur := make([]int64, len(r.Rates))
	prev := make([]int64, len(r.Rates))
	for i, rt := range r.Rates {
		cur[i] = m.get(fmt.Sprintf("%s:%d", rt.Key, n), r.Now)
		prev[i] = m.get(fmt.Sprintf("%s:%d", rt.Key, n-1), r.Now)
		if d.Allowed && prev[i]*(w-el)+(cur[i]+rt.Cost)*w > rt.Limit*w {
			d.Allowed, d.DeniedRate = false, i
		}
	}
	spend := make([]int64, len(r.Budgets))
	for j, b := range r.Budgets {
		spend[j] = m.get(b.Key, r.Now)
		d.Reserved = append(d.Reserved, refReserve(b.Amount, b.Discount, ratio))
		if d.Allowed && b.Hard && spend[j]+d.Reserved[j] > b.Limit {
			d.Allowed, d.DeniedBudget = false, j
		}
	}
	for i, rt := range r.Rates {
		c := cur[i]
		if d.Allowed {
			c += rt.Cost
			m.set(fmt.Sprintf("%s:%d", rt.Key, n), c, rateTTL, r.Now)
		}
		left := rt.Limit*w - prev[i]*(w-el) - c*w
		d.Rates = append(d.Rates, RateState{Limit: rt.Limit, Remaining: max(left/w, 0)})
	}
	for j, b := range r.Budgets {
		d.Spend = append(d.Spend, spend[j])
		if d.Allowed {
			d.Spend[j] += d.Reserved[j]
			m.set(b.Key, spend[j]+d.Reserved[j], b.TTL, r.Now)
		}
	}
	if d.Reserved == nil {
		d.Reserved = []int64{}
	}
	return d
}

func (m *refStore) settle(s *Settlement) {
	n := s.Now.UnixMilli() / 60_000
	if s.Minute >= n-1 {
		for _, a := range s.Rates {
			if a.Delta != 0 {
				k := fmt.Sprintf("%s:%d", a.Key, s.Minute)
				m.set(k, max(m.get(k, s.Now)+a.Delta, 0), rateTTL, s.Now)
			}
		}
	}
	for _, a := range s.Budgets {
		if a.Delta != 0 {
			m.set(a.Key, max(m.get(a.Key, s.Now)+a.Delta, 0), a.TTL, s.Now)
		}
	}
	if e := s.Sticky; e != nil {
		m.set(e.Key, e.Value, e.TTL, s.Now)
	}
}

func (m *refStore) claim(k string, ttl time.Duration, now time.Time) bool {
	if m.alive(k, now) {
		return false
	}
	m.set(k, 1, ttl, now)
	return true
}

// modelRun is one random operation sequence against a store and the model.
type modelRun struct {
	t     *testing.T
	rng   *rand.Rand
	store Store
	model *refStore
	now   time.Time
	// ttl returns the lifetime of a counter for operation op.
	ttl func(op int) time.Duration
	// advance returns the time to the next operation.
	advance func() time.Duration
	// value returns the value of key in the store at now.
	value func(key string) int64
	// check, if not nil, runs after each operation.
	check func(op int)

	rates, budgets, claims []string
	sticky                 string
	open                   []openAdmission
}

type openAdmission struct {
	req *Request
	d   Decision
}

func newModelRun(t *testing.T, seed uint64, s Store) *modelRun {
	p := prefix()
	r := &modelRun{t: t, rng: rand.New(rand.NewPCG(seed, 7)), store: s, model: newRefStore(), now: base.Add(17 * time.Second)}
	r.rates = []string{p + ":rl:a", p + ":rl:b"}
	r.budgets = []string{p + ":bud:a", p + ":bud:b", p + ":bud:c"}
	r.claims = []string{p + ":alert:a", p + ":alert:b"}
	r.sticky = p + ":sticky"
	return r
}

func (r *modelRun) pick(n int) []int {
	var out []int
	for i := range n {
		if r.rng.IntN(2) == 0 {
			out = append(out, i)
		}
	}
	return out
}

func (r *modelRun) admitOp(op int) {
	req := &Request{Now: r.now}
	for _, i := range r.pick(len(r.rates)) {
		req.Rates = append(req.Rates, Rate{Key: r.rates[i], Limit: r.rng.Int64N(20) + 1, Cost: r.rng.Int64N(8)})
	}
	for _, j := range r.pick(len(r.budgets)) {
		req.Budgets = append(req.Budgets, Budget{
			Key: r.budgets[j], Limit: r.rng.Int64N(120), Amount: r.rng.Int64N(40),
			Discount: r.rng.Int64N(50) - 5, Hard: r.rng.IntN(3) > 0, TTL: r.ttl(op),
		})
	}
	if r.rng.IntN(2) == 0 {
		req.Sticky = r.sticky
	}
	got, err := r.store.Admit(r.t.Context(), req)
	if err != nil {
		r.t.Fatal(err)
	}
	want := r.model.admit(req)
	got.RetryAfter = 0
	for i := range got.Rates {
		got.Rates[i].Reset = 0
	}
	if got.Allowed != want.Allowed || got.DeniedRate != want.DeniedRate || got.DeniedBudget != want.DeniedBudget ||
		got.Sticky != want.Sticky || got.Minute != want.Minute || !slices.Equal(got.Spend, want.Spend) ||
		!slices.Equal(got.Reserved, want.Reserved) || !slices.Equal(got.Rates, want.Rates) {
		r.t.Fatalf("op %d: Admit(%+v)\n got %+v\nwant %+v", op, req, got, want)
	}
	if got.Allowed {
		r.open = append(r.open, openAdmission{req, got})
	}
}

// settleOp settles an open admission as the server does: each budget gets
// the charge less its reservation.
func (r *modelRun) settleOp(op int) {
	if len(r.open) == 0 {
		return
	}
	i := r.rng.IntN(len(r.open))
	a := r.open[i]
	r.open = slices.Delete(r.open, i, i+1)
	st := &Settlement{Now: r.now, Minute: a.d.Minute}
	for _, rt := range a.req.Rates {
		st.Rates = append(st.Rates, Adjust{Key: rt.Key, Delta: r.rng.Int64N(10) - rt.Cost})
	}
	var charge int64
	switch r.rng.IntN(4) {
	case 0: // released: no usage
	case 1: // charged the reservation (the delta is 0)
		charge = -1
	default:
		charge = r.rng.Int64N(60)
	}
	for j, b := range a.req.Budgets {
		c := charge
		if c < 0 {
			c = a.d.Reserved[j]
		}
		st.Budgets = append(st.Budgets, Adjust{Key: b.Key, Delta: c - a.d.Reserved[j], TTL: r.ttl(op)})
	}
	if r.rng.IntN(2) == 0 {
		st.Sticky = &Entry{Key: r.sticky, Value: StickyValue(r.rng.Int64N(1<<40), r.rng.Int64N(1100)), TTL: r.ttl(op)}
	}
	if err := r.store.Settle(r.t.Context(), st); err != nil {
		r.t.Fatal(err)
	}
	r.model.settle(st)
}

func (r *modelRun) claimOp(op int) {
	k := r.claims[r.rng.IntN(len(r.claims))]
	ttl := r.ttl(op)
	got, err := r.store.Claim(r.t.Context(), k, ttl, r.now)
	if err != nil {
		r.t.Fatal(err)
	}
	if want := r.model.claim(k, ttl, r.now); got != want {
		r.t.Fatalf("op %d: Claim(%s) = %v, want %v", op, k, got, want)
	}
}

func (r *modelRun) run(ops int) {
	for op := range ops {
		switch x := r.rng.IntN(10); {
		case x < 4:
			r.admitOp(op)
		case x < 8:
			r.settleOp(op)
		default:
			r.claimOp(op)
		}
		for _, k := range append(append([]string{r.sticky}, r.budgets...), r.claims...) {
			if got, want := r.value(k), r.model.get(k, r.now); got != want {
				r.t.Fatalf("op %d at %v: value of %s = %d, want %d", op, r.now.Sub(base), k, got, want)
			}
		}
		if r.check != nil {
			r.check(op)
		}
		r.now = r.now.Add(r.advance())
	}
}

// TestMemoryMatchesModelInvariant runs random sequences of Admit, Settle
// and Claim against the memory store and the reference model, with
// lifetimes short enough that counters expire during the sequence.
func TestMemoryMatchesModelInvariant(t *testing.T) {
	ttls := []time.Duration{time.Second, 20 * time.Second, 2 * time.Minute, time.Hour}
	for seed := range uint64(400) {
		m := NewMemory()
		r := newModelRun(t, seed, m)
		r.ttl = func(int) time.Duration { return ttls[r.rng.IntN(len(ttls))] }
		r.advance = func() time.Duration {
			if r.rng.IntN(20) == 0 {
				return time.Duration(r.rng.Int64N(int64(2 * time.Hour)))
			}
			return time.Duration(r.rng.Int64N(int64(30 * time.Second)))
		}
		r.value = func(k string) int64 { return m.Value(k, r.now) }
		t.Run(fmt.Sprint("seed", seed), func(t *testing.T) {
			r.t = t
			r.run(150)
		})
		if t.Failed() {
			return
		}
	}
}

// invariantRedis returns a Redis store and its client, or skips the test.
func invariantRedis(t *testing.T) (*Redis, *redis.Client) {
	t.Helper()
	s := newTestRedis(t)
	return s, s.client
}

// TestRedisMatchesModelInvariant runs the random sequences against Redis.
// Redis expires keys by its own clock, so the lifetimes are longer than
// the sequence, and each operation uses a different lifetime: the
// remaining lifetime of a counter shows which operation set it last.
func TestRedisMatchesModelInvariant(t *testing.T) {
	s, c := invariantRedis(t)
	seeds := uint64(60)
	if testing.Short() {
		seeds = 10
	}
	for seed := range seeds {
		r := newModelRun(t, seed, s)
		r.ttl = func(op int) time.Duration { return 10*time.Hour + time.Duration(op)*time.Minute }
		r.advance = func() time.Duration { return time.Duration(r.rng.Int64N(int64(60 * time.Second))) }
		ctx := context.Background()
		r.value = func(k string) int64 {
			v, err := c.Get(ctx, k).Int64()
			if errors.Is(err, redis.Nil) {
				return 0
			}
			if err != nil {
				t.Fatal(err)
			}
			return v
		}
		r.check = func(op int) {
			for _, k := range append(append([]string{r.sticky}, r.budgets...), r.claims...) {
				it, ok := r.model.items[k]
				if !ok {
					continue
				}
				pttl, err := c.PTTL(ctx, k).Result()
				if err != nil {
					t.Fatal(err)
				}
				// pttl is the lifetime of the last change less the real
				// time since then.
				if lag := it.ttl - pttl; lag < 0 || lag > 20*time.Second {
					t.Fatalf("op %d: %s has the lifetime %v, want the lifetime %v of its last change", op, k, pttl, it.ttl)
				}
			}
		}
		t.Run(fmt.Sprint("seed", seed), func(t *testing.T) {
			r.t = t
			r.run(120)
		})
		if t.Failed() {
			return
		}
	}
}

// TestZeroSettleKeepsCounterLifetimeInvariant is the smallest
// counterexample that TestMemoryMatchesModelInvariant found: a settle
// whose charge equals the reservation (delta 0) gave the counter a new
// lifetime in the memory store, but not in Redis. A session budget
// counter of the memory store then lived up to 24 hours after the end of a
// long request, and a Redis counter 24 hours after its admission.
func TestZeroSettleKeepsCounterLifetimeInvariant(t *testing.T) {
	stores := map[string]Store{"memory": NewMemory()}
	if os.Getenv("TOLLGATE_TEST_REDIS_URL") != "" {
		s, _ := invariantRedis(t)
		stores["redis"] = s
	}
	for name, s := range stores {
		t.Run(name, func(t *testing.T) {
			k := prefix() + ":sess"
			b := Budget{Key: k, Limit: 1000, Amount: 40, Hard: true, TTL: 24 * time.Hour}
			d := mustAdmit(t, s, &Request{Now: at(0), Budgets: []Budget{b}})
			if r, ok := s.(*Redis); ok {
				// Redis cannot jump 24 hours ahead. A settle with delta 0
				// and a lifetime of 48 hours must keep the lifetime of the
				// admission.
				mustSettle(t, s, &Settlement{Now: at(3600), Minute: d.Minute, Budgets: []Adjust{{Key: k, Delta: 0, TTL: 48 * time.Hour}}})
				pttl, err := r.client.PTTL(t.Context(), k).Result()
				if err != nil {
					t.Fatal(err)
				}
				if pttl > 24*time.Hour {
					t.Errorf("after a settle with delta 0, the lifetime is %v, want the lifetime of the admission", pttl)
				}
				return
			}
			mustSettle(t, s, &Settlement{Now: at(3600), Minute: d.Minute, Budgets: []Adjust{{Key: k, Delta: 0, TTL: 24 * time.Hour}}})
			later := at(24*3600 + 1800)
			d = mustAdmit(t, s, &Request{Now: later, Budgets: []Budget{b}})
			if d.Spend[0] != b.Amount {
				t.Errorf("24.5 hours after the admission, the spend is %d, want %d: the counter must end 24 hours after its last change", d.Spend[0], b.Amount)
			}
		})
	}
}

// ilRequest is one request of TestReservationInterleavingsInvariant.
type ilRequest struct {
	amount, discount int64
	key              int // index of the key budget
}

// ilEvent is one step of an interleaving: request i is admitted (end ==
// false) or ends with outcome (end == true).
type ilEvent struct {
	i   int
	end bool
	// outcome is the charge less the reservation; crash means no
	// settle.
	outcome int64
}

// The outcomes that are not a charge less the reservation.
const (
	ilCrash   = math.MinInt64     // the request never settles
	ilRelease = math.MinInt64 + 1 // the request settles with no charge
)

// TestReservationInterleavingsInvariant checks each ordering of the admit
// and end steps of three concurrent requests, with each end outcome:
// released (charge 0), charged less than, equal to or more than the
// reservation, and a crash that never settles. Each request has a hard
// tenant budget, a hard key budget (two requests share a key) and a soft
// budget. After each step:
//
//   - each counter is the sum of the charges of the settled requests and
//     the reservations of the open and crashed requests (conservation);
//   - an admitted request fit in each hard budget, and a denied request
//     changed no counter;
//   - each hard counter is at most its limit plus the sum of the charges
//     above the reservation of the settled requests;
//   - no counter is below 0.
func TestReservationInterleavingsInvariant(t *testing.T) {
	stores := map[string]func() Store{"memory": func() Store { return NewMemory() }}
	if os.Getenv("TOLLGATE_TEST_REDIS_URL") != "" && !testing.Short() {
		s, _ := invariantRedis(t)
		stores["redis"] = func() Store { return s }
	}
	outcomes := []int64{ilRelease, 0, -1, 1, 3, ilCrash}
	reqs := []ilRequest{{amount: 3, discount: 2, key: 0}, {amount: 2, discount: 0, key: 0}, {amount: 4, discount: 4, key: 1}}
	// All orderings of the six steps in which each admit comes before its
	// end, with each outcome.
	var paths [][]ilEvent
	var walk func(path []ilEvent, admitted, ended [3]bool)
	walk = func(path []ilEvent, admitted, ended [3]bool) {
		if len(path) == 2*len(reqs) {
			paths = append(paths, slices.Clone(path))
			return
		}
		for i := range reqs {
			switch {
			case !admitted[i]:
				a := admitted
				a[i] = true
				walk(append(path, ilEvent{i: i}), a, ended)
			case !ended[i]:
				e := ended
				e[i] = true
				for _, o := range outcomes {
					walk(append(path, ilEvent{i: i, end: true, outcome: o}), admitted, e)
				}
			}
		}
	}
	walk(nil, [3]bool{}, [3]bool{})
	type limits struct{ tenant, key, ratio int64 }
	var cases []limits
	for _, tl := range []int64{0, 4, 6, 9} {
		for _, kl := range []int64{3, 5} {
			for _, ratio := range []int64{0, 500, 1000} {
				cases = append(cases, limits{tl, kl, ratio})
			}
		}
	}
	t.Logf("%d orderings with outcomes, %d limit cases", len(paths), len(cases))
	for name, newStore := range stores {
		t.Run(name, func(t *testing.T) {
			step := 1
			if name == "redis" {
				// Each step is a Redis round trip: check one path in 15.
				step = 15
			}
			for ci, lc := range cases {
				for pi := ci % step; pi < len(paths); pi += step {
					path := paths[pi]
					checkInterleaving(t, newStore(), reqs, path, lc.tenant, lc.key, lc.ratio)
					if t.Failed() {
						t.Fatalf("limits %+v, path %+v", lc, path)
					}
				}
			}
		})
	}
}

func checkInterleaving(t *testing.T, s Store, reqs []ilRequest, path []ilEvent, tenantLimit, keyLimit, ratio int64) {
	t.Helper()
	ctx := t.Context()
	p := prefix()
	tenant, soft, sticky := p+":tenant", p+":soft", p+":sticky"
	keys := []string{p + ":key0", p + ":key1"}
	now := at(5)
	if err := s.Settle(ctx, &Settlement{Now: now, Sticky: &Entry{Key: sticky, Value: StickyValue(3, ratio), TTL: time.Hour}}); err != nil {
		t.Fatal(err)
	}
	type state struct {
		admitted, denied, settled bool
		d                         Decision
		charge                    int64
	}
	st := make([]state, len(reqs))
	counters := []string{tenant, keys[0], keys[1], soft}
	value := func(k string) int64 {
		// A zero settle on an unknown key reads the counter without a
		// change.
		var v int64
		switch s := s.(type) {
		case *Memory:
			v = s.Value(k, now)
		case *Redis:
			n, err := s.client.Get(ctx, k).Int64()
			if err != nil && !errors.Is(err, redis.Nil) {
				t.Fatal(err)
			}
			v = n
		}
		return v
	}
	budgetsOf := func(i int) []Budget {
		r := reqs[i]
		return []Budget{
			{Key: tenant, Limit: tenantLimit, Amount: r.amount, Discount: r.discount, Hard: true, TTL: time.Hour},
			{Key: keys[r.key], Limit: keyLimit, Amount: r.amount, Discount: r.discount, Hard: true, TTL: time.Hour},
			{Key: soft, Limit: 0, Amount: r.amount, Discount: r.discount, Hard: false, TTL: time.Hour},
		}
	}
	for step, ev := range path {
		before := make([]int64, len(counters))
		for c, k := range counters {
			before[c] = value(k)
		}
		i := ev.i
		switch {
		case !ev.end:
			d, err := s.Admit(ctx, &Request{Now: now, Budgets: budgetsOf(i), Sticky: sticky})
			if err != nil {
				t.Fatal(err)
			}
			st[i].d = d
			if d.Allowed {
				st[i].admitted = true
				if before[0]+d.Reserved[0] > tenantLimit || before[1+reqs[i].key]+d.Reserved[1] > keyLimit {
					t.Errorf("step %d: request %d was admitted over a hard limit: spend %v, reservation %v", step, i, before, d.Reserved)
				}
			} else {
				st[i].denied = true
				if d.DeniedBudget < 0 || d.DeniedBudget > 1 {
					t.Errorf("step %d: request %d was denied by budget %d, want a hard budget", step, i, d.DeniedBudget)
				}
			}
		case st[i].admitted && ev.outcome != ilCrash:
			r := st[i].d.Reserved
			var charge int64
			if ev.outcome != ilRelease {
				charge = max(r[0]+ev.outcome, 0)
			}
			st[i].settled, st[i].charge = true, charge
			adj := make([]Adjust, 3)
			for j, k := range []string{tenant, keys[reqs[i].key], soft} {
				adj[j] = Adjust{Key: k, Delta: charge - r[j], TTL: time.Hour}
			}
			if err := s.Settle(ctx, &Settlement{Now: now, Minute: st[i].d.Minute, Budgets: adj}); err != nil {
				t.Fatal(err)
			}
		}
		// The expected counters.
		want := make([]int64, len(counters))
		over := make([]int64, len(counters))
		for j := range reqs {
			if !st[j].admitted {
				continue
			}
			for b, c := range []int{0, 1 + reqs[j].key, 3} {
				v := st[j].d.Reserved[b]
				if st[j].settled {
					v = st[j].charge
					over[c] += max(st[j].charge-st[j].d.Reserved[b], 0)
				}
				want[c] += v
			}
		}
		for c, k := range counters {
			got := value(k)
			if got != want[c] {
				t.Errorf("step %d: counter %s = %d, want %d (the charges of the settled requests and the reservations of the others)", step, k, got, want[c])
			}
			if got < 0 {
				t.Errorf("step %d: counter %s = %d is below 0", step, k, got)
			}
			if !ev.end && st[i].denied && got != before[c] {
				t.Errorf("step %d: denied request %d changed counter %s from %d to %d", step, i, k, before[c], got)
			}
		}
		for c, limit := range []int64{tenantLimit, keyLimit, keyLimit} {
			if got := value(counters[c]); got > limit+over[c] {
				t.Errorf("step %d: hard counter %s = %d is over its limit %d plus the overcharge %d", step, counters[c], got, limit, over[c])
			}
		}
		if t.Failed() {
			return
		}
	}
}

// luaReserve is the reservation formula of admit.lua, in the float64
// numbers of Lua 5.1.
func luaReserve(amount, discount, ratio int64) int64 {
	return int64(float64(amount) - math.Floor(float64(discount)*float64(ratio)/1000))
}

// luaRatio is the ratio decoding of admit.lua.
func luaRatio(sticky int64) int64 {
	if sticky <= 0 {
		return 0
	}
	return int64(math.Min(math.Mod(math.Floor(float64(sticky)/1099511627776), 1024), 1000))
}

// TestReserveInvariant checks Budget.Reserve exhaustively for amounts to
// 60, discounts from -5 to 65 and each ratio from -2 to 1002:
//
//   - 0 ≤ Reserve(r) ≤ Amount, Reserve(0) = Amount;
//   - Reserve does not grow with the ratio;
//   - the Lua formula of admit.lua (with the discount that redis.go
//     clamps) gives the same value.
//
// It also checks the Lua formula for large random values, below the
// bound of the written argument: discount × 1000 < 2^53.
func TestReserveInvariant(t *testing.T) {
	for amount := int64(0); amount <= 60; amount++ {
		for discount := int64(-5); discount <= 65; discount++ {
			b := Budget{Amount: amount, Discount: discount}
			prev := int64(math.MaxInt64)
			for ratio := int64(-2); ratio <= 1002; ratio++ {
				got := b.Reserve(ratio)
				if got < 0 || got > amount || got > prev {
					t.Fatalf("Budget{%d, %d}.Reserve(%d) = %d (previous %d)", amount, discount, ratio, got, prev)
				}
				if ratio <= 0 && got != amount {
					t.Fatalf("Budget{%d, %d}.Reserve(%d) = %d, want the amount", amount, discount, ratio, got)
				}
				clamped := min(max(discount, 0), amount)
				if lua := luaReserve(amount, clamped, min(max(ratio, 0), 1000)); lua != got {
					t.Fatalf("Budget{%d, %d}.Reserve(%d) = %d, admit.lua gives %d", amount, discount, ratio, got, lua)
				}
				prev = got
			}
		}
	}
	rng := rand.New(rand.NewPCG(1, 2))
	for range 200_000 {
		amount := rng.Int64N(1 << 43)
		discount := rng.Int64N(amount + 1)
		ratio := rng.Int64N(1001)
		if got, lua := (Budget{Amount: amount, Discount: discount}).Reserve(ratio), luaReserve(amount, discount, ratio); got != lua {
			t.Fatalf("Budget{%d, %d}.Reserve(%d) = %d, admit.lua gives %d", amount, discount, ratio, got, lua)
		}
	}
}

// TestStickyValueInvariant checks the sticky routing entry encoding for
// each ratio from -2 to 1100 and a set of targets: the ratio and the
// target come back, clamped, and admit.lua decodes the same ratio.
func TestStickyValueInvariant(t *testing.T) {
	targets := []int64{0, 1, 5, 0x12345678_05, targetMask - 1, targetMask, targetMask + 1, 1<<45 | 9, -1}
	for _, target := range targets {
		for ratio := int64(-2); ratio <= 1100; ratio++ {
			v := StickyValue(target, ratio)
			want := min(max(ratio, 0), RatioScale)
			if got := CacheRatio(v); got != want {
				t.Fatalf("CacheRatio(StickyValue(%#x, %d)) = %d, want %d", target, ratio, got, want)
			}
			if got := StickyTarget(v); got != target&targetMask {
				t.Fatalf("StickyTarget(StickyValue(%#x, %d)) = %#x", target, ratio, got)
			}
			if got := luaRatio(v); got != want {
				t.Fatalf("admit.lua decodes the ratio of StickyValue(%#x, %d) as %d, want %d", target, ratio, got, want)
			}
		}
	}
}
