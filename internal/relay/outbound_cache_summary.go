package relay

import (
	"bytes"
	"encoding/json"
	"strconv"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// 出站缓存断点摘要：把「这次真正发给上游的 body 里 cache_control 打在哪几个位置」
// 抄成一小份结构。
//
// 集成状态：采集点 outbound_request.go（ApplyParamOverride 后的完整 body 副本）→ 暂存 →
// relay_send.go 真发包处晋升 → 普通链 endAttemptSpan / 竞速 winner+loser 各自挂到自己
// 那条 attempt。竞速每个 racer 的 metrics 都是独立副本，所以互不可见。
//
// 只读、离线、不阻塞：不读 http.Request.Body，解析失败只会被记为 parse_error 或 nil。

// stageOutboundCacheSummary 记下这一次出站 body 的摘要（nil 也算一次采集：真发包时就
// 会把旧值清成 nil，不留上一发残影）。只在审计开关打开时调用。
func (m *RelayMetrics) stageOutboundCacheSummary(summary *dbmodel.OutboundCacheSummary) {
	if m == nil {
		return
	}
	m.cacheSummaryPending = summary
	m.cacheSummaryStaged = true
}

// commitOutboundCacheSummary 在**真的把请求发出去**那一刻把暂存晋升为已发；本地准备
// 失败（没走到发包）不调它，于是不会挂上一份没发出去的摘要。
func (m *RelayMetrics) commitOutboundCacheSummary() {
	if m == nil || !m.cacheSummaryStaged {
		return
	}
	m.cacheSummarySent = m.cacheSummaryPending
	m.cacheSummaryPending = nil
	m.cacheSummaryStaged = false
}

// clearOutboundCacheSummary 清掉本次尝试的摘要状态（attempt 入口调用），让上一次尝试的
// 摘要不可能飘到这一次的 attempt 上。
func (m *RelayMetrics) clearOutboundCacheSummary() {
	if m == nil {
		return
	}
	m.cacheSummaryPending = nil
	m.cacheSummarySent = nil
	m.cacheSummaryStaged = false
}

// takeOutboundCacheSummary 取走本次尝试「最后一次真正发出」的摘要并清干净。
func (m *RelayMetrics) takeOutboundCacheSummary() *dbmodel.OutboundCacheSummary {
	if m == nil {
		return nil
	}
	summary := m.cacheSummarySent
	m.clearOutboundCacheSummary()
	return summary
}

// takeOutboundCacheSummary 是 attempt 级便捷入口：relayRequest / metrics 任一缺失
// （envelope-only 夹具）都返回 nil，不崩。
func (ra *relayAttempt) takeOutboundCacheSummary() *dbmodel.OutboundCacheSummary {
	if ra == nil || ra.relayRequest == nil {
		return nil
	}
	return ra.metrics.takeOutboundCacheSummary()
}

// outboundCacheSummaryFor 从完整出站 body 里数缓存断点。返回 nil = 这份 body 与我们
// 无关或根本没采到。
//
// 提取范围：Anthropic 渠道（type 2）无条件提取；其它渠道只在 body 确实是 Anthropic
// 形状（见 hasAnthropicMessageShape）或真的扫到了断点时才产出。
func outboundCacheSummaryFor(body []byte, channel *dbmodel.Channel) *dbmodel.OutboundCacheSummary {
	if len(body) == 0 {
		return nil
	}
	anthropicChannel := channel != nil && channel.Type == outbound.OutboundTypeAnthropic
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		if !looksLikeJSONObject(body) {
			// multipart / 纯文本 / 数组之类：不是我们的格式，优雅降级。
			return nil
		}
		// 看着是 Anthropic 的 JSON 对象却解析不出来：如实记 parse_error，不阻塞请求。
		return &dbmodel.OutboundCacheSummary{
			Status:    dbmodel.OutboundCacheSummaryStatusParseError,
			BodyBytes: len(body),
		}
	}
	summary := &dbmodel.OutboundCacheSummary{
		Status:    dbmodel.OutboundCacheSummaryStatusOK,
		BodyBytes: len(body),
		Slots:     make([]dbmodel.OutboundCacheSlot, 0, 4),
	}
	scanOutboundCacheBreakpoints(top, summary)
	// 非 Anthropic 渠道：只有“确实是 Anthropic 形状”或“真的扫到断点”才值得落库。
	// OpenAI chat 的 body 也带 messages/tools，光看这两个键会把它误当 Anthropic。
	if !anthropicChannel && summary.Total == 0 && !hasAnthropicMessageShape(top) {
		return nil
	}
	return summary
}

func looksLikeJSONObject(body []byte) bool {
	trimmed := bytes.TrimSpace(body)
	return len(trimmed) > 0 && trimmed[0] == '{'
}

