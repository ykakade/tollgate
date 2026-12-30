package main

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ykakade/tollgate/internal/config"
)

// The statusline command prints one line for the Claude Code status line:
// the model, and the money left in the session and month budgets. Claude
// Code runs it with a JSON description of the session on stdin. The budget
// data comes from the admin API, so the line shows the spend that this
// Tollgate process has in its usage index (see docs/admin-api.md).

// statusTimeout is the longest time for the admin API requests of one
// status line. Claude Code runs the command again on each update.
const statusTimeout = 2 * time.Second

// Limits of the data that the statusline command reads.
const (
	maxStatusInput = 1 << 20
	maxAdminBody   = 8 << 20
)

// ANSI colors of a budget in the status line.
const (
	ansiYellow = "\x1b[33m"
	ansiRed    = "\x1b[31m"
	ansiReset  = "\x1b[0m"
)

// adminBudget is a budget in the /admin/v1/keys response.
type adminBudget struct {
	Window        string `json:"window"`
	LimitUSD      string `json:"limit_usd"`
	SpendMicroUSD *int64 `json:"spend_micro_usd"`
}

// adminTenant is a tenant in the /admin/v1/keys response.
type adminTenant struct {
	ID      string        `json:"id"`
	Budgets []adminBudget `json:"budgets"`
}

// adminSession is a session in the /admin/v1/sessions response.
type adminSession struct {
	TenantID     string `json:"tenant_id"`
	CostMicroUSD int64  `json:"cost_micro_usd"`
	Budget       *struct {
		LimitMicroUSD int64   `json:"limit_micro_usd"`
		WarnRatio     float64 `json:"warn_ratio"`
	} `json:"budget"`
}

// budgetLine is the spend and the limit of one budget, in micro-USD.
type budgetLine struct {
	Spend int64
	Limit int64
}

// statusData is the content of the status line.
type statusData struct {
	// Err is a short message if the admin API gave no data.
	Err string
	// Waiting is true if the tenant is not known yet: the session has no
	// request, and the configuration has more than one tenant.
	Waiting bool
	Session string
	// SessionSpend is the spend of the session. SessionBudget is nil if
	// the tenant has no session budget.
	SessionSpend  int64
	SessionBudget *budgetLine
	MonthBudget   *budgetLine
	WarnRatio     float64
}

