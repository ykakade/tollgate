package server

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ykakade/tollgate/internal/budget"
	"github.com/ykakade/tollgate/internal/config"
	"github.com/ykakade/tollgate/internal/limiter"
	"github.com/ykakade/tollgate/internal/preflight"
	"github.com/ykakade/tollgate/internal/pricing"
	"github.com/ykakade/tollgate/internal/provider"
	"github.com/ykakade/tollgate/internal/redact"
	"github.com/ykakade/tollgate/internal/telemetry"
	"github.com/ykakade/tollgate/internal/usage"
)

// Settings of the limit checks.
const (
	// storeRetryAfter is the retry-after value, in seconds, of the 503
	// response when the limit store is not available.
	storeRetryAfter = 5
	// settleTimeout is the longest time for the settle call after a
	// response.
	settleTimeout = 2 * time.Second
	// pingTimeout is the longest time for the store check of /readyz.
	pingTimeout = time.Second
)

// tenantPolicy is the configuration of one tenant.
type tenantPolicy struct {
	models  map[string]bool
	limits  config.Limits
	budgets []config.Budget
	// redactor masks personal data in the requests of the tenant, or is
	// nil.
	redactor *redact.Redactor
	// downgrade holds the model downgrade of the tenant (ADR 0035).
	downgrade config.Downgrade
	// alerts holds the spend alerts of the tenant budgets, or is nil.
	alerts *alertPolicy
	// keys holds the policy of each key with a budget (ADR 0037).
	keys map[string]*keyPolicy
}

// admission is the result of the limit check of one request.
type admission struct {
	// prices and ests hold the price and the estimate of each target. est
	// covers the estimate of each target, so the reservation covers each
	// target (ADR 0021 and ADR 0038).
	prices  []*pricing.Entry
	ests    []budget.Estimate
	est     budget.Estimate
	rates   []limiter.Rate
	budgets []limiter.Budget
	// used holds the configured budget of each entry in budgets.
	used     []budget.Use
	decision limiter.Decision
	// sticky is the key of the sticky routing entry of the session, or "".
	sticky string
	list   *targetList
}

// counted reports whether the request uses the store.
func (a *admission) counted() bool {
	return len(a.rates) > 0 || len(a.budgets) > 0 || a.sticky != ""
}

// cacheRatio returns the cache ratio of the session, in permille, from the
// sticky routing entry that Admit read (ADR 0038).
func (a *admission) cacheRatio() int64 {
	return limiter.CacheRatio(a.decision.Sticky)
}

// reserved returns the reservation of budget j: what Admit added to its
// counter.
func (a *admission) reserved(j int) int64 {
	if j < len(a.decision.Reserved) {
		return a.decision.Reserved[j]
	}
	return a.budgets[j].Amount
}

