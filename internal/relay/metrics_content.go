package relay

import (
	"fmt"
	"strings"

	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/utils/tokenizer"
)

func (m *RelayMetrics) SetClientSession(info clientSessionInfo) {
	m.SessionKey = info.Key
	m.SessionSource = info.Source
}

func (m *RelayMetrics) SetPromptOverrideSnapshot(snapshot promptOverrideSnapshot) {
	m.PromptSnapshot = snapshot
}

// upstreamRequestBodyLogLimit 是落库快照的字节上限。
//
// 请求体实测最大 818KB（智能体会话：880 条 messages + 43KB tools），整份存进
// SQLite 会让日志表膨胀数倍。128KB 覆盖绝大多数请求的完整顶层结构（model /
// thinking / reasoning_effort / tools 声明都在 messages 之前或之中），超出部分
// 截断并标记，绝不静默丢。
// 注意：**只有存储这份截断，真正发出去的 body 永远是完整的**。
const upstreamRequestBodyLogLimit = 128 * 1024

// SetUpstreamRequestBody 记录真实出站请求体（调用方已确认开关打开）。
// 只存一份快照，供 saveLog 落库；不参与路由、计费、指纹。规则见 upstreamBodyLog.set。
func (m *RelayMetrics) SetUpstreamRequestBody(body []byte) {
	if m == nil {
		return
	}
	m.upstreamBodyLog.set(body)
}

// truncateUTF8 按字节上限截断，但不切在多字节字符中间
// （半截 UTF-8 会让 JSON 落库与前端渲染出现乱码）。
func truncateUTF8(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	cut := limit
	// 回退到字符边界：0b10xxxxxx 是 UTF-8 续字节。
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut]
}

// logContentColumnLimit 是 request_content / response_content 这两列各自的落库字节上限。
//
// 与 upstreamRequestBodyLogLimit 同一个约定：只截断**存储副本**，真实上游/下游对象与
// 出站/入站字节一个都不动。取 1 MiB 而不是 128 KiB 的理由是这两列不是"可丢的摘要"：
// 详情页与被动检测都读它们，而内联图片在截断前已经被换成短占位符，剩下的通常是
// 文本/工具结果。1 MiB 足以盖住正常回复，又能把 23MB 这种异常单行砍下来。
//
// 被动检测对超长正文的口径不受影响：op 侧在解析前就有 128 KiB 的整体上限
// （op/log_passive.go passiveMaxEnvelopeBytes），比这个上限更早生效。
const logContentColumnLimit = 1 << 20

// logContentTruncatedMarker 是截断标记。它是**自描述**的：写明被截断，并给出截断前
// 这一列的实际字节数，不让人误以为存下来的是完整的。
// 注意这个数字是"这一列在剥离内联二进制之后、截断之前的长度"，不是上游原始
// body 的字节数（那个数只有 upstream_request_body 那一列的标记才有）。
func logContentTruncatedMarker(before int) string {
	return fmt.Sprintf("\n...[truncated: %d bytes before truncation]", before)
}

// capLogColumn 把一列即将落库的正文压到 logContentColumnLimit 以内。
//
// 调用方必须先完成剥离内联二进制（正文本身已不再脱敏，见文件头「落库正文的脱敏边界」）：
// 这里只负责长度，不重新解析 JSON。
// 标记本身也算在预算内（最终长度 <= 上限），且始终用 truncateUTF8 回退到字符边界，
// 不会把多字节字符/emoji 切半。
func capLogColumn(s string) string {
	if len(s) <= logContentColumnLimit {
		return s
	}
	marker := logContentTruncatedMarker(len(s))
	keep := logContentColumnLimit - len(marker)
	if keep < 0 {
		keep = 0
	}
	return truncateUTF8(s, keep) + marker
}

func (m *RelayMetrics) SetInternalResponse(resp *transformerModel.InternalLLMResponse, actualModel string) {
	m.setInternalResponse(resp, actualModel, false)
}

