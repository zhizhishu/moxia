package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

const dispatchGuardKey = "moxia.internal.relay.dispatch-guard"

type rescueDispatchGuard struct {
	scope      op.RescueDispatchScope
	sessionKey string
	mu         sync.Mutex

	fallback bool
	denied   bool
	cancel   context.CancelFunc
}

func (h *relayHandlerPhases) installDispatchGuard() {
	if h.internalTestChannel != nil {
		return // Only the in-process channel test can provide this object.
	}
	h.requestState.bindClientSessionKey(h.clientSessionKey)
	if scope := originalDispatchScope(h.c, h.apiKeyID, h.userID, h.requestModel, h.originRoute, h.anthropicAliases); scope != nil {
		h.c.Set(dispatchGuardKey, &rescueDispatchGuard{scope: *scope, sessionKey: h.clientSessionKey})
	}
}

func originalDispatchScope(c *gin.Context, keyID, userID int, requestModel string, origin routeGroupResult, aliases []string) *op.RescueDispatchScope {
	// Identity-less in-process invocations have no external API principal. The
	// public route always runs APIKeyAuth, which sets both IDs and request_type.
	if keyID == 0 && userID == 0 && c.GetString("request_type") == "" {
		return nil
	}
	s := op.RescueDispatchScope{
		KeyID: keyID, UserID: userID, RequestModel: requestModel,
		RouteModel: origin.Group.Name, Aliases: append([]string(nil), aliases...),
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
		s.RouteModel = requestModel
	}
	if origin.AccessRouteUsed {
		s.OriginalTargets = append(s.OriginalTargets, origin.Group.Items...)
	}
	s.FreezeOwnerSource()
	if v, ok := c.Get("user"); ok {
		// The authenticated owner snapshot predates route selection. If the
		// master was removed between those reads, it cannot become site-default.
		if owner, ok := v.(dbmodel.User); ok && owner.ID == s.UserID && s.PlanID != 0 && owner.DefaultAccessPlanID == s.PlanID {
			s.OwnerMaster = true
		}
	}
	// A paused user/session has no dispatch authority at all. Returning an
	// invalid scope reuses the existing fail-closed send boundary (standalone
	// paths and rescue) instead of adding a second forwarding chain.
	headerSession := ""
	if c.Request != nil {
		headerSession = deriveClientSessionKeyFromHeaders(c.Request.Header)
	}
	if userPauseBlocksDispatch(c, s.UserID, headerSession) {
		return &op.RescueDispatchScope{}
	}
	return &s
}

func dispatchGuard(c *gin.Context) *rescueDispatchGuard {
	if c == nil {
		return nil
	}
	v, _ := c.Get(dispatchGuardKey)
	g, _ := v.(*rescueDispatchGuard)
	return g
}

// Bind the controlled attempt; even its first serial send may follow a blocking audit.
func (h *relayHandlerPhases) bindDispatchAttempt(cancel context.CancelFunc) {
	g := dispatchGuard(h.c)
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.fallback = !h.originRoute.PlanMembersOnly && !h.group.PlanRoute &&
		(h.triedReturnGroup || (!h.originRoute.AccessRouteUsed && h.originRoute.AccessRouteRule != nil))
	g.cancel = cancel
}