func runStatusline(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := newFlags("statusline", "statusline [-admin-url url] [-session id] [-tenant id]", stderr)
	adminFlag := fs.String("admin-url", "", "Address of the Tollgate admin API. The default is $"+envAdminURL+", or "+defaultAdminURL+".")
	sessionFlag := fs.String("session", "", "Session `ID`. The default is $"+envSession+", or the "+sessionHeader+" header in $"+envCustomHeaders+".")
	tenantFlag := fs.String("tenant", "", "Tenant `ID`. By default, the tenant of the session, or the only tenant of the configuration.")
	if code := parseFlags(fs, args, stderr); code >= 0 {
		return code
	}
	raw := firstNonEmpty(*adminFlag, getenv(envAdminURL), defaultAdminURL)
	adminURL, ok := baseURL(raw)
	if !ok {
		fmt.Fprintf(stderr, "The admin address %q is not valid. Use an http or https address, for example %s.\n", raw, defaultAdminURL)
		return exitUsage
	}
	session := firstNonEmpty(*sessionFlag, getenv(envSession), headerSession(getenv(envCustomHeaders)))

	model := statusModel(stdin)
	c := &adminClient{base: adminURL, token: getenv(envAdminToken), http: adminHTTPClient(adminURL)}
	ctx, cancel := context.WithTimeout(ctx, statusTimeout)
	defer cancel()
	st := fetchStatus(ctx, c, session, *tenantFlag)
	fmt.Fprintln(stdout, renderStatus(model, &st, getenv("NO_COLOR") == ""))
	return exitOK
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// headerSession returns the value of the session header in an
// ANTHROPIC_CUSTOM_HEADERS value, or "".
func headerSession(headers string) string {
	for line := range strings.SplitSeq(headers, "\n") {
		name, value, ok := strings.Cut(line, ":")
		if ok && strings.EqualFold(strings.TrimSpace(name), sessionHeader) {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// statusModel returns the display name of the model in the JSON that
// Claude Code sends on stdin, or "" if there is none.
func statusModel(stdin io.Reader) string {
	var in struct {
		Model struct {
			DisplayName string `json:"display_name"`
		} `json:"model"`
	}
	if err := json.UnmarshalRead(io.LimitReader(stdin, maxStatusInput), &in); err != nil {
		return ""
	}
	return in.Model.DisplayName
}

// adminHTTPClient returns the HTTP client of the admin URL. A loopback
// host does not ask for gzip, because compression adds CPU time on loopback.
func adminHTTPClient(raw string) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if u, err := url.Parse(raw); err == nil && isLoopbackHost(u.Hostname()) {
		transport.DisableCompression = true
	}
	return &http.Client{Transport: transport, Timeout: statusTimeout}
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// adminClient sends GET requests to the admin API.
type adminClient struct {
	base  string
	token string
	http  *http.Client
}

// get decodes the JSON response of path into v. It returns the HTTP status,
// or 0 if the admin API did not answer.
func (c *adminClient) get(ctx context.Context, path string, query url.Values, v any) (int, error) {
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, http.NoBody)
	if err != nil {
		return 0, fmt.Errorf("make request: %w", err)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("get %s: %w", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return resp.StatusCode, nil
	}
	if err := json.UnmarshalRead(io.LimitReader(resp.Body, maxAdminBody), v); err != nil {
		return resp.StatusCode, fmt.Errorf("decode %s: %w", path, err)
	}
	return resp.StatusCode, nil
}

// fetchStatus gets the budget data of the session from the admin API.
func fetchStatus(ctx context.Context, c *adminClient, session, tenant string) statusData {
	st := statusData{Session: session, WarnRatio: config.DefaultWarnRatio}
	var sess *adminSession
	if session != "" {
		q := url.Values{"session": {session}, "from": {time.Unix(0, 0).UTC().Format(time.RFC3339)}, "limit": {"1"}}
		if tenant != "" {
			q.Set("tenant", tenant)
		}
		var resp struct {
			Sessions []adminSession `json:"sessions"`
		}
		code, err := c.get(ctx, "/admin/v1/sessions", q, &resp)
		if msg := adminProblem(c.base, code, err); msg != "" {
			st.Err = msg
			return st
		}
		if len(resp.Sessions) > 0 {
			sess = &resp.Sessions[0]
		}
	}
	var keys struct {
		Tenants []adminTenant `json:"tenants"`
	}
	code, err := c.get(ctx, "/admin/v1/keys", nil, &keys)
	if msg := adminProblem(c.base, code, err); msg != "" {
		st.Err = msg
		return st
	}

	switch {
	case tenant != "":
	case sess != nil:
		tenant = sess.TenantID
	case len(keys.Tenants) == 1:
		tenant = keys.Tenants[0].ID
	default:
		st.Waiting = true
		return st
	}
	var t *adminTenant
	for i := range keys.Tenants {
		if keys.Tenants[i].ID == tenant {
			t = &keys.Tenants[i]
		}
	}
	if t == nil {
		st.Err = fmt.Sprintf("the configuration has no tenant %q", tenant)
		return st
	}
	if sess != nil {
		st.SessionSpend = sess.CostMicroUSD
	}
	for _, b := range t.Budgets {
		limit, ok := microUSD(b.LimitUSD)
		if !ok {
			continue
		}
		switch b.Window {
		case config.WindowMonth:
			var spend int64
			if b.SpendMicroUSD != nil {
				spend = *b.SpendMicroUSD
			}
			st.MonthBudget = &budgetLine{Spend: spend, Limit: limit}
		case config.WindowSession:
			if session != "" {
				st.SessionBudget = &budgetLine{Spend: st.SessionSpend, Limit: limit}
			}
		}
	}
	if sess != nil && sess.Budget != nil {
		if st.SessionBudget != nil {
			st.SessionBudget.Limit = sess.Budget.LimitMicroUSD
		}
		if sess.Budget.WarnRatio > 0 {
			st.WarnRatio = sess.Budget.WarnRatio
		}
	}
	return st
}

// adminProblem returns a short message for a failed admin API request, or
// "" if the request was successful.
func adminProblem(base string, code int, err error) string {
	switch {
	case code == 0:
		return fmt.Sprintf("the admin API at %s does not answer", base)
	case code == http.StatusUnauthorized:
		return "set " + envAdminToken + " to the admin token"
	case err != nil:
		return "the admin API sent data that is not valid"
	case code != http.StatusOK:
		return fmt.Sprintf("the admin API returned status %d", code)
	}
	return ""
}

// microUSD converts a limit_usd value of the admin API, such as "5.00", to
// micro-USD.
func microUSD(s string) (int64, bool) {
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f < 0 || math.IsInf(f, 0) {
		return 0, false
	}
	return int64(math.Round(f * 1e6)), true
}

// renderStatus returns the status line. With color, a budget is yellow
// from the warning ratio, and red when it has no money left.
func renderStatus(model string, st *statusData, color bool) string {
	var parts []string
	if model != "" {
		parts = append(parts, model)
	}
	switch {
	case st.Err != "":
		parts = append(parts, "Tollgate: "+st.Err)
	case st.Waiting:
		parts = append(parts, "Tollgate: no request in this session yet")
	default:
		n := len(parts)
		if st.SessionBudget != nil {
			parts = append(parts, budgetText("session", st.SessionBudget, st.WarnRatio, color))
		} else if st.Session != "" {
			parts = append(parts, "session "+usd(st.SessionSpend)+" spent")
		}
		if st.MonthBudget != nil {
			parts = append(parts, budgetText("month", st.MonthBudget, st.WarnRatio, color))
		}
		if len(parts) == n {
			parts = append(parts, "Tollgate: no budget")
		}
	}
	return strings.Join(parts, " | ")
}

func budgetText(window string, b *budgetLine, warnRatio float64, color bool) string {
	left := max(b.Limit-b.Spend, 0)
	text := window + " " + usd(left) + " left of " + usd(b.Limit)
	if !color {
		return text
	}
	switch {
	case left == 0:
		return ansiRed + text + ansiReset
	case b.Limit > 0 && float64(b.Spend) >= warnRatio*float64(b.Limit):
		return ansiYellow + text + ansiReset
	}
	return text
}

// usd formats an amount in micro-USD as dollars and cents, rounded down,
// so that the line never shows more money than is left.
func usd(micro int64) string {
	cents := max(micro, 0) / 10_000
	return fmt.Sprintf("$%d.%02d", cents/100, cents%100)
}
