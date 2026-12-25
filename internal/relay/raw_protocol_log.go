package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/bodycache"
	"github.com/zhizhishu/moxia/internal/server/middleware"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

func (m *rawProtocolRelayMetrics) Save(ctx context.Context, success bool, err error, attempts []model.ChannelAttempt) {
	// 请求次数限制（用户×方案）的成功位在这里结算（M1，next-1130）：raw 透传族的终态
	// 以本函数的 success 为准（流头 200 不算成功；实时语音的成功由会话终态单独报）。
	middleware.RequestLimitSettleTerminal(ctx, success)
	// 用户独立限速的 TPM 记账（Track 22）：口径与 metrics_persist.go 一致——
	// 这次请求真实的 input + output token，一次请求只记一笔，没配 TPM 时是空操作。
	middleware.RequestLimitRecordTokens(ctx, m.Stats.InputToken+m.Stats.OutputToken)
	duration := time.Since(m.StartTime)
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
	// 成功照旧结算；已交付且拿到权威 usage 后才失败的 raw 请求（UsageSeen 由
	// raw_protocol.go 在 committed failure 分支写入）也按实际用量结算，失败状态不变。
	totalCost := globalStats.InputCost + globalStats.OutputCost
	billableFailure := !success && m.UsageSeen && totalCost > 0
	billable := success || billableFailure
	quotaCost := 0.0
	if billable {
		quotaCost = totalCost - m.PreCharged
	}
	if quotaCost < 0 {
		quotaCost = 0
	}
	if !m.quota.finish(persistCtx, quotaCost, success) && billable {
		if charge := totalCost - m.PreCharged; charge > 0 {
			if err := op.UserRecordUsage(m.UserID, charge, persistCtx); err != nil {
				log.Warnf("failed to record user usage: %v", err)
			}
		}
	}

	errorStatus, errorCode, errorStrategy, _ := relayErrorDetails(err)
	log.Infof("raw protocol relay complete: protocol=%s model=%s, channel=%d(%s), success=%t, duration=%dms, input_token=%d, output_token=%d, cache_hit_token=%d, cache_rate=%.2f%%, input_cost=%f, output_cost=%f, total_cost=%f, attempts=%d, error_status=%d, error_code=%s, error_strategy=%s",
		m.Protocol, m.RequestModel, channelID, channelName, success, duration.Milliseconds(),
		m.Stats.InputToken, m.Stats.OutputToken, m.Stats.CacheHitToken, cacheHitRate(m.Stats.CacheHitToken, m.Stats.CacheInputToken)*100,
		m.Stats.InputCost, m.Stats.OutputCost, m.Stats.InputCost+m.Stats.OutputCost,
		len(attempts), errorStatus, errorCode, errorStrategy)

	m.saveLog(persistCtx, err, duration, attempts, channelID, channelName)
}