// hasAnthropicMessageShape 认 Anthropic 请求的**专有**标记，不拿 messages / tools 顶数：
// OpenAI chat 的 body 也有这两个键，照着它们判会把每一条 OpenAI 请求都当成 Anthropic。
// 专有标记只取两个：
//   - 顶层 system（string 或块数组）—— Anthropic Messages API 才有；
//   - 顶层 anthropic_version —— 动词式/透传请求里常见的显式标记；
//   - tools[].input_schema —— Anthropic 工具声明的形状（OpenAI 用 parameters）。
func hasAnthropicMessageShape(top map[string]json.RawMessage) bool {
	if raw, ok := top["system"]; ok && len(raw) > 0 && string(raw) != "null" {
		return true
	}
	if raw, ok := top["anthropic_version"]; ok && len(raw) > 0 && string(raw) != "null" {
		return true
	}
	var tools []json.RawMessage
	if raw, ok := top["tools"]; ok && json.Unmarshal(raw, &tools) == nil {
		for _, tool := range tools {
			fields := outboundCacheBlockFields(tool)
			if fields == nil {
				continue
			}
			if _, ok := fields["input_schema"]; ok {
				return true
			}
		}
	}
	return false
}

func scanOutboundCacheBreakpoints(top map[string]json.RawMessage, summary *dbmodel.OutboundCacheSummary) {
	scanOutboundCacheSystemBlocks(top["system"], summary)
	scanOutboundCacheTools(top["tools"], summary)
	scanOutboundCacheMessages(top["messages"], summary)
}

// scanOutboundCacheSystemBlocks：system 可能是纯字符串（没有断点），也可能是块数组。
func scanOutboundCacheSystemBlocks(raw json.RawMessage, summary *dbmodel.OutboundCacheSummary) {
	var blocks []json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &blocks) != nil {
		return
	}
	for i, block := range blocks {
		fields := outboundCacheBlockFields(block)
		if fields == nil {
			continue
		}
		recordOutboundCacheBreakpoint(fields, "system["+strconv.Itoa(i)+"]", outboundCacheString(fields["type"]), summary)
	}
}

func scanOutboundCacheTools(raw json.RawMessage, summary *dbmodel.OutboundCacheSummary) {
	var tools []json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &tools) != nil {
		return
	}
	for i, tool := range tools {
		fields := outboundCacheBlockFields(tool)
		if fields == nil {
			continue
		}
		// 工具声明的断点语义上就是「这个 tool」，块类型固定记 tool。
		recordOutboundCacheBreakpoint(fields, "tools["+strconv.Itoa(i)+"]", "tool", summary)
	}
}

// scanOutboundCacheMessages 只走 messages[i].content[j] 这一层：断点按 Anthropic 协议就
// 打在 content 块上（尾部 tool_result 是最常见的一处），消息级 / 更深嵌套的 content 不是
// 断点位置，不去猜。
func scanOutboundCacheMessages(raw json.RawMessage, summary *dbmodel.OutboundCacheSummary) {
	var messages []json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &messages) != nil {
		return
	}
	for i, message := range messages {
		fields := outboundCacheBlockFields(message)
		if fields == nil {
			continue
		}
		content := bytes.TrimSpace(fields["content"])
		if len(content) == 0 || content[0] != '[' {
			// content 是纯字符串（或缺失）：没有可以打断点的块。
			continue
		}
		var blocks []json.RawMessage
		if json.Unmarshal(content, &blocks) != nil {
			continue
		}
		prefix := "messages[" + strconv.Itoa(i) + "].content["
		for j, block := range blocks {
			blockFields := outboundCacheBlockFields(block)
			if blockFields == nil {
				continue
			}
			recordOutboundCacheBreakpoint(blockFields, prefix+strconv.Itoa(j)+"]", outboundCacheString(blockFields["type"]), summary)
		}
	}
}

// recordOutboundCacheBreakpoint 数一块：没有 cache_control 就什么都不做；Total 永远是
// 真实扫描总数，只有 Slots 受 OutboundCacheSummaryMaxSlots 限制。
func recordOutboundCacheBreakpoint(fields map[string]json.RawMessage, path, blockType string, summary *dbmodel.OutboundCacheSummary) {
	raw, ok := fields["cache_control"]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return
	}
	summary.Total++
	if len(summary.Slots) >= dbmodel.OutboundCacheSummaryMaxSlots {
		summary.Truncated = true
		return
	}
	cacheType, ttl := outboundCacheControl(raw)
	summary.Slots = append(summary.Slots, dbmodel.OutboundCacheSlot{
		Path:      path,
		BlockType: blockType,
		CacheType: cacheType,
		TTL:       ttl,
	})
}

// outboundCacheControl 读 cache_control 自身的 type / ttl（"ephemeral" / "5m" / "1h"）。
// 不是对象就只当"有个断点"，类型字段空着，不猜。
func outboundCacheControl(raw json.RawMessage) (cacheType, ttl string) {
	fields := outboundCacheBlockFields(raw)
	if fields == nil {
		return "", ""
	}
	return outboundCacheString(fields["type"]), outboundCacheString(fields["ttl"])
}

// outboundCacheBlockFields 把一块 content / tool / system 元素解成按需读的字段表。
// nil = 不是 JSON 对象（纯字符串块、null 元素）：调用方当"没有断点"处理。
func outboundCacheBlockFields(raw json.RawMessage) map[string]json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil
	}
	return fields
}

func outboundCacheString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return value
}
