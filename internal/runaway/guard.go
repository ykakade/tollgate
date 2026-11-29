package runaway

import (
	"crypto/sha256"
	"encoding/binary"
	"sync"
	"time"
)

// Outcome is the result of Guard.Check.
type Outcome int

// The outcomes of Guard.Check.
const (
	// Trip is a new repeat of the failed tool use: refuse the request.
	Trip Outcome = iota + 1
	// Repeat is the same request as the refused request: refuse it again.
	Repeat
	// Resume is a changed request after a refusal, for example with a new
	// message from a person, and with no new repeat: send it.
	Resume
)

// Guard remembers the refused findings of each conversation. It lets a
// changed request continue after a refusal, but it refuses the same request
// again and each new repeat. Guard keeps its state in process memory, like
// the circuit breakers (ADR 0023). It is safe for concurrent use.
type Guard struct {
	mu      sync.Mutex
	entries map[string]entry
	max     int
	ttl     time.Duration
}

type entry struct {
	// position is the Finding.Position of the refused request.
	position int
	// digest is the Digest of the messages of the refused request.
	digest  [sha256.Size]byte
	expires time.Time
}

// NewGuard makes a guard that keeps at most maxEntries refusals, each for
// ttl after its last use. When the guard is full, it removes the entry that
// expires first.
func NewGuard(maxEntries int, ttl time.Duration) *Guard {
	return &Guard{entries: make(map[string]entry), max: max(maxEntries, 1), ttl: ttl}
}

// Check returns the outcome of a finding that reached the repeat limit. The
// key identifies the conversation and the failed tool use, for example the
// tenant, the session and Finding.Key.
func (g *Guard) Check(key string, f Finding, msgs Messages, now time.Time) Outcome {
	d := Digest(msgs)
	g.mu.Lock()
	defer g.mu.Unlock()
	e, ok := g.entries[key]
	if ok && !now.Before(e.expires) {
		ok = false
	}
	switch {
	case !ok || e.position != f.Position:
		g.put(key, entry{position: f.Position, digest: d, expires: now.Add(g.ttl)}, now)
		return Trip
	case e.digest == d:
		e.expires = now.Add(g.ttl)
		g.entries[key] = e
		return Repeat
	default:
		e.expires = now.Add(g.ttl)
		g.entries[key] = e
		return Resume
	}
}

// Len returns the number of entries, expired entries included.
func (g *Guard) Len() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.entries)
}

// put adds an entry. If the guard is full, it first removes the expired
// entries, and then the entry that expires first.
func (g *Guard) put(key string, e entry, now time.Time) {
	if _, ok := g.entries[key]; !ok && len(g.entries) >= g.max {
		for k, old := range g.entries {
			if !now.Before(old.expires) {
				delete(g.entries, k)
			}
		}
		if len(g.entries) >= g.max {
			first := ""
			var at time.Time
			for k, old := range g.entries {
				if first == "" || old.expires.Before(at) {
					first, at = k, old.expires
				}
			}
			delete(g.entries, first)
		}
	}
	g.entries[key] = e
}

// Digest returns a hash of all messages. Two requests with the same
// messages have the same digest.
func Digest(msgs Messages) [sha256.Size]byte {
	h := sha256.New()
	for i := range msgs.MessageCount() {
		m := msgs.Message(i)
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(m)))
		h.Write(n[:])
		h.Write(m)
	}
	var out [sha256.Size]byte
	h.Sum(out[:0])
	return out
}