// Racer-local requests share the guard via their server-created gin context. A
// refusal cancels THIS controlled attempt (including sibling hedges), not the
// client context used for the unified terminal response.
func (g *rescueDispatchGuard) authorizeDispatch(ctx context.Context, ra *relayAttempt, wire string) error {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.pauseActive(ctx) {
		g.denied = true
		if g.cancel != nil {
			g.cancel()
		}
		return errRescuePlanRevoked
	}
	if g.denied {
		return errRescuePlanRevoked
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if ra.channel != nil && ra.channel.ID > 0 && wire != "" && g.originallyAllowed(ra.channel.ID, wire) {
		if err := g.scope.CheckPreparedDispatch(ctx, ra.channel.ID, wire, g.fallback, ra.usedKey); err == nil {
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

// Preserve the original plan intersection when a channel override changes its
// target. A spill to a new channel still needs the existing pool check in op.
func (g *rescueDispatchGuard) originallyAllowed(channelID int, wire string) bool {
	if !g.scope.PlanRoute {
		return true
	}
	originalChannel := false
	for _, target := range g.scope.OriginalTargets {
		if target.ChannelID == channelID {
			originalChannel = true
			if strings.EqualFold(dbmodel.CleanOneMillionCapabilityModelName(target.ModelName), dbmodel.CleanOneMillionCapabilityModelName(wire)) {
				return true
			}
		}
	}
	return g.fallback && !originalChannel
}

// All serializers and body overrides have finished. Read the target using
// the protocol actually being sent, without consuming or logging the payload.
func (ra *relayAttempt) authorizePreparedRequest(req *http.Request) error {
	g := dispatchGuard(relayAttemptGin(ra))
	if g == nil {
		return nil
	}
	wire := ""
	if ra.channel != nil && ra.channel.Type == outbound.OutboundTypeGemini && !ra.embeddingRequest() {
		wire = geminiDispatchModel(req, ra.resolveRuntimeModel())
	} else {
		// Snapshot Body itself and send those exact bytes, not a possibly
		// stale GetBody replay closure from an earlier serialization pass.
		if body, err := snapshotOutboundRequestBody(req); err == nil {
			wire = jsonDispatchModel(bytes.NewReader(body))
		}
	}
	return g.authorizeDispatch(req.Context(), ra, wire)
}

// The Gemini adapters send /v1beta/<resource>:<method>. Only the choice
// between bare and qualified spelling comes from routing, never the target.
func geminiDispatchModel(req *http.Request, routed string) string {
	if req.URL == nil {
		return ""
	}
	path := req.URL.Path
	i := strings.LastIndex(path, "/v1beta/")
	if i < 0 {
		return ""
	}
	resource, method, ok := strings.Cut(path[i+len("/v1beta/"):], ":")
	if !ok || (method != "generateContent" && method != "streamGenerateContent" && method != "predict") {
		return ""
	}
	for _, segment := range strings.Split(resource, "/") {
		if segment == "" || segment == "." || segment == ".." || strings.TrimSpace(segment) != segment {
			return ""
		}
	}
	if !strings.Contains(routed, "/") {
		name, found := strings.CutPrefix(resource, "models/")
		if !found || strings.Contains(name, "/") {
			return ""
		}
		return name
	}
	return resource
}

type dispatchSkipValue struct{}

func (*dispatchSkipValue) UnmarshalJSON([]byte) error { return nil }

// Treat absent, duplicate or non-string model fields as indeterminate. Skip
// unrelated values without materializing message histories or images as maps.
func jsonDispatchModel(body io.Reader) string {
	dec := json.NewDecoder(body)
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return ""
	}
	var name string
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return ""
		}
		field, ok := key.(string)
		if !ok {
			return ""
		}
		if strings.EqualFold(field, "model") {
			if field != "model" || name != "" || dec.Decode(&name) != nil || name == "" || name != strings.TrimSpace(name) {
				return ""
			}
		} else if dec.Decode(&dispatchSkipValue{}) != nil {
			return ""
		}
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return ""
	}
	if _, err := dec.Token(); err != io.EOF {
		return ""
	}
	return name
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
	if g == nil {
		return true
	}
	if g.pauseActive(h.c.Request.Context()) {
		h.lastErr, h.fatalClientErr = errRescuePlanRevoked, errRescuePlanRevoked
		return false
	}
	if !g.scope.PlanRoute {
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
	if g.pauseActive(h.c.Request.Context()) {
		h.lastErr, h.fatalClientErr = errRescuePlanRevoked, errRescuePlanRevoked
		return false
	}
	if err := g.scope.CheckDispatch(h.c.Request.Context(), 0, "", false); err != nil {
		h.lastErr, h.fatalClientErr = errRescuePlanRevoked, errRescuePlanRevoked
		return false
	}
	return true
}
