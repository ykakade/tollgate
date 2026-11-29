package runaway

import (
	"regexp"
	"strconv"
)

// The OpenAI APIs have no flag for a failed tool result, so Failed guesses
// a failure from the text of the result (ADR 0040).

// failScanBytes is the part of a long result that Failed reads: this many
// bytes at the start and this many at the end. Errors are usually at one of
// the two ends, and the limit bounds the time of a scan.
const failScanBytes = 64 << 10

var (
	// exitCode finds a reported exit code, for example "Exit code: 1",
	// "exit status 2", "exited with code 1", "returncode=1" or
	// "exit_code": 1 in JSON. The first match decides.
	exitCode = regexp.MustCompile(`(?i)\b(?:exit(?:ed)?(?:[ _-]?(?:code|status)| with (?:code|status))|return[ _-]?code)"?\s*[:=]?\s*(-?\d+)`)
	// errorText finds the error output of common tools and runtimes.
	errorText = regexp.MustCompile(
		// "error: ...", "fatal: ...", "panic: ...", "error[E0425]: ...",
		// also after a file position such as "main.c:3:1: ".
		`(?im)^\s*(?:\S+:\d+(?::\d+)?:\s*)?(?:fatal error|error|fatal|panic)(?:\[[^\]\n]*\])?:` +
			// TypeScript: "src/a.ts(3,5): error TS2322: ...".
			`|\berror TS\d+` +
			// Python, Java and JavaScript errors: "NameError: ...",
			// "java.lang.IllegalStateException: ...".
			`|(?m)^\s*(?:[\w$]+\.)*[\w$]*(?:Error|Exception)\b:` +
			`|Traceback \(most recent call last\)` +
			// Go tests and pytest.
			`|(?m)^(?:--- )?FAIL\b|(?m)^\s*FAILED\b` +
			// make: "make: *** [all] Error 2".
			`|\*\*\* \[[^\]\n]*\] Error \d+` +
			`|npm ERR!|command not found|No such file or directory|Permission denied` +
			// JSON results: a non-empty "error", or a false "success" or
			// "ok".
			`|"error"\s*:\s*(?:"[^"]|\{\s*"|\[\s*[^\]\s])|"is_error"\s*:\s*true|"(?:success|ok)"\s*:\s*false`)
)

// Failed reports whether the text of a tool result shows a failure. A
// reported exit code decides: a code other than 0 is a failure, and 0 is a
// success. Without an exit code, error output counts as a failure, for
// example "error: ...", "--- FAIL", a Python traceback or a JSON "error"
// member.
func Failed(text []byte) bool {
	for _, part := range scanParts(text) {
		if m := exitCode.FindSubmatch(part); m != nil {
			n, err := strconv.Atoi(string(m[1]))
			return err != nil || n != 0
		}
	}
	for _, part := range scanParts(text) {
		if errorText.Match(part) {
			return true
		}
	}
	return false
}

// scanParts returns the parts of text that Failed reads.
func scanParts(text []byte) [][]byte {
	if len(text) <= 2*failScanBytes {
		return [][]byte{text}
	}
	return [][]byte{text[:failScanBytes], text[len(text)-failScanBytes:]}
}

// volatile holds the values that change between two runs of the same tool
// use with the same result, and their replacements.
var volatile = []struct {
	re   *regexp.Regexp
	with []byte
}{
	// Dates and times: "2026-11-29", "2026-11-29T15:04:05.123Z", "15:04:05".
	{regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}(?:[T ]\d{2}:\d{2}(?::\d{2})?(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?)?`), []byte("<time>")},
	{regexp.MustCompile(`\b\d{1,2}:\d{2}:\d{2}(?:[.,]\d+)?\b`), []byte("<time>")},
	// Durations: "0.012s", "350ms", "1m30s", "2.5 seconds".
	{regexp.MustCompile(`\b(?:\d+(?:\.\d+)?(?:ns|µs|us|ms|s|m|h))+\b`), []byte("<dur>")},
	{regexp.MustCompile(`(?i)\b\d+(?:\.\d+)? ?(?:milliseconds?|seconds?|secs?|minutes?|mins?|hours?)\b`), []byte("<dur>")},
	// JSON durations: "duration_seconds": 1.2.
	{regexp.MustCompile(`("(?:duration|elapsed|wall_time|took)[a-z_]*"\s*:\s*)\d+(?:\.\d+)?`), []byte("${1}0")},
	// Addresses and process IDs.
	{regexp.MustCompile(`\b0x[0-9a-fA-F]+\b`), []byte("0x0")},
	{regexp.MustCompile(`(?i)\b(pid[ :=#]*)\d+`), []byte("${1}0")},
}

// maskVolatile returns b with durations, times, dates, addresses and
// process IDs replaced. Other numbers, such as a progress percentage or a
// count of failed tests, stay, so that a changed number makes two results
// different.
func maskVolatile(b []byte) []byte {
	for _, v := range volatile {
		b = v.re.ReplaceAll(b, v.with)
	}
	return b
}
