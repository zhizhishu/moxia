package relay

import (
	"context"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// metricsOnlyInbound wraps an inbound adapter after a committed failure so the
// later collectResponse pass in settleCommittedFailure sees no response to
// publish. The failed attempt's metrics/usage were already captured exactly once
// by collectResponseMetricsOnly; failed/truncated turns must not promote a
// half transcript or session owner.
type metricsOnlyInbound struct {
	model.Inbound
}

func (metricsOnlyInbound) GetInternalResponse(context.Context) (*model.InternalLLMResponse, error) {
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
	if _, wrapped := ra.inAdapter.(metricsOnlyInbound); wrapped {
		return err
	}
	ra.collectResponseMetricsOnly()
	ra.inAdapter = metricsOnlyInbound{Inbound: ra.inAdapter}
	return err
}
