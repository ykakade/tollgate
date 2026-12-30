package redact

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// These values and functions are the reference implementation from before
// the built-in matchers were written. The tests compare the fast code with
// the regular expressions and the original maskText and Restore.
var referenceRegexes = map[string]*regexp.Regexp{
	KindCreditCard: regexp.MustCompile(`\b\d(?:[ -]?\d){12,18}\b`),
	KindEmail:      regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}`),
	KindIPv4:       regexp.MustCompile(`\b(?:(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)\.){3}(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)\b`),
	KindUSSSN:      regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`),
}

var referencePlaceholderRE = regexp.MustCompile(`^\[[A-Z][A-Z0-9_]*_[0-9]+\]$`)

type referenceDetector struct {
	name  string
	re    *regexp.Regexp
	check func(s string, loc []int) bool
}

var referenceBuiltins = map[string]referenceDetector{
	KindCreditCard: {
		name:  "CARD",
		re:    referenceRegexes[KindCreditCard],
		check: func(s string, loc []int) bool { return luhn(s[loc[0]:loc[1]]) },
	},
	KindEmail: {name: "EMAIL", re: referenceRegexes[KindEmail]},
	KindIPv4:  {name: "IP", re: referenceRegexes[KindIPv4], check: notDotted},
	KindUSSSN: {name: "SSN", re: referenceRegexes[KindUSSSN]},
}

func referenceDetectors(kinds []string, patterns []Pattern) []referenceDetector {
	var ds []referenceDetector
	for _, k := range kinds {
		ds = append(ds, referenceBuiltins[k])
	}
	for _, p := range patterns {
		ds = append(ds, referenceDetector{name: p.Name, re: regexp.MustCompile(p.Regex)})
	}
	return ds
}

func referenceIsPlaceholderText(s string, loc []int) bool {
	open := strings.LastIndexByte(s[:loc[0]], '[')
	if open < 0 || strings.IndexByte(s[open:loc[0]], ']') >= 0 {
		return false
	}
	end := strings.IndexByte(s[loc[1]:], ']')
	return end >= 0 && referencePlaceholderRE.MatchString(s[open:loc[1]+end+1])
}

func referenceMaskText(s string, m *Mapping, ds []referenceDetector) (string, bool) {
	changed := false
	for _, d := range ds {
		locs := d.re.FindAllStringIndex(s, -1)
		if len(locs) == 0 {
			continue
		}
		var b strings.Builder
		pos := 0
		for _, loc := range locs {
			v := s[loc[0]:loc[1]]
			if (d.check != nil && !d.check(s, loc)) || referenceIsPlaceholderText(s, loc) {
				continue
			}
			b.WriteString(s[pos:loc[0]])
			b.WriteString(m.placeholder(d.name, v))
			pos = loc[1]
		}
		if pos == 0 {
			continue
		}
		b.WriteString(s[pos:])
		s, changed = b.String(), true
	}
	return s, changed
}

// referenceRewriteStrings is the original rewriteStrings from before the
// unquote buffer was reused.
func referenceRewriteStrings(body []byte, f func(string) (string, bool)) ([]byte, error) {
	dec := jsontext.NewDecoder(bytes.NewBuffer(body))
	var out []byte
	pos := 0
	for {
		switch dec.PeekKind() {
		case 0:
			if _, err := dec.ReadToken(); err != nil && !errors.Is(err, io.EOF) {
				return nil, fmt.Errorf("read json: %w", err)
			}
			if out == nil {
				return body, nil
			}
			return append(out, body[pos:]...), nil
		case '"':
			v, err := dec.ReadValue()
			if err != nil {
				return nil, fmt.Errorf("read json: %w", err)
			}
			end := int(dec.InputOffset())
			start := end - len(v)
			text, err := jsontext.AppendUnquote(nil, v)
			if err != nil {
				return nil, fmt.Errorf("read json string: %w", err)
			}
			repl, changed := f(string(text))
			if !changed {
				continue
			}
			q, err := jsontext.AppendQuote(nil, repl)
			if err != nil {
				return nil, fmt.Errorf("quote json string: %w", err)
			}
			if out == nil {
				out = make([]byte, 0, len(body)+64)
			}
			out = append(append(out, body[pos:start]...), q...)
			pos = end
		default:
			if _, err := dec.ReadToken(); err != nil {
				return nil, fmt.Errorf("read json: %w", err)
			}
		}
	}
}

