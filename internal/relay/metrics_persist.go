package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/middleware"
	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

func (m *RelayMetrics) Save(ctx context.Context, success bool, err error, attempts []model.ChannelAttempt) {
	// 请求次数限制（用户×方案）的成功位在这里结算（M1，next-1130）：Save 是主链唯一的
	// 终态记账点，success 已经是「这次业务到底成不成」的结论 —— 不是拿 HTTP 状态码反推，
	// 所以「仅心跳后失败」「流中拒绝」「客户端断开」即便头已写 200 也不会被计成成功。
	// 第一次结算为准（重复调用幂等）；没有准入（闸关 / maxSuccess=0）时是空操作。
	if m.testReceipt != nil {
		m.settleChannelTest(success, err, attempts)
	}
	middleware.RequestLimitSettleTerminal(ctx, success)
	// 用户独立限速的 TPM 在这里记账（Track 22）：用**这次请求真实的** input + output token，
	// 与上面那笔成功位结算同一个终态位置。一次请求只记一笔（重复调用幂等）；没配 TPM /
	// 闸关 / 不产生 token 的请求是空操作（见 middleware.RequestLimitRecordTokens）。
	middleware.RequestLimitRecordTokens(ctx, m.Stats.InputToken+m.Stats.OutputToken)
	// 计时终点在「上游交互结束」那一刻就收口（m.EndTime，见 attempt() / race.go）：
	// 这里到 Save 的本地尾巴（collectResponse 的同步会话写库、渠道记账、故障转移决策）
	// 不是上游请求耗时，不能算进 use_time / wait_time。没打点的路径（图片/异步）退回墙钟。
	duration := m.elapsed()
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
	// 落库分工: UserRecordRelayIP 是纯审计字段, 只写内存 + 周期任务批量补 DB;
	// UserRecordUsage 是计费(月卡/余额), 必须留在同步路径上扣减——额度判断零滞后,
	// 不能等批刷(用户定)。saveLog 里的中继日志同样已改成后台批量落库。
	if !m.internalTest {
		// 内部测试请求的来源 IP 是进程内回环，写进用户的客户端记录只会制造噪音。
		if err := op.UserRecordRelayIP(m.UserID, m.RequestIP, m.StartTime.Unix(), persistCtx); err != nil {
			log.Warnf("failed to record user relay ip: %v", err)
		}
	}
	op.APIKeyRecordUse(m.APIKeyID, m.RequestIP, m.StartTime.Unix())
	// 计费闸门: 按「实际产生的可计费用量」结算, 而不是终态成功布尔值。
	//
	// 流式请求可能在已经交付了大半内容之后才失败(客户端提前 cancel ->
	// handleStreamResponse 返回 "client disconnected during stream";
	// 上游半流读取错误 -> return error)。这类出口在 relay.go:1092-1100
	// 返回 Success=false / Written=true: 上游成本已经产生、客户端也已经拿到
	// 实质内容, 却一分不扣 —— 收到首 token 就 cancel 可稳定白嫖。
	//
	// 两个条件必须同时成立:
	//   ① usageDelivered: relay 在 Written 出口标记过, 确有实质内容交付;
	//   ② totalCost > 0 : 这次请求确实产生了可计费用量。
	// 只有①没有②(没算出成本)不该扣; 只有②没有①(完全没交付: 选路失败/
	// 上游 4xx/5xx/首字节前取消)也必须不扣, 否则无效请求就能烧掉用户余额。
	totalCost := globalStats.InputCost + globalStats.OutputCost
	billUser := shouldBillUser(success, m.usageDelivered, totalCost)
	quotaCost := 0.0
	if billUser {
		quotaCost = totalCost
	}
	if !m.quota.finish(persistCtx, quotaCost, success) && billUser && !m.internalTest {
		if err := op.UserRecordUsage(m.UserID, totalCost, persistCtx); err != nil {
			log.Warnf("failed to record user usage: %v", err)
		}
	}

	errorStatus, errorCode, errorStrategy, _ := relayErrorDetails(err)
	log.Infof("relay complete: model=%s, channel=%d(%s), success=%t, duration=%dms, input_token=%d, output_token=%d, cache_hit_token=%d, cache_rate=%.2f%%, input_cost=%f, output_cost=%f, total_cost=%f, attempts=%d, error_status=%d, error_code=%s, error_strategy=%s",
		m.RequestModel, channelID, channelName, success, duration.Milliseconds(),
		m.Stats.InputToken, m.Stats.OutputToken,
		m.Stats.CacheHitToken, cacheHitRate(m.Stats.CacheHitToken, m.Stats.CacheInputToken)*100,
		m.Stats.InputCost, m.Stats.OutputCost, m.Stats.InputCost+m.Stats.OutputCost,
		len(attempts), errorStatus, errorCode, errorStrategy)

	if m.chatImageUsesUpstreamDefaultTier() {
		log.Infof("image tier: upstream default (client sent none)")
	}

	m.logDiagnostics(success, duration, attempts, channelID, channelName)

	if !m.suppressRelayLog {
		row := m.buildRelayLog(persistCtx, err, duration, attempts, channelID, channelName)
		row.ID = m.LogID
		if logErr := op.RelayLogAdd(persistCtx, row); logErr != nil {
			log.Warnf("failed to save relay log: %v", logErr)
		}
	}
}

