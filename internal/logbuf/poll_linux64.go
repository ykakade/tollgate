//go:build linux && (amd64 || arm64)

package logbuf

import (
	"strconv"
	"syscall"
)

// pipeWriteLimit is the largest write that a pipe accepts without blocking
// after poll reports that it is writable.
const pipeWriteLimit = 4096

// openNonblocking returns a new nonblocking descriptor for the pipe at fd,
// or -1. The new descriptor has its own file status flags.
func openNonblocking(fd int) int {
	nfd, err := syscall.Open("/proc/self/fd/"+strconv.Itoa(fd),
		syscall.O_WRONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil || nfd < 0 {
		return -1
	}
	return nfd
}

// pollWritable reports whether a zero-time select marks fd writable.
func pollWritable(fd int) bool {
	if fd < 0 || fd >= 1024 {
		return false
	}
	for {
		var set syscall.FdSet
		set.Bits[fd/64] |= 1 << (uint(fd) % 64)
		tv := syscall.Timeval{}
		n, err := syscall.Select(fd+1, nil, &set, nil, &tv)
		if err == syscall.EINTR {
			continue
		}
		return err == nil && n > 0
	}
}
