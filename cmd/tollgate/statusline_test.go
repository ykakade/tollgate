package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ykakade/tollgate/internal/admin"
	"github.com/ykakade/tollgate/internal/config"
	"github.com/ykakade/tollgate/internal/telemetry"
	"github.com/ykakade/tollgate/internal/usage"
)

var statusNow = time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)

const statusAdminToken = "admin-secret"

func statusConfig(tenants string) string {
	return `version: 1
providers:
  anthropic: {kind: anthropic, api_key: env:K}
routes:
  - model: claude-sonnet-5-5
    api: anthropic
    targets: [{provider: anthropic}]
sessions:
  warn_ratio: 0.5
tenants:
` + tenants
}

const teamTenant = `  - id: team
    keys: [{id: laptop, hash: "sha256:0000000000000000000000000000000000000000000000000000000000000001"}]
    models: [claude-sonnet-5-5]
    budgets:
      - {window: month, limit_usd: 50}
      - {window: session, limit_usd: 5}
`

const soloTenant = `  - id: solo
    keys: [{id: phone, hash: "sha256:0000000000000000000000000000000000000000000000000000000000000002"}]
    models: [claude-sonnet-5-5]
`

// statusAdmin starts the real admin API with the tenants and events, and a
// token.
func statusAdmin(t *testing.T, tenants string, events ...usage.Event) string {
	t.Helper()
	cfg, err := config.Parse("tollgate.yaml", []byte(statusConfig(tenants)), config.Env{LookupEnv: func(string) (string, bool) { return "key", true }})
	if err != nil {
		t.Fatal(err)
	}
	ix := usage.NewIndex(100)
	for _, e := range events {
		ix.Emit(e)
	}
	api := &admin.API{
		Index:    ix,
		Config:   cfg,
		Breakers: func() []telemetry.BreakerState { return nil },
		Now:      func() time.Time { return statusNow },
	}
	srv := httptest.NewServer(admin.Handler(admin.Options{Metrics: http.NotFoundHandler(), Token: statusAdminToken, API: api.Handler()}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func runStatus(t *testing.T, env map[string]string, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := runStatusline(t.Context(), args, strings.NewReader(stdin), &stdout, &stderr, func(k string) string { return env[k] })
	return code, stdout.String(), stderr.String()
}

func TestStatusline(t *testing.T) {
	events := []usage.Event{
		// An old event of the month, in no session.
		{TS: statusNow.Add(-72 * time.Hour), TenantID: "team", KeyID: "laptop", Status: 200, CostMicroUSD: 10_000_000},
		{TS: statusNow.Add(-20 * time.Minute), TenantID: "team", KeyID: "laptop", SessionID: "task-1", Status: 200, CostMicroUSD: 1_250_000},
		{TS: statusNow.Add(-10 * time.Minute), TenantID: "team", KeyID: "laptop", SessionID: "task-1", Status: 200, CostMicroUSD: 1_005_000},
		{TS: statusNow.Add(-5 * time.Minute), TenantID: "team", KeyID: "laptop", SessionID: "big", Status: 200, CostMicroUSD: 6_000_000},
		{TS: statusNow.Add(-5 * time.Minute), TenantID: "solo", KeyID: "phone", SessionID: "solo-task", Status: 200, CostMicroUSD: 123_456},
	}
	both := statusAdmin(t, teamTenant+soloTenant, events...)
	one := statusAdmin(t, teamTenant, events[:3]...)
	auth := map[string]string{envAdminToken: statusAdminToken, "NO_COLOR": "1"}
	with := func(m map[string]string) map[string]string {
		out := map[string]string{envAdminToken: statusAdminToken, "NO_COLOR": "1"}
		for k, v := range m {
			out[k] = v
		}
		return out
	}
	model := `{"session_id":"abc","model":{"id":"claude-opus-5-5","display_name":"Opus 5.5"},"cost":{"total_cost_usd":0.5}}`

	tests := []struct {
		name  string
		env   map[string]string
		stdin string
		args  []string
		want  string
	}{
		{
			name: "session and month", env: auth, stdin: model,
			args: []string{"-admin-url", both, "-session", "task-1"},
			want: "Opus 5.5 | session $2.74 left of $5.00 | month $31.74 left of $50.00",
		},
		{
			name: "values from the environment", env: with(map[string]string{envAdminURL: both, envSession: "task-1"}),
			want: "session $2.74 left of $5.00 | month $31.74 left of $50.00",
		},
		{
			name: "session from the custom headers", env: with(map[string]string{envAdminURL: both, envCustomHeaders: "x-team: blue\nX-Tollgate-Session: task-1"}),
			want: "session $2.74 left of $5.00 | month $31.74 left of $50.00",
		},
		{
			name: "budget used", env: auth,
			args: []string{"-admin-url", both, "-session", "big"},
			want: "session $0.00 left of $5.00 | month $31.74 left of $50.00",
		},
		{
			name: "tenant with no budget", env: auth,
			args: []string{"-admin-url", both, "-session", "solo-task"},
			want: "session $0.12 spent",
		},
		{
			name: "no budget and no session", env: auth,
			args: []string{"-admin-url", both, "-tenant", "solo"},
			want: "Tollgate: no budget",
		},
		{
			name: "new session of the only tenant", env: auth, stdin: model,
			args: []string{"-admin-url", one, "-session", "new-task"},
			want: "Opus 5.5 | session $5.00 left of $5.00 | month $37.74 left of $50.00",
		},
		{
			name: "new session with two tenants", env: auth,
			args: []string{"-admin-url", both, "-session", "new-task"},
			want: "Tollgate: no request in this session yet",
		},
		{
			name: "new session with a tenant flag", env: auth,
			args: []string{"-admin-url", both, "-session", "new-task", "-tenant", "team"},
			want: "session $5.00 left of $5.00 | month $31.74 left of $50.00",
		},
		{
			name: "no session", env: auth,
			args: []string{"-admin-url", one},
			want: "month $37.74 left of $50.00",
		},
		{
			name: "unknown tenant", env: auth,
			args: []string{"-admin-url", both, "-tenant", "nobody"},
			want: `Tollgate: the configuration has no tenant "nobody"`,
		},
		{
			name: "no token", env: map[string]string{"NO_COLOR": "1"}, stdin: model,
			args: []string{"-admin-url", both, "-session", "task-1"},
			want: "Opus 5.5 | Tollgate: set TOLLGATE_ADMIN_TOKEN to the admin token",
		},
		{
			name: "stdin not JSON", env: auth, stdin: "not json",
			args: []string{"-admin-url", one},
			want: "month $37.74 left of $50.00",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, stdout, stderr := runStatus(t, tt.env, tt.stdin, tt.args...)
			if code != exitOK {
				t.Fatalf("exit code %d, want %d; stderr: %s", code, exitOK, stderr)
			}
			if got := strings.TrimSuffix(stdout, "\n"); got != tt.want {
				t.Errorf("status line = %q, want %q", got, tt.want)
			}
			if stderr != "" {
				t.Errorf("stderr = %q, want empty", stderr)
			}
		})
	}
}

func TestStatuslineKeysQuery(t *testing.T) {
	events := []usage.Event{
		{TS: statusNow.Add(-72 * time.Hour), TenantID: "team", KeyID: "laptop", Status: 200, CostMicroUSD: 10_000_000},
		{TS: statusNow.Add(-20 * time.Minute), TenantID: "team", KeyID: "laptop", SessionID: "task-1", Status: 200, CostMicroUSD: 1_250_000},
		{TS: statusNow.Add(-10 * time.Minute), TenantID: "team", KeyID: "laptop", SessionID: "task-1", Status: 200, CostMicroUSD: 1_005_000},
		{TS: statusNow.Add(-5 * time.Minute), TenantID: "solo", KeyID: "phone", SessionID: "solo-task", Status: 200, CostMicroUSD: 123_456},
	}
	cfg, err := config.Parse("tollgate.yaml", []byte(statusConfig(teamTenant+soloTenant)), config.Env{LookupEnv: func(string) (string, bool) { return "key", true }})
	if err != nil {
		t.Fatal(err)
	}
	ix := usage.NewIndex(100)
	for _, e := range events {
		ix.Emit(e)
	}
	api := &admin.API{Index: ix, Config: cfg, Breakers: func() []telemetry.BreakerState { return nil }, Now: func() time.Time { return statusNow }}
	handler := admin.Handler(admin.Options{Metrics: http.NotFoundHandler(), Token: statusAdminToken, API: api.Handler()})
	newServer := func(ignoreKeysTenant bool) (*httptest.Server, *[]string) {
		var queries []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			queries = append(queries, r.URL.Path+"?"+r.URL.RawQuery)
			if ignoreKeysTenant && r.URL.Path == "/admin/v1/keys" {
				r2 := r.Clone(r.Context())
				q := r2.URL.Query()
				q.Del("tenant")
				r2.URL.RawQuery = q.Encode()
				handler.ServeHTTP(w, r2)
				return
			}
			handler.ServeHTTP(w, r)
		}))
		t.Cleanup(srv.Close)
		return srv, &queries
	}
	newSrv, newQueries := newServer(false)
	oldSrv, oldQueries := newServer(true)
	keysQuery := func(queries []string) string {
		for _, q := range queries {
			if strings.HasPrefix(q, "/admin/v1/keys") {
				return q
			}
		}
		return ""
	}
	env := map[string]string{envAdminToken: statusAdminToken, "NO_COLOR": "1"}
	run := func(srvURL string, queries *[]string, args ...string) string {
		*queries = nil
		code, stdout, stderr := runStatus(t, env, "", append([]string{"-admin-url", srvURL}, args...)...)
		if code != exitOK || stderr != "" {
			t.Fatalf("%s: exit code %d, stderr %q", args, code, stderr)
		}
		return strings.TrimSuffix(stdout, "\n")
	}
	tests := []struct {
		name      string
		args      []string
		want      string
		wantQuery string
	}{
		{
			name: "tenant flag", args: []string{"-tenant", "team"},
			want: "month $37.74 left of $50.00", wantQuery: "/admin/v1/keys?tenant=team",
		},
		{
			name: "session tenant", args: []string{"-session", "task-1"},
			want: "session $2.74 left of $5.00 | month $37.74 left of $50.00", wantQuery: "/admin/v1/keys?tenant=team",
		},
		{
			name: "unknown tenant", args: []string{"-tenant", "nobody"},
			want: `Tollgate: the configuration has no tenant "nobody"`, wantQuery: "/admin/v1/keys?tenant=nobody",
		},
		{
			name: "new session with two tenants", args: []string{"-session", "new-task"},
			want: "Tollgate: no request in this session yet", wantQuery: "/admin/v1/keys?",
		},
		{
			name: "no session with two tenants",
			want: "Tollgate: no request in this session yet", wantQuery: "/admin/v1/keys?",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := run(newSrv.URL, newQueries, tt.args...); got != tt.want {
				t.Errorf("status line = %q, want %q", got, tt.want)
			}
			if got := keysQuery(*newQueries); got != tt.wantQuery {
				t.Errorf("keys request = %q, want %q", got, tt.wantQuery)
			}
		})
	}
	// An old server ignores the tenant parameter of /admin/v1/keys and
	// returns all tenants. The command must find its tenant in that list.
	for _, tt := range []struct {
		name      string
		args      []string
		want      string
		wantQuery string
	}{
		{"tenant flag", []string{"-tenant", "team"}, "month $37.74 left of $50.00", "/admin/v1/keys?tenant=team"},
		{"session tenant", []string{"-session", "task-1"}, "session $2.74 left of $5.00 | month $37.74 left of $50.00", "/admin/v1/keys?tenant=team"},
		{"unknown tenant", []string{"-tenant", "nobody"}, `Tollgate: the configuration has no tenant "nobody"`, "/admin/v1/keys?tenant=nobody"},
	} {
		t.Run("old server "+tt.name, func(t *testing.T) {
			if got := run(oldSrv.URL, oldQueries, tt.args...); got != tt.want {
				t.Errorf("old server status line = %q, want %q", got, tt.want)
			}
			if got := keysQuery(*oldQueries); got != tt.wantQuery {
				t.Errorf("old server keys request = %q, want %q", got, tt.wantQuery)
			}
		})
	}
}

