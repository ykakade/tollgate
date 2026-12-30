//go:build linux

package provider

import (
	"syscall"
	"time"
)

const (
	// tcpUserTimeoutOption is TCP_USER_TIMEOUT from <linux/tcp.h>.
	tcpUserTimeoutOption = 0x12
	// tcpUserTimeout is the longest time that transmitted data may stay
	// unacknowledged, or that keepalive probes may get no answer, before
	// Linux closes the connection. A slow upload that receives ACKs stays
	// open. A request that retransmits after a 20 s network stop arrives
	// before this timeout, and the timeout stays below the 30 s default
	// first_token timeout.
	tcpUserTimeout = 28 * time.Second
)

// controlSocket sets TCP_USER_TIMEOUT on a new TCP socket. It is best effort:
// TCP_USER_TIMEOUT is an improvement, not a requirement. Some kernels and
// sandboxes do not permit the option, so a failed call must not fail the dial.
// The keepalive settings still close a dead connection.
func controlSocket(_, _ string, c syscall.RawConn) error {
	// A kernel or sandbox that rejects the option still keeps the keepalive
	// settings, so ignore the error.
	_ = c.Control(func(fd uintptr) {
		_ = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_TCP, tcpUserTimeoutOption, int(tcpUserTimeout/time.Millisecond))
	})
	return nil
}
