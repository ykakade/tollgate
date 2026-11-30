package provider_test

import (
	"testing"

	"github.com/ykakade/tollgate/internal/provider"
	"github.com/ykakade/tollgate/internal/provider/anthropic"
	"github.com/ykakade/tollgate/internal/provider/openai"
)

type streamInvariantMeter interface {
	provider.Meter
	TrackOutput()
	Running() (provider.Usage, bool)
}

func TestStreamUsageChunkBoundariesInvariant(t *testing.T) {
	type event struct {
		wire string
		use  provider.Usage
		run  provider.Usage
		seen bool
	}
	for _, tc := range []struct {
		name   string
		make   func() streamInvariantMeter
		events []event
	}{
		{"messages", func() streamInvariantMeter { return anthropic.NewStreamMeter() }, []event{
			{"event: message_start\r\ndata: {\"message\":{\"usage\":{\"input_tokens\":3,\"output_tokens\":1}}}\r\n\r\n", provider.Usage{InputTokens: 3, OutputTokens: 1}, provider.Usage{InputTokens: 3, OutputTokens: 1}, true},
			{"event: content_block_delta\ndata: {\"delta\":{\"text\":\"éééé\"}}\n\n", provider.Usage{InputTokens: 3, OutputTokens: 1}, provider.Usage{InputTokens: 3, OutputTokens: 2}, true},
			{"event: message_delta\ndata: {\"usage\":{\"output_tokens\":3}}\n\n", provider.Usage{InputTokens: 3, OutputTokens: 3}, provider.Usage{InputTokens: 3, OutputTokens: 3}, true},
		}},
		{"chat", func() streamInvariantMeter { return openai.NewStreamMeter() }, []event{
			{"data: {\"choices\":[{\"delta\":{\"content\":\"éééé\"}}]}\r\n\r\n", provider.Usage{}, provider.Usage{OutputTokens: 2}, false},
			{"data: {\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":1}}\n\n", provider.Usage{InputTokens: 3, OutputTokens: 1}, provider.Usage{InputTokens: 3, OutputTokens: 2}, true},
			{"data: [DONE]\n\n", provider.Usage{InputTokens: 3, OutputTokens: 1}, provider.Usage{InputTokens: 3, OutputTokens: 2}, true},
		}},
		{"responses", func() streamInvariantMeter { return openai.NewResponsesStreamMeter() }, []event{
			{"data: {\"type\":\"response.output_text.delta\",\"delta\":\"éééé\"}\r\n\r\n", provider.Usage{}, provider.Usage{OutputTokens: 2}, false},
			{"data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":3,\"output_tokens\":1}}}\n\n", provider.Usage{InputTokens: 3, OutputTokens: 1}, provider.Usage{InputTokens: 3, OutputTokens: 2}, true},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write := func(m streamInvariantMeter, chunk string) {
				t.Helper()
				if _, err := m.Write([]byte(chunk)); err != nil {
					t.Fatal(err)
				}
			}
			check := func(m streamInvariantMeter, want event) {
				t.Helper()
				if u, ok := m.Usage(); u != want.use || ok != want.seen {
					t.Fatalf("reported usage %+v, %v, want %+v, %v at %q", u, ok, want.use, want.seen, want.wire)
				}
				if u, ok := m.Running(); u != want.run || ok != want.seen {
					t.Fatalf("running usage %+v, %v, want %+v, %v at %q", u, ok, want.run, want.seen, want.wire)
				}
			}
			// Try every one-cut position inside each event and a
			// byte-at-a-time feed. Check every event boundary.
			for i, target := range tc.events {
				for cut := 0; cut <= len(target.wire); cut++ {
					m := tc.make()
					m.TrackOutput()
					for j, ev := range tc.events {
						if j == i {
							write(m, ev.wire[:cut])
							write(m, ev.wire[cut:])
						} else {
							write(m, ev.wire)
						}
						check(m, ev)
					}
				}
			}
			m := tc.make()
			m.TrackOutput()
			for _, ev := range tc.events {
				for i := 0; i < len(ev.wire); i++ {
					write(m, ev.wire[i:i+1])
				}
				check(m, ev)
			}
		})
	}
}
