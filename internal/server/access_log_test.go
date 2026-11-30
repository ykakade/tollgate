package server

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.opentelemetry.io/otel/trace"

	"github.com/ykakade/tollgate/internal/auth"
	"github.com/ykakade/tollgate/internal/config"
	"github.com/ykakade/tollgate/internal/provider"
	"github.com/ykakade/tollgate/internal/redact"
	"github.com/ykakade/tollgate/internal/telemetry"
)

func TestAccessLogLine(t *testing.T) {
	var buf bytes.Buffer
	s := Server{
		logger: slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{
			ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
				if a.Key == slog.TimeKey {
					return slog.Attr{}
				}
				return a
			},
		})),
		metrics: telemetry.NewMetrics(),
	}
	x := accessLogExchange(t)
	s.finish(t.Context(), x)
	// The zero start time gives a saturated duration, so its integer
	// representation is stable without modifying the logged attributes.
	const want = `{"level":"INFO","msg":"request done","request_id":"req","method":"POST","path":"/v1/messages",` +
		`"status":200,"duration_ms":9223372036854,"tenant_id":"tenant","key_id":"key","session_id":"session",` +
		`"session_derived":true,"api":"anthropic","route_model":"route","stream":true,"cache":"miss","redacted":1,` +
		`"target_switched":true,"cache_loss_micro_usd":9,"budget_cutoff":true,"downgraded_to":"cheaper",` +
		`"provider":"p","provider_model":"model","attempts":2,"overhead_us":123,"bytes_in":456,"bytes_out":789,` +
		`"input_tokens":1,"output_tokens":2,"cache_read_tokens":3,"cache_write_tokens":4,"reasoning_tokens":5,` +
		`"usage_estimated":true,"cost_micro_usd":6,"denied_by":"budget","ttft_ms":7,"upstream_request_id":"up",` +
		`"error":"test error"}` + "\n"
	if got := buf.String(); got != want {
		t.Fatalf("access log = %s\nwant %s", got, want)
	}
}

func accessLogExchange(t testing.TB) *exchange {
	t.Helper()
	r, err := redact.New(redact.Kinds(), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, mapping, err := r.Mask([]byte(`{"text":"ann@example.com"}`))
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", nil)
	return &exchange{
		r: req, span: trace.SpanFromContext(req.Context()),
		id: "req", api: config.APIAnthropic, status: http.StatusOK,
		identity: auth.Identity{TenantID: "tenant", KeyID: "key"},
		session:  "session", sessionDerived: true,
		routeModel: "route", stream: true, cache: "miss", mapping: mapping,
		switched: true, cacheLoss: 9, cutoff: true, downgradedTo: "cheaper",
		provider: "p", providerModel: "model", attempts: 2,
		overhead: 123 * time.Microsecond, bytesIn: 456, bytesOut: 789,
		usage:      provider.Usage{InputTokens: 1, OutputTokens: 2, CacheReadTokens: 3, CacheWriteTokens: 4, ReasoningTokens: 5},
		usageKnown: true, estimated: true, cost: 6, denied: "budget",
		ttft: 7 * time.Millisecond, upstreamID: "up", err: errors.New("test error"),
	}
}
