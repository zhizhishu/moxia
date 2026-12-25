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
// observed key generation is still current.
func recordObservedFailureHealth(channelID int, key dbmodel.ChannelKey, modelName string, statusCode int, duration time.Duration, err error) {
	if channelID <= 0 || !observedChannelKeyCurrent(key) {
		return
	}
	retryAfter, _ := retryAfterFromError(err)
	balancer.RecordRuntimeFailure(channelID, key.ID, modelName, statusCode, duration, retryAfter)
	balancer.RecordFailureWithStatus(channelID, key.ID, modelName, statusCode)
	applyCircuitErrorRules(channelID, key.ID, modelName, statusCode, err)
	if !observedChannelKeyCurrent(key) {
		balancer.ResetScoped(channelID, key.ID, modelName)
	}
}

func applyCircuitErrorRulesForObservedKey(channelID int, key dbmodel.ChannelKey, modelName string, statusCode int, err error, endpoint, capability string) {
	if channelID <= 0 || !observedChannelKeyCurrent(key) {
		return
	}
	applyCircuitErrorRulesScoped(channelID, key.ID, modelName, statusCode, err, endpoint, capability)
	if !observedChannelKeyCurrent(key) {
		balancer.ResetScoped(channelID, key.ID, modelName)
	}
}

// rollbackObservedHold removes a hold that landed after its observed key
// generation was retired (the rotation hook may have already run).
func rollbackObservedHold(channelID, keyID int, modelName, scope string) {
	switch scope {
	case dbmodel.CircuitRuleScopeModel:
		balancer.ResetScoped(channelID, keyID, modelName)
	case dbmodel.CircuitRuleScopeKey:
		balancer.ResetScoped(channelID, keyID, "")
	case dbmodel.CircuitRuleScopeChannel:
		balancer.ResetScoped(channelID, 0, "")
	}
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
		ra.collectResponse()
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
