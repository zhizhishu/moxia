package relay

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/requestsource"
	"github.com/zhizhishu/moxia/internal/server/middleware"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

type imagesRelayMetrics struct {
	quota *relayUserQuota
	passthroughIdentityEvidence
	APIKeyID         int
	UserID           int
	RequestIP        string
	RequestUserAgent string
	RequestModel     string
	RequestEndpoint  string
	RequestPath      string
	RequestSource    *string
	ImageCount       int
	ActualModel      string
	StartTime        time.Time
	FirstToken       time.Time

	Stats model.StatsMetrics

	RequestContent  string
	ResponseContent string
	AccessPlan      *model.AccessPlan
	AccessRouteRule *model.AccessRouteRule
	AccessRouteUsed bool
	BillingSnapshot model.AccessPlanBillingSnapshot
	SessionKey      string
	SessionSource   string
	UsageSeen       bool

	// deliveredImages 是本次请求真的落到下游的**可举证**完整图片张数（口径见
	// images_sync_result_helper.go）：成功按它收费；上游交过至少一张完整图后断流时
	// 按它结算实际交付。
	deliveredImages int
	// partialBillable 标记「已按实际交付结算的失败请求」：Save 照旧记失败，但把实际
	// 交付的那笔钱结给用户。
	partialBillable bool

	// 真实出站请求体快照（与聊天主路径同一开关、同一套规则，见 upstream_body_log.go）。
	upstreamBodyLog

	// 调试详情记录器：只在「日志模式 = 调试」时非 nil（见 debug_capture.go）。
	debug          *debugRecorder
	failureSecrets []string
}

// enableDebugCapture 调试模式打开时挂上记录器，并返回带记录器的 ctx
// （发送函数从 req 的 ctx 取）。关着时原样返回 ctx。
func (m *imagesRelayMetrics) enableDebugCapture(ctx context.Context, inbound http.Header) context.Context {
	if m == nil {
		return ctx
	}
	m.debug = newDebugRecorderForAPIKey(m.APIKeyID, m.StartTime, inbound)
	return withDebugRecorder(ctx, m.debug)
}

// bodyLog 返回出站 body 快照的存放处；m 为 nil 时返回 nil（采集函数据此直接跳过）。
func (m *imagesRelayMetrics) bodyLog() *upstreamBodyLog {
	if m == nil {
		return nil
	}
	return &m.upstreamBodyLog
}

func newImagesRelayMetrics(apiKeyID int, userID int, requestIP string, requestModel string, requestEndpoint string, requestPath string) *imagesRelayMetrics {
	return &imagesRelayMetrics{
		APIKeyID:        apiKeyID,
		UserID:          userID,
		RequestIP:       requestIP,
		RequestModel:    requestModel,
		RequestEndpoint: cleanRelayEndpointName(requestEndpoint),
		RequestPath:     strings.TrimSpace(requestPath),
		StartTime:       time.Now(),
	}
}

func imageEndpointName(endpoint string) string {
	name := strings.Trim(strings.TrimSpace(endpoint), "/")
	if strings.HasPrefix(name, "images/") {
		name = strings.TrimPrefix(name, "images/")
	}
	if name == "" {
		return "images"
	}
	return "images_" + strings.ReplaceAll(name, "/", "_")
}

func (m *imagesRelayMetrics) SetFirstTokenTime(t time.Time) {
	if m.FirstToken.IsZero() {
		m.FirstToken = t
	}
}

func (m *imagesRelayMetrics) SetAccessPlan(plan *model.AccessPlan, rule *model.AccessRouteRule, routeUsed bool) {
	m.AccessPlan = plan
	m.AccessRouteRule = rule
	m.AccessRouteUsed = routeUsed
}

func (m *imagesRelayMetrics) SetClientSession(info clientSessionInfo) {
	m.SessionKey = info.Key
	m.SessionSource = info.Source
}

func (m *imagesRelayMetrics) SetUsageFromImages(actualModel string, u imagesUsage) {
	m.ActualModel = actualModel
	m.UsageSeen = true
	m.Stats.InputToken = int64(u.InputTokenCount())
	m.Stats.OutputToken = int64(u.OutputTokenCount())
	m.Stats.CacheHitToken = int64(u.CacheReadTokenCount())
	m.Stats.CacheWriteToken = int64(u.CacheWriteTokenCount())
	m.Stats.CacheInputToken = int64(u.CacheInputTokenCount())

	m.BillingSnapshot = m.buildBillingSnapshot(actualModel, &u)
	m.Stats.InputCost = m.BillingSnapshot.FinalInputCost + m.BillingSnapshot.FinalCacheReadCost + m.BillingSnapshot.FinalCacheWriteCost
	m.Stats.OutputCost = m.BillingSnapshot.FinalOutputCost
}

