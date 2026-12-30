package admin

import (
	"bytes"
	"compress/gzip"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ykakade/tollgate/internal/config"
	"github.com/ykakade/tollgate/internal/httpgz"
	"github.com/ykakade/tollgate/internal/telemetry"
	"github.com/ykakade/tollgate/internal/usage"
)

func bigAPI(t *testing.T) *API {
	t.Helper()
	var b strings.Builder
	b.WriteString(`version: 1
providers:
  anthropic: {kind: anthropic, api_key: env:K}
routes:
  - model: claude-sonnet-5-5
    api: anthropic
    targets: [{provider: anthropic}]
tenants:
`)
	hash := 1
	for tenant := range 60 {
		fmt.Fprintf(&b, "  - id: tenant-%02d\n    keys:\n", tenant)
		for key := range 8 {
			fmt.Fprintf(&b, "      - {id: key-%02d, hash: \"sha256:%064x\"}\n", key, hash)
			hash++
		}
		b.WriteString(`    models: [claude-sonnet-5-5]
    limits: {requests_per_minute: 60}
    budgets:
      - {window: month, limit_usd: 50}
      - {window: session, limit_usd: 1}
    redact: {kinds: [email], patterns: [{name: TICKET, regex: 'T-[0-9]+'}]}
`)
	}
	cfg, err := config.Parse("admin.yaml", []byte(b.String()), config.Env{LookupEnv: func(string) (string, bool) { return "key", true }})
	if err != nil {
		t.Fatal(err)
	}
	ix := usage.NewIndex(1000)
	for i := range 120 {
		ix.Emit(usage.Event{
			TS: apiNow.Add(-time.Duration(i+1) * time.Minute), TenantID: "tenant-00", KeyID: "key-00",
			SessionID: "big", Status: 200, Provider: "anthropic", ProviderModel: "m", Attempts: 1,
			CostMicroUSD: 1000, TTFTMs: ttft(int64(100 + i)),
		})
	}
	for i := range 40 {
		ix.Emit(usage.Event{
			TS: apiNow.Add(-time.Duration(i+1) * time.Minute), TenantID: fmt.Sprintf("tenant-%02d", i%60),
			KeyID: fmt.Sprintf("key-%02d", i%8), SessionID: fmt.Sprintf("s-%02d", i), Status: 200,
			Provider: "anthropic", ProviderModel: "m", CostMicroUSD: 500,
		})
	}
	breakers := make([]telemetry.BreakerState, 100)
	for i := range breakers {
		breakers[i] = telemetry.BreakerState{Provider: fmt.Sprintf("provider-%02d", i), Model: "claude-sonnet-5-5", Region: "us-east-1", State: i % 3}
	}
	return &API{
		Index:    ix,
		Config:   cfg,
		Breakers: func() []telemetry.BreakerState { return breakers },
		Info:     Info{Version: "v0.0.0-test", Store: "memory", UsageSink: "jsonl", IndexCapacity: 1000},
		Now:      func() time.Time { return apiNow },
	}
}

func service(t *testing.T) http.Handler {
	t.Helper()
	return Handler(Options{Metrics: metrics, Token: "s3cret", PProf: true, API: bigAPI(t).Handler()})
}