func TestStatuslineColor(t *testing.T) {
	events := []usage.Event{
		{TS: statusNow.Add(-time.Minute), TenantID: "team", KeyID: "laptop", SessionID: "warn", Status: 200, CostMicroUSD: 3_000_000},
		{TS: statusNow.Add(-time.Minute), TenantID: "team", KeyID: "laptop", SessionID: "used", Status: 200, CostMicroUSD: 5_000_000},
	}
	url := statusAdmin(t, teamTenant, events...)
	env := map[string]string{envAdminToken: statusAdminToken}
	tests := []struct{ session, want string }{
		// The warning ratio of the configuration is 0.5: $3 of $5 is past it.
		{"warn", ansiYellow + "session $2.00 left of $5.00" + ansiReset + " | month $42.00 left of $50.00"},
		{"used", ansiRed + "session $0.00 left of $5.00" + ansiReset + " | month $42.00 left of $50.00"},
		{"fresh", "session $5.00 left of $5.00 | month $42.00 left of $50.00"},
	}
	for _, tt := range tests {
		_, stdout, _ := runStatus(t, env, "", "-admin-url", url, "-session", tt.session)
		if got := strings.TrimSuffix(stdout, "\n"); got != tt.want {
			t.Errorf("session %s: status line = %q, want %q", tt.session, got, tt.want)
		}
	}
}