func (m *rawProtocolRelayMetrics) saveLog(ctx context.Context, err error, duration time.Duration, attempts []model.ChannelAttempt, channelID int, channelName string) {
	actualModel := m.ActualModel
	if actualModel == "" {
		actualModel = m.RequestModel
	}
	billingSnapshot := m.currentBillingSnapshot(actualModel)

	relayLog := model.RelayLog{
		ID:                        m.LogID,
		UpstreamResponseModel:     m.passthroughIdentityEvidence.Model,
		UpstreamSystemFingerprint: m.passthroughIdentityEvidence.Fingerprint,
		UserID:                    m.UserID,
		APIKeyID:                  m.APIKeyID,
		RequestIP:                 m.RequestIP,
		RequestUserAgent:          truncateUserAgentForLog(m.RequestUserAgent),
		Time:                      m.StartTime.Unix(),
		RequestEndpoint:           cleanRelayEndpointName(m.Protocol),
		RequestPath:               m.RequestPath,
		RequestModelName:          m.RequestModel,
		ChannelName:               channelName,
		ChannelId:                 channelID,
		ActualModelName:           actualModel,
		UseTime:                   int(duration.Milliseconds()),
		Attempts:                  attempts,
		TotalAttempts:             len(attempts),
		SessionKey:                m.SessionKey,
		SessionSource:             m.SessionSource,
		RouteStickyHit:            routeStickyHit(attempts),
		RequestContent:            m.RequestContent,
		ResponseContent:           m.ResponseContent,
	}
	m.upstreamBodyLog.applyTo(&relayLog)
	relayLog.DebugInfo = m.debug.build(duration, m.FirstToken)
	applyBillingSnapshotToRelayLog(&relayLog, billingSnapshot)

	if apiKey, getErr := op.APIKeyGet(m.APIKeyID, ctx); getErr == nil {
		relayLog.RequestAPIKeyName = apiKey.Name
	}
	if user, getErr := op.UserGet(m.UserID); getErr == nil {
		relayLog.UserName = user.Username
	}
	if !m.FirstToken.IsZero() {
		relayLog.Ftut = int(m.FirstToken.Sub(m.StartTime).Milliseconds())
	}
	relayLog.UsageSource, relayLog.UsageMissingReason = usageAuditFromStats(m.Stats, m.UsageSeen, err, m.OpaqueResponse)
	if m.Stats.InputToken > 0 || m.Stats.OutputToken > 0 {
		relayLog.InputTokens = int(m.Stats.InputToken)
		relayLog.OutputTokens = int(m.Stats.OutputToken)
		relayLog.CacheHitTokens = int(m.Stats.CacheHitToken)
		relayLog.CacheWriteTokens = int(m.Stats.CacheWriteToken)
		relayLog.CacheInputTokens = int(m.Stats.CacheInputToken)
		relayLog.CacheHitRate = cacheHitRate(m.Stats.CacheHitToken, m.Stats.CacheInputToken)
		relayLog.Cost = m.Stats.InputCost + m.Stats.OutputCost
	} else if cost := m.Stats.InputCost + m.Stats.OutputCost; cost > 0 {
		// 按次 / 按分钟计费的端点（视频、Grok 语音、/v1/realtime）没有 token，
		// 但确实扣了钱；日志的金额列要与扣费一致，不能显示 0。
		relayLog.Cost = cost
	}
	if err != nil {
		relayLog.Error = loggedFailureMessage(err, m.failureSecrets)
		status, code, strategy, ok := relayErrorDetails(err)
		if !ok {
			status, code, strategy, ok = relayLogLocalTerminalDetails(err)
		}
		if ok {
			relayLog.ErrorStatus = status
			relayLog.ErrorCode = code
			relayLog.ErrorStrategy = strategy
		}
		relayLog.ErrorStrategy = model.RelayLogStrategyWithPublicError(relayLog.ErrorStrategy, m.publicErrorStatus, m.publicErrorCode)
	}

	if logErr := op.RelayLogAdd(ctx, relayLog); logErr != nil {
		log.Warnf("failed to save relay log: %v", logErr)
	}
}

// buildRawProtocolRequestContentWith：剥内联图片在截断之前（理由同
// buildImagesRequestContentForLogWith）。
func buildRawProtocolRequestContentWith(isMultipart bool, bc *bodycache.BodyCache, jsonPayload map[string]any, protocol string, capture *imageCapture) string {
	if isMultipart {
		return fmt.Sprintf(`{"protocol":%q,"content_type":"multipart/form-data","size_bytes":%d,"note":"multipart request content omitted for storage"}`, protocol, bc.Size())
	}
	if jsonPayload == nil {
		return ""
	}
	b, err := json.Marshal(jsonPayload)
	if err != nil {
		return ""
	}
	return truncateString(stripInlineBinaryWith(string(b), capture), 8*1024)
}

func buildRawProtocolResponseContent(options RawProtocolOptions, stream bool, upstreamCT string, usage *imagesUsage) string {
	type respForLog struct {
		Protocol    string       `json:"protocol"`
		Stream      bool         `json:"stream"`
		ContentType string       `json:"content_type,omitempty"`
		Usage       *imagesUsage `json:"usage,omitempty"`
		Note        string       `json:"note,omitempty"`
	}
	obj := respForLog{
		Protocol:    options.Name,
		Stream:      stream,
		ContentType: upstreamCT,
		Usage:       usage,
	}
	if options.BinaryResponse || usage == nil {
		obj.Note = options.ResponseLogNote
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return ""
	}
	return string(b)
}