func adminRequest(t *testing.T, h http.Handler, method, path, token, encoding string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if encoding != "" {
		req.Header.Set("Accept-Encoding", encoding)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decodeGzipBytes(body []byte) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	out, err := io.ReadAll(zr)
	if err != nil {
		_ = zr.Close()
		return nil, err
	}
	if err := zr.Close(); err != nil {
		return nil, err
	}
	return out, nil
}

func decodeGzip(t *testing.T, body []byte) []byte {
	t.Helper()
	out, err := decodeGzipBytes(body)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCompressedAdminJSON(t *testing.T) {
	h := service(t)
	paths := []string{
		"/admin/v1/info",
		"/admin/v1/usage",
		"/admin/v1/usage?group_by=session",
		"/admin/v1/usage?group_by=key",
		"/admin/v1/usage?group_by=hour",
		"/admin/v1/sessions",
		"/admin/v1/sessions?limit=200",
		"/admin/v1/sessions/big?tenant=tenant-00",
		"/admin/v1/breakers",
		"/admin/v1/keys",
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			plain := adminRequest(t, h, http.MethodGet, path, "s3cret", "")
			if plain.Code != http.StatusOK {
				t.Fatalf("plain status %d: %s", plain.Code, plain.Body.String())
			}
			if got := plain.Header().Get("Vary"); got != "Accept-Encoding" {
				t.Errorf("plain Vary = %q", got)
			}
			if got := plain.Header().Get("Content-Type"); got != "application/json" {
				t.Errorf("plain Content-Type = %q", got)
			}
			if got := plain.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("plain Cache-Control = %q", got)
			}
			if got := plain.Header().Get("Content-Encoding"); got != "" {
				t.Errorf("plain Content-Encoding = %q", got)
			}
			if got := plain.Header().Get("Content-Length"); got != "" && got != fmt.Sprint(plain.Body.Len()) {
				t.Errorf("plain Content-Length = %q, body %d", got, plain.Body.Len())
			}

			packed := adminRequest(t, h, http.MethodGet, path, "s3cret", "gzip, br;q=0.5")
			if packed.Code != http.StatusOK {
				t.Fatalf("gzip status %d: %s", packed.Code, packed.Body.String())
			}
			if got := packed.Header().Get("Vary"); got != "Accept-Encoding" {
				t.Errorf("gzip Vary = %q", got)
			}
			if got := packed.Header().Get("Content-Type"); got != "application/json" {
				t.Errorf("gzip Content-Type = %q", got)
			}
			if got := packed.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("gzip Cache-Control = %q", got)
			}
			if got := packed.Header().Get("Content-Length"); got != fmt.Sprint(packed.Body.Len()) {
				t.Errorf("gzip Content-Length = %q, body %d", got, packed.Body.Len())
			}
			wantGzip := plain.Body.Len() >= httpgz.MinSize
			encoding := packed.Header().Get("Content-Encoding")
			if wantGzip && encoding != "gzip" {
				t.Fatalf("Content-Encoding = %q, want gzip for %d bytes", encoding, plain.Body.Len())
			}
			if !wantGzip && encoding != "" {
				t.Fatalf("Content-Encoding = %q for small body of %d bytes", encoding, plain.Body.Len())
			}
			body := packed.Body.Bytes()
			if encoding == "gzip" {
				body = decodeGzip(t, body)
			}
			if !bytes.Equal(body, plain.Body.Bytes()) {
				t.Errorf("decoded body differs from plain body")
			}
		})
	}
}

