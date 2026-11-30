package respcache

import (
	"bytes"
	"math/rand/v2"
	"testing"
	"time"
)

func TestCacheMatchesModelInvariant(t *testing.T) {
	const maxEntry = 5
	const maxBytes = 2*itemOverhead + 6
	type slot struct {
		body       []byte
		expiry     time.Time
		lastAccess int
	}
	for seed := range 16 {
		rng := rand.New(rand.NewPCG(31, uint64(seed)))
		c := New(maxBytes, maxEntry)
		model := make(map[int]slot)
		now := t0
		size := func() int64 {
			var n int64
			for _, entry := range model {
				n += int64(itemOverhead + len(entry.body))
			}
			return n
		}
		for step := range 1000 {
			now = now.Add(time.Duration(rng.IntN(2)) * time.Second)
			i := rng.IntN(4)
			key := NewKey("tenant", "anthropic", "route", nil, []byte{byte(i)})
			switch rng.IntN(2) {
			case 0:
				body := bytes.Repeat([]byte{byte(step % 256)}, rng.IntN(8))
				ttl := time.Duration(1+rng.IntN(8)) * time.Second
				c.Put(key, &Entry{Body: body}, now, ttl)
				if len(body) <= maxEntry {
					model[i] = slot{body: body, expiry: now.Add(ttl), lastAccess: step}
					for size() > maxBytes {
						oldest, last := i, step
						for k, v := range model {
							if v.lastAccess < last {
								oldest, last = k, v.lastAccess
							}
						}
						delete(model, oldest)
					}
				}
			case 1:
				entry, ok := c.Get(key, now)
				want, exists := model[i]
				hit := exists && now.Before(want.expiry)
				if ok != hit || (hit && !bytes.Equal(entry.Body, want.body)) {
					t.Fatalf("seed %d step %d: Get(%d) = %+v, %v, want %q, %v", seed, step, i, entry, ok, want.body, hit)
				}
				if hit {
					want.lastAccess = step
					model[i] = want
				} else {
					delete(model, i)
				}
			}
			if count, used := c.Stats(); count != len(model) || used != size() || used > maxBytes {
				t.Fatalf("seed %d step %d: Stats = %d, %d, want %d, %d", seed, step, count, used, len(model), size())
			}
		}
	}
}
