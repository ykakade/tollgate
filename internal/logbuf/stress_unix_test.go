//go:build unix

package logbuf

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// TestReaderStopStartStress switches a pipe reader between stopped and
// working while 16 writers send lines.
func TestReaderStopStartStress(t *testing.T) {
	for _, procs := range []int{0, 1} {
		name := fmt.Sprintf("GOMAXPROCS=%d", procs)
		t.Run(name, func(t *testing.T) {
			if procs > 0 {
				old := runtime.GOMAXPROCS(procs)
				defer runtime.GOMAXPROCS(old)
			}
			runReaderStopStartStress(t)
		})
	}
}

func runReaderStopStartStress(t *testing.T) {
	const (
		writers = 16
		perWork = 700
		cycles  = 15
	)
	r, f, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer f.Close()

	raw, err := r.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	rfd := -1
	if err := raw.Control(func(u uintptr) { rfd = int(u) }); err != nil || rfd < 0 {
		t.Fatal("cannot get the pipe read descriptor")
	}

	var (
		paused      atomic.Bool
		got         bytes.Buffer
		readErr     error
		readerDone  = make(chan struct{})
		w           = New(f, 16<<10)
		stopToggle  = make(chan struct{})
		toggleDone  = make(chan struct{})
		startWrites = make(chan struct{})
		ready       sync.WaitGroup
		writeDone   sync.WaitGroup
	)
	paused.Store(true)

	go func() {
		defer close(readerDone)
		buf := make([]byte, 32<<10)
		for {
			if paused.Load() {
				time.Sleep(100 * time.Microsecond)
				continue
			}
			n, err := syscall.Read(rfd, buf)
			switch {
			case err == syscall.EINTR:
				continue
			case err == syscall.EAGAIN || err == syscall.EWOULDBLOCK:
				time.Sleep(100 * time.Microsecond)
				continue
			case err != nil:
				readErr = err
				return
			case n == 0:
				return
			default:
				got.Write(buf[:n])
			}
		}
	}()

	pad := strings.Repeat("x", 350)
	line := func(writer, seq int) []byte {
		return fmt.Appendf(nil, `{"level":"INFO","msg":"line","w":%d,"seq":%d,"pad":"%s"}`+"\n", writer, seq, pad)
	}
	ready.Add(writers)
	for g := range writers {
		writeDone.Go(func() {
			ready.Done()
			<-startWrites
			for seq := range perWork {
				if _, err := w.Write(line(g, seq)); err != nil {
					return
				}
				time.Sleep(100 * time.Microsecond)
			}
		})
	}
	ready.Wait()
	close(startWrites)

	deadline := time.Now().Add(2 * time.Second)
	for w.Dropped() == 0 && time.Now().Before(deadline) {
		time.Sleep(100 * time.Microsecond)
	}
	if w.Dropped() == 0 {
		t.Fatal("the stopped reader did not fill the pipe and buffer")
	}
	go func() {
		defer close(toggleDone)
		for range cycles {
			paused.Store(true)
			select {
			case <-time.After(2 * time.Millisecond):
			case <-stopToggle:
				paused.Store(false)
				return
			}
			paused.Store(false)
			select {
			case <-time.After(time.Millisecond):
			case <-stopToggle:
				return
			}
		}
		paused.Store(false)
	}()
	writeDone.Wait()
	close(stopToggle)
	<-toggleDone
	paused.Store(false)
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	<-readerDone
	if readErr != nil {
		t.Fatalf("read pipe: %v", readErr)
	}

	data := got.Bytes()
	if len(data) == 0 {
		t.Fatal("the reader got no data")
	}
	lines := bytes.Split(bytes.TrimSuffix(data, []byte("\n")), []byte("\n"))
	next := make([]int, writers)
	for i := range next {
		next[i] = -1
	}
	written := 0
	for i, raw := range lines {
		var v struct {
			Level   string `json:"level"`
			Msg     string `json:"msg"`
			W       int    `json:"w"`
			Seq     int    `json:"seq"`
			Dropped int64  `json:"dropped"`
		}
		if err := json.Unmarshal(raw, &v); err != nil {
			t.Fatalf("line %d is damaged: %v: %q", i, err, raw)
		}
		if v.Msg == "log lines dropped" {
			if v.Level != "WARN" || v.Dropped <= 0 {
				t.Fatalf("line %d is not a drop warning: %+v", i, v)
			}
			continue
		}
		if v.Level != "INFO" || v.Msg != "line" || v.W < 0 || v.W >= writers {
			t.Fatalf("line %d has bad fields: %+v", i, v)
		}
		if v.Seq <= next[v.W] {
			t.Fatalf("writer %d has seq %d after %d", v.W, v.Seq, next[v.W])
		}
		next[v.W] = v.Seq
		written++
	}
	sent := writers * perWork
	dropped := w.Dropped()
	if int64(written)+dropped != int64(sent) {
		t.Errorf("written %d + dropped %d = %d, want sent %d", written, dropped, int64(written)+dropped, sent)
	}
	if written == 0 || dropped == 0 {
		t.Errorf("written = %d, dropped = %d; want both positive", written, dropped)
	}
}
