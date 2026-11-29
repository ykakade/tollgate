// Package budget turns the limits and budgets of a tenant and of its keys
// into the counters of the limit store, and estimates the reservation of a
// request (ADR 0005, ADR 0018 and ADR 0037).
//
// All keys of a tenant have the tenant in a Redis hash tag, so that the
// Lua script of one request touches one Redis Cluster slot.
package budget

import (
	"strconv"
	"time"

	"github.com/ykakade/tollgate/internal/config"
	"github.com/ykakade/tollgate/internal/limiter"
	"github.com/ykakade/tollgate/internal/pricing"
	"github.com/ykakade/tollgate/internal/provider"
)

// SessionTTL is the lifetime of a session budget counter after its last
// change.
const SessionTTL = 24 * time.Hour

// monthGrace is the time that a month counter stays after the month ends.
const monthGrace = 7 * 24 * time.Hour

// maxSessionLen is the largest length of a session ID.
const maxSessionLen = 128

func tag(tenant string) string { return "{" + tenant + "}" }

// RequestsKey is the key prefix of the request rate counter of a tenant.
func RequestsKey(tenant string) string { return "tg:rl:req:" + tag(tenant) }

// TokensKey is the key prefix of the token rate counter of a tenant.
func TokensKey(tenant string) string { return "tg:rl:tok:" + tag(tenant) }

// MonthKey is the key of the month budget counter of a tenant for the
// month of t, in UTC.
func MonthKey(tenant string, t time.Time) string {
	return "tg:bud:" + tag(tenant) + ":month:" + MonthPeriod(t)
}

// SessionKey is the key of the session budget counter of a session.
func SessionKey(tenant, session string) string {
	return "tg:bud:sess:" + tag(tenant) + ":" + session
}

// KeyMonthKey is the key of the month budget counter of the key keyID of
// a tenant, for the month of t, in UTC. A key ID has no ":", so it cannot
// make the key of a tenant budget.
func KeyMonthKey(tenant, keyID string, t time.Time) string {
	return "tg:bud:" + tag(tenant) + ":key:" + keyID + ":month:" + MonthPeriod(t)
}

// KeySessionKey is the key of the session budget counter of the key keyID
// of a tenant in a session.
func KeySessionKey(tenant, keyID, session string) string {
	return "tg:bud:keysess:" + tag(tenant) + ":" + keyID + ":" + session
}

// MonthPeriod returns the month of t in UTC, in the form 2026-11.
func MonthPeriod(t time.Time) string { return t.UTC().Format("2006-01") }

// AlertKey is the key of the claim of a spend alert: the budget counter
// counterKey reached ratio of its limit (ADR 0037). The counter key has
// the window, so each window has its own claim.
func AlertKey(counterKey string, ratio float64) string {
	return "tg:alert:" + counterKey + ":" + strconv.FormatFloat(ratio, 'f', -1, 64)
}

// StickyKey is the key of the sticky routing entry of a session (ADR
// 0028).
func StickyKey(tenant, session string) string {
	return "tg:sticky:" + tag(tenant) + ":" + session
}

