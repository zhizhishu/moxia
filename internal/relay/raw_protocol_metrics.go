package relay

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/utils/log"
	"github.com/zhizhishu/moxia/internal/utils/snowflake"
)

type rawProtocolRelayMetrics struct {
	quota *relayUserQuota
	passthroughIdentityEvidence
	LogID            int64
	APIKeyID         int
	UserID           int
	RequestIP        string
	RequestUserAgent string
	RequestModel     string
	Protocol         string
	RequestPath      string
	ActualModel      string
	StartTime        time.Time
	FirstToken       time.Time

	publicErrorStatus int
	publicErrorCode   string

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
	OpaqueResponse  bool
	// PreCharged 是会话进行中已经从用户账上扣掉的金额（目前只有 /v1/realtime 中途分段扣费）。
	// Save 只扣 总价 - PreCharged，统计与日志仍记整段总价。
	PreCharged float64

	// 真实出站请求体快照（与聊天主路径同一开关、同一套规则，见 upstream_body_log.go）。
	upstreamBodyLog

	// 调试详情记录器：只在「日志模式 = 调试」时非 nil（见 debug_capture.go）。
	// 原样转发、视频、MJ、统一任务查询共用这一个 metrics 类型。
	debug          *debugRecorder
	failureSecrets []string
}

// enableDebugCapture 调试模式打开时挂上记录器，并返回带记录器的 ctx
// （发送函数从 req 的 ctx 取）。关着时原样返回 ctx。
func (m *rawProtocolRelayMetrics) enableDebugCapture(ctx context.Context, inbound http.Header) context.Context {
	if m == nil {
		return ctx
	}
	m.debug = newDebugRecorderForAPIKey(m.APIKeyID, m.StartTime, inbound)
	return withDebugRecorder(ctx, m.debug)
}

// bodyLog 返回出站 body 快照的存放处；m 为 nil 时返回 nil（采集函数据此直接跳过）。
func (m *rawProtocolRelayMetrics) bodyLog() *upstreamBodyLog {
	if m == nil {
		return nil
	}
	return &m.upstreamBodyLog
}

func newRawProtocolRelayMetrics(apiKeyID int, userID int, requestIP string, requestModel string, protocol string, requestPath string) *rawProtocolRelayMetrics {
	return &rawProtocolRelayMetrics{
		LogID:        snowflake.GenerateID(),
		APIKeyID:     apiKeyID,
		UserID:       userID,
		RequestIP:    requestIP,
		RequestModel: requestModel,
		Protocol:     protocol,
		RequestPath:  strings.TrimSpace(requestPath),
		StartTime:    time.Now(),
	}
}

// setPublicError records the wire projection without replacing the upstream evidence.
func (m *rawProtocolRelayMetrics) setPublicError(status int, code string) {
	if m != nil && status > 0 && code != "" {
		m.publicErrorStatus, m.publicErrorCode = status, code
	}
}

func (m *rawProtocolRelayMetrics) SetFirstTokenTime(t time.Time) {
	if m.FirstToken.IsZero() {
		m.FirstToken = t
	}
}

func (m *rawProtocolRelayMetrics) SetAccessPlan(plan *model.AccessPlan, rule *model.AccessRouteRule, routeUsed bool) {
	m.AccessPlan = plan
	m.AccessRouteRule = rule
	m.AccessRouteUsed = routeUsed
}

func (m *rawProtocolRelayMetrics) SetClientSession(info clientSessionInfo) {
	m.SessionKey = info.Key
	m.SessionSource = info.Source
}

func (m *rawProtocolRelayMetrics) SetUsage(actualModel string, u imagesUsage) {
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

func (m *rawProtocolRelayMetrics) currentBillingSnapshot(actualModel string) model.AccessPlanBillingSnapshot {
	if m.BillingSnapshot.BillingModelName != "" || m.BillingSnapshot.AccessPlanID != 0 {
		return m.BillingSnapshot
	}
	return m.buildBillingSnapshot(actualModel, nil)
}

func (m *rawProtocolRelayMetrics) buildBillingSnapshot(actualModel string, usage *imagesUsage) model.AccessPlanBillingSnapshot {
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
			warnMissingRawProtocolPrice(m.Protocol, snapshot.BillingModelName)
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

	inputTokens := usage.InputTokenCount()
	cacheReadTokens := usage.CacheReadTokenCount()
	cacheWriteTokens := usage.CacheWriteTokenCount()
	if !usage.HasSeparateCacheInputTokens() {
		if inputTokens < cacheReadTokens+cacheWriteTokens {
			inputTokens = cacheReadTokens + cacheWriteTokens
		}
		inputTokens -= cacheReadTokens
		if inputTokens < 0 {
			inputTokens = 0
		}
	}

	snapshot.FinalInputCost = float64(inputTokens) * snapshot.BaseInputPrice * snapshot.FinalMultiplier * 1e-6
	snapshot.FinalOutputCost = float64(usage.OutputTokenCount()) * snapshot.BaseOutputPrice * snapshot.FinalMultiplier * 1e-6
	snapshot.FinalCacheReadCost = float64(cacheReadTokens) * snapshot.BaseCacheReadPrice * snapshot.FinalMultiplier * 1e-6
	snapshot.FinalCacheWriteCost = float64(cacheWriteTokens) * snapshot.BaseCacheWritePrice * snapshot.FinalMultiplier * 1e-6
	return snapshot
}

func rawProtocolUsagePositive(usage *imagesUsage) bool {
	if usage == nil {
		return false
	}
	return usage.InputTokenCount() > 0 || usage.OutputTokenCount() > 0 ||
		usage.CacheReadTokenCount() > 0 || usage.CacheWriteTokenCount() > 0 ||
		usage.TotalTokens > 0
}

// unpricedRawProtocolWarned records models that already emitted the missing-price
// warning. One warning per model per process; later usage of the same model stays
// silent so a busy unpriced model cannot flood the log.
var unpricedRawProtocolWarned sync.Map

// unpricedRawProtocolWarnCount is how many times the warning was actually logged
// for a model (0 or 1). Tests use it to lock the rate limit.
var unpricedRawProtocolWarnCount sync.Map

// missingRawProtocolPriceLogf is the warning sink. Tests replace it to count logs
// without depending on the global zap logger.
var missingRawProtocolPriceLogf = log.Warnf

func warnMissingRawProtocolPrice(protocol, modelName string) {
	name := strings.ToLower(strings.TrimSpace(modelName))
	if name == "" {
		return
	}
	if _, loaded := unpricedRawProtocolWarned.LoadOrStore(name, struct{}{}); loaded {
		return
	}
	unpricedRawProtocolWarnCount.Store(name, 1)
	missingRawProtocolPriceLogf("raw protocol %s recorded usage with cost 0: model %q has no price configured", protocol, strings.TrimSpace(modelName))
}

func rawProtocolUnpricedWarningCount(modelName string) int {
	name := strings.ToLower(strings.TrimSpace(modelName))
	value, ok := unpricedRawProtocolWarnCount.Load(name)
	if !ok {
		return 0
	}
	count, _ := value.(int)
	return count
}
