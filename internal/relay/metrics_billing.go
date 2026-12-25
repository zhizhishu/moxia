package relay

import (
	"strings"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/price"
	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
)

func (m *RelayMetrics) currentBillingSnapshot(actualModel string) model.AccessPlanBillingSnapshot {
	if m.BillingSnapshot.BillingModelName != "" || m.BillingSnapshot.AccessPlanID != 0 {
		return m.BillingSnapshot
	}
	return m.buildBillingSnapshot(actualModel, nil)
}

// Missing completion usage alone need not invalidate an upstream prompt count.
func (m *RelayMetrics) promptEstimated() bool {
	return m.usageEstimated && (m.InternalResponse == nil || m.InternalResponse.Usage == nil || m.InternalResponse.Usage.PromptTokens == 0)
}

// Resolve only the unit price after applying the rule's multipliers. An
// upstream with a per-call rate is priced, even when all token rates are zero.
func billingPrice(s *model.AccessPlanBillingSnapshot, requestModel string) *model.LLMPrice {
	if p := price.GetLLMPrice(s.BillingModelName); p != nil && !p.IsZero() {
		return p
	}
	requestModel = strings.TrimSpace(requestModel)
	if s.BillingModelSource == model.AccessBillingModelSourceUpstream && requestModel != "" &&
		!strings.EqualFold(requestModel, strings.TrimSpace(s.BillingModelName)) {
		if p := price.GetLLMPrice(requestModel); p != nil && !p.IsZero() {
			s.BillingModelName = requestModel
			return p
		}
	}
	return nil
}

func (m *RelayMetrics) buildBillingSnapshot(actualModel string, usage *transformerModel.Usage) model.AccessPlanBillingSnapshot {
	upstreamModel := strings.TrimSpace(actualModel)
	if upstreamModel == "" {
		upstreamModel = m.RequestModel
	}

	snapshot := model.AccessPlanBillingSnapshot{
		DefaultMultiplier: 1,
		ModelMultiplier:   1,
		FinalMultiplier:   1,
	}

	billingSource := model.AccessBillingModelSourceRequest
	if m.AccessPlan != nil {
		snapshot.AccessPlanID = m.AccessPlan.ID
		snapshot.AccessPlanSlug = m.AccessPlan.Slug
		snapshot.AccessPlanName = m.AccessPlan.DisplayName
		if m.AccessPlan.RouteProfile != nil {
			snapshot.RouteProfileID = m.AccessPlan.RouteProfile.ID
			snapshot.RouteProfileName = m.AccessPlan.RouteProfile.Name
		}
		if m.AccessPlan.BillingProfile != nil {
			snapshot.BillingProfileID = m.AccessPlan.BillingProfile.ID
			snapshot.BillingProfileName = m.AccessPlan.BillingProfile.Name
			snapshot.DefaultMultiplier = positiveMultiplier(m.AccessPlan.BillingProfile.DefaultMultiplier)
		}
	}
	if m.AccessRouteRule != nil {
		if m.AccessRouteRule.BillingModelSource != "" {
			billingSource = m.AccessRouteRule.BillingModelSource
		}
	}

	switch billingSource {
	case model.AccessBillingModelSourceRequest:
		snapshot.BillingModelName = m.RequestModel
	case model.AccessBillingModelSourceOverride:
		if m.AccessRouteRule != nil && strings.TrimSpace(m.AccessRouteRule.BillingModelOverride) != "" {
			snapshot.BillingModelName = strings.TrimSpace(m.AccessRouteRule.BillingModelOverride)
		} else {
			snapshot.BillingModelName = upstreamModel
		}
	default:
		snapshot.BillingModelName = upstreamModel
	}
	if snapshot.BillingModelName == "" {
		snapshot.BillingModelName = m.RequestModel
	}
	snapshot.BillingModelSource = billingSource

	if m.AccessPlan != nil && m.AccessPlan.BillingProfile != nil {
		snapshot.ModelMultiplier = billingModelMultiplier(m.AccessPlan.BillingProfile.ModelRules, snapshot.BillingModelName)
	}
	snapshot.FinalMultiplier = snapshot.DefaultMultiplier * snapshot.ModelMultiplier

	modelPrice := billingPrice(&snapshot, m.RequestModel)
	if modelPrice == nil {
		read, write, prompt := usageCacheStats(usage)
		if usage != nil && (prompt > 0 || read > 0 || write > 0 || usage.CompletionTokens > 0 ||
			usageHasSeparateReasoning(usage) || usage.TotalTokens > 0) {
			warnMissingRawProtocolPrice("chat", snapshot.BillingModelName)
		}
		return snapshot
	}
	if modelPrice.ContextRates != "" && usage != nil && !m.promptEstimated() {
		_, _, prompt := usageCacheStats(usage)
		rate := modelPrice.ForPrompt(prompt)
		modelPrice = &rate
	}
	snapshot.BaseInputPrice = modelPrice.Input
	snapshot.BaseOutputPrice = modelPrice.Output
	snapshot.BaseCacheReadPrice = modelPrice.CacheRead
	snapshot.BaseCacheWritePrice = modelPrice.CacheWrite

	if usage == nil {
		return snapshot
	}
	if usage.PromptTokensDetails == nil {
		usage.PromptTokensDetails = &transformerModel.PromptTokensDetails{}
	}

	inputTokens := usage.PromptTokens
	cacheReadTokens := usage.PromptTokensDetails.CachedTokens
	cacheWriteTokens := usage.CacheCreationInputTokens
	// The nested TTL split is a breakdown of the write total, never an extra
	// amount. Only derive the total from the split when the authoritative flat
	// total is genuinely absent; an explicitly reported 0 stays 0.
	if !usage.CacheCreationInputTokensPresent && cacheWriteTokens == 0 &&
		(usage.CacheCreation5mInputTokens > 0 || usage.CacheCreation1hInputTokens > 0) {
		cacheWriteTokens = usage.CacheCreation5mInputTokens + usage.CacheCreation1hInputTokens
	}
	if !usage.AnthropicUsage && !usage.SeparateCacheInputTokens {
		inputTokens -= cacheReadTokens + cacheWriteTokens
		if inputTokens < 0 {
			inputTokens = 0
		}
	}

	snapshot.FinalInputCost = float64(inputTokens) * snapshot.BaseInputPrice * snapshot.FinalMultiplier * 1e-6
	// Gemini reports thoughts as a parallel column: its converter keeps
	// candidatesTokenCount in CompletionTokens and thoughtsTokenCount in
	// CompletionTokensDetails.ReasoningTokens with SeparateReasoningTokens=true, so
	// billing CompletionTokens alone would under-bill the visible output + thinking
	// the request actually consumed. Charge both columns exactly once, mirroring
	// new-api's canonicalGeminiUsage (candidates + thoughts). For inclusive
	// upstreams (flag false) the reasoning count is already inside
	// CompletionTokens; adding it again would double-bill. A nil details block or a
	// zero count carries no separate reasoning to add.
	outputTokens := usage.CompletionTokens
	if usageHasSeparateReasoning(usage) {
		outputTokens += usage.CompletionTokensDetails.ReasoningTokens
	}
	snapshot.FinalOutputCost = float64(outputTokens) * snapshot.BaseOutputPrice * snapshot.FinalMultiplier * 1e-6
	snapshot.FinalCacheReadCost = float64(cacheReadTokens) * snapshot.BaseCacheReadPrice * snapshot.FinalMultiplier * 1e-6
	snapshot.FinalCacheWriteCost = float64(cacheWriteTokens) * snapshot.BaseCacheWritePrice * snapshot.FinalMultiplier * 1e-6
	applyImageRates(&snapshot, *modelPrice, chatImageModalities(usage), inputTokens, cacheReadTokens, outputTokens,
		usage.AnthropicUsage || usage.SeparateCacheInputTokens)
	return snapshot
}

