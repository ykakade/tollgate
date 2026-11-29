package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"time"

	"github.com/ykakade/tollgate/internal/alert"
	"github.com/ykakade/tollgate/internal/budget"
	"github.com/ykakade/tollgate/internal/config"
)

// keyPolicy holds the budgets and the spend alerts of one key.
type keyPolicy struct {
	budgets []config.Budget
	// alerts is nil if the key has no alerts.
	alerts *alertPolicy
}

// alertPolicy holds the spend alerts of a tenant or a key (ADR 0037).
type alertPolicy struct {
	// ratios are in ascending order.
	ratios []float64
	// webhook is nil if the alerts have no webhook.
	webhook *alert.Webhook
}

// newAlertPolicy returns the alert policy of a, or nil if a has no ratio.
func newAlertPolicy(a config.Alerts) *alertPolicy {
	if !a.On() {
		return nil
	}
	p := &alertPolicy{ratios: slices.Clone(a.AtRatios)}
	slices.Sort(p.ratios)
	if a.Webhook.On() {
		p.webhook = &alert.Webhook{URL: a.Webhook.URL, Secret: []byte(a.Webhook.Secret.Value())}
	}
	return p
}

// hasWebhook reports whether the configuration has an alert webhook.
func hasWebhook(tenants []config.Tenant) bool {
	for _, t := range tenants {
		if t.Alerts.Webhook.On() {
			return true
		}
		for _, k := range t.Keys {
			if k.Alerts.Webhook.On() {
				return true
			}
		}
	}
	return false
}

// owners returns the tenant and, if the key has budgets, the key, with
// their budgets. A request must fit in the budgets of each owner.
func (tp *tenantPolicy) owners(tenant, keyID string) []budget.Owner {
	out := []budget.Owner{{Tenant: tenant, Budgets: tp.budgets}}
	if kp := tp.keys[keyID]; kp != nil && len(kp.budgets) > 0 {
		out = append(out, budget.Owner{Tenant: tenant, KeyID: keyID, Budgets: kp.budgets})
	}
	return out
}

// alertsOf returns the alert policy of the owner of the budget u, or nil.
func (tp *tenantPolicy) alertsOf(u budget.Use) *alertPolicy {
	if u.KeyID == "" {
		return tp.alerts
	}
	if kp := tp.keys[u.KeyID]; kp != nil {
		return kp.alerts
	}
	return nil
}

// checkBudgets updates the spend gauges of the month budgets of the
// request, and fires each spend alert whose threshold the spend reached
// for the first time in the window (ADR 0037). spend holds the spend of
// each budget of the admission. A hard budget at denied refused the
// request: its spend counts as the full limit.
func (s *Server) checkBudgets(ctx context.Context, x *exchange, a *admission, spend []int64, denied int) {
	if a.decision.Local {
		return
	}
	tenant := x.identity.TenantID
	tp := s.tenants[tenant]
	now := s.now()
	for j, u := range a.used {
		if u.Window == config.WindowMonth {
			s.metrics.BudgetSpend(tenant, u.KeyID, u.Window, spend[j])
		}
		ap := tp.alertsOf(u)
		if ap == nil {
			continue
		}
		limit := int64(u.LimitUSD)
		reached := spend[j]
		if j == denied {
			reached = max(reached, limit)
		}
		for _, r := range ap.ratios {
			if reached < int64(r*float64(limit)) {
				break
			}
			key := budget.AlertKey(a.budgets[j].Key, r)
			if s.claimAlert(ctx, key, a.budgets[j].TTL, now) {
				s.fireAlert(ctx, x, u, r, spend[j], ap, key, now)
			}
		}
	}
}

// claimAlert reports whether this request fires the alert with the claim
// key. Each Tollgate copy first claims the alert in its own memory, so
// that it asks the shared store at most one time for each alert. The
// shared store makes the alert fire one time for all copies. If the store
// fails, the alert fires, so that a store failure does not lose it.
func (s *Server) claimAlert(ctx context.Context, key string, ttl time.Duration, now time.Time) bool {
	if ok, _ := s.alertSeen.Claim(ctx, key, ttl, now); !ok {
		return false
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleTimeout)
	defer cancel()
	ok, err := s.store.Claim(cctx, key, ttl, now)
	if err != nil {
		s.logger.WarnContext(ctx, "alert claim failed", "error", err.Error())
		return true
	}
	return ok
}

// fireAlert writes the alert to the log and the metrics, and queues it
// for the webhook of the policy.
func (s *Server) fireAlert(ctx context.Context, x *exchange, u budget.Use, ratio float64, spend int64, ap *alertPolicy, key string, now time.Time) {
	sum := sha256.Sum256([]byte(key))
	spend = max(spend, 0)
	e := alert.Event{
		ID:            hex.EncodeToString(sum[:16]),
		Time:          now.UTC(),
		TenantID:      x.identity.TenantID,
		KeyID:         u.KeyID,
		Budget:        u.Owner(),
		Window:        u.Window,
		Period:        u.Period,
		Mode:          u.Mode,
		Threshold:     ratio,
		SpendMicroUSD: spend,
		LimitMicroUSD: int64(u.LimitUSD),
		SpendUSD:      config.USD(spend).String(),
		LimitUSD:      u.LimitUSD.String(),
	}
	s.logger.WarnContext(ctx, "budget alert",
		"request_id", x.id,
		"alert_id", e.ID,
		"tenant_id", e.TenantID,
		"key_id", e.KeyID,
		"budget", e.Budget,
		"window", e.Window,
		"period", e.Period,
		"mode", e.Mode,
		"threshold", ratio,
		"limit_micro_usd", e.LimitMicroUSD,
		"spend_micro_usd", e.SpendMicroUSD,
	)
	s.metrics.BudgetAlert(e.TenantID, e.KeyID, e.Window, ratio)
	if ap.webhook != nil && s.alerts != nil {
		s.alerts.Send(ap.webhook, e)
	}
}

// closeAlerts stops the alert webhook sender, after it sent the queued
// alerts or when ctx ends.
func (s *Server) closeAlerts(ctx context.Context) error {
	if s.alerts == nil {
		return nil
	}
	return s.alerts.Close(ctx)
}

// setBudgetLimits sets the limit gauge of each month budget in the
// configuration.
func (s *Server) setBudgetLimits(tenants []config.Tenant) {
	set := func(tenant, key string, budgets []config.Budget) {
		for _, b := range budgets {
			if b.Window == config.WindowMonth {
				s.metrics.BudgetLimit(tenant, key, b.Window, int64(b.LimitUSD))
			}
		}
	}
	for _, t := range tenants {
		set(t.ID, "", t.Budgets)
		for _, k := range t.Keys {
			set(t.ID, k.ID, k.Budgets)
		}
	}
}