// admit checks the rate limits and budgets of the request and reserves its
// estimated cost. If the tenant has a downgrade and a budget is near its
// limit, admit changes the route of f to the cheaper route (ADR 0035). If
// the request cannot continue, admit sends the error response and returns
// false.
func (s *Server) admit(ctx context.Context, x *exchange, f *flow) (admitted *admission) {
	tenant := x.identity.TenantID
	tp := s.tenants[tenant]
	now := s.now()
	if month := budget.MonthPeriod(now); month != budget.MonthPeriod(x.start) {
		x.budgetMonth = month
	}
	bodyLen := len(f.bodies[0])
	a, req := s.newAdmission(x, f.ep, tp, f.list, f.pre, bodyLen, now)
	if !a.counted() {
		a.decision.Allowed = true
		return a
	}

	// Until the caller receives the admission, this function owns its
	// settlement. Header and downgrade reporting can panic after Admit.
	defer func() {
		if admitted == nil && a.decision.Allowed {
			s.settle(ctx, x, a)
		}
	}()
	d, err := s.store.Admit(ctx, req)
	if err != nil {
		s.storeDown(x, err)
		return nil
	}
	a.decision = d
	if alt := s.downgradeRoute(f.ep, tp, f.rt); alt != nil {
		list := &alt.all
		switch j := nearLimit(a, tp.downgrade.AtRatio); {
		case d.Allowed && j >= 0:
			// The reservation of the requested model stays in the
			// counters, and settle replaces it with the real cost. Only
			// the targets and their prices change.
			a.price(s, list, f.pre, bodyLen, now)
			s.downgrade(ctx, x, f, alt, a.used[j], d.Spend[j], downgradeNearLimit)
		case !d.Allowed && d.DeniedRate < 0 && d.DeniedBudget >= 0:
			// The denied Admit changed no counter, so the request can
			// try again with the cheaper route.
			j := d.DeniedBudget
			b, req := s.newAdmission(x, f.ep, tp, list, f.pre, bodyLen, now)
			bd, err := s.store.Admit(ctx, req)
			if err != nil {
				s.storeDown(x, err)
				return nil
			}
			if bd.Allowed {
				used, spend := a.used[j], d.Spend[j]
				b.decision = bd
				a, d = b, bd
				s.downgrade(ctx, x, f, alt, used, spend, downgradeNoBudget)
			}
		}
	}
	x.limitHeader = rateHeader(d)
	for k, v := range x.limitHeader {
		x.w.Header()[k] = v
	}
	sessionHeader(x, a)
	setDowngradeHeader(x)
	if d.Allowed {
		s.warnSoftBudgets(ctx, x, a)
		return a
	}
	switch {
	case d.DeniedRate >= 0:
		r := a.rates[d.DeniedRate]
		secs := int(d.RetryAfter / time.Second)
		var msg string
		switch {
		case r.Key == budget.TokensKey(tenant) && r.Cost > r.Limit:
			msg = fmt.Sprintf("The request needs about %d tokens, but the tenant %q has a limit of %d tokens per minute. Make the request smaller, or increase limits.tokens_per_minute.", r.Cost, tenant, r.Limit)
		case r.Key == budget.TokensKey(tenant):
			msg = fmt.Sprintf("The tenant %q used its limit of %d tokens per minute. Wait %d seconds. Then send the request again.", tenant, r.Limit, secs)
		default:
			msg = fmt.Sprintf("The tenant %q sent its limit of %d requests per minute. Wait %d seconds. Then send the request again.", tenant, r.Limit, secs)
		}
		x.denied = "rate_limit"
		if r.Key == budget.TokensKey(tenant) {
			s.metrics.LimitRejection(telemetry.LimitTokens)
		} else {
			s.metrics.LimitRejection(telemetry.LimitRequests)
		}
		x.fail(http.StatusTooManyRequests, msg, secs)
	default:
		b := a.used[d.DeniedBudget]
		x.denied = "budget_" + b.Window
		if b.KeyID != "" {
			x.denied = "key_budget_" + b.Window
		}
		s.metrics.LimitRejection(telemetry.LimitBudget)
		x.fail(http.StatusPaymentRequired, budgetMessage(x, b, d.Spend[d.DeniedBudget]), 0)
		s.checkBudgets(ctx, x, a, d.Spend, d.DeniedBudget)
	}
	return nil
}

// budgetMessage returns the message of the 402 response when the hard
// budget b has no money for the request. It names the budget: of the
// tenant or of the key.
func budgetMessage(x *exchange, b budget.Use, spend int64) string {
	tenant, limit, sp := x.identity.TenantID, b.LimitUSD, config.USD(spend)
	switch {
	case b.KeyID != "" && b.Window == config.WindowSession:
		return fmt.Sprintf("The session %q of the key %q does not have sufficient budget for this request. The session budget of the key is %s USD, and the spend is %s USD. Start a new session, or increase the limit_usd of the session budget of the key.", x.session, b.KeyID, limit, sp)
	case b.KeyID != "":
		return fmt.Sprintf("The key %q of the tenant %q does not have sufficient budget for this request. The month budget of the key is %s USD, and the spend is %s USD. Wait for the next month, or increase the limit_usd of the month budget of the key.", b.KeyID, tenant, limit, sp)
	case b.Window == config.WindowSession:
		return fmt.Sprintf("The session %q does not have sufficient budget for this request. The session budget of the tenant %q is %s USD, and the spend is %s USD. Start a new session, or increase the limit_usd of the session budget.", x.session, tenant, limit, sp)
	default:
		return fmt.Sprintf("The tenant %q does not have sufficient budget for this request. The month budget is %s USD, and the spend is %s USD. Wait for the next month, or increase the limit_usd of the month budget.", tenant, limit, sp)
	}
}