func chatImageModalities(u *transformerModel.Usage) (s imageModalities) {
	for _, b := range u.PromptModalityTokenDetails {
		switch strings.ToUpper(b.Modality) {
		case "IMAGE":
			s.inputImage += max(0, b.TokenCount)
		case "TEXT":
			s.inputText += max(0, b.TokenCount)
		case "CACHED_IMAGE":
			s.cachedImage += max(0, b.TokenCount)
			s.cacheSplitKnown = true
		}
	}
	for _, b := range u.CompletionModalityTokenDetails {
		switch strings.ToUpper(b.Modality) {
		case "IMAGE":
			s.outputImage += max(0, b.TokenCount)
		case "TEXT":
			s.outputText += max(0, b.TokenCount)
		}
	}
	if usageHasSeparateReasoning(u) {
		s.outputText += u.CompletionTokensDetails.ReasoningTokens
	}
	return s
}

// Replace a measured subset's base price, not its parent total. All counts are
// per response. Partial or contradictory detail cannot add to the upstream total.
func applyImageRates(s *model.AccessPlanBillingSnapshot, p model.LLMPrice, d imageModalities, input, cache, output int64, separateCache bool) {
	if p.ImageInputPrice == 0 && p.ImageCacheReadPrice == 0 && p.ImageOutputPrice == 0 && p.TextOutputPrice == 0 {
		return
	}
	input, cache, output = max(0, input), max(0, cache), max(0, output)
	scale := s.FinalMultiplier * 1e-6
	cachedImage := min(cache, d.cachedImage)
	if !separateCache && d.inputImage > 0 {
		cachedImage = min(cachedImage, d.inputImage)
	}
	if cachedImage > 0 && p.ImageCacheReadPrice > 0 {
		s.FinalCacheReadCost = (float64(cache-cachedImage)*p.CacheRead + float64(cachedImage)*p.ImageCacheReadPrice) * scale
	}
	// An aggregate mixed cache hit does not identify which input tokens
	// were cached. Leave the ambiguous input at the base rate.
	if p.ImageInputPrice > 0 && (cache == 0 || separateCache || d.cacheSplitKnown) {
		img := d.inputImage
		if !separateCache {
			img -= cachedImage
		}
		img = min(input, max(0, img))
		s.FinalInputCost = (float64(input-img)*p.Input + float64(img)*p.ImageInputPrice) * scale
	}
	if (p.ImageOutputPrice > 0 || p.TextOutputPrice > 0) && (d.outputImage > 0 || d.outputText > 0) {
		img := min(output, d.outputImage)
		txt := min(output-img, d.outputText)
		imageRate := p.Output
		if p.ImageOutputPrice > 0 {
			imageRate = p.ImageOutputPrice
		}
		textRate := p.Output
		if p.TextOutputPrice > 0 {
			textRate = p.TextOutputPrice
		}
		// For an image output with a reported split the remaining tokens
		// include text and thinking; the aggregate already contains both.
		if img > 0 {
			txt = output - img
		}
		s.FinalOutputCost = (float64(img)*imageRate + float64(txt)*textRate + float64(output-img-txt)*p.Output) * scale
	}
}

