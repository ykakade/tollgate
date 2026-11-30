package usage

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// maxLineBytes is the largest line that ReadSpend reads. An event line is
// much smaller. ReadSpend skips a longer line.
const maxLineBytes = 64 << 10

var errClosed = errors.New("usage file is closed")

// JSONL is a Sink that appends one JSON line for each event to a file.
// Use OpenJSONL to make one.
type JSONL struct {
	mu  sync.Mutex
	f   *os.File
	buf []byte
}

// OpenJSONL opens the file at path for append, and makes the file and its
// directory if they do not exist. If the last line of the file is not
// complete, for example after a crash, it adds a line end, so that the
// next event starts on a new line.
func OpenJSONL(path string) (*JSONL, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, fmt.Errorf("make usage directory: %w", err)
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND|os.O_CREATE, 0o600) //nolint:gosec // The operator gives the path in the configuration.
	if err != nil {
		return nil, fmt.Errorf("open usage file: %w", err)
	}
	if err := endLine(f); err != nil {
		_ = f.Close()
		return nil, err
	}
	return &JSONL{f: f}, nil
}

// endLine adds a line end if the file does not end with one.
func endLine(f *os.File) error {
	st, err := f.Stat()
	if err != nil {
		return fmt.Errorf("read usage file: %w", err)
	}
	if st.Size() == 0 {
		return nil
	}
	last := make([]byte, 1)
	if _, err := f.ReadAt(last, st.Size()-1); err != nil {
		return fmt.Errorf("read usage file: %w", err)
	}
	if last[0] != '\n' {
		if _, err := f.Write([]byte{'\n'}); err != nil {
			return fmt.Errorf("write usage file: %w", err)
		}
	}
	return nil
}

// Write implements Sink. It writes all events with one write call.
func (j *JSONL) Write(_ context.Context, events []Event) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.f == nil {
		return errClosed
	}
	j.buf = j.buf[:0]
	for i := range events {
		b, err := json.Marshal(&events[i])
		if err != nil {
			return fmt.Errorf("encode usage event: %w", err)
		}
		j.buf = append(append(j.buf, b...), '\n')
	}
	if _, err := j.f.Write(j.buf); err != nil {
		return fmt.Errorf("write usage file: %w", err)
	}
	return nil
}

// Close implements Sink. It writes the file to the disk and closes it.
func (j *JSONL) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.f == nil {
		return errClosed
	}
	f := j.f
	j.f = nil
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync usage file: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close usage file: %w", err)
	}
	return nil
}

// SessionSpend is the spend of one session.
type SessionSpend struct {
	TenantID string
	// KeyID is the key of the requests in KeySessions, and "" in
	// Sessions.
	KeyID     string
	SessionID string
	Cost      int64
	// Last is the time of the last event of the session.
	Last time.Time
}

// Spend is the spend that ReadSpend found.
type Spend struct {
	// Month holds the spend of each tenant in the month of now.
	Month map[string]int64
	// Sessions holds the sessions with an event in the session window
	// before now.
	Sessions []SessionSpend
	// KeyMonth holds the spend of each key in the month of now. The map
	// key is the tenant, "/" and the key ID.
	KeyMonth map[string]int64
	// KeySessions holds the spend of each key in each session of
	// Sessions, for the session budgets of the keys.
	KeySessions []SessionSpend
	// Events is the number of events that ReadSpend read.
	Events int
	// Bad is the number of lines that are not events.
	Bad int
}

// SpendHistory holds the totals needed to restore spend after startup.
type SpendHistory struct {
	Events, Bad int
	months      map[usageMonth]monthSpend
	sessions    map[sessionKey]*SessionSpend
}

type usageMonth struct {
	year  int
	month time.Month
}

type monthSpend struct {
	tenants map[string]int64
	keys    map[string]int64
}

type sessionKey struct{ tenant, key, session string }

// ReadFile reads the usage file once, giving each event to emit if set
// and collecting the spend. A missing file has no events or spend.
func ReadFile(path string, emit func(*Event)) (SpendHistory, error) {
	h := SpendHistory{
		months:   make(map[usageMonth]monthSpend),
		sessions: make(map[sessionKey]*SessionSpend),
	}
	events, bad, err := ReadEvents(path, func(e *Event) {
		h.add(e)
		if emit != nil {
			emit(e)
		}
	})
	h.Events, h.Bad = events, bad
	return h, err
}

func monthOf(ts time.Time) usageMonth {
	y, m, _ := ts.UTC().Date()
	return usageMonth{y, m}
}