// newAdmission returns the admission of the request with the targets of
// list, and the request to the limit store.
func (s *Server) newAdmission(x *exchange, ep endpoint, tp *tenantPolicy, list *targetList, pre *preflight.Request, bodyLen int, now time.Time) (*admission, *limiter.Request) {
	tenant := x.identity.TenantID
	a := &admission{}
	a.est = a.price(s, list, pre, bodyLen, now)
	if ep.metered {
		a.budgets, a.used = budget.Budgets(tp.owners(tenant, x.identity.KeyID), x.session, now, a.est)
	} else {
		// The response has no usage, so the request reserves nothing.
		a.est = budget.Estimate{}
	}
	a.rates = budget.Rates(tenant, tp.limits, a.est.Tokens(), ep.metered)
	req := &limiter.Request{Now: now, Rates: a.rates, Budgets: a.budgets}
	a.sticky = stickyRequest(req, tenant, x.session, list, ep.metered, len(a.budgets) > 0)
	return a, req
}

// price sets the targets of the admission to list, with the price and the
// estimate of each target. It returns an estimate that covers each target
// at each cache ratio, so that a reservation of it covers each target (ADR
// 0021 and ADR 0038).
func (a *admission) price(s *Server, list *targetList, pre *preflight.Request, bodyLen int, now time.Time) budget.Estimate {
	a.list = list
	a.prices, a.ests = nil, nil
	input := pre.EstimateInputTokens(bodyLen)
	for _, t := range list.targets {
		price := s.prices.Find(t.Provider, t.kind, t.Model, now)
		a.prices = append(a.prices, price)
		a.ests = append(a.ests, budget.NewEstimate(price, input, pre.MaxTokens, s.reserveOutput))
	}
	return budget.Cover(a.ests)
}

// storeDown sends the 503 response when the limit store is not available.
func (s *Server) storeDown(x *exchange, err error) {
	x.err = err
	x.fail(http.StatusServiceUnavailable, fmt.Sprintf("Tollgate cannot check the budget of the tenant %q, because the limit store is not available. Send the request again later.", x.identity.TenantID), storeRetryAfter)
}

// warnSoftBudgets logs a warning for each soft budget that the request
// took over its limit.
func (s *Server) warnSoftBudgets(ctx context.Context, x *exchange, a *admission) {
	if a.decision.Local {
		return
	}
	for i, b := range a.used {
		if b.Mode == config.ModeSoft && a.decision.Spend[i] > int64(b.LimitUSD) {
			s.logger.WarnContext(ctx, "soft budget exceeded",
				"request_id", x.id,
				"tenant_id", x.identity.TenantID,
				"key_id", b.KeyID,
				"budget", b.Owner(),
				"window", b.Window,
				"limit_micro_usd", int64(b.LimitUSD),
				"spend_micro_usd", a.decision.Spend[i],
			)
		}
	}
}

// rateHeader returns the rate limit headers for the limit with the least
// room left.
func rateHeader(d limiter.Decision) http.Header {
	if len(d.Rates) == 0 {
		return nil
	}
	best := 0
	for i, r := range d.Rates {
		// Compare remaining/limit without division.
		if r.Remaining*d.Rates[best].Limit < d.Rates[best].Remaining*r.Limit {
			best = i
		}
	}
	r := d.Rates[best]
	return http.Header{
		"Ratelimit-Limit":     {strconv.FormatInt(r.Limit, 10)},
		"Ratelimit-Remaining": {strconv.FormatInt(r.Remaining, 10)},
		"Ratelimit-Reset":     {strconv.FormatInt(int64((r.Reset+time.Second-1)/time.Second), 10)},
	}
}

