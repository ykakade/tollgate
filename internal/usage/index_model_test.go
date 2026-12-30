package usage

import (
	"cmp"
	"fmt"
	"math/rand"
	"reflect"
	"slices"
	"testing"
	"time"
)

// This file holds the old index and query code as the reference model for
// the differential test and the fuzz target.

type refIndex struct {
	blocks [][]Event
	size   int
	limit  int
	next   int
}

func newRefIndex(capacity int) *refIndex {
	return &refIndex{limit: max(capacity, 1)}
}

func (ix *refIndex) Emit(e Event) bool {
	pos := ix.next
	if ix.size < ix.limit {
		pos = ix.size
		if pos%indexBlockSize == 0 {
			ix.blocks = append(ix.blocks, make([]Event, min(indexBlockSize, ix.limit-pos)))
		}
		ix.size++
	} else {
		ix.next = (ix.next + 1) % ix.size
	}
	ix.blocks[pos/indexBlockSize][pos%indexBlockSize] = e
	return true
}

func (ix *refIndex) Len() int { return ix.size }

func (ix *refIndex) Events(f Filter) []Event {
	var out []Event
	for i := range ix.size {
		pos := (ix.next + i) % ix.size
		e := &ix.blocks[pos/indexBlockSize][pos%indexBlockSize]
		if f.Match(e) {
			out = append(out, *e)
		}
	}
	return out
}

func refGroupKey(e *Event, groupBy string) string {
	switch groupBy {
	case ByTenant:
		return e.TenantID
	case ByKey:
		return e.TenantID + "/" + e.KeyID
	case BySession:
		return e.TenantID + "/" + e.SessionID
	case ByRoute:
		return e.RouteModel
	case ByProvider:
		if e.Provider == "" {
			return ""
		}
		return e.Provider + "/" + e.ProviderModel
	case ByHour:
		return e.TS.UTC().Truncate(time.Hour).Format(time.RFC3339)
	case ByDay:
		return e.TS.UTC().Format(time.DateOnly)
	}
	return ""
}

func refSummarize(events []Event, groupBy string) ([]Group, error) {
	if !slices.Contains(GroupByValues, groupBy) {
		return nil, fmt.Errorf("unknown group %q", groupBy)
	}
	byKey := make(map[string]*Group)
	var out []*Group
	for i := range events {
		k := refGroupKey(&events[i], groupBy)
		g := byKey[k]
		if g == nil {
			g = &Group{Key: k}
			byKey[k] = g
			out = append(out, g)
		}
		g.add(&events[i])
	}
	result := make([]Group, len(out))
	for i, g := range out {
		g.finish()
		result[i] = *g
	}
	if groupBy == ByHour || groupBy == ByDay {
		slices.SortFunc(result, func(a, b Group) int { return cmp.Compare(a.Key, b.Key) })
	} else {
		slices.SortStableFunc(result, func(a, b Group) int {
			return cmp.Or(cmp.Compare(b.CostMicroUSD, a.CostMicroUSD), cmp.Compare(b.Requests, a.Requests), cmp.Compare(a.Key, b.Key))
		})
	}
	return result, nil
}

func refSessions(events []Event) []Session {
	type key struct{ tenant, session string }
	byKey := make(map[key]*Session)
	for i := range events {
		e := &events[i]
		if e.SessionID == "" {
			continue
		}
		k := key{e.TenantID, e.SessionID}
		s := byKey[k]
		if s == nil {
			s = &Session{TenantID: e.TenantID, SessionID: e.SessionID, Derived: e.SessionDerived, First: e.TS}
			byKey[k] = s
		}
		if e.TS.Before(s.First) {
			s.First = e.TS
		}
		if !e.TS.Before(s.Last) {
			s.Last = e.TS
			if e.Provider != "" {
				s.Provider, s.Model = e.Provider, e.ProviderModel
			}
		}
		s.add(e)
	}
	out := make([]Session, 0, len(byKey))
	for _, s := range byKey {
		s.finish()
		out = append(out, *s)
	}
	slices.SortFunc(out, func(a, b Session) int {
		return cmp.Or(b.Last.Compare(a.Last), cmp.Compare(a.TenantID, b.TenantID), cmp.Compare(a.SessionID, b.SessionID))
	})
	return out
}

