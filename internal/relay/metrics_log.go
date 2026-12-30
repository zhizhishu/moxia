package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

func (m *RelayMetrics) saveLog(ctx context.Context, err error, duration time.Duration, attempts []model.ChannelAttempt, channelID int, channelName string) {
	relayLog := m.buildRelayLog(ctx, err, duration, attempts, channelID, channelName)
	if logErr := op.RelayLogAdd(ctx, relayLog); logErr != nil {
		log.Warnf("failed to save relay log: %v", logErr)
	}
}

func countResponseOutputImages(resp *transformerModel.InternalLLMResponse) int {
	if resp == nil {
		return 0
	}
	n := 0
	for _, choice := range resp.Choices {
		for _, msg := range []*transformerModel.Message{choice.Message, choice.Delta} {
			if msg == nil {
				continue
			}
			for _, part := range msg.Images {
				if part.ImageURL != nil && strings.TrimSpace(part.ImageURL.URL) != "" {
					n++
				}
			}
			for _, part := range msg.Content.MultipleContent {
				if part.Type == "image_url" && part.ImageURL != nil && strings.TrimSpace(part.ImageURL.URL) != "" {
					n++
				}
			}
		}
	}
	return n
}

// buildRelayLog assembles the row saveLog persists. It does not write.
func (m *RelayMetrics) buildRelayLog(ctx context.Context, err error, duration time.Duration, attempts []model.ChannelAttempt, channelID int, channelName string) model.RelayLog {
	m.setArchiveAttemptFromAttempts(attempts)
	actualModel := m.ActualModel
	if actualModel == "" {
		actualModel = m.RequestModel
	}
	billingSnapshot := m.currentBillingSnapshot(actualModel)

	// 回显三态只算一次, 保证 UpstreamModelMismatch / UpstreamMismatchCode / ModelFamilyVerdict
	// 三列互相一致(mismatch 与 code 沿用早先口径: 只拿 m.ActualModel 比, 不做 RequestModel 回退)。
	mismatch := upstreamModelMismatch(m.ActualModel, m.UpstreamDeclaredModel)
	mismatchCode := UpstreamModelMismatchCode(mismatch, m.ActualModel, m.UpstreamDeclaredModel)
	familyVerdict, vendorHint := evalModelFamilyVerdict(m.RequestModel, m.ActualModel, m.UpstreamDeclaredModel, mismatchCode)

	relayLog := model.RelayLog{
		ID:                    m.LogID,
		UserID:                m.UserID,
		APIKeyID:              m.APIKeyID,
		RequestIP:             m.RequestIP,
		RequestUserAgent:      truncateUserAgentForLog(m.RequestUserAgent),
		Time:                  m.StartTime.Unix(),
		RequestEndpoint:       m.RequestEndpoint,
		ImageCount:            countResponseOutputImages(m.InternalResponse),
		RequestPath:           m.RequestPath,
		RequestModelName:      m.RequestModel,
		ChannelName:           channelName,
		ChannelId:             channelID,
		ChannelKeyRemark:      m.ChannelKeyRemark,
		ActualModelName:       actualModel,
		UpstreamResponseModel: m.UpstreamDeclaredModel,
		UpstreamEnvelope:      m.UpstreamEnvelope,
		UpstreamModelMismatch: mismatch,
		UpstreamMismatchCode:  mismatchCode,
		ModelFamilyVerdict:    familyVerdict,
		ModelVendorHint:       vendorHint,
		UseTime:               int(duration.Milliseconds()),
		TotalAttempts:         retryAttemptCount(attempts),
		SessionKey:            m.SessionKey,
		SessionSource:         m.SessionSource,
		RouteStickyHit:        routeStickyHit(attempts),
		IsStream:              m.InternalRequest != nil && m.InternalRequest.Stream != nil && *m.InternalRequest.Stream,
		PromptOverrideMode:    string(m.PromptSnapshot.Mode),
		PromptOverrideSources: append([]string(nil), m.PromptSnapshot.Sources...),
	}
	if m.internalTest {
		// 渠道测试/模型检测的转发日志标记为 model_test（对齐 new-api 的 TokenName
		// "Model test"）：日志页按 request_source 一眼分辨检测流量与真实流量。
		src := "model_test"
		relayLog.RequestSource = &src
	}
	applyBillingSnapshotToRelayLog(&relayLog, billingSnapshot)

	// 推理强度: InternalRequest 是与转发链共享的指针, 此处读到的是经 gpt-5.6 自动抬升等
	// 归一化后的有效值(见 transformer/model/model.go:ReasoningEffort)。reasoning_effort 是
	// 客户端自由透传字段(Validate 不校验), 必须按列宽 size:32 截断——否则一个超长值会让
	// PG/MySQL 批量 INSERT 失败, 而 flush 失败的坏行不排空, 会卡死整个 relay 日志落库批次。
	// 纯审计快照, 截断无害; 已知 effort(high/low/max/…) 远短于 32。
	if m.InternalRequest != nil {
		effort := m.InternalRequest.ReasoningEffort
		if r := []rune(effort); len(r) > 32 {
			effort = string(r[:32])
		}
		relayLog.ReasoningEffort = effort
	}

	if apiKey, getErr := op.APIKeyGet(m.APIKeyID, ctx); getErr == nil {
		relayLog.RequestAPIKeyName = apiKey.Name
	}
	// 用户名: 与 APIKeyGet 同样按 id 反查, 命中失败则留空(不阻断日志写入)。
	if user, getErr := op.UserGet(m.UserID); getErr == nil {
		relayLog.UserName = user.Username
	}

	// 首字时间
	if !m.FirstTokenTime.IsZero() {
		relayLog.Ftut = int(m.FirstTokenTime.Sub(m.StartTime).Milliseconds())
	}

	// Usage. Token/cost fields come from m.Stats, which holds either the real
	// upstream usage or the local estimate (see SetInternalResponse). This keeps the
	// logged tokens consistent with the cost/billing that m.Stats also feeds — a
	// locally-estimated usage would otherwise log 0 tokens while the cost reflected
	// the estimate. usage_missing_reason (from resp.Usage) still flags that the count
	// is estimated, not upstream-authoritative. The detailed cache-creation breakdown
	// is only available from the raw upstream usage.
	relayLog.UsageSource, relayLog.UsageMissingReason = usageAuditFromInternalResponse(m.InternalResponse, err)
	if m.usageEstimated {
		// Tokens/cost were counted locally because the upstream omitted usage; mark the
		// source as an estimate (keep the missing reason to say why it was estimated).
		relayLog.UsageSource = model.RelayLogUsageSourceLocalEstimate
	}
	relayLog.InputTokens = int(m.Stats.InputToken)
	relayLog.OutputTokens = int(m.Stats.OutputToken)
	relayLog.CacheHitTokens = int(m.Stats.CacheHitToken)
	relayLog.CacheWriteTokens = int(m.Stats.CacheWriteToken)
	relayLog.CacheInputTokens = int(m.Stats.CacheInputToken)
	relayLog.CacheHitRate = cacheHitRate(m.Stats.CacheHitToken, m.Stats.CacheInputToken)
	relayLog.Cost = m.Stats.InputCost + m.Stats.OutputCost
	// 用量口径与用量一起落库：把「思考 token 是否与可见输出并列」钉到这次请求最终成功的
	// 那条尝试上，且只用上游自报的用量（本地估算/根本没报 -> nil = 不知道，读日志时
	// 退回旧的按渠道类型推断）。attempts 是与调用方共享的切片，这里只写副本。
	// 必须在 UsageSource 定下来之后做：它就是「这份用量是不是上游自报」的判据。
	relayLog.Attempts = attemptsWithReasoningTokenProvenance(attempts, relayLog.UsageSource, m.InternalResponse)
	if m.InternalResponse != nil && m.InternalResponse.Usage != nil {
		usage := m.InternalResponse.Usage
		cacheWrite5m, cacheWrite1h := usage.CacheCreation5mInputTokens, usage.CacheCreation1hInputTokens
		// An authoritative explicit zero flat total supersedes any stale TTL
		// breakdown carried from an earlier cumulative frame; keep the logged
		// buckets consistent with the billed total.
		if usage.CacheCreationInputTokensPresent && usage.CacheCreationInputTokens == 0 {
			cacheWrite5m, cacheWrite1h = 0, 0
		}
		relayLog.CacheWrite5mTokens = int(cacheWrite5m)
		relayLog.CacheWrite1hTokens = int(cacheWrite1h)
	}

	// 请求内容。marshal、ParamOverride 合并、剥二进制都在副本上完成，正文按原样落库
	// （见文件头「落库正文的脱敏边界」），InternalRequest 与真正发出去的 body 一个字节不动。
	if m.InternalRequest != nil {
		relayLog.RequestContent = m.upstreamBodyLog.contentWithImagesField("request_content", func(c *imageCapture) string {
			return m.requestTranscriptForLog(c)
		})
	}

	// Prefer the attempt observation once it has been committed, including an
	// explicit empty value. Otherwise keep the unprojected response's own fields
	// for callers that only SetInternalResponse. A client projection is never
	// treated as the upstream declaration.
	fingerprint := m.UpstreamSystemFingerprint
	serviceTier := m.UpstreamServiceTier
	if !m.upstreamIdentityCaptured && m.InternalResponse != nil {
		fingerprint = m.InternalResponse.SystemFingerprint
		serviceTier = m.InternalResponse.ServiceTier
	}
	relayLog.UpstreamSystemFingerprint = truncateRunes(fingerprint, 128)
	relayLog.UpstreamServiceTier = truncateRunes(serviceTier, 32)
	relayLog.RequestServiceTier = truncateRunes(m.RequestServiceTier, 32)

	// 响应内容
	if m.InternalResponse != nil {
		relayLog.ResponseContent = m.upstreamBodyLog.contentWithImagesField("response_content", func(c *imageCapture) string {
			respForLog := filterResponseForLogWith(m.InternalResponse, c)
			respJSON, jsonErr := json.Marshal(respForLog)
			if jsonErr != nil {
				return ""
			}
			if m.InternalResponse.Usage != nil && m.InternalResponse.Usage.AnthropicUsage {
				respStr := string(respJSON)
				old := `"usage":{`
				insert := fmt.Sprintf(`"usage":{"cache_creation_input_tokens":%d,`, m.InternalResponse.Usage.CacheCreationInputTokens)
				respJSON = []byte(strings.Replace(respStr, old, insert, 1))
			}
			return string(respJSON)
		})
	}

	// 真实出站请求体（开关打开且采集成功时才有；否则留空，不假装有值）。
	// 放在请求 / 响应内容之后：那两列另存的图片哈希也要一起带进 ImageHashes。
	m.upstreamBodyLog.applyTo(&relayLog)

	// 调试详情（只在调试模式下采集；关闭时为 nil，不落任何东西）。
	relayLog.DebugInfo = m.buildDebugInfo(duration)

	// 错误信息
	if err != nil {
		// 只补日志展示；无成功跳时以最后一次有效失败为准，不回溯更早的映射。
		if _, success := model.RelayLogFinalSuccessAttemptIndex(attempts); !success && m.ActualModel == "" && m.UpstreamDeclaredModel == "" {
			for i := len(attempts) - 1; i >= 0; i-- {
				if !countedChannelAttempt(attempts[i]) {
					continue
				}
				if name := strings.TrimSpace(attempts[i].ModelName); name != "" {
					relayLog.ActualModelName = name
				}
				break
			}
		}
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
		// 写日志那一刻就把「客户端可见的错误投影」固化进 error_strategy（0 新列、0 迁移）：
		// 普通用户的 list/detail/export/实时流都只读这一份结论，真实上游状态码/错误码
		// 永远留在管理员可见的 error_status / error_code 里。收尾路径已经算过 wire 投影
		// 时以它为准（避免设置读两次、两处不一致）；否则（其它写日志入口）现场分类。
		publicStatus, publicCode := m.publicErrorStatus, m.publicErrorCode
		if publicStatus <= 0 {
			publicStatus, _, publicCode, _ = classifyClientError(err, clientErrorScope{})
		}
		relayLog.ErrorStrategy = model.RelayLogStrategyWithPublicError(relayLog.ErrorStrategy, publicStatus, publicCode)
		if m.heartbeatInbandError {
			// 已对客户端提交 200 + 心跳、最终只能写流内错误帧：与真实 HTTP 错误区分开。
			relayLog.ErrorStrategy += ";delivery=heartbeat_then_inband_error"
		} else if m.heartbeatInbandWriteFailed {
			// 已提交 200 + 心跳，但终帧没写出去（连接已断/写错误）：不得标成已发。
			relayLog.ErrorStrategy += ";delivery=heartbeat_then_inband_error_write_failed"
		}
	}

	return relayLog
}