func referenceMask(body []byte, ds []referenceDetector) ([]byte, *Mapping, error) {
	m := &Mapping{byValue: make(map[string]string), values: make(map[string]string), counts: make(map[string]int)}
	out, err := referenceRewriteStrings(body, func(s string) (string, bool) {
		return referenceMaskText(s, m, ds)
	})
	if err != nil {
		return nil, nil, err
	}
	return out, m, nil
}

func referenceRestore(m *Mapping, s string) string {
	if m.Len() == 0 || !strings.Contains(s, "[") {
		return s
	}
	var b strings.Builder
	pos := 0
	for i := 0; i < len(s); i++ {
		if s[i] != '[' {
			continue
		}
		end := strings.IndexByte(s[i:], ']')
		if end < 0 || end+1 > m.maxLen {
			continue
		}
		if v, ok := m.values[s[i:i+end+1]]; ok {
			b.WriteString(s[pos:i])
			b.WriteString(v)
			pos = i + end + 1
			i = pos - 1
		}
	}
	if pos == 0 {
		return s
	}
	b.WriteString(s[pos:])
	return b.String()
}

func referenceUnmaskJSON(m *Mapping, body []byte) []byte {
	if m.Len() == 0 || !bytes.Contains(body, []byte("[")) {
		return body
	}
	out, err := referenceRewriteStrings(body, func(s string) (string, bool) {
		r := referenceRestore(m, s)
		return r, r != s
	})
	if err != nil {
		return body
	}
	return out
}

func flattenLocations(locs [][]int) []int {
	var flat []int
	for _, loc := range locs {
		flat = append(flat, loc[0], loc[1])
	}
	return flat
}

func regexLocations(re *regexp.Regexp, s string) []int {
	var flat []int
	for _, loc := range re.FindAllStringIndex(s, -1) {
		flat = append(flat, loc[0], loc[1])
	}
	return flat
}

func sameMapping(a, b *Mapping) bool {
	if a.Len() != b.Len() || a.maxLen != b.maxLen {
		return false
	}
	if len(a.byValue) != len(b.byValue) || len(a.values) != len(b.values) || len(a.counts) != len(b.counts) {
		return false
	}
	for k, v := range a.byValue {
		if b.byValue[k] != v {
			return false
		}
	}
	for k, v := range a.values {
		if b.values[k] != v {
			return false
		}
	}
	for k, v := range a.counts {
		if b.counts[k] != v {
			return false
		}
	}
	return true
}

func quoteJSONString(s string) []byte {
	q, _ := jsontext.AppendQuote(nil, s)
	return q
}

func jsonTextBody(s string) []byte {
	body := append([]byte(`{"text":`), quoteJSONString(s)...)
	body = append(body, `,"more":`...)
	body = append(body, quoteJSONString(s+" tail")...)
	return append(body, '}')
}

func randomAlphabetString(r *rand.Rand, alphabet string, n int) string {
	if n <= 0 {
		return ""
	}
	b := make([]byte, n)
	for i := range b {
		b[i] = alphabet[r.IntN(len(alphabet))]
	}
	return string(b)
}

func smallAlphabetStrings(seed uint64, alphabet string, count, maxLen int) []string {
	r := rand.New(rand.NewPCG(seed, 0x5eed))
	out := make([]string, count)
	for i := range out {
		out[i] = randomAlphabetString(r, alphabet, r.IntN(maxLen+1))
	}
	return out
}