func randomEvent(rng *rand.Rand, i int, base time.Time) Event {
	pick := func(values []string) string { return values[rng.Intn(len(values))] }
	tenants := []string{"a", "b", ""}
	sessions := []string{"s1", "s2", "s3", ""}
	keys := []string{"k1", "k2", ""}
	routes := []string{"m1", "m2", ""}
	providers := []string{"p1", "p2", ""}
	models := []string{"x1", "x2", ""}
	ts := base.Add(time.Duration(rng.Intn(5*30*24))*time.Hour + time.Duration(rng.Intn(2))*30*time.Minute)
	switch rng.Intn(20) {
	case 0:
		ts = time.Time{}
	case 1:
		ts = time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(rng.Intn(1000)) * time.Hour)
	}
	var ttft *int64
	if rng.Intn(10) < 7 {
		v := int64(rng.Intn(1000))
		ttft = &v
	}
	return Event{
		RequestID:         fmt.Sprintf("r%d", i),
		TS:                ts,
		TenantID:          pick(tenants),
		KeyID:             pick(keys),
		SessionID:         pick(sessions),
		RouteModel:        pick(routes),
		Provider:          pick(providers),
		ProviderModel:     pick(models),
		Status:            []int{200, 402, 429, 500, 502}[rng.Intn(5)],
		Attempts:          1 + rng.Intn(3),
		Cache:             []string{"hit", "miss", "bypass"}[rng.Intn(3)],
		InputTokens:       int64(rng.Intn(100000)),
		OutputTokens:      int64(rng.Intn(5000)),
		CacheReadTokens:   int64(rng.Intn(50000)),
		CacheWriteTokens:  int64(rng.Intn(10000)),
		CostMicroUSD:      int64(rng.Intn(100000)),
		CacheLossMicroUSD: int64(rng.Intn(1000)),
		TTFTMs:            ttft,
		SessionDerived:    rng.Intn(4) == 0,
		TargetSwitched:    rng.Intn(5) == 0,
		BudgetCutoff:      rng.Intn(20) == 0,
	}
}

func randomFilter(rng *rand.Rand, events []Event, base time.Time) Filter {
	pick := func(values []string) string {
		if rng.Intn(2) == 0 {
			return ""
		}
		return values[rng.Intn(len(values))]
	}
	f := Filter{
		TenantID:  pick([]string{"a", "b", "c"}),
		SessionID: pick([]string{"s1", "s2", "s3", "s4"}),
		KeyID:     pick([]string{"k1", "k2", "k3"}),
	}
	if rng.Intn(2) == 0 {
		f.From = base.Add(time.Duration(rng.Intn(5*30*24)) * time.Hour)
	}
	if rng.Intn(2) == 0 {
		f.To = base.Add(time.Duration(rng.Intn(5*30*24)) * time.Hour)
	}
	if rng.Intn(5) == 0 && len(events) > 0 {
		f.From = events[rng.Intn(len(events))].TS
	}
	if rng.Intn(5) == 0 && len(events) > 0 {
		f.To = events[rng.Intn(len(events))].TS
	}
	return f
}