// attemptsWithReasoningTokenProvenance 返回「要落进这条日志的 attempts」：一个副本，
// 其中**最终成功的那条尝试**带上了本次请求的思考用量口径和上游实际回报的缓存写入。
//
// 为什么要钉在下标而不是另开一列：节奏二选一——一列就是 schema 变更，而 attempts JSON
// 里本来就属于“这次尝试身上发生了什么”。
//
// 三条约束（每一条都有它守的东西）：
//   - 选的是 model.RelayLogFinalSuccessAttemptIndex 那一条，和 finalChannel / 渠道聚合
//     同一个口径：渠道名、token、口径必须在同一条尝试上，否则日志自相矛盾，而且末尾的
//     竞速输家/熔断跳过可能把真正的赢家顶掉；
//   - 只在 usage_source=upstream_usage 时写：本地估算或根本没报的用量不是上游的口径，
//     写 true/false 都会把“不知道”冒充成“知道”（历史行为、nil 的语义就是不知道）；
//   - 只写副本：attempts 是调用方（balancer 迭代器 / 竞速路径）共享的切片，改它等于拿
//     落库副作用去改别人的状态，还会在并发读取下变成数据竞争。
//
// 失败/全跳过时原样返回（没有“最终成功尝试”可钉）——此时日志会保留 nil，读侧继续用
// 旧的渠道类型推断兜底。
func attemptsWithReasoningTokenProvenance(attempts []model.ChannelAttempt, usageSource string, resp *transformerModel.InternalLLMResponse) []model.ChannelAttempt {
	if len(attempts) == 0 || usageSource != model.RelayLogUsageSourceUpstream {
		return attempts
	}
	if resp == nil || resp.Usage == nil {
		return attempts
	}
	idx, ok := model.RelayLogFinalSuccessAttemptIndex(attempts)
	if !ok {
		return attempts
	}
	out := make([]model.ChannelAttempt, len(attempts))
	copy(out, attempts)
	separate := resp.Usage.SeparateReasoningTokens
	out[idx].ReasoningTokensSeparate = &separate
	// Snapshot upstream evidence only. The nested total is not an additional
	// charge, and the lifetime buckets are not cache reads or Claude writes.
	if write := resp.Usage.OpenAICacheWrite; write != nil {
		clone := func(n *int64) *int64 {
			if n == nil {
				return nil
			}
			v := *n
			return &v
		}
		out[idx].ReportedCacheWriteTokens = clone(write.Tokens)
		out[idx].ReportedCacheWrite30mTokens = clone(write.TTL30mTokens)
		out[idx].ReportedCacheWrite12hTokens = clone(write.TTL12hTokens)
	}
	return out
}

