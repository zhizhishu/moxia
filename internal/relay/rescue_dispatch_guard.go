package relay

import (
	"context"
	"sync"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

const dispatchGuardKey = "moxia.internal.relay.dispatch-guard"

type rescueDispatchGuard struct {
	scope op.RescueDispatchScope
	mu    sync.Mutex

	attempts int
	first    bool
	fallback bool
	denied   bool
	cancel   context.CancelFunc
}

func (h *relayHandlerPhases) installDispatchGuard() {
	if h.internalTestChannel != nil {
		return // Only the in-process channel test can provide this object.
	}
	// Identity-less in-process invocations have no external API principal. The
	// public route always runs APIKeyAuth, which sets both IDs and request_type.
	if h.apiKeyID == 0 && h.userID == 0 && h.c.GetString("request_type") == "" {
		return
	}
	origin := h.originRoute
	s := op.RescueDispatchScope{
		KeyID: h.apiKeyID, UserID: h.userID, RequestModel: h.requestModel,
		RouteModel: origin.Group.Name, Aliases: append([]string(nil), h.anthropicAliases...),
		Explicit: origin.PlanMembersOnly, PlanRoute: origin.AccessRouteUsed,
	}
	if origin.AccessPlan != nil {
		s.PlanID = origin.AccessPlan.ID
		s.HadMembers = len(origin.AccessPlan.MemberChannelIDs) != 0
	}
	if rule := origin.AccessRouteRule; rule != nil {
		s.RuleID = rule.ID
		s.RouteModel = rule.RequestModel
	}
	if s.RouteModel == "" {
		s.RouteModel = h.requestModel
	}
	if origin.AccessRouteUsed {
		s.OriginalTargets = append(s.OriginalTargets, origin.Group.Items...)
	}
	s.FreezeOwnerSource()
	if v, ok := h.c.Get("user"); ok {
		// The authenticated owner snapshot predates route selection. If the
		// master was removed between those reads, it cannot become site-default.
		if owner, ok := v.(dbmodel.User); ok && owner.ID == s.UserID && s.PlanID != 0 && owner.DefaultAccessPlanID == s.PlanID {
			s.OwnerMaster = true
		}
	}
	h.c.Set(dispatchGuardKey, &rescueDispatchGuard{scope: s})
}

func dispatchGuard(c *gin.Context) *rescueDispatchGuard {
	if c == nil {
		return nil
	}
	v, _ := c.Get(dispatchGuardKey)
	g, _ := v.(*rescueDispatchGuard)
	return g
}

// Called before the candidate gets a gate ticket, not after an actual send:
// requeue after a gate-only first sweep is a genuine redispatch.
func (h *relayHandlerPhases) bindDispatchAttempt(cancel context.CancelFunc) {
	g := dispatchGuard(h.c)
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.attempts++
	g.first = g.attempts == 1 && h.iter.Index() == 0 && !h.gateRequeued && !h.triedReturnGroup &&
		!h.rescueDispatchPending && !h.operatorRescueRequested && h.req.interventionKeyID == 0
	g.fallback = !h.originRoute.PlanMembersOnly && !h.group.PlanRoute &&
		(h.triedReturnGroup || (!h.originRoute.AccessRouteUsed && h.originRoute.AccessRouteRule != nil))
	g.cancel = cancel
}

// Racer-local requests share the guard via their server-created gin context. A
// refusal cancels THIS controlled attempt (including sibling hedges), not the
// client context used for the unified terminal response.
func (ra *relayAttempt) authorizeDispatch(ctx context.Context) error {
	g := dispatchGuard(relayAttemptGin(ra))
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.denied {
		return errRescuePlanRevoked
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	first := g.first
	g.first = false
	// Only the immediate initial serial send may reuse entrance authorization.
	// Every hedge (including wave one), adapter retry, gate requeue, manual switch
	// and subsequent serial send checks its own actual channel/model.
	if first && ra.channel != nil && !ra.channel.RaceMode {
		return nil
	}
	if ra.channel != nil && ra.channel.ID > 0 {
		if err := g.scope.CheckPreparedDispatch(ctx, ra.channel.ID, ra.resolveRuntimeModel(), g.fallback, ra.usedKey); err == nil {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err // A canceled losing hedge isn't a revocation.
		}
	}
	g.denied = true
	if g.cancel != nil {
		g.cancel()
	}
	return errRescuePlanRevoked
}

func (h *relayHandlerPhases) stopDeniedDispatch(result attemptResult) bool {
	g := dispatchGuard(h.c)
	if g == nil || result.Success || result.Written {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.denied {
		return false
	}
	h.lastErr, h.fatalClientErr = errRescuePlanRevoked, errRescuePlanRevoked
	return true
}

// If cached selection returns no candidates, distinguish temporary local routing
// state from authoritative removal of the last originally allowed plan target.
func (h *relayHandlerPhases) hasCurrentDispatchTarget() bool {
	g := dispatchGuard(h.c)
	if g == nil || !g.scope.PlanRoute {
		return true
	}
	for _, item := range g.scope.OriginalTargets {
		if err := g.scope.CheckDispatch(h.c.Request.Context(), item.ChannelID, item.ModelName, false); err == nil {
			return true
		}
	}
	h.lastErr, h.fatalClientErr = errRescuePlanRevoked, errRescuePlanRevoked
	return false
}

// Recheck the principal before reselecting, even if a stale routing cache has
// no candidate left and the final send boundary would otherwise never run.
func (h *relayHandlerPhases) dispatchPrincipalCurrent() bool {
	g := dispatchGuard(h.c)
	if g == nil {
		return true
	}
	if err := g.scope.CheckDispatch(h.c.Request.Context(), 0, "", false); err != nil {
		h.lastErr, h.fatalClientErr = errRescuePlanRevoked, errRescuePlanRevoked
		return false
	}
	return true
}
