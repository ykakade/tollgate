//go:build unix

package logbuf

import (
	"io"
	"os"
	"testing"
	"time"
)

// TestDirectRegularFileWritesBeforeReturn checks that a regular file gets
// the line before Write returns, and that the buffer limit does not drop it.
func TestDirectRegularFileWritesBeforeReturn(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "log")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w := New(f, 64)
	line := fixedLine("INFO", "line", 200)
	if _, err := w.Write(line); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(line) {
		t.Errorf("file has %q, want %q", got, line)
	}
	if got := w.Dropped(); got != 0 {
		t.Errorf("Dropped = %d, want 0", got)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// TestDirectPipeWritesBeforeReturn checks that a pipe with space gets the
// line before Write returns.
func TestDirectPipeWritesBeforeReturn(t *testing.T) {
	r, f, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer f.Close()
	w := New(f, 64)
	line := fixedLine("INFO", "line", 200)
	if _, err := w.Write(line); err != nil {
		t.Fatal(err)
	}
	if err := r.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, len(line))
	if _, err := io.ReadFull(r, buf); err != nil {
		t.Fatalf("read the line before Close: %v", err)
	}
	if string(buf) != string(line) {
		t.Errorf("pipe has %q, want %q", buf, line)
	}
	if got := w.Dropped(); got != 0 {
		t.Errorf("Dropped = %d, want 0", got)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// TestWriteErrorCountsLines checks that a failed write counts its lines as
// dropped.
func TestWriteErrorCountsLines(t *testing.T) {
	r, f, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w := New(f, 1024)
	if _, err := w.Write([]byte("line\n")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := w.Dropped(); got != 1 {
		t.Errorf("Dropped = %d, want 1", got)
	}
}
