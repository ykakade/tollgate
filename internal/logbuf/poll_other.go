//go:build unix && !darwin && !(linux && (amd64 || arm64))

package logbuf

// pipeWriteLimit is zero when this platform has no safe pipe readiness check.
const pipeWriteLimit = 0

// openNonblocking is not available on this platform.
func openNonblocking(int) int { return -1 }

// pollWritable reports false when this platform has no safe pipe readiness
// check.
func pollWritable(int) bool { return false }
