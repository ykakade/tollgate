package usage

import (
	"cmp"
	"fmt"
	"iter"
	"slices"
	"sync"
	"time"
)

// Index keeps the most recent usage events in memory, for the admin API
// and the dashboard (ADR 0032). It is an Emitter: put it next to the usage
// queue. Use NewIndex to make one. It is safe for concurrent use.
type Index struct {
	mu     sync.RWMutex
	blocks []*indexBlock
	head   int // the offset of the oldest event in the first block
	size   int
	limit  int
}

const indexBlockSize = 256

// indexBlock holds up to 256 events. A slot is written one time and never
// changes. The time range includes only written slots, and it can include
// events that the head offset has evicted.
type indexBlock struct {
	events [indexBlockSize]Event
	minTS  time.Time
	maxTS  time.Time
}

// NewIndex returns an index that keeps at most capacity events. When it is
// full, a new event replaces the oldest event.
func NewIndex(capacity int) *Index {
	return &Index{limit: max(capacity, 1)}
}

// Emit adds e to the index. It always returns true.
func (ix *Index) Emit(e Event) bool {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	pos := ix.head + ix.size
	var b *indexBlock
	if pos/indexBlockSize == len(ix.blocks) {
		b = &indexBlock{minTS: e.TS, maxTS: e.TS}
		ix.blocks = append(ix.blocks, b)
	} else {
		b = ix.blocks[pos/indexBlockSize]
		if b.maxTS.Before(e.TS) {
			b.maxTS = e.TS
		} else if e.TS.Before(b.minTS) {
			b.minTS = e.TS
		}
	}
	b.events[pos%indexBlockSize] = e
	if ix.size < ix.limit {
		ix.size++
	} else {
		ix.head++
		if ix.head == indexBlockSize {
			ix.head = 0
			ix.blocks[0] = nil
			ix.blocks = ix.blocks[1:]
		}
	}
	return true
}

// Len returns the number of events in the index.
func (ix *Index) Len() int {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	return ix.size
}

// Select yields the events that match f, in the order that the index got
// them. The events are immutable, and the iterator scans without the lock.
func (ix *Index) Select(f Filter) iter.Seq[*Event] {
	type snapshotBlock struct {
		block *indexBlock
		minTS time.Time
		maxTS time.Time
	}
	return func(yield func(*Event) bool) {
		ix.mu.RLock()
		if ix.size == 0 {
			ix.mu.RUnlock()
			return
		}
		blocks := make([]snapshotBlock, len(ix.blocks))
		for i, b := range ix.blocks {
			blocks[i] = snapshotBlock{block: b, minTS: b.minTS, maxTS: b.maxTS}
		}
		head, size := ix.head, ix.size
		ix.mu.RUnlock()
		remaining := size
		for i, sb := range blocks {
			if remaining == 0 {
				return
			}
			start := 0
			if i == 0 {
				start = head
			}
			n := min(indexBlockSize-start, remaining)
			remaining -= n
			if (!f.From.IsZero() && sb.maxTS.Before(f.From)) || (!f.To.IsZero() && !sb.minTS.Before(f.To)) {
				continue
			}
			for j := start; j < start+n; j++ {
				e := &sb.block.events[j]
				if f.Match(e) && !yield(e) {
					return
				}
			}
		}
	}
}

// Filter selects events. An empty field matches all events.
type Filter struct {
	TenantID  string
	SessionID string
	KeyID     string
	// From and To select events with From <= TS < To. A zero time has no
	// limit.
	From, To time.Time
}

// Match reports whether e matches f.
func (f Filter) Match(e *Event) bool {
	return (f.TenantID == "" || e.TenantID == f.TenantID) &&
		(f.SessionID == "" || e.SessionID == f.SessionID) &&
		(f.KeyID == "" || e.KeyID == f.KeyID) &&
		(f.From.IsZero() || !e.TS.Before(f.From)) &&
		(f.To.IsZero() || e.TS.Before(f.To))
}

// Totals are the sums of a set of events.
type Totals struct {
	Requests int64 `json:"requests"`
	// Errors are requests with a status of 500 or more.
	Errors int64 `json:"errors"`
	// Rejected are requests with a status from 400 to 499, for example a
	// rate limit or a budget.
	Rejected          int64 `json:"rejected"`
	CacheHits         int64 `json:"cache_hits"`
	Fallbacks         int64 `json:"fallbacks"`
	TargetSwitches    int64 `json:"target_switches"`
	BudgetCutoffs     int64 `json:"budget_cutoffs"`
	InputTokens       int64 `json:"input_tokens"`
	OutputTokens      int64 `json:"output_tokens"`
	CacheReadTokens   int64 `json:"cache_read_tokens"`
	CacheWriteTokens  int64 `json:"cache_write_tokens"`
	CostMicroUSD      int64 `json:"cost_micro_usd"`
	CacheLossMicroUSD int64 `json:"cache_loss_micro_usd"`
	// TTFTP50Ms and TTFTP95Ms are percentiles of the time to first token,
	// or nil if no event has one.
	TTFTP50Ms *int64 `json:"ttft_p50_ms"`
	TTFTP95Ms *int64 `json:"ttft_p95_ms"`

	ttft []int64
}

func (t *Totals) add(e *Event) {
	t.Requests++
	switch {
	case e.Status >= 500:
		t.Errors++
	case e.Status >= 400:
		t.Rejected++
	}
	if e.Cache == "hit" {
		t.CacheHits++
	}
	if e.Attempts > 1 {
		t.Fallbacks++
	}
	if e.TargetSwitched {
		t.TargetSwitches++
	}
	if e.BudgetCutoff {
		t.BudgetCutoffs++
	}
	t.InputTokens += e.InputTokens
	t.OutputTokens += e.OutputTokens
	t.CacheReadTokens += e.CacheReadTokens
	t.CacheWriteTokens += e.CacheWriteTokens
	t.CostMicroUSD += e.CostMicroUSD
	t.CacheLossMicroUSD += e.CacheLossMicroUSD
	if e.TTFTMs != nil {
		t.ttft = append(t.ttft, *e.TTFTMs)
	}
}