// settle replaces the estimates of the request with its real usage and
// cost, with the price of the target that served it. It runs after the
// response, also when the client disconnected. If the response stopped
// early, the usage can be lower than what the provider charges, so the
// request keeps at least the estimated cost of that target.
func (s *Server) settle(ctx context.Context, x *exchange, a *admission) {
	var tokens int64
	if x.usageKnown && x.served >= 0 {
		x.cost = budget.Charge(a.prices[x.served], x.chargedUsage(), x.report(), a.ests[x.served], a.cacheRatio())
		tokens = totalTokens(x.usage)
		if x.prevTarget >= 0 && x.prevTarget != x.served {
			x.switched = true
			x.cacheLoss = cacheLoss(a.prices[x.served], x.usage)
		}
	}
	if !a.counted() || !a.decision.Allowed {
		return
	}
	s.warnSession(ctx, x, a)
	st := &limiter.Settlement{Now: s.now(), Minute: a.decision.Minute, Local: a.decision.Local}
	if a.sticky != "" && x.served >= 0 && x.status >= 200 && x.status < 300 {
		t := a.list.targets[x.served]
		ratio := a.cacheRatio()
		if x.usageKnown && !x.estimated {
			if r, ok := budget.CacheRatio(x.usage); ok {
				ratio = r
			}
		}
		st.Sticky = &limiter.Entry{Key: a.sticky, Value: limiter.StickyValue(stickyValue(x.served, t), ratio), TTL: t.cacheTTL}
	}
	for _, r := range a.rates {
		if r.Key == budget.TokensKey(x.identity.TenantID) {
			st.Rates = append(st.Rates, limiter.Adjust{Key: r.Key, Delta: tokens - r.Cost})
		}
	}
	spend := make([]int64, len(a.budgets))
	for j, b := range a.budgets {
		st.Budgets = append(st.Budgets, limiter.Adjust{Key: b.Key, Delta: x.cost - a.reserved(j), TTL: b.TTL})
		spend[j] = a.decision.Spend[j] - a.reserved(j) + x.cost
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleTimeout)
	defer cancel()
	if err := s.store.Settle(sctx, st); err != nil {
		s.logger.WarnContext(ctx, "settle failed", "request_id", x.id, "error", err.Error())
		return
	}
	s.checkBudgets(ctx, x, a, spend, -1)
}

// report returns how much of the usage of the response the provider
// reported (ADR 0039).
func (x *exchange) report() budget.Report {
	switch {
	case !x.estimated && !x.incomplete:
		return budget.Complete
	case x.inputExact:
		return budget.InputOnly
	default:
		return budget.Estimated
	}
}

// chargedUsage returns the usage for the charge of the request: the usage
// of the response, and for a response that did not report its full usage,
// at least the output that Tollgate received.
func (x *exchange) chargedUsage() provider.Usage {
	u := x.usage
	if x.report() != budget.Complete {
		u.OutputTokens = max(u.OutputTokens, x.outputSeen)
	}
	return u
}

func totalTokens(u provider.Usage) int64 {
	return u.InputTokens + u.OutputTokens + u.CacheReadTokens + u.CacheWriteTokens
}