func compareQuery(t testing.TB, step int, name string, ix *Index, ref *refIndex, f Filter) {
	t.Helper()
	gotEvents := slices.Collect(ix.Select(f))
	wantEvents := ref.Events(f)
	if len(gotEvents) != len(wantEvents) {
		t.Fatalf("step %d %s: got %d events, want %d", step, name, len(gotEvents), len(wantEvents))
	}
	for i := range gotEvents {
		if *gotEvents[i] != wantEvents[i] {
			t.Fatalf("step %d %s event %d: got %+v, want %+v", step, name, i, *gotEvents[i], wantEvents[i])
		}
	}
	for _, groupBy := range GroupByValues {
		got, err := Summarize(ix.Select(f), groupBy)
		if err != nil {
			t.Fatalf("step %d %s group %s: %v", step, name, groupBy, err)
		}
		want, err := refSummarize(wantEvents, groupBy)
		if err != nil {
			t.Fatalf("step %d %s reference group %s: %v", step, name, groupBy, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("step %d %s group %s: got %+v, want %+v", step, name, groupBy, got, want)
		}
	}
	if got, want := Sessions(ix.Select(f)), refSessions(wantEvents); !reflect.DeepEqual(got, want) {
		t.Fatalf("step %d %s sessions: got %+v, want %+v", step, name, got, want)
	}
}

func checkModel(t testing.TB, step int, ix *Index, ref *refIndex, rng *rand.Rand, base time.Time) {
	t.Helper()
	if got, want := ix.Len(), ref.Len(); got != want {
		t.Fatalf("step %d: Len = %d, want %d", step, got, want)
	}
	all := ref.Events(Filter{})
	f := randomFilter(rng, all, base)
	compareQuery(t, step, "random filter", ix, ref, f)

	session := []string{"s1", "s2", "s3"}[rng.Intn(3)]
	tenant := []string{"", "a", "b"}[rng.Intn(3)]
	compareQuery(t, step, "one session", ix, ref, Filter{TenantID: tenant, SessionID: session})

	key := []string{"k1", "k2"}[rng.Intn(2)]
	keyFilter := Filter{KeyID: key}
	gotKey, err := Summarize(ix.Select(keyFilter), ByKey)
	if err != nil {
		t.Fatal(err)
	}
	wantKey, err := refSummarize(ref.Events(keyFilter), ByKey)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotKey, wantKey) {
		t.Fatalf("step %d key totals: got %+v, want %+v", step, gotKey, wantKey)
	}
	monthFilter := Filter{From: base}
	gotMonth, _ := Summarize(ix.Select(monthFilter), ByKey)
	wantMonth, _ := refSummarize(ref.Events(monthFilter), ByKey)
	if !reflect.DeepEqual(gotMonth, wantMonth) {
		t.Fatalf("step %d month key totals: got %+v, want %+v", step, gotMonth, wantMonth)
	}
}

func runModel(t testing.TB, capacity, steps int, rng *rand.Rand) {
	t.Helper()
	base := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	ix := NewIndex(capacity)
	ref := newRefIndex(capacity)
	for step := 0; step < steps; step++ {
		e := randomEvent(rng, step, base)
		if !ix.Emit(e) || !ref.Emit(e) {
			t.Fatalf("step %d: Emit returned false", step)
		}
		checkModel(t, step, ix, ref, rng, base)
	}
}

func TestIndexMatchesReference(t *testing.T) {
	for _, capacity := range []int{1, 2, 255, 256, 257, 1000} {
		t.Run(fmt.Sprint(capacity), func(t *testing.T) {
			steps := capacity + 200
			if steps < 200 {
				steps = 200
			}
			runModel(t, capacity, steps, rand.New(rand.NewSource(int64(42+capacity))))
		})
	}
}

func FuzzIndexMatchesReference(f *testing.F) {
	capacities := []int{1, 2, 255, 256, 257, 1000}
	for i := range capacities {
		f.Add([]byte{byte(i), byte(i + 1), byte(i * 3), byte(i * 7)})
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 2 {
			data = append(data, 0, 0)
		}
		var seed uint64 = 1469598103934665603
		for _, b := range data {
			seed ^= uint64(b)
			seed *= 1099511628211
		}
		rng := rand.New(rand.NewSource(int64(seed)))
		capacity := capacities[int(data[0])%len(capacities)]
		steps := 1 + int(data[1])%32
		runModel(t, capacity, steps, rng)
	})
}
