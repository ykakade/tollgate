package server

import (
	"context"
	"fmt"
	"net/http"

	"github.com/ykakade/tollgate/internal/budget"
	"github.com/ykakade/tollgate/internal/config"
	"github.com/ykakade/tollgate/internal/preflight"
	"github.com/ykakade/tollgate/internal/runaway"
	"github.com/ykakade/tollgate/internal/telemetry"
)

// Settings of runaway agent detection (ADR 0034).
const (
	// runawayEntries is the largest number of refusals that the guard
	// keeps.
	runawayEntries = 10_000
	// runawayTTL is the time that the guard keeps a refusal after its last
	// use: the lifetime of a session budget.
	runawayTTL = budget.SessionTTL
)

// checkRunaway stops an agent that repeats the same failed tool use (ADR
// 0034 and ADR 0040). It runs before the limit check, so a refused request reserves no
// money and uses no rate limit. If the request cannot continue, it sends
// the error response and returns false.
func (s *Server) checkRunaway(ctx context.Context, x *exchange, ep endpoint, pre *preflight.Request) bool {
	if s.runaway == nil || !ep.metered {
		return true
	}
	rc := s.runawayCfg
	var msgs runaway.Messages = pre
	var f runaway.Finding
	var ok bool
	if ep.responses {
		// The conversation of a Responses API request is in its input
		// items (ADR 0040).
		items := pre.InputItems()
		msgs = items
		f, ok = runaway.ScanResponses(items, rc.Turns)
	} else {
		f, ok = runaway.Scan(ep.api, pre, rc.Turns)
	}
	if !ok || f.Repeats < rc.Repeats {
		return true
	}
	key := x.identity.TenantID + "\x00" + x.session + "\x00" + f.Key
	outcome := s.runaway.Check(key, f, msgs, s.now())
	if outcome == runaway.Trip {
		s.logger.WarnContext(ctx, "runaway agent detected",
			"request_id", x.id,
			"tenant_id", x.identity.TenantID,
			"session_id", x.session,
			"tool", f.Tool,
			"repeats", f.Repeats,
			"turns", f.Turns,
			"mode", rc.Mode,
		)
	}
	if outcome == runaway.Resume || rc.Mode == config.ModeSoft {
		return true
	}
	x.denied = "runaway"
	s.metrics.LimitRejection(telemetry.LimitRunaway)
	x.fail(http.StatusUnprocessableEntity, runawayMessage(x.session, f), 0)
	return false
}

// runawayMessage is the error message of a request that runaway agent
// detection refused.
func runawayMessage(session string, f runaway.Finding) string {
	who := "The agent"
	if session != "" {
		who = fmt.Sprintf("The agent of the session %q", session)
	}
	return fmt.Sprintf("%s repeats a failed tool use, so Tollgate stopped the request. "+
		"The tool %q failed with the same input and the same result in %d of the last %d tool turns. "+
		"Tell the agent to use a different method, or correct the cause of the failure. Then send a changed request.",
		who, f.Tool, f.Repeats, f.Turns)
}