var commonFuzzSeeds = []string{
	"",
	"a",
	"1",
	" ",
	"-",
	".",
	"@",
	"[",
	"]",
	"[]",
	"[EMAIL_12]",
	"[EMAIL_1] [IP_2] [A_B_3] [lower_1]",
	"café ann@example.com",
	"naïve@example.com 10.0.0.1",
	"日本語123-45-6789",
	"ann@example.com",
	"bob@example.org",
	"a+b@sub.example.co.uk",
	"123-45-6789",
	"123-45-678",
	"1234-56-7890",
	"123-45-67890",
	"10.0.0.1",
	"255.255.255.255",
	"256.1.1.1",
	"01.2.3.4",
	"1.2.3.4.5",
	"4111 1111 1111 1111",
	"4111111111111111",
	"4111-1111-1111-1111",
	"4111 1111 1111 1112",
	"1234567890123",
	"1234567890123456789",
	"12345678901234567890",
	"4111 1111 1111 1111 2a",
	"4111 1111 1111 1111a",
	"x10.0.0.1",
	"10.0.0.1x",
	"1.2.3.4 [IP_1]",
	"[IP_1]1.2.3.4",
	"a@b.c",
	"a@b.co",
	"a@b.com.",
	"a@b..com",
	"a@b.com.x",
	"a@b.com-x.yy",
	"ann@example.combob@example.org",
	"ann@example.com@bob@example.org",
	"122.1.1.1",
	"1.1.1.1",
	"a.a.a.a.a",
	"1-1-1-1-1-1-1-1-1-1-1-1-1",
	"@@@@",
	"a@a@a@a@a@",
	"111111111111111111111111111111",
	"[EMAIL_1 and 10.0.0.1",
	"weird [abc and ann@example.com inside [EMAIL_1]",
	"ttl 10.0.0.1 [IP_1] [A_B_12] [lower_1]",
	"[123_45] 123-45-6789",
	strings.Repeat("a", 40),
	strings.Repeat("1", 40),
	strings.Repeat("a@", 20),
	strings.Repeat("1-", 20),
	strings.Repeat("1.", 20),
	strings.Repeat("@", 20),
	strings.Repeat("[", 30),
	strings.Repeat("]", 30),
}

func fuzzLocations(f *testing.F, kind string, re *regexp.Regexp, alphabet string) {
	for _, s := range commonFuzzSeeds {
		f.Add(s)
	}
	for _, s := range smallAlphabetStrings(uint64(len(alphabet))+1, alphabet, 40, 120) {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got := flattenLocations(findSpans(builtins[kind].re, spanRules[kind], s))
		want := regexLocations(re, s)
		if !slices.Equal(got, want) {
			t.Fatalf("matches of %q:\n got %v\nwant %v", s, got, want)
		}
	})
}

func FuzzCreditCardLocations(f *testing.F) {
	fuzzLocations(f, KindCreditCard, referenceRegexes[KindCreditCard], "0123456789 -a_")
}

func FuzzEmailLocations(f *testing.F) {
	fuzzLocations(f, KindEmail, referenceRegexes[KindEmail], "ab01@.-_+")
}

func FuzzIPv4Locations(f *testing.F) {
	fuzzLocations(f, KindIPv4, referenceRegexes[KindIPv4], "0123456789.a_")
}

func FuzzUSSSNLocations(f *testing.F) {
	fuzzLocations(f, KindUSSSN, referenceRegexes[KindUSSSN], "0123456789-a_")
}

