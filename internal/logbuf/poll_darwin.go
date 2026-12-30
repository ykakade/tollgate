//go:build darwin

package logbuf

import "syscall"

// pipeWriteLimit is the largest write that a pipe accepts without blocking
// after poll reports that it is writable.
const pipeWriteLimit = 512

// openNonblocking is not available on Darwin.
func openNonblocking(int) int { return -1 }

// pollWritable reports whether a zero-time select marks fd writable.
func pollWritable(fd int) bool {
	if fd < 0 || fd >= 1024 {
		return false
	}
	for {
		var set syscall.FdSet
		bit := uint(fd) % 32
		word := fd / 32
		set.Bits[word] |= 1 << bit
		tv := syscall.Timeval{}
		err := syscall.Select(fd+1, nil, &set, nil, &tv)
		if err == syscall.EINTR {
			continue
		}
		return err == nil && set.Bits[word]&(1<<bit) != 0
	}
}