// finish sets the percentiles.
func (t *Totals) finish() {
	if len(t.ttft) == 0 {
		return
	}
	slices.Sort(t.ttft)
	t.TTFTP50Ms, t.TTFTP95Ms = percentile(t.ttft, 50), percentile(t.ttft, 95)
	t.ttft = nil
}

// percentile returns the nearest-rank percentile p of sorted values.
func percentile(sorted []int64, p int) *int64 {
	rank := (p*len(sorted) + 99) / 100
	v := sorted[max(rank-1, 0)]
	return &v
}

// Group is the totals of the events with one key.
type Group struct {
	Key string `json:"key"`
	Totals
}

// The values of the groupBy argument of Summarize.
const (
	ByNone     = "none"
	ByTenant   = "tenant"
	ByKey      = "key"
	BySession  = "session"
	ByRoute    = "route"
	ByProvider = "provider"
	ByHour     = "hour"
	ByDay      = "day"
)

// GroupByValues lists the values of the groupBy argument of Summarize.
var GroupByValues = []string{ByNone, ByTenant, ByKey, BySession, ByRoute, ByProvider, ByHour, ByDay}

// groupKey is a comparable key of one group. ts is the Unix time of an
// hour or a day for time groups.
type groupKey struct {
	a, b string
	ts   int64
}

// groupLabel returns the key string of a group.
func groupLabel(k groupKey, groupBy string) string {
	switch groupBy {
	case ByTenant, ByRoute:
		return k.a
	case ByKey, BySession:
		return k.a + "/" + k.b
	case ByProvider:
		if k.a == "" {
			return ""
		}
		return k.a + "/" + k.b
	case ByHour:
		return time.Unix(k.ts, 0).UTC().Format(time.RFC3339)
	case ByDay:
		return time.Unix(k.ts, 0).UTC().Format(time.DateOnly)
	}
	return ""
}

// Accumulator collects the totals of events for each key of groupBy, one
// of GroupByValues. Use NewAccumulator to make one, Add for each event,
// and Finish to get the groups. It does not keep the event pointers.
type Accumulator struct {
	groupBy string
	byKey   map[groupKey]*Group
	out     []*Group
}

// NewAccumulator returns an accumulator for groupBy, one of
// GroupByValues.
func NewAccumulator(groupBy string) (*Accumulator, error) {
	if !slices.Contains(GroupByValues, groupBy) {
		return nil, fmt.Errorf("unknown group %q", groupBy)
	}
	return &Accumulator{groupBy: groupBy, byKey: make(map[groupKey]*Group)}, nil
}

// Add adds the totals of e to its group.
func (a *Accumulator) Add(e *Event) {
	var k groupKey
	switch a.groupBy {
	case ByTenant:
		k.a = e.TenantID
	case ByKey:
		k.a, k.b = e.TenantID, e.KeyID
	case BySession:
		k.a, k.b = e.TenantID, e.SessionID
	case ByRoute:
		k.a = e.RouteModel
	case ByProvider:
		if e.Provider != "" {
			k.a, k.b = e.Provider, e.ProviderModel
		}
	case ByHour:
		k.ts = e.TS.UTC().Truncate(time.Hour).Unix()
	case ByDay:
		k.ts = e.TS.UTC().Truncate(24 * time.Hour).Unix()
	}
	g := a.byKey[k]
	if g == nil {
		g = &Group{Key: groupLabel(k, a.groupBy)}
		a.byKey[k] = g
		a.out = append(a.out, g)
	}
	g.add(e)
}

// Finish returns the groups. Groups by time are in time order. Other
// groups are in order of cost, the largest first.
func (a *Accumulator) Finish() []Group {
	result := make([]Group, len(a.out))
	for i, g := range a.out {
		g.finish()
		result[i] = *g
	}
	if a.groupBy == ByHour || a.groupBy == ByDay {
		slices.SortFunc(result, func(a, b Group) int { return cmp.Compare(a.Key, b.Key) })
	} else {
		slices.SortStableFunc(result, func(a, b Group) int {
			return cmp.Or(cmp.Compare(b.CostMicroUSD, a.CostMicroUSD), cmp.Compare(b.Requests, a.Requests), cmp.Compare(a.Key, b.Key))
		})
	}
	return result
}

// Summarize returns the totals of events for each key of groupBy, one of
// GroupByValues. Groups by time are in time order. Other groups are in
// order of cost, the largest first.
func Summarize(events iter.Seq[*Event], groupBy string) ([]Group, error) {
	a, err := NewAccumulator(groupBy)
	if err != nil {
		return nil, err
	}
	if events != nil {
		for e := range events {
			a.Add(e)
		}
	}
	return a.Finish(), nil
}

// Session is the summary of one session.
type Session struct {
	TenantID  string    `json:"tenant_id"`
	SessionID string    `json:"session_id"`
	Derived   bool      `json:"derived"`
	First     time.Time `json:"first"`
	Last      time.Time `json:"last"`
	// Provider and Model are the target of the last request.
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Totals
}

// Sessions returns the sessions of the events, the most recent first.
// Events without a session are not in a session.
func Sessions(events iter.Seq[*Event]) []Session {
	type key struct{ tenant, session string }
	byKey := make(map[key]*Session)
	if events != nil {
		for e := range events {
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
