// Package logbuf holds log lines in a bounded buffer before it writes them
// to an output.
//
// The Writer writes a line directly to the output while the output accepts
// it. If the output stops, the buffer fills and the Writer drops new lines.
// It keeps a part of the buffer for WARN and ERROR lines.
package logbuf

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultLimit is the default size of the buffer in bytes.
const DefaultLimit = 4 << 20

// CloseTimeout is the longest time that Close waits for the output.
const CloseTimeout = 2 * time.Second

// reservePart is the part of the buffer that only WARN and ERROR lines use.
const reservePart = 8

// ErrClosed is returned by Write after Close.
var ErrClosed = errors.New("log buffer is closed")

// ErrTimeout is returned by Close when the output does not accept the
// buffer before the timeout ends.
var ErrTimeout = errors.New("log buffer did not drain before the timeout")

// directWriter attempts to write one line without blocking. A false result
// means that the Writer must buffer the line.
type directWriter interface {
	writeDirect(p []byte) (handled bool, n int, err error)
	close()
}

// Writer writes complete lines to an output without blocking the caller.
// It is safe for concurrent use.
type Writer struct {
	dst     io.Writer
	direct  directWriter
	limit   int
	reserve int
	timeout time.Duration

	mu               sync.Mutex
	cond             *sync.Cond
	pending          []byte
	pendingWarnStart int
	pendingWarnEnd   int
	inflight         int
	unreported       int64
	closed           bool
	done             chan struct{}

	dropped atomic.Int64
}

// New returns a Writer that sends its output to dst. The buffer holds limit
// bytes. A limit of 0 or less uses DefaultLimit.
func New(dst io.Writer, limit int) *Writer {
	if limit <= 0 {
		limit = DefaultLimit
	}
	w := &Writer{
		dst:              dst,
		direct:           newDirect(dst),
		limit:            limit,
		reserve:          limit / reservePart,
		timeout:          CloseTimeout,
		pendingWarnStart: -1,
		pendingWarnEnd:   -1,
		done:             make(chan struct{}),
	}
	w.cond = sync.NewCond(&w.mu)
	go w.run()
	return w
}

// Write sends p to the output, or copies p into the buffer if the output
// does not accept it at once. It drops p if the buffer is full. WARN and
// ERROR lines can use a reserved part of the buffer.
func (w *Writer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	important := isImportant(p)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, ErrClosed
	}
	if w.direct != nil && w.inflight == 0 && len(w.pending) == 0 && w.unreported == 0 {
		handled, n, _ := w.direct.writeDirect(p)
		if handled {
			if n < 0 {
				n = 0
			}
			if n < len(p) {
				w.countLost(p[n:])
			}
			return len(p), nil
		}
	}
	capacity := w.limit - w.reserve
	if important {
		capacity = w.limit
	}
	if len(w.pending)+w.inflight+len(p) > capacity {
		lines := countLines(p)
		if lines == 0 {
			lines = 1
		}
		w.unreported += lines
		w.dropped.Add(lines)
		return len(p), nil
	}
	w.pending = append(w.pending, p...)
	w.cond.Signal()
	return len(p), nil
}

// Dropped returns the total number of lines that the Writer lost.
func (w *Writer) Dropped() int64 { return w.dropped.Load() }

// Close stops new writes and waits until the output accepts all buffered
// lines. It returns ErrTimeout if the output stays blocked for CloseTimeout.
func (w *Writer) Close() error {
	w.mu.Lock()
	if !w.closed {
		w.closed = true
		if w.direct != nil {
			w.direct.close()
			w.direct = nil
		}
		w.cond.Broadcast()
	}
	w.mu.Unlock()
	timer := time.NewTimer(w.timeout)
	defer timer.Stop()
	select {
	case <-w.done:
		return nil
	case <-timer.C:
		return ErrTimeout
	}
}

// countLost records lines that a failed write lost.
func (w *Writer) countLost(p []byte) {
	lost := countLines(p)
	if lost == 0 && len(p) > 0 {
		lost = 1
	}
	w.unreported += lost
	w.dropped.Add(lost)
}

// appendWarning adds one warning to the pending bytes.
func (w *Writer) appendWarning(n int64) {
	w.pendingWarnStart = len(w.pending)
	w.pending = append(w.pending, dropWarning(n)...)
	w.pendingWarnEnd = len(w.pending)
}

// isImportant reports whether p is a JSON log line at the WARN or ERROR
// level.
func isImportant(p []byte) bool {
	const key = `"level":"`
	i := bytes.Index(p, []byte(key))
	if i < 0 {
		return false
	}
	rest := p[i+len(key):]
	j := bytes.IndexByte(rest, '"')
	if j < 0 {
		return false
	}
	return bytes.Equal(rest[:j], []byte("WARN")) || bytes.Equal(rest[:j], []byte("ERROR"))
}

// run writes the buffered lines to the output in one goroutine.
func (w *Writer) run() {
	defer close(w.done)
	for {
		w.mu.Lock()
		for len(w.pending) == 0 && !w.closed {
			w.cond.Wait()
		}
		if len(w.pending) == 0 && w.closed {
			if w.unreported == 0 {
				w.mu.Unlock()
				return
			}
			n := w.unreported
			w.unreported = 0
			w.appendWarning(n)
		}
		chunk := w.pending
		warnStart, warnEnd := w.pendingWarnStart, w.pendingWarnEnd
		w.pending = nil
		w.pendingWarnStart, w.pendingWarnEnd = -1, -1
		w.inflight = len(chunk)
		w.mu.Unlock()

		written, err := writeChunk(w.dst, chunk)

		w.mu.Lock()
		w.inflight = 0
		if err != nil {
			if lost := lostSentLines(chunk, written, warnStart, warnEnd); lost > 0 {
				w.unreported += lost
				w.dropped.Add(lost)
			}
		} else if w.unreported > 0 {
			n := w.unreported
			w.unreported = 0
			w.appendWarning(n)
		}
		w.mu.Unlock()
	}
}

// writeChunk writes p to dst and returns the number of bytes written.
func writeChunk(dst io.Writer, p []byte) (int, error) {
	written := 0
	for written < len(p) {
		n, err := dst.Write(p[written:])
		if n > 0 {
			written += n
		}
		if err != nil {
			return written, err
		}
		if n == 0 {
			return written, io.ErrShortWrite
		}
	}
	return written, nil
}

// countLines returns the number of lines in p.
func countLines(p []byte) int64 {
	if len(p) == 0 {
		return 0
	}
	n := int64(bytes.Count(p, []byte{'\n'}))
	if p[len(p)-1] != '\n' {
		n++
	}
	return n
}

// lostSentLines returns the number of lines from Write that a failed write
// did not send. The warning line, if present, is not from Write.
func lostSentLines(chunk []byte, written, warnStart, warnEnd int) int64 {
	if written >= len(chunk) {
		return 0
	}
	if written < 0 {
		written = 0
	}
	lost := countLines(chunk[written:])
	if warnStart >= 0 && warnEnd > warnStart && warnEnd <= len(chunk) && written < warnEnd && lost > 0 {
		lost--
	}
	return lost
}

// dropWarning returns a JSON log line at the WARN level with the number of
// dropped lines.
func dropWarning(n int64) []byte {
	var b bytes.Buffer
	slog.New(slog.NewJSONHandler(&b, nil)).Warn("log lines dropped", "dropped", n)
	return b.Bytes()
}