// SetDeliveredImages 记录本次尝试真的交付给客户端的可举证完整图片张数。每次尝试覆盖、
// 不累加：能换家重试的尝试一定没有交付过完整图（交付即 committed，不再换家）。
func (m *imagesRelayMetrics) SetDeliveredImages(count int) {
	if m == nil {
		return
	}
	if count < 0 {
		count = 0
	}
	if count > imageRequestCountMax {
		count = imageRequestCountMax
	}
	m.deliveredImages = count
	m.partialBillable = false
}

// DeliveredImages 报告本次尝试实际交付的完整图片张数。
func (m *imagesRelayMetrics) DeliveredImages() int {
	if m == nil {
		return 0
	}
	return m.deliveredImages
}

// BillDeliveredOnFailure 在「上游已经交付过至少一张完整图、随后断流/报错」时按实际
// 交付结算（D-IMG-P1-5）：一张完整图都没到客户端就一分不收；到了就按实际张数（按张价）
// 或已知用量（token 价）收费，失败事实仍由 Save 按失败单独记。
// 返回 true 表示这次失败请求有可结算的交付。
func (m *imagesRelayMetrics) BillDeliveredOnFailure(actualModel string, usage *imagesUsage) bool {
	if m == nil || m.deliveredImages <= 0 {
		return false
	}
	if usage != nil {
		m.SetUsageFromImages(actualModel, *usage)
	}
	m.ApplyImagePricing(actualModel, func() int { return m.deliveredImages })
	m.partialBillable = true
	m.ImageCount = m.deliveredImages
	return true
}

func (m *imagesRelayMetrics) currentBillingSnapshot(actualModel string) model.AccessPlanBillingSnapshot {
	if m.BillingSnapshot.BillingModelName != "" || m.BillingSnapshot.AccessPlanID != 0 {
		return m.BillingSnapshot
	}
	return m.buildBillingSnapshot(actualModel, nil)
}

func (m *imagesRelayMetrics) buildBillingSnapshot(actualModel string, usage *imagesUsage) model.AccessPlanBillingSnapshot {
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
	if m.AccessRouteRule != nil && m.AccessRouteRule.BillingModelSource != "" {
		billingSource = m.AccessRouteRule.BillingModelSource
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
		if rawProtocolUsagePositive(usage) {
			warnMissingRawProtocolPrice("images", snapshot.BillingModelName)
		}
		return snapshot
	}
	if usage != nil && modelPrice.ContextRates != "" {
		rate := modelPrice.ForPrompt(int64(usage.CacheInputTokenCount()))
		modelPrice = &rate
	}
	snapshot.BaseInputPrice = modelPrice.Input
	snapshot.BaseOutputPrice = modelPrice.Output
	snapshot.BaseCacheReadPrice = modelPrice.CacheRead
	snapshot.BaseCacheWritePrice = modelPrice.CacheWrite
	if usage == nil {
		return snapshot
	}
	applyImagesUsageCost(&snapshot, usage)
	applyImageRates(&snapshot, *modelPrice, usage.modalities(), int64(imagesBillableInput(usage)),
		int64(usage.CacheReadTokenCount()), int64(usage.OutputTokenCount()), usage.HasSeparateCacheInputTokens())
	return snapshot
}

// applyImagesUsageCost 按快照里的 token 单价与倍率算出这次用量的费用，写回快照。
// 同步路径（现查价）与异步任务结算（提交时冻结的价）共用这一份算法。
func applyImagesUsageCost(snapshot *model.AccessPlanBillingSnapshot, usage *imagesUsage) {
	inputTokens := imagesBillableInput(usage)
	cacheReadTokens := usage.CacheReadTokenCount()
	cacheWriteTokens := usage.CacheWriteTokenCount()
	snapshot.FinalInputCost = float64(inputTokens) * snapshot.BaseInputPrice * snapshot.FinalMultiplier * 1e-6
	snapshot.FinalOutputCost = float64(usage.OutputTokenCount()) * snapshot.BaseOutputPrice * snapshot.FinalMultiplier * 1e-6
	snapshot.FinalCacheReadCost = float64(cacheReadTokens) * snapshot.BaseCacheReadPrice * snapshot.FinalMultiplier * 1e-6
	snapshot.FinalCacheWriteCost = float64(cacheWriteTokens) * snapshot.BaseCacheWritePrice * snapshot.FinalMultiplier * 1e-6
}

