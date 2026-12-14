package relay

// finishPolicyReplayBlock 是 Lane 2 政策复读拦截落主日志的预埋接缝；Lane 0 阶段维持原样返回。
func (h *relayHandlerPhases) finishPolicyReplayBlock() bool {
	return true
}

// finishAuditBlock 是 Lane 2 请求审查拦截落主日志与配额结算的预埋接缝；Lane 0 阶段维持原样拒答返回。
func (h *relayHandlerPhases) finishAuditBlock() bool {
	writeRequestAuditBlockedWithOptions(
		h.c,
		h.inboundType,
		h.requestModel,
		internalRequestPrefersStream(h.internalRequest),
		h.requestAudit.blockResponseOptions(),
	)
	return true
}
