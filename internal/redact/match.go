package redact

import "strings"

// The functions in this file find the same matches as the built-in regular
// expressions, in linear time. Each function appends the start and end
// offsets of each non-overlapping match in s to dst and returns the new
// slice.

func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

func isLetter(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
}

// isWord reports whether c is an ASCII word character. The \b assertion of
// Go regular expressions uses this set.
func isWord(c byte) bool {
	return isLetter(c) || isDigit(c) || c == '_'
}

// wordBoundary reports whether a word boundary is at offset i of s.
func wordBoundary(s string, i int) bool {
	before := i > 0 && isWord(s[i-1])
	after := i < len(s) && isWord(s[i])
	return before != after
}

// findCreditCard matches \b\d(?:[ -]?\d){12,18}\b.
func findCreditCard(s string, dst []int) []int {
	for i := 0; i < len(s); {
		if !isDigit(s[i]) || (i > 0 && isWord(s[i-1])) {
			i++
			continue
		}
		end := matchCreditCard(s, i)
		if end == 0 {
			i++
			continue
		}
		dst = append(dst, i, end)
		i = end
	}
	return dst
}

// matchCreditCard returns the end of the greedily matched card number at
// start, or 0 if there is no match. The regex has at most 19 digits, so this
// work is bounded.
func matchCreditCard(s string, start int) int {
	var ends [20]int
	count := 1
	pos := start + 1
	ends[1] = pos
	for count < 19 {
		next := pos
		if next < len(s) && (s[next] == ' ' || s[next] == '-') {
			next++
		}
		if next >= len(s) || !isDigit(s[next]) {
			break
		}
		count++
		pos = next + 1
		ends[count] = pos
	}
	for k := count; k >= 13; k-- {
		if wordBoundary(s, ends[k]) {
			return ends[k]
		}
	}
	return 0
}

// findEmail matches
// [A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}.
func findEmail(s string, dst []int) []int {
	start := 0
	at := 0
	for at < len(s) {
		rel := strings.IndexByte(s[at:], '@')
		if rel < 0 {
			break
		}
		a := at + rel
		at = a + 1
		if a <= start || !isEmailLocal(s[a-1]) {
			continue
		}
		p := a - 1
		for p > start && isEmailLocal(s[p-1]) {
			p--
		}
		end, ok := emailDomainEnd(s, a+1)
		if !ok {
			continue
		}
		dst = append(dst, p, end)
		start = end
		if at < end {
			at = end
		}
	}
	return dst
}

func isEmailLocal(c byte) bool {
	return isLetter(c) || isDigit(c) || c == '.' || c == '_' || c == '%' || c == '+' || c == '-'
}

func isEmailDomain(c byte) bool {
	return isLetter(c) || isDigit(c) || c == '-'
}

// emailDomainEnd returns the end of the domain match that starts at start.
// The repeated label group is greedy, so it uses the last dot that has at
// least two letters after it.
func emailDomainEnd(s string, start int) (int, bool) {
	if start >= len(s) || !isEmailDomain(s[start]) {
		return 0, false
	}
	i := start + 1
	for i < len(s) && isEmailDomain(s[i]) {
		i++
	}
	best := -1
	for i < len(s) && s[i] == '.' {
		d := i
		if d+2 < len(s) && isLetter(s[d+1]) && isLetter(s[d+2]) {
			j := d + 1
			for j < len(s) && isLetter(s[j]) {
				j++
			}
			best = j
		}
		if d+1 >= len(s) || !isEmailDomain(s[d+1]) {
			break
		}
		i = d + 1
		for i < len(s) && isEmailDomain(s[i]) {
			i++
		}
	}
	if best < 0 {
		return 0, false
	}
	return best, true
}

// findIPv4 matches
// \b(?:(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)\.){3}(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)\b.
func findIPv4(s string, dst []int) []int {
	start := 0
	at := 0
	for at < len(s) {
		rel := strings.IndexByte(s[at:], '.')
		if rel < 0 {
			break
		}
		d := at + rel
		at = d + 1
		p := d
		for p > 0 && d-p < 3 && isDigit(s[p-1]) {
			p--
		}
		if d-p == 0 || p < start || (p > 0 && isDigit(s[p-1])) {
			continue
		}
		if p > 0 && isWord(s[p-1]) {
			continue
		}
		if !validOctet(s[p:d]) {
			continue
		}
		i := d + 1
		i, ok := parseOctetDot(s, i)
		if !ok {
			continue
		}
		i, ok = parseOctetDot(s, i)
		if !ok {
			continue
		}
		end, ok := parseLastOctet(s, i)
		if !ok {
			continue
		}
		dst = append(dst, p, end)
		start = end
		if at < end {
			at = end
		}
	}
	return dst
}

// validOctet reports whether the text is a decimal number from 0 to 255
// with no leading zero.
func validOctet(s string) bool {
	if len(s) == 0 || len(s) > 3 || (len(s) > 1 && s[0] == '0') {
		return false
	}
	v := 0
	for i := 0; i < len(s); i++ {
		if !isDigit(s[i]) {
			return false
		}
		v = v*10 + int(s[i]-'0')
	}
	return v <= 255
}

// parseOctetDot reads an octet and the dot that follows it.
func parseOctetDot(s string, i int) (int, bool) {
	start := i
	for i < len(s) && i-start < 3 && isDigit(s[i]) {
		i++
	}
	if i == start || i >= len(s) || s[i] != '.' || !validOctet(s[start:i]) {
		return 0, false
	}
	return i + 1, true
}

// parseLastOctet reads the last octet of an IPv4 address.
func parseLastOctet(s string, i int) (int, bool) {
	start := i
	for i < len(s) && i-start < 3 && isDigit(s[i]) {
		i++
	}
	if i == start || !validOctet(s[start:i]) {
		return 0, false
	}
	if i < len(s) && isWord(s[i]) {
		return 0, false
	}
	return i, true
}

// findUSSSN matches \b\d{3}-\d{2}-\d{4}\b.
func findUSSSN(s string, dst []int) []int {
	start := 0
	at := 0
	for at < len(s) {
		rel := strings.IndexByte(s[at:], '-')
		if rel < 0 {
			break
		}
		h := at + rel
		at = h + 1
		p := h - 3
		if p < start || p < 0 || h+7 >= len(s) {
			continue
		}
		if !wordBoundary(s, p) {
			continue
		}
		if !isDigit(s[p]) || !isDigit(s[p+1]) || !isDigit(s[p+2]) ||
			!isDigit(s[h+1]) || !isDigit(s[h+2]) || s[h+3] != '-' ||
			!isDigit(s[h+4]) || !isDigit(s[h+5]) || !isDigit(s[h+6]) || !isDigit(s[h+7]) {
			continue
		}
		end := h + 8
		if !wordBoundary(s, end) {
			continue
		}
		dst = append(dst, p, end)
		start = end
		if at < end {
			at = end
		}
	}
	return dst
}
