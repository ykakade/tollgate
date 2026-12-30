//go:build linux

package provider

import (
	"fmt"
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

// controlSocket sets TCP_USER_TIMEOUT on a new TCP socket.
func controlSocket(_, _ string, c syscall.RawConn) error {
	var sockErr error
	if err := c.Control(func(fd uintptr) {
		sockErr = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_TCP, tcpUserTimeoutOption, int(tcpUserTimeout/time.Millisecond))
	}); err != nil {
		return err
	}
	if sockErr != nil {
		return fmt.Errorf("set TCP_USER_TIMEOUT: %w", sockErr)
	}
	return nil
}
