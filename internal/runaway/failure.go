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

const (
	// The exit code pattern, for example "Exit code: 1", "exit status 2",
	// "exited with code 1", "returncode=1" or "exit_code": 1 in JSON. The
	// first match decides.
	exitCodePattern = `(?i)\b(?:exit(?:ed)?(?:[ _-]?(?:code|status)| with (?:code|status))|return[ _-]?code)"?\s*[:=]?\s*(-?\d+)`
	// The pattern of common error output. The (?im) flag at the start
	// applies to all alternatives.
	errorTextPattern = "" +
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
		`|"error"\s*:\s*(?:"[^"]|\{\s*"|\[\s*[^\]\s])|"is_error"\s*:\s*true|"(?:success|ok)"\s*:\s*false`
)

var (
	exitCodeStart  = regexp.MustCompile(`^(?:` + exitCodePattern + `)`)
	exitCodeAfter  = regexp.MustCompile(`^(?s:.)(?:` + exitCodePattern + `)`)
	errorTextStart = regexp.MustCompile(`^(?:` + errorTextPattern + `)`)
	errorTextAfter = regexp.MustCompile(`^(?s:.)(?:` + errorTextPattern + `)`)
)

// Failed reports whether the text of a tool result shows a failure. A
// reported exit code decides: a code other than 0 is a failure, and 0 is a
// success. Without an exit code, error output counts as a failure, for
// example "error: ...", "--- FAIL", a Python traceback or a JSON "error"
// member.
func Failed(text []byte) bool {
	for _, part := range scanParts(text) {
		if m, ok := findExitCode(part); ok {
			n, err := strconv.Atoi(string(m))
			return err != nil || n != 0
		}
	}
	for _, part := range scanParts(text) {
		if hasErrorText(part) {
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

// findExitCode returns the digits of the first exit code in b.
func findExitCode(b []byte) ([]byte, bool) {
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case 'e', 'E':
			if end := matchFoldAt(b, i, "exit"); end >= 0 && exitContinuation(b, end) {
				if m := exitCodeAt(b, i); m != nil {
					return m, true
				}
			}
		case 'r', 'R':
			if end := matchFoldAt(b, i, "return"); end >= 0 && returnContinuation(b, end) {
				if m := exitCodeAt(b, i); m != nil {
					return m, true
				}
			}
		}
	}
	return nil, false
}

// exitCodeAt returns the digits of an exit code match at i, or nil.
func exitCodeAt(b []byte, i int) []byte {
	if i == 0 {
		loc := exitCodeStart.FindSubmatchIndex(b)
		if loc == nil {
			return nil
		}
		return b[loc[2]:loc[3]]
	}
	base := i - 1
	loc := exitCodeAfter.FindSubmatchIndex(b[base:])
	if loc == nil {
		return nil
	}
	return b[base+loc[2] : base+loc[3]]
}

// exitContinuation reports whether the text after "exit" can continue the
// exit code pattern.
func exitContinuation(b []byte, p int) bool {
	if p+2 <= len(b) && isFoldByte(b[p], 'e') && isFoldByte(b[p+1], 'd') {
		p += 2
	}
	q := p
	if q < len(b) && (b[q] == ' ' || b[q] == '_' || b[q] == '-') {
		q++
	}
	if hasFoldPrefix(b, q, "code") || hasFoldPrefix(b, q, "status") {
		return true
	}
	if hasFoldPrefix(b, p, " with ") {
		q = p + len(" with ")
		return hasFoldPrefix(b, q, "code") || hasFoldPrefix(b, q, "status")
	}
	return false
}

// returnContinuation reports whether the text after "return" can continue
// the exit code pattern.
func returnContinuation(b []byte, p int) bool {
	q := p
	if q < len(b) && (b[q] == ' ' || b[q] == '_' || b[q] == '-') {
		q++
	}
	return hasFoldPrefix(b, q, "code")
}

// hasErrorText reports whether the error output pattern matches b.
func hasErrorText(b []byte) bool {
	lineStart := 0
	lastLine := -1
	testLine := func() bool {
		if lineStart == lastLine {
			return false
		}
		lastLine = lineStart
		return errorTextAt(b, lineStart)
	}
	for i := 0; i < len(b); i++ {
		c := b[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		switch c {
		case 'e':
			if hasFoldPrefix(b, i, "error") {
				if testLine() {
					return true
				}
				if i != lineStart && errorTSFollows(b, i+len("error")) && errorTextAt(b, i) {
					return true
				}
			}
			if hasFoldPrefix(b, i, "exception") && testLine() {
				return true
			}
		case 'f':
			if (hasFoldPrefix(b, i, "fatal") || hasFoldPrefix(b, i, "fail")) && testLine() {
				return true
			}
		case 'p':
			if hasFoldPrefix(b, i, "panic") && testLine() {
				return true
			}
			if hasFoldPrefix(b, i, "permission denied") && errorTextAt(b, i) {
				return true
			}
		case 'n':
			if (hasFoldPrefix(b, i, "no such file or directory") || hasFoldPrefix(b, i, "npm err!")) && errorTextAt(b, i) {
				return true
			}
		case 'c':
			if hasFoldPrefix(b, i, "command not found") && errorTextAt(b, i) {
				return true
			}
		case 't':
			if hasFoldPrefix(b, i, "traceback") && errorTextAt(b, i) {
				return true
			}
		case '"':
			if (hasFoldPrefix(b, i, `"error"`) || hasFoldPrefix(b, i, `"is_error"`) ||
				hasFoldPrefix(b, i, `"success"`) || hasFoldPrefix(b, i, `"ok"`)) && errorTextAt(b, i) {
				return true
			}
		case '*':
			if i+len("*** [") <= len(b) && string(b[i:i+len("*** [")]) == "*** [" && errorTextAt(b, i) {
				return true
			}
		}
		if b[i] == '\n' {
			lineStart = i + 1
		}
	}
	return false
}

// errorTSFollows reports whether the text after "error" can continue the
// pattern "\berror TS\d+".
func errorTSFollows(b []byte, p int) bool {
	if p >= len(b) || b[p] != ' ' {
		return false
	}
	q := matchFoldAt(b, p+1, "ts")
	return q >= 0 && q < len(b) && isDigit(b[q])
}

// errorTextAt reports whether the error output pattern matches at i of b.
func errorTextAt(b []byte, i int) bool {
	if i == 0 {
		return errorTextStart.Match(b)
	}
	return errorTextAfter.Match(b[i-1:])
}

// matchFoldAt matches lit, which is lowercase ASCII, at pos of b with
// Unicode simple case folding for ASCII letters. It returns the index
// after the match, or -1.
func matchFoldAt(b []byte, pos int, lit string) int {
	p := pos
	for j := 0; j < len(lit); j++ {
		if p >= len(b) {
			return -1
		}
		c := lit[j]
		if c >= 'a' && c <= 'z' {
			bc := b[p]
			if bc == c || bc == c-32 {
				p++
				continue
			}
			if c == 's' && bc == 0xC5 && p+1 < len(b) && b[p+1] == 0xBF {
				p += 2
				continue
			}
			if c == 'k' && bc == 0xE2 && p+2 < len(b) && b[p+1] == 0x84 && b[p+2] == 0xAA {
				p += 3
				continue
			}
			return -1
		}
		if b[p] != c {
			return -1
		}
		p++
	}
	return p
}

// hasFoldPrefix reports whether lit matches at pos of b.
func hasFoldPrefix(b []byte, pos int, lit string) bool {
	return matchFoldAt(b, pos, lit) >= 0
}

// isFoldByte reports whether c is an ASCII letter equal to lower under
// simple case folding.
func isFoldByte(c, lower byte) bool {
	return c == lower || c == lower-32
}

// isDigit reports whether c is an ASCII digit.
func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

// isWordByte reports whether c is an ASCII word character, as for \b.
func isWordByte(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_'
}

// isRegexSpace reports whether c is ASCII whitespace, as for \s.
func isRegexSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\f' || c == '\r'
}

// maskVolatile returns b with durations, times, dates, addresses and
// process IDs replaced. Other numbers, such as a progress percentage or a
// count of failed tests, stay, so that a changed number makes two results
// different.
func maskVolatile(b []byte) []byte {
	for _, rule := range volatileRules {
		b = replaceMatches(b, rule.match, rule.with)
	}
	return b
}

type maskRule struct {
	match func(b []byte, i int) (keepTo, end int)
	with  string
}

// volatileRules is the order of the masking rules. Each rule sees the output
// of the rules before it.
var volatileRules = []maskRule{
	{matchDate, "<time>"},
	{matchTime, "<time>"},
	{matchCompactDuration, "<dur>"},
	{matchWordDuration, "<dur>"},
	{matchJSONDuration, "0"},
	{matchHex, "0x0"},
	{matchPID, "0"},
}

// replaceMatches calls match at each position of b and replaces each match
// with the bytes from the start of the match to keepTo, followed by with.
// It returns b with no copy if nothing matches.
func replaceMatches(b []byte, match func(b []byte, i int) (keepTo, end int), with string) []byte {
	var out []byte
	copied := 0
	for i := 0; i < len(b); {
		keepTo, end := match(b, i)
		if end <= i {
			i++
			continue
		}
		if out == nil {
			out = make([]byte, 0, len(b)+len(with))
		}
		out = append(out, b[copied:i]...)
		out = append(out, b[i:keepTo]...)
		out = append(out, with...)
		copied = end
		i = end
	}
	if out == nil {
		return b
	}
	return append(out, b[copied:]...)
}

// matchDate matches the regexp
// `\b\d{4}-\d{2}-\d{2}(?:[T ]\d{2}:\d{2}(?::\d{2})?(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?)?`.
func matchDate(b []byte, i int) (int, int) {
	if !isDigit(b[i]) || (i > 0 && isWordByte(b[i-1])) {
		return 0, 0
	}
	end := parseDate(b, i)
	if end < 0 {
		return 0, 0
	}
	return i, end
}

// parseDate matches the date pattern at i of b and returns the end.
func parseDate(b []byte, i int) int {
	if i+10 > len(b) || b[i+4] != '-' || b[i+7] != '-' {
		return -1
	}
	for _, p := range []int{i, i + 1, i + 2, i + 3, i + 5, i + 6, i + 8, i + 9} {
		if !isDigit(b[p]) {
			return -1
		}
	}
	end := i + 10
	if end >= len(b) || (b[end] != 'T' && b[end] != ' ') {
		return end
	}
	p := end + 1
	if p+5 > len(b) || !isDigit(b[p]) || !isDigit(b[p+1]) || b[p+2] != ':' ||
		!isDigit(b[p+3]) || !isDigit(b[p+4]) {
		return end
	}
	end = p + 5
	if end+3 <= len(b) && b[end] == ':' && isDigit(b[end+1]) && isDigit(b[end+2]) {
		end += 3
	}
	if end < len(b) && (b[end] == '.' || b[end] == ',') {
		q := end + 1
		if q < len(b) && isDigit(b[q]) {
			q++
			for q < len(b) && isDigit(b[q]) {
				q++
			}
			end = q
		}
	}
	if end < len(b) {
		switch b[end] {
		case 'Z':
			end++
		case '+', '-':
			q := end + 1
			if q+2 <= len(b) && isDigit(b[q]) && isDigit(b[q+1]) {
				q += 2
				if q+3 <= len(b) && b[q] == ':' && isDigit(b[q+1]) && isDigit(b[q+2]) {
					end = q + 3
				} else if q+2 <= len(b) && isDigit(b[q]) && isDigit(b[q+1]) {
					end = q + 2
				}
			}
		}
	}
	return end
}

// matchTime matches the regexp
// `\b\d{1,2}:\d{2}:\d{2}(?:[.,]\d+)?\b`.
func matchTime(b []byte, i int) (int, int) {
	if !isDigit(b[i]) || (i > 0 && isWordByte(b[i-1])) {
		return 0, 0
	}
	end := parseTime(b, i)
	if end < 0 {
		return 0, 0
	}
	return i, end
}

// parseTime matches the clock time pattern at i of b and returns the end.
func parseTime(b []byte, i int) int {
	p := i + 1
	switch {
	case p < len(b) && isDigit(b[p]):
		// The hour has two digits.
		if p+1 >= len(b) || b[p+1] != ':' {
			return -1
		}
		p += 2
	case p < len(b) && b[p] == ':':
		p++
	default:
		return -1
	}
	if p+5 > len(b) || !isDigit(b[p]) || !isDigit(b[p+1]) || b[p+2] != ':' ||
		!isDigit(b[p+3]) || !isDigit(b[p+4]) {
		return -1
	}
	baseEnd := p + 5
	end := baseEnd
	if end < len(b) && (b[end] == '.' || b[end] == ',') {
		q := end + 1
		if q < len(b) && isDigit(b[q]) {
			q++
			for q < len(b) && isDigit(b[q]) {
				q++
			}
			if q == len(b) || !isWordByte(b[q]) {
				return q
			}
			// The optional fraction backtracks to the seconds.
			return baseEnd
		}
	}
	if baseEnd < len(b) && isWordByte(b[baseEnd]) {
		return -1
	}
	return baseEnd
}

// matchCompactDuration matches the regexp
// `\b(?:\d+(?:\.\d+)?(?:ns|µs|us|ms|s|m|h))+\b`.
func matchCompactDuration(b []byte, i int) (int, int) {
	if !isDigit(b[i]) || (i > 0 && isWordByte(b[i-1])) {
		return 0, 0
	}
	end := parseCompactDuration(b, i)
	if end < 0 {
		return 0, 0
	}
	return i, end
}

// parseCompactDuration matches the compact duration pattern at i of b and
// returns the end.
func parseCompactDuration(b []byte, i int) int {
	p := i
	last := -1
	for {
		q := digitsWithFraction(b, p)
		if q < 0 {
			break
		}
		u := compactUnitEnd(b, q)
		if u < 0 {
			break
		}
		last = u
		p = u
	}
	if last < 0 {
		return -1
	}
	if last < len(b) && isWordByte(b[last]) {
		return -1
	}
	return last
}

// compactUnitEnd matches a compact duration unit at q of b and returns the
// end, or -1.
func compactUnitEnd(b []byte, q int) int {
	if q >= len(b) {
		return -1
	}
	switch b[q] {
	case 'n', 'u':
		if q+1 < len(b) && b[q+1] == 's' {
			return q + 2
		}
	case 'm':
		if q+1 < len(b) && b[q+1] == 's' {
			return q + 2
		}
		return q + 1
	case 's', 'h':
		return q + 1
	case 0xC2:
		if q+2 < len(b) && b[q+1] == 0xB5 && b[q+2] == 's' {
			return q + 3
		}
	}
	return -1
}

// matchWordDuration matches the regexp
// `(?i)\b\d+(?:\.\d+)? ?(?:milliseconds?|seconds?|secs?|minutes?|mins?|hours?)\b`.
func matchWordDuration(b []byte, i int) (int, int) {
	if !isDigit(b[i]) || (i > 0 && isWordByte(b[i-1])) {
		return 0, 0
	}
	end := parseWordDuration(b, i)
	if end < 0 {
		return 0, 0
	}
	return i, end
}

// wordDurationUnits are the unit words of the word duration pattern, in
// the order of the pattern.
var wordDurationUnits = []string{"millisecond", "second", "sec", "minute", "min", "hour"}

// parseWordDuration matches the word duration pattern at i of b and
// returns the end.
func parseWordDuration(b []byte, i int) int {
	p := digitsWithFraction(b, i)
	if p < 0 {
		return -1
	}
	if p < len(b) && b[p] == ' ' {
		p++
	}
	for _, unit := range wordDurationUnits {
		base := matchFoldAt(b, p, unit)
		if base < 0 {
			continue
		}
		end, lastWord := base, true
		if base < len(b) {
			if b[base] == 's' || b[base] == 'S' {
				end = base + 1
			} else if b[base] == 0xC5 && base+1 < len(b) && b[base+1] == 0xBF {
				end, lastWord = base+2, false
			}
		}
		if wordBoundaryAfter(b, end, lastWord) {
			return end
		}
		// The optional "s" backtracks if the boundary after it fails.
		if end != base && wordBoundaryAfter(b, base, true) {
			return base
		}
	}
	return -1
}

// wordBoundaryAfter reports whether \b matches at pos after a match whose
// last rune is an ASCII word character if lastWord is true, and a
// non-ASCII non-word rune otherwise.
func wordBoundaryAfter(b []byte, pos int, lastWord bool) bool {
	if lastWord {
		return pos == len(b) || !isWordByte(b[pos])
	}
	return pos < len(b) && isWordByte(b[pos])
}

// matchJSONDuration matches the regexp
// `("(?:duration|elapsed|wall_time|took)[a-z_]*"\s*:\s*)\d+(?:\.\d+)?`
// and replaces the number after group 1 with 0.
func matchJSONDuration(b []byte, i int) (int, int) {
	if b[i] != '"' {
		return 0, 0
	}
	numStart, end, ok := parseJSONDuration(b, i)
	if !ok {
		return 0, 0
	}
	return numStart, end
}

// parseJSONDuration matches the JSON duration pattern at i of b and
// returns the start of the number, the end of the match and true.
func parseJSONDuration(b []byte, i int) (int, int, bool) {
	p := i + 1
	matched := false
	for _, key := range []string{"duration", "elapsed", "wall_time", "took"} {
		if len(b)-p >= len(key) && string(b[p:p+len(key)]) == key {
			p += len(key)
			matched = true
			break
		}
	}
	if !matched {
		return 0, 0, false
	}
	for p < len(b) && (b[p] == '_' || b[p] >= 'a' && b[p] <= 'z') {
		p++
	}
	if p >= len(b) || b[p] != '"' {
		return 0, 0, false
	}
	p++
	for p < len(b) && isRegexSpace(b[p]) {
		p++
	}
	if p >= len(b) || b[p] != ':' {
		return 0, 0, false
	}
	p++
	for p < len(b) && isRegexSpace(b[p]) {
		p++
	}
	if p >= len(b) || !isDigit(b[p]) {
		return 0, 0, false
	}
	numStart := p
	p = digitsWithFraction(b, p)
	if p < 0 {
		return 0, 0, false
	}
	return numStart, p, true
}

// matchHex matches the regexp `\b0x[0-9a-fA-F]+\b`.
func matchHex(b []byte, i int) (int, int) {
	if b[i] != '0' || (i > 0 && isWordByte(b[i-1])) || i+1 >= len(b) || b[i+1] != 'x' {
		return 0, 0
	}
	p := i + 2
	for p < len(b) && isHexDigit(b[p]) {
		p++
	}
	if p == i+2 || (p < len(b) && isWordByte(b[p])) {
		return 0, 0
	}
	return i, p
}

// isHexDigit reports whether c is an ASCII hexadecimal digit.
func isHexDigit(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

// matchPID matches the regexp `(?i)\b(pid[ :=#]*)\d+` and replaces the
// number after group 1 with 0.
func matchPID(b []byte, i int) (int, int) {
	if (b[i] != 'p' && b[i] != 'P') || (i > 0 && isWordByte(b[i-1])) {
		return 0, 0
	}
	end := matchFoldAt(b, i, "pid")
	if end < 0 {
		return 0, 0
	}
	p := end
	for p < len(b) && (b[p] == ' ' || b[p] == ':' || b[p] == '=' || b[p] == '#') {
		p++
	}
	if p >= len(b) || !isDigit(b[p]) {
		return 0, 0
	}
	numStart := p
	for p < len(b) && isDigit(b[p]) {
		p++
	}
	return numStart, p
}

// digitsWithFraction matches `\d+(?:\.\d+)?` at i of b and returns the
// end, or -1 if there is no digit at i.
func digitsWithFraction(b []byte, i int) int {
	if i >= len(b) || !isDigit(b[i]) {
		return -1
	}
	p := i + 1
	for p < len(b) && isDigit(b[p]) {
		p++
	}
	if p+1 < len(b) && b[p] == '.' && isDigit(b[p+1]) {
		p += 2
		for p < len(b) && isDigit(b[p]) {
			p++
		}
	}
	return p
}
