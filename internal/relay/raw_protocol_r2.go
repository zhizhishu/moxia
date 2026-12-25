package relay

// applyRawProtocolUsage commits a raw-protocol usage snapshot to metrics with
// the endpoint-specific billing shape (OpenAI Decisions bills input only).
func applyRawProtocolUsage(metrics *rawProtocolRelayMetrics, options RawProtocolOptions, actualModel string, usage *imagesUsage) {
	if metrics == nil || usage == nil {
		return
	}
	if isDecisionsRawProtocol(options) {
		// OpenAI Decisions API（gpt-6-luna）：输出免费，只按输入计费
		// （官方价目 output $0）。价格本身不写死、仍走模型价目表——
		// 这里只是把输出 token 清零，等效于输出单价为零时的结果。
		usage.OutputTokens = 0
		usage.CompletionTokens = 0
	}
	metrics.SetUsage(actualModel, *usage)
}
