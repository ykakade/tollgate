//go:build linux && (amd64 || arm64)

package logbuf

import (
	"io"
	"os"
	"syscall"
	"testing"
	"time"
)

func getFlags(fd int) (int, error) {
	r1, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), uintptr(syscall.F_GETFL), 0)
	if errno != 0 {
		return 0, errno
	}
	return int(r1), nil
}

// TestPipeDoesNotChangeSharedFlags checks that a blocking pipe keeps its
// flags while the writer uses a direct write.
func TestPipeDoesNotChangeSharedFlags(t *testing.T) {
	var fds [2]int
	if err := syscall.Pipe(fds[:]); err != nil {
		t.Fatal(err)
	}
	rf := os.NewFile(uintptr(fds[0]), "read")
	wf := os.NewFile(uintptr(fds[1]), "write")
	defer rf.Close()
	defer wf.Close()

	flags, err := getFlags(fds[1])
	if err != nil {
		t.Fatal(err)
	}
	if flags&syscall.O_NONBLOCK != 0 {
		t.Fatal("the test pipe is already nonblocking")
	}
	w := New(wf, 64)
	line := fixedLine("INFO", "line", 200)
	if _, err := w.Write(line); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	after, err := getFlags(fds[1])
	if err != nil {
		t.Fatal(err)
	}
	if after&syscall.O_NONBLOCK != 0 {
		t.Errorf("the original pipe flags changed: before %#x, after %#x", flags, after)
	}
	read := make(chan []byte, 1)
	go func() {
		buf := make([]byte, len(line))
		_, _ = io.ReadFull(rf, buf)
		read <- buf
	}()
	select {
	case buf := <-read:
		if string(buf) != string(line) {
			t.Errorf("pipe has %q, want %q", buf, line)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the line did not arrive")
	}
}
