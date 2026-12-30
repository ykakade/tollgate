package redact

import (
	"strings"
	"testing"
	"time"
)

const (
	linearSmall    = 64 << 10
	linearLarge    = 1 << 20
	linearMaxRatio = 64
	linearAttempts = 3
)

func measureBatch(f func(), repeat int) time.Duration {
	start := time.Now()
	for range repeat {
		f()
	}
	return time.Since(start)
}

// assertLinear compares one operation on a 64 KB input with the same
// operation on a 1 MB input. Linear work is about 16 times more, and
// quadratic work is about 256 times more. It accepts a ratio below 64 and
// makes up to 3 attempts, so a busy machine can cause a failed attempt
// without failing the test.
func assertLinear(t *testing.T, name string, smallOp, largeOp func()) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		repeat := 1
		for {
			d := measureBatch(smallOp, repeat)
			if d >= time.Millisecond || repeat >= 256 {
				break
			}
			repeat *= 2
		}
		var small, large time.Duration
		var ratio float64
		for range linearAttempts {
			small = measureBatch(smallOp, repeat)
			large = measureBatch(largeOp, repeat)
			if small <= 0 {
				t.Fatalf("small time = %v", small)
			}
			ratio = float64(large) / float64(small)
			if ratio <= linearMaxRatio {
				return
			}
		}
		t.Fatalf("1 MB took %v, 64 KB took %v: ratio %.1f is too high for linear work (limit %d, %d attempts)",
			large, small, ratio, linearMaxRatio, linearAttempts)
	})
}

func linearLog(size int, email bool) string {
	line := "2026-12-29T10:14:02Z INFO http: request done method=POST path=/v1/messages status=200 remote=10.0.0.1 dur=12ms\n"
	if email {
		line = "2026-12-29T10:14:02Z INFO http: login done method=POST path=/v1/login status=200 user=user@example.com dur=12ms\n"
	}
	var b strings.Builder
	b.Grow(size + len(line))
	if email {
		for b.Len() < size {
			b.WriteString(line)
		}
	} else {
		// Start with an unbalanced bracket to exercise the bracket scan.
		b.WriteByte('[')
		for b.Len() < size {
			b.WriteString(line)
		}
	}
	return b.String()[:size]
}

func linearBody(s string) []byte {
	body := append([]byte(`{"text":`), quoteJSONString(s)...)
	return append(body, '}')
}

func TestLinearGrowth(t *testing.T) {
	redactor, err := New(Kinds(), nil)
	if err != nil {
		t.Fatal(err)
	}

	smallIPv4Body := linearBody(linearLog(linearSmall, false))
	largeIPv4Body := linearBody(linearLog(linearLarge, false))
	smallEmailBody := linearBody(linearLog(linearSmall, true))
	largeEmailBody := linearBody(linearLog(linearLarge, true))

	var sinkBytes []byte
	var sinkMapping *Mapping
	var sinkString string
	var sinkLocs []int

	maskOp := func(body []byte) func() {
		return func() {
			out, m, err := redactor.Mask(body)
			if err != nil {
				t.Fatal(err)
			}
			sinkBytes, sinkMapping = out, m
		}
	}
	assertLinear(t, "mask_ipv4_log", maskOp(smallIPv4Body), maskOp(largeIPv4Body))
	assertLinear(t, "mask_email_log", maskOp(smallEmailBody), maskOp(largeEmailBody))

	matcherCases := []struct {
		name string
		find func(string, []int) []int
		make func(int) string
	}{
		{"email_ats", findEmail, func(n int) string { return strings.Repeat("@", n) }},
		{"email_at_a", findEmail, func(n int) string { return strings.Repeat("a@", n/2) }},
		{"ipv4_a_dot", findIPv4, func(n int) string { return strings.Repeat("a.", n/2) }},
		{"ipv4_octets", findIPv4, func(n int) string { return strings.Repeat("1.", n/2) }},
		{"ssn_ones_dash", findUSSSN, func(n int) string { return strings.Repeat("1-", n/2) }},
		{"card_ones_dash", findCreditCard, func(n int) string { return strings.Repeat("1-", n/2) }},
		{"card_digits", findCreditCard, func(n int) string { return strings.Repeat("1", n) }},
	}
	for _, c := range matcherCases {
		small := c.make(linearSmall)
		large := c.make(linearLarge)
		assertLinear(t, "matcher_"+c.name,
			func() { sinkLocs = c.find(small, nil) },
			func() { sinkLocs = c.find(large, nil) })
	}

	_, mapping, err := redactor.Mask([]byte(`{"content":"contact ann@example.com"}`))
	if err != nil {
		t.Fatal(err)
	}
	if mapping.Len() == 0 {
		t.Fatal("the test mapping is empty")
	}
	unit := "abc def ghi jkl [ mnopqrstu\n"
	bracketText := func(size int) string {
		var b strings.Builder
		b.Grow(size + len(unit))
		for b.Len() < size {
			b.WriteString(unit)
		}
		return b.String()[:size]
	}
	smallBrackets := bracketText(linearSmall)
	largeBrackets := bracketText(linearLarge)
	smallBracketBody := linearBody(smallBrackets)
	largeBracketBody := linearBody(largeBrackets)
	assertLinear(t, "restore_brackets",
		func() { sinkString = mapping.Restore(smallBrackets) },
		func() { sinkString = mapping.Restore(largeBrackets) })
	assertLinear(t, "unmask_json_brackets",
		func() { sinkBytes = mapping.UnmaskJSON(smallBracketBody) },
		func() { sinkBytes = mapping.UnmaskJSON(largeBracketBody) })

	_ = sinkBytes
	_ = sinkMapping
	_ = sinkString
	_ = sinkLocs
}
