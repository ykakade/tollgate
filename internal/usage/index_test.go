package usage

import (
	"fmt"
	"iter"
	"math/rand"
	"reflect"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func filteredSeq(events []Event, f Filter) iter.Seq[*Event] {
	return func(yield func(*Event) bool) {
		for i := range events {
			if f.Match(&events[i]) && !yield(&events[i]) {
				return
			}
		}
	}
}

func randomEvent(rng *rand.Rand, i int, base time.Time) Event {
	pick := func(values []string) string { return values[rng.Intn(len(values))] }
	tenants := []string{"a", "b", ""}
	sessions := []string{"s1", "s2", "s3", ""}
	keys := []string{"k1", "k2", ""}
	routes := []string{"m1", "m2", ""}
	providers := []string{"p1", "p2", ""}
	models := []string{"x1", "x2", ""}
	var ttft *int64
	if rng.Intn(10) < 7 {
		v := int64(rng.Intn(1000))
		ttft = &v
	}
	return Event{
		RequestID:         fmt.Sprintf("r%d", i),
		TS:                base.Add(time.Duration(rng.Intn(5*30*24))*time.Hour + time.Duration(rng.Intn(2))*30*time.Minute),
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

func TestIndexMatchesReference(t *testing.T) {
	base := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	for _, capacity := range []int{1, 2, 255, 256, 257, 1000} {
		t.Run(fmt.Sprint(capacity), func(t *testing.T) {
			rng := rand.New(rand.NewSource(int64(42 + capacity)))
			ix := NewIndex(capacity)
			var ref []Event
			total := max(2000, 4*capacity)
			for i := 0; i < total; i++ {
				e := randomEvent(rng, i, base)
				ix.Emit(e)
				ref = append(ref, e)
				if len(ref) > capacity {
					ref = ref[len(ref)-capacity:]
				}
			}
			if ix.Len() != len(ref) {
				t.Fatalf("Len = %d, want %d", ix.Len(), len(ref))
			}
			filters := []Filter{{}}
			for i := 0; i < 20; i++ {
				filters = append(filters, randomFilter(rng, ref, base))
			}
			for fi, f := range filters {
				got := slices.Collect(ix.Select(f))
				var want []*Event
				for i := range ref {
					if f.Match(&ref[i]) {
						want = append(want, &ref[i])
					}
				}
				if len(got) != len(want) {
					t.Fatalf("filter %d: got %d events, want %d", fi, len(got), len(want))
				}
				for i := range got {
					if *got[i] != *want[i] {
						t.Fatalf("filter %d event %d: got %+v, want %+v", fi, i, *got[i], *want[i])
					}
				}
				for _, groupBy := range GroupByValues {
					gotGroups, err := Summarize(ix.Select(f), groupBy)
					if err != nil {
						t.Fatal(err)
					}
					wantGroups, err := Summarize(filteredSeq(ref, f), groupBy)
					if err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(gotGroups, wantGroups) {
						t.Fatalf("filter %d group %s: got %+v, want %+v", fi, groupBy, gotGroups, wantGroups)
					}
				}
				gotSessions := Sessions(ix.Select(f))
				wantSessions := Sessions(filteredSeq(ref, f))
				if !reflect.DeepEqual(gotSessions, wantSessions) {
					t.Fatalf("filter %d sessions: got %+v, want %+v", fi, gotSessions, wantSessions)
				}
			}
		})
	}
}

func TestIndexConcurrentReadWrite(t *testing.T) {
	const capacity = 300
	const total = 20000
	ix := NewIndex(capacity)
	done := make(chan struct{})
	ready := make(chan struct{}, 4)
	errs := make(chan string, 4)
	var writer sync.WaitGroup
	writer.Add(1)
	go func() {
		defer writer.Done()
		for range 4 {
			<-ready
		}
		for i := 0; i < total; i++ {
			ix.Emit(Event{CostMicroUSD: int64(i)})
			if i%16 == 0 {
				runtime.Gosched()
			}
		}
		close(done)
	}()
	var reads atomic.Int64
	var readers sync.WaitGroup
	for r := 0; r < 4; r++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			ready <- struct{}{}
			for {
				select {
				case <-done:
					return
				default:
				}
				events := slices.Collect(ix.Select(Filter{}))
				reads.Add(1)
				if len(events) > capacity {
					errs <- fmt.Sprintf("snapshot has %d events, limit %d", len(events), capacity)
					return
				}
				for i := 1; i < len(events); i++ {
					if events[i].CostMicroUSD != events[i-1].CostMicroUSD+1 {
						errs <- fmt.Sprintf("snapshot is not contiguous: %d then %d", events[i-1].CostMicroUSD, events[i].CostMicroUSD)
						return
					}
				}
			}
		}()
	}
	writer.Wait()
	readers.Wait()
	close(errs)
	for msg := range errs {
		t.Error(msg)
	}
	if reads.Load() == 0 {
		t.Fatal("readers saw no snapshots")
	}
}

func TestIndexEvictionKeepsBlocksBounded(t *testing.T) {
	for _, capacity := range []int{1, 255, 256, 257, 1000} {
		t.Run(fmt.Sprint(capacity), func(t *testing.T) {
			ix := NewIndex(capacity)
			for i := 0; i < 100*capacity; i++ {
				ix.Emit(Event{CostMicroUSD: int64(i)})
			}
			maxBlocks := (capacity+indexBlockSize-1)/indexBlockSize + 1
			if len(ix.blocks) > maxBlocks {
				t.Fatalf("index has %d blocks, want at most %d", len(ix.blocks), maxBlocks)
			}
			for i, b := range ix.blocks {
				if b == nil {
					t.Fatalf("block %d is nil", i)
				}
			}
		})
	}
}

func TestIndexSelectStops(t *testing.T) {
	ix := NewIndex(10)
	for i := 0; i < 3; i++ {
		ix.Emit(Event{CostMicroUSD: int64(i)})
	}
	count := 0
	for range ix.Select(Filter{}) {
		count++
		break
	}
	if count != 1 {
		t.Fatalf("iterator yielded %d events after break, want 1", count)
	}
}
