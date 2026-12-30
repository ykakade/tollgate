//go:build unix

package logbuf

import (
	"io"
	"os"
	"syscall"
)

// directKind is the kind of output that can accept a direct write.
type directKind int

const (
	kindRegular directKind = iota + 1
	kindPipe
)

// direct writes lines to a regular file or pipe without buffer use.
type direct struct {
	file *os.File
	fd   int
	nfd  int
	kind directKind
}

// newDirect returns a direct writer for a regular file or pipe, or nil.
func newDirect(dst io.Writer) directWriter {
	f, ok := dst.(*os.File)
	if !ok || f == nil {
		return nil
	}
	fi, err := f.Stat()
	if err != nil {
		return nil
	}
	mode := fi.Mode()
	if mode.IsRegular() {
		return &direct{file: f, kind: kindRegular}
	}
	if mode&os.ModeNamedPipe == 0 {
		return nil
	}
	raw, err := f.SyscallConn()
	if err != nil {
		return nil
	}
	fd := -1
	if err := raw.Control(func(u uintptr) { fd = int(u) }); err != nil || fd < 0 {
		return nil
	}
	return &direct{file: f, fd: fd, nfd: openNonblocking(fd), kind: kindPipe}
}

// close closes the private descriptor of a pipe.
func (d *direct) close() {
	if d.kind == kindPipe && d.nfd >= 0 {
		_ = syscall.Close(d.nfd)
		d.nfd = -1
	}
}

// writeDirect writes p to the output when it does not block.
func (d *direct) writeDirect(p []byte) (bool, int, error) {
	switch d.kind {
	case kindRegular:
		n, err := d.file.Write(p)
		return true, n, err
	case kindPipe:
		if len(p) > pipeWriteLimit {
			return false, 0, nil
		}
		fd := d.nfd
		if fd < 0 {
			if !pollWritable(d.fd) {
				return false, 0, nil
			}
			fd = d.fd
		}
		for {
			n, err := syscall.Write(fd, p)
			if err == syscall.EINTR {
				continue
			}
			if err == syscall.EAGAIN || err == syscall.EWOULDBLOCK {
				return false, 0, nil
			}
			return true, n, err
		}
	}
	return false, 0, nil
}
