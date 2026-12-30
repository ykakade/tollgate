//go:build linux

package provider

import (
	"context"
	"errors"
	"net"
	"os"
	"syscall"
	"testing"
)

const (
	tcpKeepIdleOption  = 0x4
	tcpKeepIntvlOption = 0x5
	tcpKeepCountOption = 0x6
)

// TestTransportSocketOptions checks the TCP options of a connection that
// NewTransport dials.
func TestTransportSocketOptions(t *testing.T) {
	lc := net.ListenConfig{}
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	tr := NewTransport()
	conn, err := tr.DialContext(context.Background(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	tc, ok := conn.(*net.TCPConn)
	if !ok {
		t.Fatalf("connection is %T, want *net.TCPConn", conn)
	}
	raw, err := tc.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	want := map[int]int{
		tcpUserTimeoutOption: 28000,
		tcpKeepIdleOption:    10,
		tcpKeepIntvlOption:   2,
		tcpKeepCountOption:   7,
	}
	err = raw.Control(func(fd uintptr) {
		for opt, wantVal := range want {
			got, err := syscall.GetsockoptInt(int(fd), syscall.IPPROTO_TCP, opt)
			if err != nil {
				t.Errorf("getsockopt %d: %v", opt, err)
				continue
			}
			if got != wantVal {
				t.Errorf("socket option %d = %d, want %d", opt, got, wantVal)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
}

type failingRawConn struct{}

func (failingRawConn) Control(func(uintptr)) error { return errors.New("control failed") }
func (failingRawConn) Read(func(uintptr) bool) error {
	return errors.New("read failed")
}
func (failingRawConn) Write(func(uintptr) bool) error {
	return errors.New("write failed")
}

// TestControlSocketBestEffort checks that a rejected TCP_USER_TIMEOUT does
// not fail controlSocket.
func TestControlSocketBestEffort(t *testing.T) {
	if err := controlSocket("tcp", "127.0.0.1:1", failingRawConn{}); err != nil {
		t.Errorf("controlSocket with a Control error = %v, want nil", err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	raw, err := r.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	if err := controlSocket("tcp", "127.0.0.1:1", raw); err != nil {
		t.Errorf("controlSocket on a non-TCP socket = %v, want nil", err)
	}
}