// event returns the usage event of the request.
func (x *exchange) event() usage.Event {
	e := usage.Event{
		RequestID:          x.id,
		TS:                 x.start.UTC(),
		TenantID:           x.identity.TenantID,
		KeyID:              x.identity.KeyID,
		SessionID:          x.session,
		RouteModel:         x.routeModel,
		Provider:           x.provider,
		ProviderModel:      x.providerModel,
		Status:             x.status,
		Attempts:           x.attempts,
		Cache:              x.cacheLabel(),
		InputTokens:        x.usage.InputTokens,
		OutputTokens:       x.usage.OutputTokens,
		CacheReadTokens:    x.usage.CacheReadTokens,
		CacheWriteTokens:   x.usage.CacheWriteTokens,
		CacheWrite1hTokens: x.usage.CacheWrite1hTokens,
		ReasoningTokens:    x.usage.ReasoningTokens,
		UsageEstimated:     x.estimated,
		CostMicroUSD:       x.cost,
		BudgetMonth:        x.budgetMonth,
		DurationMs:         time.Since(x.start).Milliseconds(),
		OverheadUs:         x.overhead.Microseconds(),
		SessionDerived:     x.sessionDerived,
		TargetSwitched:     x.switched,
		CacheLossMicroUSD:  x.cacheLoss,
		BudgetCutoff:       x.cutoff,
		DowngradedTo:       x.downgradedTo,
		Redacted:           x.mapping.Len(),
	}
	if x.ttft >= 0 {
		ms := x.ttft.Milliseconds()
		e.TTFTMs = &ms
	}
	return e
}

// storeState returns "ok" if the limit store answers, else "unavailable".
func (s *Server) storeState(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	if err := s.store.Ping(ctx); err != nil {
		return "unavailable"
	}
	return "ok"
}

// RestoreSpend adds the spend in sp to the limit store. Use it at start,
// before Serve, to rebuild the spend of a memory store from the usage
// file (ADR 0019). Do not use it with a Redis store: Redis keeps the spend
// when Tollgate stops.
func (s *Server) RestoreSpend(ctx context.Context, sp usage.Spend) error {
	now := s.now()
	st := &limiter.Settlement{Now: now}
	for tenant, cost := range sp.Month {
		if cost > 0 {
			st.Budgets = append(st.Budgets, limiter.Adjust{Key: budget.MonthKey(tenant, now), Delta: cost, TTL: budget.MonthTTL(now)})
		}
	}
	for _, ss := range sp.Sessions {
		if ss.Cost > 0 {
			ttl := budget.SessionTTL - now.Sub(ss.Last)
			st.Budgets = append(st.Budgets, limiter.Adjust{Key: budget.SessionKey(ss.TenantID, ss.SessionID), Delta: ss.Cost, TTL: ttl})
		}
	}
	// Only the keys with a budget have counters.
	for id, cost := range sp.KeyMonth {
		tenant, key, _ := strings.Cut(id, "/")
		if cost > 0 && s.keyBudget(tenant, key) {
			st.Budgets = append(st.Budgets, limiter.Adjust{Key: budget.KeyMonthKey(tenant, key, now), Delta: cost, TTL: budget.MonthTTL(now)})
		}
	}
	for _, ss := range sp.KeySessions {
		if ss.Cost > 0 && s.keyBudget(ss.TenantID, ss.KeyID) {
			ttl := budget.SessionTTL - now.Sub(ss.Last)
			st.Budgets = append(st.Budgets, limiter.Adjust{Key: budget.KeySessionKey(ss.TenantID, ss.KeyID, ss.SessionID), Delta: ss.Cost, TTL: ttl})
		}
	}
	if err := s.store.Settle(ctx, st); err != nil {
		return fmt.Errorf("restore spend: %w", err)
	}
	s.restoreSpendGauges(sp)
	return nil
}

// keyBudget reports whether the key of the tenant has a budget.
func (s *Server) keyBudget(tenant, key string) bool {
	tp := s.tenants[tenant]
	return tp != nil && tp.keys[key] != nil
}

// restoreSpendGauges sets the spend gauge of each month budget in the
// configuration to the spend that RestoreSpend added.
func (s *Server) restoreSpendGauges(sp usage.Spend) {
	for tenant, tp := range s.tenants {
		if hasMonth(tp.budgets) {
			s.metrics.BudgetSpend(tenant, "", config.WindowMonth, sp.Month[tenant])
		}
		for key, kp := range tp.keys {
			if hasMonth(kp.budgets) {
				s.metrics.BudgetSpend(tenant, key, config.WindowMonth, sp.KeyMonth[tenant+"/"+key])
			}
		}
	}
}

func hasMonth(budgets []config.Budget) bool {
	for _, b := range budgets {
		if b.Window == config.WindowMonth {
			return true
		}
	}
	return false
}