// budgetMonth returns the month whose budget e counts against: the
// admission month that the event records, or else the UTC month of TS. It
// returns false if the recorded month is not valid, so the event counts
// against no month.
func budgetMonth(e *Event) (usageMonth, bool) {
	if e.BudgetMonth == "" {
		return monthOf(e.TS), true
	}
	t, err := time.Parse("2006-01", e.BudgetMonth)
	if err != nil {
		return usageMonth{}, false
	}
	return monthOf(t), true
}

func (h *SpendHistory) add(e *Event) {
	if m, ok := budgetMonth(e); ok {
		totals, ok := h.months[m]
		if !ok {
			totals = monthSpend{tenants: make(map[string]int64), keys: make(map[string]int64)}
			h.months[m] = totals
		}
		totals.tenants[e.TenantID] += e.CostMicroUSD
		if e.KeyID != "" {
			totals.keys[e.TenantID+"/"+e.KeyID] += e.CostMicroUSD
		}
	}
	if e.SessionID != "" {
		h.addSession(sessionKey{e.TenantID, "", e.SessionID}, e)
		if e.KeyID != "" {
			h.addSession(sessionKey{e.TenantID, e.KeyID, e.SessionID}, e)
		}
	}
}

func (h *SpendHistory) addSession(k sessionKey, e *Event) {
	s := h.sessions[k]
	if s == nil {
		s = &SessionSpend{TenantID: k.tenant, KeyID: k.key, SessionID: k.session}
		h.sessions[k] = s
	}
	s.Cost += e.CostMicroUSD
	if e.TS.After(s.Last) {
		s.Last = e.TS
	}
}

// ReadSpend reads the spend for the UTC month of now and for sessions
// with an event in the window before now. A missing file has no spend.
// Lines that are not events, such as a partial last line, are skipped.
func ReadSpend(path string, now time.Time, window time.Duration) (Spend, error) {
	h, err := ReadFile(path, nil)
	if err != nil {
		return h.monthlySpend(now), err
	}
	return h.SpendAt(now, window), nil
}

func (h *SpendHistory) monthlySpend(now time.Time) Spend {
	totals := h.months[monthOf(now)]
	if totals.tenants == nil {
		totals = monthSpend{tenants: make(map[string]int64), keys: make(map[string]int64)}
	}
	return Spend{Month: totals.tenants, KeyMonth: totals.keys, Events: h.Events, Bad: h.Bad}
}

// SpendAt selects the UTC month and the sessions active at now. This
// lets startup choose the time of restoration after the file is read.
func (h *SpendHistory) SpendAt(now time.Time, window time.Duration) Spend {
	sp := h.monthlySpend(now)
	for _, s := range h.sessions {
		if now.Sub(s.Last) >= window {
			continue
		}
		if s.KeyID == "" {
			sp.Sessions = append(sp.Sessions, *s)
		} else {
			sp.KeySessions = append(sp.KeySessions, *s)
		}
	}
	order := func(a, b SessionSpend) int {
		return cmp.Or(strings.Compare(a.TenantID, b.TenantID), strings.Compare(a.KeyID, b.KeyID), strings.Compare(a.SessionID, b.SessionID))
	}
	slices.SortFunc(sp.Sessions, order)
	slices.SortFunc(sp.KeySessions, order)
	return sp
}

// scan reads the events of a usage file and calls fn for each event. It
// skips lines that are not events, for example a partial last line, and
// lines that are longer than maxLineBytes. It returns the number of events
// and of bad lines.
func scan(r io.Reader, fn func(e *Event)) (events, bad int, err error) {
	add := func(line []byte) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			return
		}
		var e Event
		if err := json.Unmarshal(line, &e); err != nil || e.TenantID == "" {
			bad++
			return
		}
		events++
		fn(&e)
	}
	br := bufio.NewReaderSize(r, maxLineBytes)
	for {
		line, rerr := br.ReadSlice('\n')
		if errors.Is(rerr, bufio.ErrBufferFull) {
			// Skip the rest of a line that is too long.
			bad++
			for errors.Is(rerr, bufio.ErrBufferFull) {
				_, rerr = br.ReadSlice('\n')
			}
		} else {
			add(line)
		}
		if errors.Is(rerr, io.EOF) {
			return events, bad, nil
		}
		if rerr != nil {
			return events, bad, fmt.Errorf("read usage file: %w", rerr)
		}
	}
}

// ReadEvents reads the usage file at path and calls fn for each event. A
// missing file has no events. It returns the number of events and of bad
// lines.
func ReadEvents(path string, fn func(e *Event)) (events, bad int, err error) {
	f, err := os.Open(path) //nolint:gosec // The operator gives the path in the configuration.
	if errors.Is(err, fs.ErrNotExist) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, fmt.Errorf("open usage file: %w", err)
	}
	defer f.Close()
	return scan(f, fn)
}
