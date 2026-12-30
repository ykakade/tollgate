//go:build !unix && !windows

package logbuf

import "io"

// newDirect returns nil because this platform uses only the buffer.
func newDirect(io.Writer) directWriter { return nil }