func TestSpanScannerMatchesRegexOnSmallAlphabets(t *testing.T) {
	cases := []struct {
		name     string
		kind     string
		re       *regexp.Regexp
		alphabet string
		maxLen   int
		count    int
	}{
		{KindCreditCard, KindCreditCard, referenceRegexes[KindCreditCard], "0123456789 -a_", 90, 5000},
		{KindEmail, KindEmail, referenceRegexes[KindEmail], "ab01@.-_+", 100, 8000},
		{KindIPv4, KindIPv4, referenceRegexes[KindIPv4], "0123456789.a_", 60, 5000},
		{KindUSSSN, KindUSSSN, referenceRegexes[KindUSSSN], "0123456789-a_", 50, 5000},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := rand.New(rand.NewPCG(uint64(i)+1, 0xc0ffee))
			for j := 0; j < c.count; j++ {
				s := randomAlphabetString(r, c.alphabet, r.IntN(c.maxLen+1))
				got := flattenLocations(findSpans(builtins[c.kind].re, spanRules[c.kind], s))
				want := regexLocations(c.re, s)
				if !slices.Equal(got, want) {
					t.Fatalf("matches of %q:\n got %v\nwant %v", s, got, want)
				}
			}
		})
	}
}

type maskConfig struct {
	name     string
	kinds    []string
	patterns []Pattern
}

var maskReferenceConfigs = []maskConfig{
	{"all", Kinds(), nil},
	{"email_ipv4", []string{KindEmail, KindIPv4}, nil},
	{"card_ssn", []string{KindCreditCard, KindUSSSN}, nil},
	{"custom_overlap", Kinds(), []Pattern{
		{Name: "EMAIL", Regex: `[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+`},
		{Name: "ID", Regex: `\d{3}-\d{2}-\d{4}`},
		{Name: "CARD", Regex: `\d{4}`},
		{Name: "IP", Regex: `\d+\.\d+`},
		{Name: "DIGITS", Regex: `[0-9]+`},
	}},
	{"custom_only", nil, []Pattern{
		{Name: "WORD", Regex: `[A-Za-z]+@[A-Za-z]+`},
		{Name: "NUM", Regex: `\d+\.\d+`},
	}},
}

func newMaskTestRedactors(t testing.TB, cfg maskConfig) (*Redactor, []referenceDetector) {
	t.Helper()
	r, err := New(cfg.kinds, cfg.patterns)
	if err != nil {
		t.Fatal(err)
	}
	return r, referenceDetectors(cfg.kinds, cfg.patterns)
}

func checkMaskAndRestore(t *testing.T, text string) {
	t.Helper()
	if !utf8.ValidString(text) {
		return
	}
	body := jsonTextBody(text)
	for _, cfg := range maskReferenceConfigs {
		r, refDs := newMaskTestRedactors(t, cfg)
		out, m, err := r.Mask(body)
		refOut, refM, refErr := referenceMask(body, refDs)
		if err != nil || refErr != nil {
			t.Fatalf("%s: Mask error %v, reference error %v", cfg.name, err, refErr)
		}
		if !bytes.Equal(out, refOut) {
			t.Fatalf("%s: Mask of %q:\n got %s\nwant %s", cfg.name, text, out, refOut)
		}
		if !sameMapping(m, refM) {
			t.Fatalf("%s: mapping of %q:\n got %+v\nwant %+v", cfg.name, text, m, refM)
		}
		if m.Len() == 0 && &out[0] != &body[0] {
			t.Fatalf("%s: Mask copied a body with no match", cfg.name)
		}
		restoreInputs := []string{
			text,
			string(out),
			"[" + text + "]",
			"[EMAIL_12]" + text + "[IP_1",
			"[EMAIL_1][" + text + "][A_B_3]",
		}
		for _, in := range restoreInputs {
			if got, want := m.Restore(in), referenceRestore(refM, in); got != want {
				t.Fatalf("%s: Restore of %q (text %q):\n got %q\nwant %q", cfg.name, in, text, got, want)
			}
		}
		gotJSON := m.UnmaskJSON(out)
		wantJSON := referenceUnmaskJSON(refM, refOut)
		if !bytes.Equal(gotJSON, wantJSON) {
			t.Fatalf("%s: UnmaskJSON of %q:\n got %s\nwant %s", cfg.name, text, gotJSON, wantJSON)
		}
	}
}

