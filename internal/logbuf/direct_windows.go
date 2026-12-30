//go:build windows

package logbuf

import (
	"io"
	"os"
)

// direct writes lines to a regular file without buffer use.
type direct struct {
	file *os.File
}

// newDirect returns a direct writer for a regular file, or nil.
func newDirect(dst io.Writer) directWriter {
	f, ok := dst.(*os.File)
	if !ok || f == nil {
		return nil
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return nil
	}
	return &direct{file: f}
}

// writeDirect writes p to the regular file.
func (d *direct) writeDirect(p []byte) (bool, int, error) {
	n, err := d.file.Write(p)
	return true, n, err
}

// close does nothing because a regular file has no private descriptor.
func (d *direct) close() {}
