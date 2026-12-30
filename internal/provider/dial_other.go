//go:build !linux

package provider

import "syscall"

// controlSocket does nothing on platforms without TCP_USER_TIMEOUT. The TCP
// keepalive settings still close a dead idle connection.
func controlSocket(_, _ string, _ syscall.RawConn) error {
	return nil
}
