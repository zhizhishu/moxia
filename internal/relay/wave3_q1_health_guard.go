package relay

import (
	"context"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
)

// observedChannelKeyCurrent reports whether a key snapshot observed by an
// in-flight request still matches the live published channel/key identity.
// Synthetic fixtures without persisted IDs keep the legacy behavior.
func observedChannelKeyCurrent(key dbmodel.ChannelKey) bool {
	if key.ID <= 0 || key.ChannelID <= 0 {
		return true
	}
	return op.ChannelKeyObservationCurrent(key)
}

// recordObservedFailureHealth applies the bypass-path health side effects
// (runtime cooldown, breaker failure, operator error rules) only while the
// observed key generation is still current. The check and every write happen in
// one balancer commit boundary; no post-check broad reset is used as undo.
func recordObservedFailureHealth(channelID int, key dbmodel.ChannelKey, modelName string, statusCode int, duration time.Duration, err error) {
	if channelID <= 0 {
		return
	}
	retryAfter, _ := retryAfterFromError(err)
	balancer.RecordObservedFailureHealth(channelID, key, modelName, statusCode, duration, retryAfter, circuitRuleEvidence(err))
}

func applyCircuitErrorRulesForObservedKey(channelID int, key dbmodel.ChannelKey, modelName string, statusCode int, err error, endpoint, capability string) {
	if channelID <= 0 {
		return
	}
	balancer.ApplyCircuitErrorRulesObserved(channelID, key, modelName, statusCode, circuitRuleEvidence(err), endpoint, capability)
}

// recordObservedProtection is the generation-fenced protection write used by
// sequential and race-winner paths. It mirrors recordProtection's policy but
// delegates the key-generation check and side effects to one commit boundary.
func recordObservedProtection(ch *dbmodel.Channel, keyID, apiKeyID int, session, name, endpoint, capability string, status int, err error, duration time.Duration, observedKey dbmodel.ChannelKey) {
	if ch == nil {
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
		balancer.RecordGentleBusyFailureObserved(target, apiKeyID, session, duration, ch.MaxRestSeconds, observedKey)
		return
	}
	balancer.RecordProtectedFailureObserved(target, apiKeyID, session, status, retryAfter, duration, mode == dbmodel.CircuitModeGentle, outage, ch.MaxRestSeconds, observedKey)
}

// upstreamCompletionEligibleForCommit separates a real upstream terminal from a
// client-side compatibility completion synthesized by the tool-call grace timer.
func (ra *relayAttempt) upstreamCompletionEligibleForCommit() bool {
	if ra == nil {
		return false
	}
	if reporter, ok := ra.outAdapter.(interface{ UpstreamTerminalObserved() bool }); ok {
		return reporter.UpstreamTerminalObserved()
	}
	return true
}

// collectResponseMetricsOnly collects the response for logging/billing without
// recording conversation sessions/transcripts. Used for committed failures and
// synthetic compatibility completions, which must not promote half history.
func (ra *relayAttempt) collectResponseMetricsOnly() {
	if ra == nil || ra.inAdapter == nil || ra.metrics == nil {
		return
	}
	ctx := context.Background()
	if ra.c != nil && ra.c.Request != nil {
		ctx = ra.c.Request.Context()
	}
	internalResponse, err := ra.inAdapter.GetInternalResponse(ctx)
	if err != nil || internalResponse == nil {
		return
	}
	internalResponse = ra.restoreInternalResponseTexts(internalResponse)
	modelName := ""
	if ra.internalRequest != nil {
		modelName = ra.internalRequest.Model
	}
	ra.metrics.SetInternalResponse(internalResponse, modelName)
	if ra.internalRequest != nil && ra.internalRequest.ServiceTier != nil {
		ra.metrics.RequestServiceTier = *ra.internalRequest.ServiceTier
	}
	ra.metrics.CommitUpstreamDeclaredModel(ra.upstreamDeclaredModel)
	ra.metrics.CommitUpstreamEnvelope(ra.upstreamEnvelope)
	ra.metrics.CommitUpstreamIdentity(ra.upstreamSystemFingerprint, ra.upstreamServiceTier)
}

func (ra *relayAttempt) commitSuccessfulResponseObservation() {
	if ra == nil {
		return
	}
	if ra.upstreamCompletionEligibleForCommit() {
		ra.commitCodexTurnState()
		ra.collectResponseWithCache(&ra.streamCacheRead)
		return
	}
	ra.collectResponseMetricsOnly()
}

// settleCommittedFailure surfaces an already-delivered stream failure and records
// the same real usage cost on the channel key that user billing will settle.
// Non-committed failures record their zero-cost key use at the original site.
func (ra *relayAttempt) settleCommittedFailure(committed bool, err error, localNoDispatch bool, key dbmodel.ChannelKey, statusCode int, usedAt int64) {
	if !committed {
		return
	}
	// Align the race-winner committed-failure path with the serial R2 path:
	// capture metrics/billing only, never publish a half transcript or session.
	ra.finishCommittedFailureMetricsOnly(err)
	writeCommittedStreamFailure(ra, err)
	ra.collectResponse()
	failureCost := 0.0
	if ra.metrics != nil {
		failureCost = ra.metrics.Stats.InputCost + ra.metrics.Stats.OutputCost
	}
	if !localNoDispatch {
		op.ChannelKeyRecordUse(key, statusCode, usedAt, failureCost)
	}
}
