package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/bodycache"
	"github.com/zhizhishu/moxia/internal/requestsource"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

func (m *imagesRelayMetrics) saveLog(ctx context.Context, slot *requestsource.MCPLogSlot, err error, duration time.Duration, attempts []model.ChannelAttempt, channelID int, channelName string) {
	actualModel := m.ActualModel
	if actualModel == "" {
		actualModel = m.RequestModel
	}
	billingSnapshot := m.currentBillingSnapshot(actualModel)

	relayLog := model.RelayLog{
		ID:                        standaloneDenialLogID(err),
		UpstreamResponseModel:     m.passthroughIdentityEvidence.Model,
		UpstreamSystemFingerprint: m.passthroughIdentityEvidence.Fingerprint,
		UserID:                    m.UserID,
		APIKeyID:                  m.APIKeyID,
		RequestIP:                 m.RequestIP,
		RequestUserAgent:          truncateUserAgentForLog(m.RequestUserAgent),
		Time:                      m.StartTime.Unix(),
		RequestEndpoint:           m.RequestEndpoint,
		RequestPath:               m.RequestPath,
		RequestSource:             m.RequestSource,
		ImageCount:                m.ImageCount,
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

	// 首字时间
	if !m.FirstToken.IsZero() {
		relayLog.Ftut = int(m.FirstToken.Sub(m.StartTime).Milliseconds())
	}

	// Usage
	relayLog.UsageSource, relayLog.UsageMissingReason = usageAuditFromStats(m.Stats, m.UsageSeen, err, false)
	if m.Stats.InputToken > 0 || m.Stats.OutputToken > 0 {
		relayLog.InputTokens = int(m.Stats.InputToken)
		relayLog.OutputTokens = int(m.Stats.OutputToken)
		relayLog.CacheHitTokens = int(m.Stats.CacheHitToken)
		relayLog.CacheWriteTokens = int(m.Stats.CacheWriteToken)
		relayLog.CacheInputTokens = int(m.Stats.CacheInputToken)
		relayLog.CacheHitRate = cacheHitRate(m.Stats.CacheHitToken, m.Stats.CacheInputToken)
	}
	// 费用与 token 数解耦：按张计费的上游常常一个 token 都不回，费用照样得落库
	// （包在 token 闸门里，按张出图的报表就会永远记成 0）。有 token 但没定价
	// （价目行缺失）时合计是 0，这里不写，未定价行为不变。
	if cost := m.Stats.InputCost + m.Stats.OutputCost; cost > 0 {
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
	}

	if slot != nil && slot.Capture(&relayLog) {
		return
	}
	if logErr := op.RelayLogAdd(ctx, relayLog); logErr != nil {
		log.Warnf("failed to save relay log: %v", logErr)
	}
}

func buildImagesRequestContentForLog(isMultipart bool, bc *bodycache.BodyCache, jsonPayload map[string]any) string {
	return buildImagesRequestContentForLogWith(isMultipart, bc, jsonPayload, nil)
}

// buildImagesRequestContentForLogWith 先在 JSON 副本上剥内联图片（capture 非空时
// 换成带 id 的占位符），再截到 8KB：先截断会把 base64 从中间切开，8KB 全是乱码，
// 后面的参数一个也看不到。
func buildImagesRequestContentForLogWith(isMultipart bool, bc *bodycache.BodyCache, jsonPayload map[string]any, capture *imageCapture) string {
	if isMultipart {
		// multipart 可能包含图片文件，避免落库
		return fmt.Sprintf(`{"content_type":"multipart/form-data","size_bytes":%d,"note":"multipart request content omitted for storage"}`, bc.Size())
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

func buildImagesResponseContentForLog(stream bool, upstreamCT string, usage *imagesUsage) string {
	if usage == nil {
		return ""
	}
	// 不记录 b64_json，仅记录 usage
	type respForLog struct {
		Stream      bool         `json:"stream"`
		ContentType string       `json:"content_type,omitempty"`
		Usage       *imagesUsage `json:"usage,omitempty"`
		Note        string       `json:"note,omitempty"`
	}
	obj := respForLog{
		Stream:      stream,
		ContentType: upstreamCT,
		Usage:       usage,
		Note:        "image data omitted for storage",
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return ""
	}
	return string(b)
}

func truncateString(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	return s[:max] + "...(truncated)"
}