func (m *RelayMetrics) setInternalResponse(resp *transformerModel.InternalLLMResponse, actualModel string, deliveredFailure bool) {
	m.InternalResponse = resp
	m.ActualModel = actualModel
	// Callers that never ran the attempt-scoped capture still pass the original
	// response here. Keep their fingerprint and service tier. A commit from the
	// winning attempt, including an explicit empty one, is left untouched.
	if !m.upstreamIdentityCaptured && resp != nil {
		m.UpstreamSystemFingerprint = strings.TrimSpace(resp.SystemFingerprint)
		m.UpstreamServiceTier = strings.TrimSpace(resp.ServiceTier)
	}

	if resp == nil {
		return
	}

	usage := resp.Usage
	// Local usage estimate. When the upstream omits usage entirely, or reports zero
	// completion tokens on a response that actually delivered content, count the
	// tokens locally via the tokenizer so a successful response is not logged/billed
	// as 0 tokens — mirroring new-api's patchGeminiZeroCompletionUsage (local
	// ResponseText2Usage). The estimate is applied only to the local Stats/billing
	// used for logging; resp.Usage is left untouched so usageAuditFromInternalResponse
	// still flags usage_missing_reason (the count is estimated, not upstream-authoritative).
	// Only a committed failure can turn an opening-only placeholder into a
	// local estimate. Never infer provenance from a small token count alone.
	openingOnly := deliveredFailure && usage != nil && usage.AnthropicOpeningOutput && usage.CompletionTokens == 1
	if usage == nil || usage.CompletionTokens == 0 || openingOnly {
		// When the upstream reported an authoritative positive thought count as a
		// parallel column (Gemini), the local estimate must cover the VISIBLE/tool text
		// only: the thought text may be absent (includeThoughts=false) or a truncated
		// summary, so estimating it would be wrong, and clearing the flag would lose the
		// upstream's count entirely. Keeping the flag lets buildBillingSnapshot add that
		// count exactly once. Every other shape keeps the whole-text estimate.
		separateReasoning := usageHasSeparateReasoning(usage)
		if est := estimateCompletionTokens(resp, actualModel, !separateReasoning); est > 0 {
			estimated := &transformerModel.Usage{}
			if usage != nil {
				*estimated = *usage
			}
			estimated.CompletionTokens = int64(est)
			// Only estimate the prompt when the upstream omitted it. An explicit
			// prompt_tokens=0 (PromptTokensPresent) is authoritative and must stay 0.
			if estimated.PromptTokens == 0 && !estimated.PromptTokensPresent && m.InternalRequest != nil {
				estimated.PromptTokens = int64(estimatePromptTokens(m.InternalRequest, actualModel))
			}
			usage = estimated
			m.usageEstimated = true
		}
	}

	if usage == nil {
		return
	}

	m.Stats.InputToken = usage.PromptTokens
	m.Stats.OutputToken = usage.CompletionTokens
	m.Stats.CacheHitToken, m.Stats.CacheWriteToken, m.Stats.CacheInputToken = usageCacheStats(usage)

	if usage.PromptTokensDetails == nil {
		usage.PromptTokensDetails = &transformerModel.PromptTokensDetails{
			CachedTokens: 0,
		}
	}
	m.BillingSnapshot = m.buildBillingSnapshot(actualModel, usage)
	m.Stats.InputCost = m.BillingSnapshot.FinalInputCost + m.BillingSnapshot.FinalCacheReadCost + m.BillingSnapshot.FinalCacheWriteCost
	m.Stats.OutputCost = m.BillingSnapshot.FinalOutputCost
}

// estimateCompletionTokens counts the tokens of a response's assistant output
// (text + reasoning + tool-call arguments) via the local tokenizer, used only as a
// fallback when the upstream did not report completion tokens. includeReasoning
// must be false when the upstream already reported an authoritative separate
// thought count (see usageHasSeparateReasoning), so the estimate covers only the
// visible/tool text that count does not cover.
func estimateCompletionTokens(resp *transformerModel.InternalLLMResponse, model string, includeReasoning bool) int {
	if resp == nil {
		return 0
	}
	var b strings.Builder
	for _, ch := range resp.Choices {
		if ch.Message != nil {
			writeMessageTextForEstimate(&b, ch.Message, includeReasoning)
		}
	}
	if b.Len() == 0 {
		return 0
	}
	return tokenizer.CountTokens(b.String(), model)
}

// estimatePromptTokens counts the tokens of a request's messages via the local
// tokenizer, used only when the upstream reported no prompt tokens alongside a
// locally-estimated completion.
func estimatePromptTokens(req *transformerModel.InternalLLMRequest, model string) int {
	if req == nil {
		return 0
	}
	var b strings.Builder
	for i := range req.Messages {
		writeMessageTextForEstimate(&b, &req.Messages[i], true)
	}
	if b.Len() == 0 {
		return 0
	}
	return tokenizer.CountTokens(b.String(), model)
}

func writeMessageTextForEstimate(b *strings.Builder, msg *transformerModel.Message, includeReasoning bool) {
	if msg == nil {
		return
	}
	if msg.Content.Content != nil {
		b.WriteString(*msg.Content.Content)
		b.WriteByte('\n')
	}
	for _, p := range msg.Content.MultipleContent {
		if p.Text != nil {
			b.WriteString(*p.Text)
			b.WriteByte('\n')
		}
	}
	if rc := msg.GetReasoningContent(); includeReasoning && rc != "" {
		b.WriteString(rc)
		b.WriteByte('\n')
	}
	for _, tc := range msg.ToolCalls {
		b.WriteString(tc.Function.Name)
		b.WriteString(tc.Function.Arguments)
		b.WriteByte('\n')
	}
}