func TestStatuslineAdminErrors(t *testing.T) {
	down := "http://" + freeAddr(t)
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/admin/v1/keys") {
			_, _ = w.Write([]byte("{not json"))
			return
		}
		http.Error(w, "fail", http.StatusInternalServerError)
	}))
	t.Cleanup(broken.Close)
	env := map[string]string{"NO_COLOR": "1"}
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"admin down", []string{"-admin-url", down, "-session", "s"}, "Tollgate: the admin API at " + down + " does not answer"},
		{"status 500", []string{"-admin-url", broken.URL, "-session", "s"}, "Tollgate: the admin API returned status 500"},
		{"bad JSON", []string{"-admin-url", broken.URL}, "Tollgate: the admin API sent data that is not valid"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, stdout, _ := runStatus(t, env, "", tt.args...)
			if code != exitOK {
				t.Errorf("exit code %d, want %d, so that Claude Code shows the line", code, exitOK)
			}
			if got := strings.TrimSuffix(stdout, "\n"); got != tt.want {
				t.Errorf("status line = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestStatuslineUsage(t *testing.T) {
	code, _, stderr := runStatus(t, nil, "", "-admin-url", "localhost:9090")
	if code != exitUsage {
		t.Errorf("exit code %d, want %d", code, exitUsage)
	}
	checkContains(t, "stderr", stderr, `The admin address "localhost:9090" is not valid.`)
	code, _, stderr = runStatus(t, nil, "", "extra")
	if code != exitUsage {
		t.Errorf("exit code %d, want %d", code, exitUsage)
	}
	checkContains(t, "stderr", stderr, `The argument "extra" is not known.`)
}

func TestUSD(t *testing.T) {
	tests := []struct {
		micro int64
		want  string
	}{{0, "$0.00"}, {-5, "$0.00"}, {9_999, "$0.00"}, {10_000, "$0.01"}, {2_745_000, "$2.74"}, {50_000_000, "$50.00"}, {1_234_567_890_000, "$1234567.89"}}
	for _, tt := range tests {
		if got := usd(tt.micro); got != tt.want {
			t.Errorf("usd(%d) = %q, want %q", tt.micro, got, tt.want)
		}
	}
}
