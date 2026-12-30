package logbuf

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fixedLine returns a JSON log line of exactly size bytes.
func fixedLine(level, msg string, size int) []byte {
	prefix := `{"level":"` + level + `","msg":"` + msg + `","pad":"`
	suffix := "\"}\n"
	n := size - len(prefix) - len(suffix)
	if n < 0 {
		panic("fixedLine size is too small")
	}
	return []byte(prefix + strings.Repeat("x", n) + suffix)
}

type chunkWriter struct {
	mu     sync.Mutex
	chunks [][]byte
}

func (c *chunkWriter) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.chunks = append(c.chunks, bytes.Clone(p))
	return len(p), nil
}

func (c *chunkWriter) bytes() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	var b bytes.Buffer
	for _, chunk := range c.chunks {
		b.Write(chunk)
	}
	return b.Bytes()
}

type blockWriter struct {
	entered chan struct{}
	release chan struct{}

	mu  sync.Mutex
	buf bytes.Buffer
}

func newBlockWriter() *blockWriter {
	return &blockWriter{entered: make(chan struct{}, 1), release: make(chan struct{})}
}

func (b *blockWriter) Write(p []byte) (int, error) {
	select {
	case b.entered <- struct{}{}:
	default:
	}
	<-b.release
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *blockWriter) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type errorWriter struct {
	calls atomic.Int64
}

func (e *errorWriter) Write([]byte) (int, error) {
	e.calls.Add(1)
	return 0, io.ErrClosedPipe
}

// TestSlogWritesOneLineForEachRecord checks that slog writes one complete
// line in one Write call.
func TestSlogWritesOneLineForEachRecord(t *testing.T) {
	var (
		mu    sync.Mutex
		calls [][]byte
		buf   bytes.Buffer
	)
	dst := writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		calls = append(calls, bytes.Clone(p))
		mu.Unlock()
		return buf.Write(p)
	})
	logger := slog.New(slog.NewJSONHandler(dst, nil))
	const records = 200
	for i := range records {
		logger.Info("line", "i", i)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != records {
		t.Fatalf("slog made %d Write calls for %d records, want %d", len(calls), len(calls), records)
	}
	for i, line := range calls {
		if !bytes.HasSuffix(line, []byte("\n")) || bytes.Count(line, []byte("\n")) != 1 {
			t.Fatalf("Write call %d is not one line: %q", i, line)
		}
		var v struct {
			Msg string `json:"msg"`
			I   int    `json:"i"`
		}
		if err := json.Unmarshal(line, &v); err != nil {
			t.Fatalf("Write call %d is not JSON: %v", i, err)
		}
		if v.Msg != "line" || v.I != i {
			t.Errorf("Write call %d = %+v, want line %d", i, v, i)
		}
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// TestOrderAndCompleteness checks that many goroutines keep the order, the
// line boundaries and the count of their lines.
func TestOrderAndCompleteness(t *testing.T) {
	dst := &chunkWriter{}
	w := New(dst, DefaultLimit)
	logger := slog.New(slog.NewJSONHandler(w, nil))
	const (
		goroutines = 8
		perG       = 250
	)
	var wg sync.WaitGroup
	for g := range goroutines {
		wg.Go(func() {
			for i := range perG {
				logger.Info("line", "worker", g, "seq", i)
			}
		})
	}
	wg.Wait()
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	dst.mu.Lock()
	chunks := append([][]byte(nil), dst.chunks...)
	dst.mu.Unlock()
	for i, chunk := range chunks {
		if len(chunk) == 0 || chunk[len(chunk)-1] != '\n' {
			t.Fatalf("output chunk %d does not end with a newline: %q", i, chunk)
		}
	}

	lines := strings.Split(strings.TrimSuffix(string(dst.bytes()), "\n"), "\n")
	if len(lines) != goroutines*perG {
		t.Fatalf("got %d lines, want %d", len(lines), goroutines*perG)
	}
	next := make([]int, goroutines)
	for _, line := range lines {
		var v struct {
			Msg    string `json:"msg"`
			Worker int    `json:"worker"`
			Seq    int    `json:"seq"`
		}
		if err := json.Unmarshal([]byte(line), &v); err != nil {
			t.Fatalf("line is not JSON: %v: %q", err, line)
		}
		if v.Msg != "line" {
			t.Fatalf("line has msg %q, want line", v.Msg)
		}
		if v.Worker < 0 || v.Worker >= goroutines {
			t.Fatalf("line has worker %d", v.Worker)
		}
		if v.Seq != next[v.Worker] {
			t.Fatalf("worker %d line %d has seq %d, want %d", v.Worker, next[v.Worker], v.Seq, next[v.Worker])
		}
		next[v.Worker]++
	}
	for g, n := range next {
		if n != perG {
			t.Errorf("worker %d has %d lines, want %d", g, n, perG)
		}
	}
}

// TestBlockedReaderNeverBlocksWrite checks that Write returns when the
// reader stops, that the drop count is exact, and that one warning follows
// the recovery.
func TestBlockedReaderNeverBlocksWrite(t *testing.T) {
	dst := newBlockWriter()
	w := New(dst, 256)

	line := fixedLine("INFO", "line", 100)
	if _, err := w.Write(line); err != nil {
		t.Fatal(err)
	}
	select {
	case <-dst.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("the writer did not send the first line")
	}
	// The first line is in flight. The next line fits in the 224 normal
	// bytes. The other 10 lines do not fit and must not block.
	if _, err := w.Write(line); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 10 {
			_, _ = w.Write(line)
		}
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Write blocked when the buffer was full")
	}
	if got := w.Dropped(); got != 10 {
		t.Errorf("Dropped = %d, want 10", got)
	}

	close(dst.release)
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(dst.String(), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d lines, want 2 lines and 1 warning:\n%s", len(lines), dst.String())
	}
	wantLine := string(bytes.TrimSuffix(line, []byte("\n")))
	var data []string
	var warned bool
	for _, raw := range lines {
		var v struct {
			Level   string `json:"level"`
			Msg     string `json:"msg"`
			Dropped int64  `json:"dropped"`
		}
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			t.Fatalf("line is not JSON: %v: %q", err, raw)
		}
		if v.Msg == "log lines dropped" {
			if warned || v.Level != "WARN" || v.Dropped != 10 {
				t.Errorf("warning = %+v, want one WARN with 10 dropped lines", v)
			}
			warned = true
			continue
		}
		data = append(data, raw)
	}
	if !warned {
		t.Errorf("the output has no drop warning:\n%s", dst.String())
	}
	if len(data) != 2 || data[0] != wantLine || data[1] != wantLine {
		t.Errorf("the two lines changed order or content:\n%s", dst.String())
	}
}