func TestAdminJSONHeadAndErrors(t *testing.T) {
	h := service(t)
	srv := httptest.NewServer(h)
	defer srv.Close()
	head := func(encoding string) (int, http.Header) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodHead, srv.URL+"/admin/v1/keys", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer s3cret")
		if encoding != "" {
			req.Header.Set("Accept-Encoding", encoding)
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if len(body) != 0 {
			t.Errorf("HEAD %q body = %d bytes, want 0", encoding, len(body))
		}
		return resp.StatusCode, resp.Header.Clone()
	}
	packedStatus, packedHeader := head("gzip")
	if packedStatus != http.StatusOK || packedHeader.Get("Content-Encoding") != "gzip" {
		t.Fatalf("HEAD: status %d, headers %v", packedStatus, packedHeader)
	}
	get := adminRequest(t, h, http.MethodGet, "/admin/v1/keys", "s3cret", "gzip")
	if got, want := packedHeader.Get("Content-Length"), fmt.Sprint(get.Body.Len()); got != want {
		t.Errorf("HEAD Content-Length = %q, want %q", got, want)
	}
	if packedHeader.Get("Vary") != "Accept-Encoding" || packedHeader.Get("Content-Type") != "application/json" {
		t.Errorf("HEAD headers: %v", packedHeader)
	}
	plainGET := adminRequest(t, h, http.MethodGet, "/admin/v1/keys", "s3cret", "")
	plainStatus, plainHeader := head("")
	if plainStatus != http.StatusOK {
		t.Errorf("plain HEAD: status %d", plainStatus)
	}
	if got, want := plainHeader.Get("Content-Length"), fmt.Sprint(plainGET.Body.Len()); got != want {
		t.Errorf("plain HEAD Content-Length = %q, want %q", got, want)
	}

	for _, tc := range []struct {
		name, path, token string
		code              int
	}{
		{"not found", "/admin/v1/absent", "s3cret", http.StatusNotFound},
		{"bad request", "/admin/v1/usage?from=yesterday", "s3cret", http.StatusBadRequest},
		{"unauthorized", "/admin/v1/keys", "", http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := adminRequest(t, h, http.MethodGet, tc.path, tc.token, "gzip")
			if rec.Code != tc.code {
				t.Fatalf("status %d, want %d", rec.Code, tc.code)
			}
			if got := rec.Header().Get("Content-Encoding"); got != "" {
				t.Errorf("Content-Encoding = %q", got)
			}
			if rec.Header().Get("Vary") != "Accept-Encoding" || rec.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("headers: %v", rec.Header())
			}
			var body struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Error == "" {
				t.Errorf("error body %q: %v", rec.Body.String(), err)
			}
			if tc.code == http.StatusUnauthorized && rec.Header().Get("WWW-Authenticate") == "" {
				t.Errorf("401 has no WWW-Authenticate")
			}
		})
	}
}

func TestMetricsAndProfilesUnchanged(t *testing.T) {
	long := strings.Repeat("tollgate_active_streams 0\n", 200)
	var sawEncoding string
	metrics := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawEncoding = r.Header.Get("Accept-Encoding")
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_, _ = io.WriteString(w, long)
	})
	h := Handler(Options{Metrics: metrics, PProf: true})
	rec := adminRequest(t, h, http.MethodGet, "/metrics", "", "gzip")
	if rec.Body.String() != long || rec.Header().Get("Content-Encoding") != "" || rec.Header().Get("Vary") != "" {
		t.Errorf("/metrics changed: encoding %q, Vary %q, body %d", rec.Header().Get("Content-Encoding"), rec.Header().Get("Vary"), rec.Body.Len())
	}
	if sawEncoding != "gzip" {
		t.Errorf("metrics handler saw Accept-Encoding %q", sawEncoding)
	}
	prof := adminRequest(t, h, http.MethodGet, "/debug/pprof/cmdline", "", "gzip")
	if prof.Code != http.StatusOK || prof.Header().Get("Content-Encoding") != "" || prof.Header().Get("Vary") != "" {
		t.Errorf("/debug/pprof/cmdline changed: %d %v", prof.Code, prof.Header())
	}
}

func TestCompressedAdminConcurrent(t *testing.T) {
	h := service(t)
	paths := []string{"/admin/v1/keys", "/admin/v1/sessions?limit=200", "/admin/v1/sessions/big?tenant=tenant-00", "/admin/v1/breakers"}
	plain := make(map[string][]byte)
	for _, p := range paths {
		plain[p] = adminRequest(t, h, http.MethodGet, p, "s3cret", "").Body.Bytes()
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			for i := range 10 {
				path := paths[i%len(paths)]
				rec := adminRequest(t, h, http.MethodGet, path, "s3cret", "gzip")
				if rec.Code != http.StatusOK {
					t.Errorf("%s: status %d", path, rec.Code)
					return
				}
				body := rec.Body.Bytes()
				if rec.Header().Get("Content-Encoding") == "gzip" {
					var err error
					body, err = decodeGzipBytes(body)
					if err != nil {
						t.Errorf("%s: decode gzip: %v", path, err)
						return
					}
				}
				if !bytes.Equal(body, plain[path]) {
					t.Errorf("%s: decoded body differs", path)
					return
				}
			}
		})
	}
	wg.Wait()
}