// 友好拒绝即使写了 HTTP 200 也不是一次成功调用。
func settleAuditBlocked(ctx context.Context) {
	middleware.RequestLimitSettleTerminal(ctx, false)
}

func (m *RelayMetrics) chatImageUsesUpstreamDefaultTier() bool {
	if m == nil || m.RequestEndpoint != "chat" || m.InternalRequest == nil ||
		!m.InternalRequest.IsImageGenerationRequest() {
		return false
	}
	request := m.InternalRequest
	var config struct {
		ImageSize string `json:"image_size"`
	}
	if raw := request.TransformerMetadata["gemini_image_config"]; raw != "" {
		if json.Unmarshal([]byte(raw), &config) == nil &&
			transformerModel.NormalizeGeminiImageSize(config.ImageSize) != "" {
			return false
		}
	}
	for _, tool := range request.Tools {
		if tool.ImageGeneration != nil &&
			transformerModel.NormalizeGeminiImageSize(tool.ImageGeneration.Quality) != "" {
			return false
		}
	}
	return true
}

// logDiagnostics 在 diagnostic_mode 开启时额外打印一行各阶段耗时 + 逐次尝试原因,
// 便于排障"卡在哪一层"(等响应头/首字/生成)。关闭时的每请求成本仅一次(带缓存的)设置读取,
// 与 debug_load_balancer 同源。所有字段皆为内部计时/下游日志, 不触上游出站字节(shape 安全)。
// header_wait / first_token / gen_start 为 -1 表示该阶段未测到(如请求在拿到响应头前就失败)。
func (m *RelayMetrics) logDiagnostics(success bool, duration time.Duration, attempts []model.ChannelAttempt, channelID int, channelName string) {
	legacy, err := op.SettingGetBool(model.SettingKeyDiagnosticMode)
	legacy = err == nil && legacy
	debugMode := op.LogModeDebugActive()
	if !legacy && !debugMode {
		return
	}

	headerWaitMs := int64(-1)
	if !m.RequestSentTime.IsZero() && !m.ResponseHeaderTime.IsZero() {
		headerWaitMs = m.ResponseHeaderTime.Sub(m.RequestSentTime).Milliseconds()
	}
	firstTokenMs := int64(-1)
	if !m.FirstTokenTime.IsZero() {
		firstTokenMs = m.FirstTokenTime.Sub(m.StartTime).Milliseconds()
	}
	genStartMs := int64(-1)
	if !m.FirstTokenTime.IsZero() && !m.ResponseHeaderTime.IsZero() {
		genStartMs = m.FirstTokenTime.Sub(m.ResponseHeaderTime).Milliseconds()
	}

	var b strings.Builder
	for i, a := range attempts {
		if i > 0 {
			b.WriteByte(' ')
		}
		fmt.Fprintf(&b, "#%d:ch%d(%s)/%s/%dms", a.AttemptNum, a.ChannelID, a.ChannelName, a.Status, a.Duration)
		if msg := strings.TrimSpace(a.Msg); msg != "" {
			fmt.Fprintf(&b, "[%s]", msg)
		}
	}

	diagLogf(legacy && !debugMode, "[diag] model=%s channel=%d(%s) success=%t total=%dms header_wait=%dms first_token=%dms gen_start=%dms attempts=%d | %s",
		m.RequestModel, channelID, channelName, success, duration.Milliseconds(),
		headerWaitMs, firstTokenMs, genStartMs, len(attempts), b.String())
}

func metricsPersistContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), metricsPersistTimeout)
}

// countedChannelAttempt 是「聚合计账认不认这一条」的唯一口径：真向某个渠道发过、
// 不是竞速输家、并且已经落到终态（成功/失败）。跳过项（CircuitBreak/GateSkipped）、
// raced_out、没有渠道号的审计行都不算——它们没在渠道上跑过。
//
// finalChannel 与 saveChannelStats 必须用同一个口径（见 finalChannel 注释）。判据本身
// 已经沉到 model.RelayLogCountedChannelAttempt：日志侧「用量口径钉在哪条尝试上」也用它，
// 这样三处不可能漂移。
func countedChannelAttempt(attempt model.ChannelAttempt) bool {
	return model.RelayLogCountedChannelAttempt(attempt)
}

// finalChannel 返回「这次请求的渠道」：优先最后一个成功的有效尝试，否则最后一个失败
// 的有效尝试。
//
// 它必须与 saveChannelStats 的聚合口径同源，否则费用/token 会落空：Save 只把 usage /
// cost 给 finalChannelID 这一个渠道，而那个渠道只有出现在聚合结果里才会被写到。
// 以前这里是「从后往前找第一个 ChannelID != 0」，于是真实失败之后菜单里再跟一条
// CircuitBreak / 闸门跳过，末尾那条跳过项就成了 finalChannel——它不在聚合结果里，
// 真正失败那个渠道拿不到 RequestFailed 之外的任何东西，费用和 token 全丢。
//
// 选取本身已经沉到 model.RelayLogFinalSuccessAttemptIndex：落库时「这次用的是哪份
// 用量口径」要钉在同一条尝试上，两处必须是同一个下标。剩下的失败/跳过回落顺序
// 保持原样。
func finalChannel(attempts []model.ChannelAttempt) (int, string) {
	if idx, ok := model.RelayLogFinalSuccessAttemptIndex(attempts); ok {
		return attempts[idx].ChannelID, attempts[idx].ChannelName
	}
	var lastFailedID int
	var lastFailedName string
	for i := len(attempts) - 1; i >= 0; i-- {
		a := attempts[i]
		if !countedChannelAttempt(a) {
			continue
		}
		if lastFailedID == 0 {
			lastFailedID = a.ChannelID
			lastFailedName = a.ChannelName
		}
	}
	if lastFailedID != 0 {
		return lastFailedID, lastFailedName
	}
	// 一条有效尝试都没有（全是熔断/闸门跳过）：照旧把最后碰过的渠道报回去，
	// 让排障日志与面板仍能看出「这次是谁挡住的」。这种时候聚合结果本来就是空的，
	// 没有任何费用/token 会因为这个返回值落空。
	for i := len(attempts) - 1; i >= 0; i-- {
		if a := attempts[i]; a.ChannelID != 0 {
			return a.ChannelID, a.ChannelName
		}
	}
	return 0, ""
}

// saveChannelStats writes each attempted channel once at request termination.
// Only the final channel gets usage and cost. A recovered channel can count one
// failure and one success, but the wait time excludes time between attempts.
func saveChannelStats(finalChannelID int, requestStats model.StatsMetrics, attempts []model.ChannelAttempt) {
	byChannel := make(map[int]model.StatsMetrics)
	for _, attempt := range attempts {
		// 同一份口径：finalChannel 与这里对「哪些尝试算账」的理解必须完全一致。
		if !countedChannelAttempt(attempt) {
			continue
		}
		stats := byChannel[attempt.ChannelID]
		if attempt.Status == model.AttemptSuccess {
			stats.RequestSuccess = 1
		} else {
			stats.RequestFailed = 1
		}
		stats.WaitTime += int64(attempt.Duration)
		byChannel[attempt.ChannelID] = stats
	}
	for channelID, stats := range byChannel {
		if channelID == finalChannelID {
			requestStats.WaitTime = stats.WaitTime
			if requestStats.RequestSuccess > 0 {
				requestStats.RequestFailed = stats.RequestFailed
			}
			stats = requestStats
		}
		op.StatsChannelUpdate(channelID, stats)
	}
}

