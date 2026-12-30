package usage

import (
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestIndexConcurrentReadWrite(t *testing.T) {
	const capacity = 32
	const writers = 4
	const perWriter = 500
	ix := NewIndex(capacity)
	base := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	stopReaders := make(chan struct{})
	errs := make(chan string, 8)
	var reads atomic.Int64
	var readers sync.WaitGroup
	for range 4 {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stopReaders:
					return
				default:
				}
				events := slices.Collect(ix.Select(Filter{}))
				if len(events) == 0 {
					runtime.Gosched()
					continue
				}
				reads.Add(1)
				if len(events) > capacity {
					errs <- fmt.Sprintf("snapshot has %d events, limit %d", len(events), capacity)
					return
				}
				var want Totals
				for i, e := range events {
					seq := e.CostMicroUSD
					if seq <= 0 {
						errs <- fmt.Sprintf("event %d has seq %d", i, seq)
						return
					}
					okTTFT := e.TTFTMs != nil && *e.TTFTMs == seq%1000
					if seq%3 != 0 {
						okTTFT = e.TTFTMs == nil
					}
					if e.RequestID != strconv.FormatInt(seq, 10) || e.TenantID != "t" || e.KeyID != "k" ||
						e.SessionID != "s" || e.RouteModel != "m" || e.Provider != "p" || e.ProviderModel != "m" ||
						!e.TS.Equal(base.Add(time.Duration(seq)*time.Second)) || e.InputTokens != seq ||
						e.OutputTokens != seq*2 || e.CostMicroUSD != seq || !okTTFT {
						errs <- fmt.Sprintf("event %d is incomplete: %+v", i, *e)
						return
					}
					if i > 0 && seq != events[i-1].CostMicroUSD+1 {
						errs <- fmt.Sprintf("snapshot is not contiguous: %d then %d", events[i-1].CostMicroUSD, seq)
						return
					}
					want.add(e)
				}
				want.finish()
				groups, err := Summarize(slices.Values(events), ByNone)
				if err != nil || len(groups) != 1 || !reflect.DeepEqual(groups[0].Totals, want) {
					errs <- fmt.Sprintf("Summarize totals = %+v, want %+v, err %v", groups, want, err)
					return
				}
				sessions := Sessions(slices.Values(events))
				if len(sessions) != 1 || !reflect.DeepEqual(sessions[0].Totals, want) {
					errs <- fmt.Sprintf("Sessions totals = %+v, want %+v", sessions, want)
					return
				}
			}
		}()
	}
	var writeMu sync.Mutex
	seq := int64(0)
	var writersWG sync.WaitGroup
	for range writers {
		writersWG.Add(1)
		go func() {
			defer writersWG.Done()
			for i := 0; i < perWriter; i++ {
				writeMu.Lock()
				seq++
				s := seq
				e := Event{
					RequestID:     strconv.FormatInt(s, 10),
					TS:            base.Add(time.Duration(s) * time.Second),
					TenantID:      "t",
					KeyID:         "k",
					SessionID:     "s",
					RouteModel:    "m",
					Provider:      "p",
					ProviderModel: "m",
					Status:        200,
					Attempts:      1,
					InputTokens:   s,
					OutputTokens:  s * 2,
					CostMicroUSD:  s,
				}
				if s%3 == 0 {
					v := s % 1000
					e.TTFTMs = &v
				}
				ix.Emit(e)
				writeMu.Unlock()
				if i%16 == 0 {
					runtime.Gosched()
				}
			}
		}()
	}
	writersWG.Wait()
	close(stopReaders)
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
