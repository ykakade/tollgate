package redact

import (
	"regexp"
	"strings"
)

// spanRule describes a safe over-estimate for one built-in expression.
// allowed maps each allowed byte to a nonzero tag with its byte class bits.
// need is the set of byte class bits that a run must contain. trigger is a
// byte that every match contains, or 0. ok is a further cheap test of the
// run when it is not nil.
type spanRule struct {
	allowed [256]uint8
	need    uint8
	trigger byte
	// digitsOnlyMax, if not 0, rejects a run longer than this with only
	// digit bytes.
	digitsOnlyMax int
	ok            func(string) bool
}

const (
	spanOther uint8 = 1 << iota
	spanAt
	spanDot
	spanDash
	spanDigit
	spanNonDigit
)

const wordBytes = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz_"

func spanTag(c byte) uint8 {
	if c >= '0' && c <= '9' {
		return spanOther | spanDigit
	}
	tag := spanOther | spanNonDigit
	switch c {
	case '@':
		tag |= spanAt
	case '.':
		tag |= spanDot
	case '-':
		tag |= spanDash
	}
	return tag
}

func spanBytes(extra string) [256]uint8 {
	var set [256]uint8
	for i := 0; i < len(wordBytes); i++ {
		set[wordBytes[i]] = spanTag(wordBytes[i])
	}
	for i := 0; i < len(extra); i++ {
		set[extra[i]] = spanTag(extra[i])
	}
	return set
}

// spanRules maps each built-in kind to a safe over-estimate of its match
// spans. Every match of the expression has bytes only from the allowed set,
// so a maximal run of allowed bytes always contains the whole match. Every
// set also includes all ASCII word bytes, so \b has the same result at the
// ends of the run: the byte outside a run is not an ASCII word byte. Go
// regular expressions use only ASCII word bytes for \b, so a non-ASCII byte
// or invalid UTF-8 byte is not a word byte; it breaks a run. The need bits,
// digitsOnlyMax, and ok checks only reject runs that cannot contain a match.
// trigger, if not 0, is a byte that every match contains; it lets the
// scanner jump to runs that can pass the condition.
//
// digitsOnlyMax rejects a run of only digits that is longer than 19. A card
// match has at most 19 digits and needs an ASCII word boundary after its
// last digit, so it cannot occur in such a run.
var spanRules = map[string]*spanRule{
	KindEmail: {
		allowed: spanBytes(".%+@-"),
		need:    spanAt | spanDot,
		trigger: '@',
		ok:      hasEmailTail,
	},
	KindIPv4: {
		allowed: spanBytes("."),
		need:    spanDot | spanDigit,
		trigger: '.',
	},
	KindUSSSN: {
		allowed: spanBytes("-"),
		need:    spanDash | spanDigit,
		trigger: '-',
		ok:      hasThreeDigits,
	},
	KindCreditCard: {
		allowed:       spanBytes(" -"),
		need:          spanDigit,
		digitsOnlyMax: 19,
		ok:            hasCardRun,
	},
}

func isASCIILetter(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
}

// hasEmailTail reports whether run has an '@' with a later dot and two
// ASCII letters after it. Every email match has this shape, so a false
// result is safe.
func hasEmailTail(run string) bool {
	seenAt := false
	for i := 0; i < len(run); i++ {
		c := run[i]
		if c == '@' {
			seenAt = true
			continue
		}
		if seenAt && c == '.' && i+2 < len(run) &&
			isASCIILetter(run[i+1]) && isASCIILetter(run[i+2]) {
			return true
		}
	}
	return false
}

// hasThreeDigits reports whether run has three adjacent digits. Every US
// SSN match has this shape, so a false result is safe.
func hasThreeDigits(run string) bool {
	runDigits := 0
	for i := 0; i < len(run); i++ {
		if run[i] >= '0' && run[i] <= '9' {
			runDigits++
			if runDigits >= 3 {
				return true
			}
			continue
		}
		runDigits = 0
	}
	return false
}