// usageHasSeparateReasoning reports whether the upstream reported a positive thought
// count as a column parallel to CompletionTokens (Gemini's candidatesTokenCount vs
// thoughtsTokenCount). Only that shape may be added on top of CompletionTokens for
// billing: inclusive upstreams already contain reasoning inside CompletionTokens, and
// a nil/zero details block carries no separate count to add.
func usageHasSeparateReasoning(usage *transformerModel.Usage) bool {
	return usage != nil && usage.SeparateReasoningTokens &&
		usage.CompletionTokensDetails != nil && usage.CompletionTokensDetails.ReasoningTokens > 0
}

func billingModelMultiplier(rules []model.AccessBillingModelRule, billingModel string) float64 {
	for _, rule := range rules {
		if !rule.Enabled {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(rule.ModelName), strings.TrimSpace(billingModel)) {
			return positiveMultiplier(rule.Multiplier)
		}
	}
	return 1
}

func positiveMultiplier(value float64) float64 {
	if value <= 0 {
		return 1
	}
	return value
}

func applyBillingSnapshotToRelayLog(relayLog *model.RelayLog, snapshot model.AccessPlanBillingSnapshot) {
	if relayLog == nil {
		return
	}
	relayLog.AccessPlanID = snapshot.AccessPlanID
	relayLog.AccessPlanSlug = snapshot.AccessPlanSlug
	relayLog.AccessPlanName = snapshot.AccessPlanName
	relayLog.RouteProfileID = snapshot.RouteProfileID
	relayLog.RouteProfileName = snapshot.RouteProfileName
	relayLog.BillingProfileID = snapshot.BillingProfileID
	relayLog.BillingProfileName = snapshot.BillingProfileName
	relayLog.BillingModel = snapshot.BillingModelName
	relayLog.BaseInputPrice = snapshot.BaseInputPrice
	relayLog.BaseOutputPrice = snapshot.BaseOutputPrice
	relayLog.BaseCacheReadPrice = snapshot.BaseCacheReadPrice
	relayLog.BaseCacheWritePrice = snapshot.BaseCacheWritePrice
	relayLog.DefaultMultiplier = snapshot.DefaultMultiplier
	relayLog.ModelMultiplier = snapshot.ModelMultiplier
	relayLog.FinalMultiplier = snapshot.FinalMultiplier
	relayLog.FinalInputCost = snapshot.FinalInputCost
	relayLog.FinalOutputCost = snapshot.FinalOutputCost
	relayLog.FinalCacheReadCost = snapshot.FinalCacheReadCost
	relayLog.FinalCacheWriteCost = snapshot.FinalCacheWriteCost
}

// shouldBillUser 是用户计费闸门的唯一判据。
//
// 抽成独立函数不是为了好看，是为了能被两侧同时钉住：只测"该扣的扣了"会漏掉
// "不该扣的扣了"——后者同样严重（无效请求能烧光用户余额）。
//
//	success=true                     → 扣（正常的成功路径，行为不变）
//	success=false, delivered, cost>0 → 扣（已交付内容后中断：上游成本已产生）
//	success=false, 未交付            → 不扣（选路失败/上游 4xx/首字节前取消）
//	success=false, delivered, cost=0 → 不扣（没有可计费的金额）
func shouldBillUser(success, delivered bool, totalCost float64) bool {
	if success {
		return true
	}
	return delivered && totalCost > 0
}

// MarkUsageDelivered 标记「本次请求已经向下游交付了实质内容」, 即使最终终态是失败。
//
// 必须与 attemptResult.Written == true 严格成对调用: 只有那两个出口, 客户端拿到的
// 字节才真的回不去(不能再故障转移), 也就才存在"已经消耗了上游成本"的事实。
func (m *RelayMetrics) MarkUsageDelivered() {
	m.usageDelivered = true
}
