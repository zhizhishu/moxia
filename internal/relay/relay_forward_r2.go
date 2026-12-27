package relay

import (
	"context"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// metricsOnlyInbound wraps an inbound adapter after a committed failure so the
// later collectResponse pass in settleCommittedFailure sees no response to
// publish. The failed attempt's metrics/usage are captured exactly once, from
// the wrapped adapter, when that later collectResponse pass runs: that pass
// happens after attempt() has stamped the upstream end (markUpstreamEnd), so
// the metrics tail is never counted as upstream time. Collecting here inside
// forward() would run before that stamp. Failed/truncated turns must not
// promote a half transcript or session owner.
type metricsOnlyInbound struct {
	model.Inbound
	ra        *relayAttempt
	collected bool
}

func (m *metricsOnlyInbound) GetInternalResponse(context.Context) (*model.InternalLLMResponse, error) {
	if m != nil && m.ra != nil && !m.collected {
		m.collected = true
		m.ra.collectResponseMetricsOnlyFrom(m.Inbound)
	}
	return nil, nil
}

// finishCommittedFailureMetricsOnly is called from forward() when a response
// handler failed after meaningful downstream content was already delivered.
// It commits only metrics/billing inputs (the same usage the channel/user will
// be settled on) and suppresses the history/transcript publication that the
// generic failure settlement would otherwise perform via collectResponse.
func (ra *relayAttempt) finishCommittedFailureMetricsOnly(err error) error {
	if err == nil || ra == nil || !ra.wroteMeaningfulDownstream {
		return err
	}
	if ra.metrics == nil || ra.inAdapter == nil {
		return err
	}
	if _, wrapped := ra.inAdapter.(*metricsOnlyInbound); wrapped {
		return err
	}
	// Do not collect here: forward() returns before the upstream end is stamped.
	// The wrapper collects metrics on the later settleCommittedFailure pass.
	ra.inAdapter = &metricsOnlyInbound{Inbound: ra.inAdapter, ra: ra}
	return err
}

// collectResponseMetricsOnlyFrom mirrors collectResponseMetricsOnly but reads
// the supplied inbound adapter, so a metricsOnlyInbound wrapper can collect
// from the adapter it replaced without recursing into itself.
func (ra *relayAttempt) collectResponseMetricsOnlyFrom(in model.Inbound) {
	if ra == nil || in == nil || ra.metrics == nil {
		return
	}
	ctx := context.Background()
	if ra.c != nil && ra.c.Request != nil {
		ctx = ra.c.Request.Context()
	}
	internalResponse, err := in.GetInternalResponse(ctx)
	if err != nil || internalResponse == nil {
		return
	}
	internalResponse = ra.restoreInternalResponseTexts(internalResponse)
	modelName := ""
	if ra.internalRequest != nil {
		modelName = ra.internalRequest.Model
	}
	ra.metrics.setInternalResponse(internalResponse, modelName, true)
	if ra.internalRequest != nil && ra.internalRequest.ServiceTier != nil {
		ra.metrics.RequestServiceTier = *ra.internalRequest.ServiceTier
	}
	ra.metrics.CommitUpstreamDeclaredModel(ra.upstreamDeclaredModel)
	ra.metrics.CommitUpstreamEnvelope(ra.upstreamEnvelope)
	ra.metrics.CommitUpstreamIdentity(ra.upstreamSystemFingerprint, ra.upstreamServiceTier)
}
