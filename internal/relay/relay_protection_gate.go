package relay

import (
	"net/http"
	"regexp"
	"strings"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
)

// Manual tests carry a request-local copy. They never consume an automatic
// recovery slot or compete with normal requests on the channel.
func (h *relayHandlerPhases) protectionSkip(ch *dbmodel.Channel) bool {
	if h.internalTestChannel != nil {
		ch.DisableCircuitBreaker = true
		return false
	}
	last := h.iter.Index()+1 >= h.iter.Len()
	if (last && ch.ResolveCircuitMode() != dbmodel.CircuitModeGentle) || (h.req != nil && h.req.interventionKeyID > 0) {
		return false
	}
	var state dbmodel.AttemptStatus
	var remaining time.Duration
	if last {
		if v, allowed := balancer.AdmitLastCandidateRest(ch.ID); !allowed {
			state, remaining = dbmodel.AttemptStatus(v.State), time.Until(time.UnixMilli(v.UntilMs))
		}
	} else {
		state, remaining = restDecision(ch, h.apiKeyID, h.clientSessionKey)
	}
	if state == "" {
		return false
	}
	h.iter.SkipWithStatus(ch.ID, ch.Name, state, string(state), remaining)
	h.recordRoutingTryStart(ch.ID, ch.Name, int(ch.Type), h.iter.Item().ModelName, false, h.iter.IsStickyChannel(ch.ID))
	h.recordRoutingTryEnd(string(state), 0, "", 0, int(remaining.Seconds()))
	return true
}

func restDecision(ch *dbmodel.Channel, apiKeyID int, session string) (dbmodel.AttemptStatus, time.Duration) {
	mode := ch.ResolveCircuitMode()
	if mode == dbmodel.CircuitModeDirect {
		return "", 0
	}
	if mode == dbmodel.CircuitModeGentle {
		if view, allowed := balancer.AdmitRest(ch.ID); !allowed {
			return dbmodel.AttemptStatus(view.State), time.Until(time.UnixMilli(view.UntilMs))
		}
		return "", 0
	}
	if d := balancer.CallerBackoff(ch.ID, apiKeyID, session); d > 0 {
		return dbmodel.AttemptResting, d
	}
	return "", 0
}

func peerResting(req *relayRequest, ch *dbmodel.Channel) bool {
	state, _ := restDecision(ch, req.apiKeyID, req.clientSessionKey)
	return state != ""
}

// Only a plain server-busy envelope is affirmative evidence that the channel-wide
// minute was inferred locally. Extra fields, other messages, codes, and provider
// wait hints are deliberately not interpreted as permission to shorten a stop.
const busyMessage = `"message"\s*:\s*"(?i:(?:(?:[a-z]+ )?(?:upstream|server|backend|service) (?:is )?)?(?:temporarily )?(?:busy|overloaded|unavailable|at capacity)\.?)"`
const serverType = `"type"\s*:\s*"server_error"`

var busyEnvelope = regexp.MustCompile(`^\s*\{\s*"error"\s*:\s*\{\s*(?:` + busyMessage + `\s*,\s*` + serverType + `|` + serverType + `\s*,\s*` + busyMessage + `)\s*\}\s*\}\s*$`)

func gentleBusyWithoutProviderStop(status int, err error) bool {
	up := upstreamErrorOf(err)
	if status != http.StatusTooManyRequests || up == nil || up.statusCode != status || up.hasRetryAfter ||
		!busyEnvelope.MatchString(up.body) || hasProtectionRiskText(strings.ToLower(up.body)) {
		return false
	}
	// The operator's matching rule and the normal referee still take precedence.
	d := judgeFailureEvidence(err, status, true, false)
	return d.Rescue && d.RuleID == "upstream.rate_limited"
}

func recordProtection(ch *dbmodel.Channel, keyID, apiKeyID int, session, name, endpoint, capability string, status int, err error, duration time.Duration, observedKey ...dbmodel.ChannelKey) {
	if ch == nil {
		return
	}
	if len(observedKey) > 0 {
		// Generation-fenced check + write in one credential commit boundary; a
		// late old-generation failure can never install or broadly reset new state.
		recordObservedProtection(ch, keyID, apiKeyID, session, name, endpoint, capability, status, err, duration, observedKey[0])
		return
	}
	mode := ch.ResolveCircuitMode()
	if mode == dbmodel.CircuitModeDirect {
		return
	}
	retryAfter, _ := retryAfterFromError(err)
	outage := classifyProtection(status, err, retryAfter) == protectionOutage
	target := balancer.CircuitProbeTarget{ChannelID: ch.ID, KeyID: keyID, Model: name, Endpoint: endpoint, Capability: capability}
	if mode == dbmodel.CircuitModeGentle && gentleBusyWithoutProviderStop(status, err) {
		balancer.RecordGentleBusyFailure(target, apiKeyID, session, duration, ch.MaxRestSeconds)
	} else {
		balancer.RecordProtectedFailure(target, apiKeyID, session, status, retryAfter, duration, mode == dbmodel.CircuitModeGentle, outage, ch.MaxRestSeconds)
	}
}

// Normalization sets DisableCircuitBreaker for gentle as well: that legacy bit
// disables the hard breaker, not gentle's key selection/rest. Keep existing
// eligibility for direct; do not add an alternate candidate or retry.
func automaticChannelKeys(ch *dbmodel.Channel) []dbmodel.ChannelKey {
	if ch.DisableCircuitBreaker && ch.ResolveCircuitMode() == dbmodel.CircuitModeDirect {
		return ch.GetAllEnabledChannelKeys()
	}
	return ch.GetAvailableChannelKeys()
}