// TestReserveKeepsWarnings checks that WARN and ERROR lines use the
// reserved part of the buffer when access lines are full.
func TestReserveKeepsWarnings(t *testing.T) {
	dst := newBlockWriter()
	w := New(dst, 800)
	w.timeout = time.Second

	info := fixedLine("INFO", "line", 100)
	warn := fixedLine("WARN", "warn", 100)
	bad := fixedLine("ERROR", "error", 100)
	if _, err := w.Write(info); err != nil {
		t.Fatal(err)
	}
	<-dst.entered
	for range 6 {
		if _, err := w.Write(info); err != nil {
			t.Fatal(err)
		}
	}
	// 700 bytes of INFO fill the normal part. One more INFO drops.
	_, _ = w.Write(info)
	if _, err := w.Write(warn); err != nil {
		t.Fatal(err)
	}
	// The WARN line fills the last 100 bytes. One ERROR and one INFO drop.
	_, _ = w.Write(bad)
	_, _ = w.Write(info)
	if got := w.Dropped(); got != 3 {
		t.Errorf("Dropped = %d, want 3", got)
	}
	close(dst.release)
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	out := dst.String()
	if !strings.Contains(out, string(warn)) {
		t.Errorf("the WARN line is not in the output:\n%s", out)
	}
	if strings.Contains(out, string(bad)) {
		t.Errorf("the ERROR line is in the output:\n%s", out)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	var warned bool
	for _, raw := range lines {
		var v struct {
			Level   string `json:"level"`
			Msg     string `json:"msg"`
			Dropped int64  `json:"dropped"`
		}
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			t.Fatalf("line is not JSON: %v: %q", err, raw)
		}
		if v.Msg == "log lines dropped" {
			if warned || v.Level != "WARN" || v.Dropped != 3 {
				t.Errorf("warning = %+v, want one WARN with 3 drops", v)
			}
			warned = true
		}
	}
	if !warned {
		t.Errorf("the output has no drop warning:\n%s", out)
	}
}

// TestCloseHealthy checks that Close writes all buffered lines.
func TestCloseHealthy(t *testing.T) {
	dst := &chunkWriter{}
	w := New(dst, DefaultLimit)
	var want strings.Builder
	for i := range 200 {
		line := fmt.Sprintf("line %d\n", i)
		want.WriteString(line)
		if _, err := w.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := string(dst.bytes()); got != want.String() {
		t.Errorf("output has %d bytes, want %d bytes", len(got), want.Len())
	}
	if _, err := w.Write([]byte("after close\n")); !errors.Is(err, ErrClosed) {
		t.Errorf("Write after Close: %v, want ErrClosed", err)
	}
}

// TestCloseStalled checks that Close does not wait for a stopped reader
// longer than its timeout.
func TestCloseStalled(t *testing.T) {
	dst := newBlockWriter()
	w := New(dst, 4096)
	w.timeout = 100 * time.Millisecond
	if _, err := w.Write([]byte("line\n")); err != nil {
		t.Fatal(err)
	}
	<-dst.entered
	start := time.Now()
	err := w.Close()
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("Close = %v, want ErrTimeout", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("Close took %v, want at most 1 s", d)
	}
	if _, err := w.Write([]byte("after close\n")); !errors.Is(err, ErrClosed) {
		t.Errorf("Write after Close: %v, want ErrClosed", err)
	}
	close(dst.release)
	if err := w.Close(); err != nil {
		t.Errorf("second Close after the reader recovered: %v", err)
	}
	if got := dst.String(); got != "line\n" {
		t.Errorf("output = %q, want %q", got, "line\n")
	}
}

// TestWriteError checks that a failed output does not block Write or Close
// and does not make the writer spin.
func TestWriteError(t *testing.T) {
	dst := &errorWriter{}
	w := New(dst, 4096)
	w.timeout = time.Second
	for i := range 100 {
		if _, err := fmt.Fprintf(w, "line %d\n", i); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if calls := dst.calls.Load(); calls == 0 || calls > 100 {
		t.Errorf("output Write calls = %d, want 1 to 100", calls)
	}
	if got := w.Dropped(); got != 100 {
		t.Errorf("Dropped = %d, want 100", got)
	}
}