func imagesBillableInput(usage *imagesUsage) int {
	inputTokens := usage.InputTokenCount()
	cacheReadTokens := usage.CacheReadTokenCount()
	if !usage.HasSeparateCacheInputTokens() {
		if inputTokens < cacheReadTokens+usage.CacheWriteTokenCount() {
			inputTokens = cacheReadTokens + usage.CacheWriteTokenCount()
		}
		inputTokens -= cacheReadTokens
		if inputTokens < 0 {
			inputTokens = 0
		}
	}
	return inputTokens
}

func (m *imagesRelayMetrics) Save(ctx context.Context, success bool, err error, attempts []model.ChannelAttempt) {
	// 请求次数限制（用户×方案）的成功位在这里结算（M1，next-1130）：图片链（含 M2 的流式
	// 终态）的成/败已经由本函数的 success 定下来，流头已写 200 也不等于成功。
	middleware.RequestLimitSettleTerminal(ctx, success)
	middleware.RequestLimitRecordTokens(ctx, m.Stats.InputToken+m.Stats.OutputToken)
	duration := time.Since(m.StartTime)
	slot := requestsource.MCPLogSlotFromContext(ctx)
	persistCtx, cancel := metricsPersistContext()
	defer cancel()

	globalStats := model.StatsMetrics{
		WaitTime:        duration.Milliseconds(),
		InputToken:      m.Stats.InputToken,
		OutputToken:     m.Stats.OutputToken,
		InputCost:       m.Stats.InputCost,
		OutputCost:      m.Stats.OutputCost,
		CacheHitToken:   m.Stats.CacheHitToken,
		CacheWriteToken: m.Stats.CacheWriteToken,
		CacheInputToken: m.Stats.CacheInputToken,
	}
	if success {
		globalStats.RequestSuccess = 1
	} else if !isClientAbortError(err) {
		globalStats.RequestFailed = 1
	}

	channelID, channelName := finalChannel(attempts)
	op.StatsTotalUpdate(globalStats)
	op.StatsHourlyUpdate(globalStats)
	op.StatsDailyUpdate(persistCtx, globalStats)
	op.StatsAPIKeyUpdate(m.APIKeyID, globalStats)
	saveChannelStats(channelID, globalStats, attempts)
	if err := op.UserRecordRelayIP(m.UserID, m.RequestIP, m.StartTime.Unix(), persistCtx); err != nil {
		log.Warnf("failed to record user relay ip: %v", err)
	}
	op.APIKeyRecordUse(m.APIKeyID, m.RequestIP, m.StartTime.Unix())
	quotaCost := 0.0
	// 计费闸门：成功照旧；「上游先交付过完整图、随后断流」的失败请求按实际交付结算
	// （D-IMG-P1-5）。失败事实仍单独记账：RequestFailed=1、日志 Error 非空。
	billable := success || m.partialBillable
	if billable {
		quotaCost = globalStats.InputCost + globalStats.OutputCost
	}
	if !m.quota.finish(persistCtx, quotaCost, success) && billable {
		if err := op.UserRecordUsage(m.UserID, globalStats.InputCost+globalStats.OutputCost, persistCtx); err != nil {
			log.Warnf("failed to record user usage: %v", err)
		}
	}

	errorStatus, errorCode, errorStrategy, _ := relayErrorDetails(err)
	log.Infof("images relay complete: model=%s, channel=%d(%s), success=%t, duration=%dms, input_token=%d, output_token=%d, cache_hit_token=%d, cache_rate=%.2f%%, input_cost=%f, output_cost=%f, total_cost=%f, attempts=%d, error_status=%d, error_code=%s, error_strategy=%s",
		m.RequestModel, channelID, channelName, success, duration.Milliseconds(),
		m.Stats.InputToken, m.Stats.OutputToken, m.Stats.CacheHitToken, cacheHitRate(m.Stats.CacheHitToken, m.Stats.CacheInputToken)*100,
		m.Stats.InputCost, m.Stats.OutputCost, m.Stats.InputCost+m.Stats.OutputCost,
		len(attempts), errorStatus, errorCode, errorStrategy)

	m.saveLog(persistCtx, slot, err, duration, attempts, channelID, channelName)
}