func FuzzMaskMatchesReference(f *testing.F) {
	for _, s := range commonFuzzSeeds {
		f.Add(s)
	}
	for _, s := range smallAlphabetStrings(42, "ab01@.-_+ -[]AZ", 50, 120) {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, text string) {
		checkMaskAndRestore(t, text)
	})
}

func TestMaskMatchesReferenceOnSmallAlphabet(t *testing.T) {
	r := rand.New(rand.NewPCG(0xfeed, 7))
	alphabet := "ab01@.-_+ -[]AZ"
	for i := 0; i < 1200; i++ {
		s := randomAlphabetString(r, alphabet, r.IntN(140))
		checkMaskAndRestore(t, s)
	}
}

func TestMaskReusedUnquoteBuffer(t *testing.T) {
	r, err := New(Kinds(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString(`{"items":[`)
	for i := 0; i < 200; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `"user%d@example.com from 10.0.0.%d ssn %03d-45-6789 card 4111 1111 1111 1111"`,
			i, i, 100+i)
	}
	b.WriteString(`]}`)
	body := []byte(b.String())
	out, m, err := r.Mask(body)
	if err != nil {
		t.Fatal(err)
	}
	if m.Len() == 0 {
		t.Fatal("the test mapping is empty")
	}
	if back := m.UnmaskJSON(out); !bytes.Equal(back, body) {
		t.Fatalf("UnmaskJSON did not restore all values: got %d bytes, want %d", len(back), len(body))
	}
}

func TestRestoreMatchesReference(t *testing.T) {
	r, err := New(Kinds(), []Pattern{{Name: "LONG_NAME", Regex: `LONG-[0-9]+`}})
	if err != nil {
		t.Fatal(err)
	}
	_, m, err := r.Mask([]byte(`{"a":"ann@example.com","b":"10.0.0.1","c":"LONG-42","d":"123-45-6789","e":"4111 1111 1111 1111"}`))
	if err != nil {
		t.Fatal(err)
	}
	const longest = "[LONG_NAME_1]"
	if len(longest) != m.maxLen {
		t.Fatalf("maxLen = %d, want %d", m.maxLen, len(longest))
	}
	if got := m.Restore("head " + longest); got != "head LONG-42" {
		t.Fatalf("a placeholder of exactly maxLen at the end gave %q", got)
	}
	cases := []string{
		longest,
		longest + " tail",
		"head " + longest,
		"[EMAIL_1]" + longest + "[IP_1]",
		"[EMAIL_1][EMAIL_1][IP_1]",
		"[" + longest + "][" + longest + "]",
		"[EMAIL_1",
		"[EMAIL_[1",
		"[",
		"]",
		"[]",
		"[EMAIL_1]]",
		"[[EMAIL_1]]",
		"[LONG_NAME_123456789]",
		"[LONG_NAME_123456789] [EMAIL_1]",
		"[UNKNOWN_1]",
		"[EMAIL_10]",
		"[email_1]",
		strings.Repeat("[", 100),
		"[" + strings.Repeat("a", 100) + "] [EMAIL_1]",
		"[" + strings.Repeat("a", 1000) + "]" + longest,
	}
	for _, s := range cases {
		got := m.Restore(s)
		want := referenceRestore(m, s)
		if got != want {
			t.Fatalf("Restore(%q):\n got %q\nwant %q", s, got, want)
		}
	}
	rng := rand.New(rand.NewPCG(0xbeef, 11))
	alphabet := "[]EMAIL_1LONG_NAME_ x"
	for i := 0; i < 3000; i++ {
		s := randomAlphabetString(rng, alphabet, rng.IntN(100))
		if got, want := m.Restore(s), referenceRestore(m, s); got != want {
			t.Fatalf("Restore(%q):\n got %q\nwant %q", s, got, want)
		}
	}
}
