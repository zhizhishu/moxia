package relay

import (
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
	if h.iter.Index()+1 >= h.iter.Len() || (h.req != nil && h.req.interventionKeyID > 0) {
		return false
	}
	state, remaining := restDecision(ch, h.apiKeyID, h.clientSessionKey)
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

func recordProtection(ch *dbmodel.Channel, keyID, apiKeyID int, session, name, endpoint, capability string, status int, err error, duration time.Duration) {
	mode := ch.ResolveCircuitMode()
	if mode == dbmodel.CircuitModeDirect {
		return
	}
	retryAfter, _ := retryAfterFromError(err)
	outage := classifyProtection(status, err, retryAfter) == protectionOutage
	target := balancer.CircuitProbeTarget{ChannelID: ch.ID, KeyID: keyID, Model: name, Endpoint: endpoint, Capability: capability}
	balancer.RecordProtectedFailure(target, apiKeyID, session, status, retryAfter, duration, mode == dbmodel.CircuitModeGentle, outage, ch.MaxRestSeconds)
}
