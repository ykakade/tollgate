package preflight

import (
	"strings"
	"testing"
)

// benchBody is a coding agent request: a 100 KiB system prompt and a few
// messages.
var benchBody = []byte(`{"model":"claude-sonnet-5-5","max_tokens":16,"stream":true,"system":"` +
	strings.Repeat("You are a careful coding agent. ", 3200) +
	`","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"hello"},{"role":"user","content":"fix the bug"}]}`)

func BenchmarkDecode(b *testing.B) {
	b.ReportAllocs()
	b.SetBytes(int64(len(benchBody)))
	for b.Loop() {
		r, err := Decode(benchBody)
		if err != nil {
			b.Fatal(err)
		}
		if r.PrefixHash() == "" {
			b.Fatal("no prefix hash")
		}
	}
}