// hasCardRun reports whether run has 13 digits with zero or one space or
// hyphen between adjacent digits. Every credit card match has this shape,
// so a false result is safe. Letters and double separators break the chain,
// which rejects prose that has many digits and spaces but no card.
func hasCardRun(run string) bool {
	chain := 0
	for i := 0; i < len(run); i++ {
		c := run[i]
		if c >= '0' && c <= '9' {
			chain++
			if chain >= 13 {
				return true
			}
			continue
		}
		if (c == ' ' || c == '-') && chain > 0 && i+1 < len(run) && run[i+1] >= '0' && run[i+1] <= '9' {
			continue
		}
		chain = 0
	}
	return false
}

// appendSpanMatches adds the matches of re in run to out. offset is the
// position of run in the original string.
func appendSpanMatches(out [][]int, re *regexp.Regexp, run string, offset int) [][]int {
	locs := re.FindAllStringIndex(run, -1)
	if len(locs) == 0 {
		return out
	}
	if offset != 0 {
		for _, loc := range locs {
			loc[0] += offset
			loc[1] += offset
		}
	}
	if out == nil {
		return locs
	}
	return append(out, locs...)
}

// findSpans returns the matches of re in s. It finds each maximal run of
// rule.allowed bytes that can contain a match and passes that run to re. A
// trigger byte lets the scanner jump to runs that can satisfy the condition.
func findSpans(re *regexp.Regexp, rule *spanRule, s string) [][]int {
	var out [][]int
	allowed := &rule.allowed
	if rule.trigger != 0 {
		for pos := 0; pos < len(s); {
			rel := strings.IndexByte(s[pos:], rule.trigger)
			if rel < 0 {
				break
			}
			hit := pos + rel
			if allowed[s[hit]] == 0 {
				pos = hit + 1
				continue
			}
			start := hit
			bits := allowed[s[hit]]
			for start > 0 && allowed[s[start-1]] != 0 {
				start--
				bits |= allowed[s[start]]
			}
			end := hit + 1
			for end+4 <= len(s) {
				t0 := allowed[s[end]]
				t1 := allowed[s[end+1]]
				t2 := allowed[s[end+2]]
				t3 := allowed[s[end+3]]
				if t0 == 0 || t1 == 0 || t2 == 0 || t3 == 0 {
					break
				}
				bits |= t0 | t1 | t2 | t3
				end += 4
			}
			for end < len(s) {
				tag := allowed[s[end]]
				if tag == 0 {
					break
				}
				bits |= tag
				end++
			}
			pos = end
			if bits&rule.need != rule.need {
				continue
			}
			run := s[start:end]
			if rule.ok != nil && !rule.ok(run) {
				continue
			}
			out = appendSpanMatches(out, re, run, start)
		}
		return out
	}
	for i := 0; i < len(s); {
		tag := allowed[s[i]]
		if tag == 0 {
			i++
			continue
		}
		start := i
		var bits uint8
		for i+4 <= len(s) {
			t0 := allowed[s[i]]
			t1 := allowed[s[i+1]]
			t2 := allowed[s[i+2]]
			t3 := allowed[s[i+3]]
			if t0 == 0 || t1 == 0 || t2 == 0 || t3 == 0 {
				break
			}
			bits |= t0 | t1 | t2 | t3
			i += 4
		}
		for i < len(s) {
			tag = allowed[s[i]]
			if tag == 0 {
				break
			}
			bits |= tag
			i++
		}
		if bits&rule.need != rule.need {
			continue
		}
		run := s[start:i]
		if rule.digitsOnlyMax > 0 && len(run) > rule.digitsOnlyMax && bits&spanNonDigit == 0 {
			continue
		}
		if rule.ok != nil && !rule.ok(run) {
			continue
		}
		out = appendSpanMatches(out, re, run, start)
	}
	return out
}
