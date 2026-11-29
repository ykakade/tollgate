package server

import (
	"context"
	"net/http"

	"github.com/ykakade/tollgate/internal/budget"
)

// downgradeHeader is the response header that names the route model that
// replaced the requested model (ADR 0035).
const downgradeHeader = "X-Tollgate-Downgraded-To"

// The reasons of a downgrade, for the log.
const (
	// downgradeNearLimit means that the spend of a budget, with the
	// reservation of the request, reached the downgrade ratio.
	downgradeNearLimit = "near_limit"
	// downgradeNoBudget means that a hard budget had no money left for
	// the requested model, but had money for the cheaper model.
	downgradeNoBudget = "no_budget"
)

// downgradeRoute returns the cheaper route of the requested route for the
// tenant, or nil if the tenant has no downgrade for it. Only metered
// endpoints have a cost, so only they downgrade.
func (s *Server) downgradeRoute(ep endpoint, tp *tenantPolicy, rt *route) *route {
	if !ep.metered || !tp.downgrade.On() {
		return nil
	}
	to, ok := tp.downgrade.Models[rt.model]
	if !ok {
		return nil
	}
	return s.routes[routeKey{ep.api, to}]
}

// nearLimit returns the index in a.used of the first budget whose spend,
// with the reservation of the request, is at ratio of its limit or more.
// It returns -1 if no budget is near its limit, or if the decision came
// from the local store, which has no budget spend.
func nearLimit(a *admission, ratio float64) int {
	if a.decision.Local {
		return -1
	}
	for j, b := range a.used {
		threshold := int64(ratio * float64(b.LimitUSD))
		if a.decision.Spend[j] >= threshold {
			return j
		}
	}
	return -1
}

// downgrade sends the request to the route alt instead of the requested
// route. It records the change for the response header, the access log,
// the usage event and the metrics. b is the budget that caused the
// downgrade, and spend is its spend in micro-USD.
func (s *Server) downgrade(ctx context.Context, x *exchange, f *flow, alt *route, b budget.Use, spend int64, reason string) {
	tp := s.tenants[x.identity.TenantID]
	s.logger.WarnContext(ctx, "budget downgrade",
		"request_id", x.id,
		"tenant_id", x.identity.TenantID,
		"route_model", f.rt.model,
		"downgraded_to", alt.model,
		"reason", reason,
		"window", b.Window,
		"limit_micro_usd", int64(b.LimitUSD),
		"spend_micro_usd", spend,
		"at_ratio", tp.downgrade.AtRatio,
		"key_id", b.KeyID,
	)
	s.metrics.BudgetDowngrade(f.rt.model, alt.model, b.Window)
	x.downgradedTo = alt.model
	f.rt, f.list = alt, &alt.all
	f.bodies = make([][]byte, len(alt.all.targets))
}

// setDowngradeHeader sets the downgrade header if the request was
// downgraded.
func setDowngradeHeader(x *exchange) {
	if x.downgradedTo == "" {
		return
	}
	if x.limitHeader == nil {
		x.limitHeader = make(http.Header)
	}
	x.limitHeader.Set(downgradeHeader, x.downgradedTo)
	x.w.Header().Set(downgradeHeader, x.downgradedTo)
}