// MonthTTL is the lifetime of the month counter at t: to the end of the
// month in UTC and 7 days more.
func MonthTTL(t time.Time) time.Duration {
	u := t.UTC()
	next := time.Date(u.Year(), u.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	return next.Add(monthGrace).Sub(u)
}

// ValidSession reports whether s can be a session ID: 1 to 128 visible
// ASCII characters.
func ValidSession(s string) bool {
	if s == "" || len(s) > maxSessionLen {
		return false
	}
	for i := range len(s) {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// Rates returns the rate limits of a tenant for a request with an
// estimate of tokens. A limit of 0 has no counter. If metered is false,
// the request has no token count, and only the request limit applies.
func Rates(tenant string, l config.Limits, tokens int64, metered bool) []limiter.Rate {
	var out []limiter.Rate
	if l.RequestsPerMinute > 0 {
		out = append(out, limiter.Rate{Key: RequestsKey(tenant), Limit: l.RequestsPerMinute, Cost: 1})
	}
	if l.TokensPerMinute > 0 && metered {
		out = append(out, limiter.Rate{Key: TokensKey(tenant), Limit: l.TokensPerMinute, Cost: tokens})
	}
	return out
}

// Owners of a budget.
const (
	OwnerTenant = "tenant"
	OwnerKey    = "key"
)

// Use is the configured budget of one budget counter of a request.
type Use struct {
	config.Budget
	// KeyID is the key of a key budget, or "" for a budget of the tenant.
	KeyID string
	// Period names the window of the counter: the month in the form
	// 2026-11, or the session ID.
	Period string
}

// Owner returns OwnerKey for a key budget and OwnerTenant for a budget of
// the tenant.
func (u Use) Owner() string {
	if u.KeyID != "" {
		return OwnerKey
	}
	return OwnerTenant
}

// Owner is a tenant or a key, with its budgets.
type Owner struct {
	Tenant string
	// KeyID is "" for the tenant.
	KeyID   string
	Budgets []config.Budget
}

// Budgets returns the budget counters of a request with the estimate est,
// and the configured budget of each counter, for each owner in order. Each
// counter reserves est.Cost, less the part of est.Discount that the cache
// ratio of the session takes off (ADR 0038). A session budget applies only
// if the request has a session ID.
func Budgets(owners []Owner, session string, now time.Time, est Estimate) ([]limiter.Budget, []Use) {
	var out []limiter.Budget
	var used []Use
	for _, o := range owners {
		for _, b := range o.Budgets {
			lb := limiter.Budget{Limit: int64(b.LimitUSD), Amount: est.Cost, Discount: est.Discount, Hard: b.Mode == config.ModeHard}
			u := Use{Budget: b, KeyID: o.KeyID}
			switch b.Window {
			case config.WindowMonth:
				lb.TTL, u.Period = MonthTTL(now), MonthPeriod(now)
				if o.KeyID == "" {
					lb.Key = MonthKey(o.Tenant, now)
				} else {
					lb.Key = KeyMonthKey(o.Tenant, o.KeyID, now)
				}
			case config.WindowSession:
				if session == "" {
					continue
				}
				lb.TTL, u.Period = SessionTTL, session
				if o.KeyID == "" {
					lb.Key = SessionKey(o.Tenant, session)
				} else {
					lb.Key = KeySessionKey(o.Tenant, o.KeyID, session)
				}
			default:
				continue
			}
			out = append(out, lb)
			used = append(used, u)
		}
	}
	return out, used
}

// Estimate is the estimate of a request before it goes to the provider.
type Estimate struct {
	InputTokens  int64
	OutputTokens int64
	// Cost is the reservation in micro-USD if no input token is a prompt
	// cache read. It is 0 if the request has no price.
	Cost int64
	// Discount is the part of Cost that the prompt cache can take off:
	// Cost less the cost if all input tokens are cache reads.
	Discount int64
}

// Tokens returns the token count that the request adds to the token rate
// counter.
func (e Estimate) Tokens() int64 { return e.InputTokens + e.OutputTokens }

// At returns the reservation of the estimate at the cache ratio ratio, in
// permille (ADR 0038). The limit store uses the same formula.
func (e Estimate) At(ratio int64) int64 {
	return limiter.Budget{Amount: e.Cost, Discount: e.Discount}.Reserve(ratio)
}

// Split returns the usage of the input estimate at the cache ratio ratio:
// that part of the input tokens as cache reads, and the rest as input
// tokens.
func (e Estimate) Split(ratio int64) provider.Usage {
	ratio = min(max(ratio, 0), limiter.RatioScale)
	read := e.InputTokens * ratio / limiter.RatioScale
	return provider.Usage{InputTokens: e.InputTokens - read, CacheReadTokens: read}
}

// Cover returns an estimate whose reservation at each cache ratio is at
// least the reservation of each estimate in list: the largest Cost, and the
// largest cost with all input tokens as cache reads. The token counts are
// those of the estimate with the largest Cost. The reservation of a
// cache ratio r is (1 − r) × Cost + r × cached, and each estimate in list
// is below it at each r.
func Cover(list []Estimate) Estimate {
	var out Estimate
	var cached int64
	for i, e := range list {
		if i == 0 || e.Cost > out.Cost {
			out.InputTokens, out.OutputTokens, out.Cost = e.InputTokens, e.OutputTokens, e.Cost
		}
		cached = max(cached, e.Cost-e.Discount)
	}
	out.Discount = max(out.Cost-cached, 0)
	return out
}

// CacheRatio returns the part of the prompt of u that was a prompt cache
// read, in permille. The bool is false if u has no prompt tokens.
func CacheRatio(u provider.Usage) (int64, bool) {
	prompt := max(u.InputTokens, 0) + max(u.CacheReadTokens, 0) + max(u.CacheWriteTokens, 0)
	if prompt <= 0 {
		return 0, false
	}
	return max(u.CacheReadTokens, 0) * limiter.RatioScale / prompt, true
}

// NewEstimate returns the estimate of a request with the given input
// token estimate and output limit. The output part is the smaller of
// maxTokens and reserveOutput. If maxTokens is 0 (no limit in the
// request), it is reserveOutput. The price can be nil.
func NewEstimate(price *pricing.Entry, inputTokens, maxTokens, reserveOutput int64) Estimate {
	out := reserveOutput
	if maxTokens > 0 {
		out = min(maxTokens, reserveOutput)
	}
	e := Estimate{InputTokens: inputTokens, OutputTokens: out}
	if price != nil {
		e.Cost = price.Cost(provider.Usage{InputTokens: inputTokens, OutputTokens: out})
		cached := price.Cost(provider.Usage{CacheReadTokens: inputTokens, OutputTokens: out})
		e.Discount = max(e.Cost-cached, 0)
	}
	return e
}

// Report says how much of the usage of a response the provider reported.
type Report int

// The values of Report.
const (
	// Complete means that the provider reported the full usage.
	Complete Report = iota
	// InputOnly means that the provider reported the input usage, but the
	// response stopped before the final output usage, for example a
	// Messages API stream after its message_start event.
	InputOnly
	// Estimated means that the provider reported no input usage, so the
	// input usage is an estimate.
	Estimated
)

// Charge returns the cost to settle for a request with the usage u and
// the estimate est (ADR 0039):
//
//   - Complete: the cost of u.
//   - InputOnly: the cost of the input and cache usage of u, and of the
//     larger of the output of u and the reserved output, at the output
//     price. The provider can charge for output that Tollgate did not
//     receive.
//   - Estimated: the larger of the cost of u and the reservation of est at
//     the cache ratio ratio.
//
// The price can be nil.
func Charge(price *pricing.Entry, u provider.Usage, r Report, est Estimate, ratio int64) int64 {
	if price == nil {
		return 0
	}
	switch r {
	case InputOnly:
		u.OutputTokens = max(u.OutputTokens, est.OutputTokens)
		return price.Cost(u)
	case Estimated:
		return max(price.Cost(u), est.At(ratio))
	default:
		return price.Cost(u)
	}
}
