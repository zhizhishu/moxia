package relay

import (
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// 只在主中继绑定；独立媒体入口保持零值。
func (m *RelayMetrics) bindAuditLogs(audit *requestAuditPlan, policy *policyReplayPlan) {
	if m == nil {
		return
	}
	if audit != nil {
		audit.logID = m.LogID
	}
	if policy != nil {
		policy.logID = m.LogID
	}
}

func (h *relayHandlerPhases) finishPolicyReplayBlock() bool {
	return h.finishLocalBlock("policy:replay")
}

func (h *relayHandlerPhases) finishAuditBlock() bool {
	writeRequestAuditBlockedWithOptions(
		h.c,
		h.inboundType,
		h.requestModel,
		internalRequestPrefersStream(h.internalRequest),
		h.requestAudit.blockResponseOptions(),
	)
	outcome := h.requestAudit.outcome
	reason := "audit"
	for _, method := range outcome.Methods {
		if !method.Blocked {
			continue
		}
		reason = method.Method
		for _, finding := range outcome.Findings {
			if finding.Method == method.Method && finding.Action == requestaudit.ActionBlock {
				reason += ":" + finding.RuleID
				break
			}
		}
		break
	}
	return h.finishLocalBlock(reason)
}

// 不走 Save 的上游统计、计费和重试路径。错误详情只保留在管理员策略字段。
func (h *relayHandlerPhases) finishLocalBlock(reason string) bool {
	ctx := h.c.Request.Context()
	settleAuditBlocked(ctx)
	h.requestState.markBlocked()
	h.routingLastHTTPStatus = h.c.Writer.Status()
	row := buildPreUpstreamRelayLog(ctx, h.c, h.inboundType, h.internalRequest,
		dbmodel.RelayLogErrorCodeRequestAuditBlocked, preUpstreamErrorStrategy("local_request_audit", reason),
		h.routingLastHTTPStatus, "request blocked by local audit")
	// The candidate already carries the mapped model. Only the frozen ingress
	// name belongs in the request column, including on policy replay.
	row.RequestModelName = h.requestModel
	if row.ActualModelName == h.requestModel {
		row.ActualModelName = "" // No distinct target and no dispatch.
	}
	row.ID = h.metrics.LogID
	if err := op.RelayLogAdd(ctx, row); err != nil {
		log.Warnf("failed to save blocked relay log: %v", err)
	}
	return true
}