func usageCacheStats(usage *transformerModel.Usage) (hitTokens int64, writeTokens int64, inputTokens int64) {
	if usage == nil {
		return 0, 0, 0
	}
	if usage.PromptTokensDetails != nil {
		hitTokens = usage.PromptTokensDetails.CachedTokens
	}
	writeTokens = usage.CacheCreationInputTokens
	inputTokens = usage.PromptTokens
	if usage.AnthropicUsage || usage.SeparateCacheInputTokens {
		inputTokens += hitTokens + writeTokens
	}
	if inputTokens < hitTokens+writeTokens {
		inputTokens = hitTokens + writeTokens
	}
	return hitTokens, writeTokens, inputTokens
}

func cacheHitRate(hitTokens, inputTokens int64) float64 {
	if hitTokens <= 0 || inputTokens <= 0 {
		return 0
	}
	return float64(hitTokens) / float64(inputTokens)
}

// filterResponseForLogWith 生成落库用的响应浅拷贝；c 非空时，MultipleContent
// 里 data:image/...;base64 的图片换成带 id 的占位符（原图另存，见
// log_image_capture.go）。http(s) 图片链接原样保留（只记文字，不下载、不访问）。
// 其余图片仍是 "[image data omitted for storage]"。
// 只改日志副本，resp 与发给客户端的响应一个字节不动。
func filterResponseForLogWith(resp *transformerModel.InternalLLMResponse, capture *imageCapture) *transformerModel.InternalLLMResponse {
	if resp == nil {
		return nil
	}

	filterMsg := func(msg *transformerModel.Message) *transformerModel.Message {
		if msg == nil {
			return nil
		}
		c := *msg
		// Images（OpenRouter / Gemini 兼容的生图回包）：以前整段丢掉。图片另存打开时
		// 换成带 id 的占位符留下来，详情页能看到模型画了什么；存不了的那张照旧丢。
		var images []transformerModel.MessageContentPart
		if capture != nil {
			for _, p := range msg.Images {
				if p.ImageURL == nil {
					continue
				}
				if stored := responseImageURLForLog(p.ImageURL.URL, capture); stored != "" {
					images = append(images, transformerModel.MessageContentPart{
						Type:     "image_url",
						ImageURL: &transformerModel.ImageURL{URL: stored},
					})
				}
			}
		}
		c.Images = images
		if len(c.Content.MultipleContent) > 0 {
			parts := make([]transformerModel.MessageContentPart, 0, len(c.Content.MultipleContent))
			for _, p := range c.Content.MultipleContent {
				if p.Type == "image_url" && p.ImageURL != nil {
					stored := responseImageURLForLog(p.ImageURL.URL, capture)
					if stored == "" {
						stored = "[image data omitted for storage]"
					}
					parts = append(parts, transformerModel.MessageContentPart{
						Type:     "image_url",
						ImageURL: &transformerModel.ImageURL{URL: stored},
					})
				} else {
					parts = append(parts, p)
				}
			}
			c.Content = transformerModel.MessageContent{Content: c.Content.Content, MultipleContent: parts}
		}
		if c.Audio != nil && c.Audio.Data != "" {
			a := *c.Audio
			a.Data = "[audio data omitted for storage]"
			c.Audio = &a
		}
		return &c
	}

	filtered := *resp
	filtered.Choices = make([]transformerModel.Choice, len(resp.Choices))
	for i, choice := range resp.Choices {
		filtered.Choices[i] = choice
		filtered.Choices[i].Message = filterMsg(choice.Message)
		filtered.Choices[i].Delta = filterMsg(choice.Delta)
	}
	return &filtered
}

// responseImageURLForLog 决定响应里一张图在日志里记成什么：http(s) 链接原样记下
// （只是一段文字，不下载、不请求它；正文按原样落库，见文件头「落库正文的脱敏边界」），
// 内联图交给 capture 换成带 id 的占位符。都不是时返回空串，调用方退回旧的省略文字。
func responseImageURLForLog(u string, capture *imageCapture) string {
	trimmed := strings.TrimSpace(u)
	if strings.HasPrefix(trimmed, "https://") || strings.HasPrefix(trimmed, "http://") {
		return u
	}
	return capture.captureDataURL(u)
}
