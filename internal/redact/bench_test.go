package redact

import (
	"encoding/json/jsontext"
	"fmt"
	"strings"
	"testing"
)

func benchQuote(s string) []byte {
	q, _ := jsontext.AppendQuote(nil, s)
	return q
}

// benchmarkAgentBody returns a valid request body of about 1 MiB with one
// value of each kind every 8 messages.
func benchmarkAgentBody() []byte {
	text := "Inspect the file, run the tests, and explain the failure clearly.\n" +
		"func handle(ctx context.Context) error { return nil }\n"
	var b strings.Builder
	b.Grow(1<<20 + 2048)
	b.WriteString(`{"model":"claude-sonnet-4-5","max_tokens":8192,"messages":[`)
	for i := 0; b.Len() < 1<<20; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		msg := text
		if i%8 == 0 {
			msg += "user@example.com 10.0.0.1 123-45-6789 4111 1111 1111 1111"
		}
		b.WriteString(`{"role":"user","content":[{"type":"text","text":`)
		b.Write(benchQuote(msg))
		b.WriteString(`}]}`)
	}
	b.WriteString(`]}`)
	return []byte(b.String())
}

func benchmarkDenseLogBody() []byte {
	line := "2026-12-29T10:14:02Z INFO http: request done method=POST path=/v1/messages status=200 remote=10.0.0.1 dur=12ms\n"
	var text strings.Builder
	text.Grow(1 << 20)
	for text.Len() < 1<<20 {
		text.WriteString(line)
	}
	body := append([]byte(`{"text":`), benchQuote(text.String()[:1<<20])...)
	return append(body, '}')
}

func BenchmarkMask(b *testing.B) {
	body := benchmarkAgentBody()
	r, err := New(Kinds(), nil)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.SetBytes(int64(len(body)))
	for b.Loop() {
		out, m, err := r.Mask(body)
		if err != nil {
			b.Fatal(err)
		}
		if len(out) == 0 || m == nil {
			b.Fatal("empty result")
		}
	}
}

func BenchmarkMaskDenseLog(b *testing.B) {
	body := benchmarkDenseLogBody()
	r, err := New([]string{KindIPv4}, nil)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.SetBytes(int64(len(body)))
	for b.Loop() {
		out, m, err := r.Mask(body)
		if err != nil {
			b.Fatal(err)
		}
		if len(out) == 0 || m == nil {
			b.Fatal("empty result")
		}
	}
}

func BenchmarkRestore(b *testing.B) {
	r, err := New(Kinds(), nil)
	if err != nil {
		b.Fatal(err)
	}
	_, m, err := r.Mask([]byte(`{"content":"contact ann@example.com"}`))
	if err != nil {
		b.Fatal(err)
	}
	cases := []struct {
		name string
		unit string
	}{
		{"code", "func handle(items []Item, i int) error {\n\tif items[i] == nil {\n\t\treturn fmt.Errorf(\"item %d is nil\", i)\n\t}\n\treturn nil\n}\n"},
		{"terminal", "\x1b[32mok\x1b[0m\n"},
		{"brackets", "["},
	}
	for _, c := range cases {
		for _, size := range []int{100 << 10, 1 << 20} {
			c, size := c, size
			b.Run(fmt.Sprintf("%s/%dKB", c.name, size>>10), func(b *testing.B) {
				text := strings.Repeat(c.unit, size/len(c.unit)+1)[:size]
				b.ReportAllocs()
				b.SetBytes(int64(len(text)))
				for b.Loop() {
					if len(m.Restore(text)) == 0 {
						b.Fatal("empty result")
					}
				}
			})
		}
	}
}