// retryAttemptCount 数的是「真实的渠道尝试次数」, 也就是 len(attempts) 去掉竞速输家。
//
// 竞速输家(model.AttemptMsgRacedOut)是同一次请求里并发发出的 contender, 被兄弟
// contender 先赢而取消 —— 它既没失败也没被"重试", 却在 attempts 里留了一条 failed。
// 直接用 len(attempts) 当 total_attempts 会让竞速模式下每一个成功请求都变成 warn /
// 「重试过」, 于是 RetriedOnly 筛选等于全量, 真正的故障转移被淹没。
func retryAttemptCount(attempts []model.ChannelAttempt) int {
	count := 0
	for _, attempt := range attempts {
		if attempt.Status == model.AttemptFailed && attempt.Msg == model.AttemptMsgRacedOut {
			continue
		}
		count++
	}
	return count
}

func routeStickyHit(attempts []model.ChannelAttempt) bool {
	for _, attempt := range attempts {
		if attempt.Sticky && attempt.Status == model.AttemptSuccess {
			return true
		}
	}
	return false
}

func usageAuditFromInternalResponse(resp *transformerModel.InternalLLMResponse, err error) (string, string) {
	if resp != nil && resp.Usage != nil {
		hitTokens, writeTokens, _ := usageCacheStats(resp.Usage)
		if resp.Usage.PromptTokens == 0 && resp.Usage.CompletionTokens == 0 && hitTokens == 0 && writeTokens == 0 {
			return model.RelayLogUsageSourceUpstream, model.RelayLogUsageMissingReasonZeroUsageReported
		}
		return model.RelayLogUsageSourceUpstream, ""
	}
	if isClientAbortError(err) {
		return model.RelayLogUsageSourceNoUsage, model.RelayLogUsageMissingReasonClientAborted
	}
	if resp == nil {
		return model.RelayLogUsageSourceNoUsage, model.RelayLogUsageMissingReasonNoInternalResponse
	}
	return model.RelayLogUsageSourceNoUsage, model.RelayLogUsageMissingReasonUpstreamUsageMissing
}

func usageAuditFromStats(stats model.StatsMetrics, usageSeen bool, err error, opaque bool) (string, string) {
	if usageSeen {
		if stats.InputToken == 0 && stats.OutputToken == 0 && stats.CacheHitToken == 0 && stats.CacheWriteToken == 0 {
			return model.RelayLogUsageSourceUpstream, model.RelayLogUsageMissingReasonZeroUsageReported
		}
		return model.RelayLogUsageSourceUpstream, ""
	}
	if isClientAbortError(err) {
		return model.RelayLogUsageSourceNoUsage, model.RelayLogUsageMissingReasonClientAborted
	}
	if opaque {
		return model.RelayLogUsageSourceNoUsage, model.RelayLogUsageMissingReasonOpaqueResponse
	}
	return model.RelayLogUsageSourceNoUsage, model.RelayLogUsageMissingReasonUpstreamUsageMissing
}

func cleanRelayEndpointName(endpoint string) string {
	endpoint = strings.TrimSpace(endpoint)
	endpoint = strings.TrimPrefix(endpoint, "/")
	endpoint = strings.TrimPrefix(endpoint, "v1/")
	endpoint = strings.TrimPrefix(endpoint, "v1beta/")
	endpoint = strings.Trim(endpoint, "/")
	endpoint = strings.ReplaceAll(endpoint, ":", "_")
	endpoint = strings.ReplaceAll(endpoint, "/", "_")
	if endpoint == "" {
		return "unknown"
	}
	return endpoint
}
