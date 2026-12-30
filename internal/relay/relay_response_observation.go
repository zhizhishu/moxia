package relay

import (
	"encoding/json"
	"strings"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	openaiOutbound "github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
)

// collectResponse 收集响应信息
func (ra *relayAttempt) collectResponse() {
	ra.collectResponseWithCache(nil)
}

func (ra *relayAttempt) collectResponseWithCache(cache *chatStreamCacheRead) {
	internalResponse, err := ra.inAdapter.GetInternalResponse(ra.c.Request.Context())
	if err != nil || internalResponse == nil {
		return
	}

	if cache != nil && ra.outputIncompleteReason == "" && ra.upstreamEnvelope.ModelSwitchedTo == "" {
		internalResponse = cache.restore(internalResponse)
	}
	// 凭据脱敏 (#6): 先把从 adapter 取回的 internal response 的受支持文字还原为原文，再交给
	// metrics 与存档——这样 metrics 与本次保存的助手历史看到的内容与客户端实际收到的还原
	// 原文一致，不会把占位符存进 transcript（后续独立会话无该 token 映射会形成还原缺口）。
	internalResponse = ra.restoreInternalResponseTexts(internalResponse)
	ra.metrics.SetInternalResponse(internalResponse, ra.internalRequest.Model)
	if ra.internalRequest != nil && ra.internalRequest.ServiceTier != nil {
		ra.metrics.RequestServiceTier = strings.TrimSpace(*ra.internalRequest.ServiceTier)
	}
	// Declared model, envelope, and identity are committed together from this
	// attempt. The inbound aggregate is the client projection, so fingerprint and
	// service tier come from the attempt observation, not from that aggregate.
	// A failed attempt never reaches this commit.
	ra.metrics.CommitUpstreamDeclaredModel(ra.upstreamDeclaredModel)
	ra.metrics.CommitUpstreamEnvelope(ra.upstreamEnvelope)
	ra.metrics.CommitUpstreamIdentity(ra.upstreamSystemFingerprint, ra.upstreamServiceTier)
	ra.recordResponsesSessionFromInbound(internalResponse)
}

// One upstream stream, not the shared inbound adapter or the frozen client ID.
// These are cumulative snapshots: only an explicit read can replace a read.
// Keep the final pointer so an unrelated/stale aggregate can never qualify.
type chatStreamCacheRead struct {
	id      string
	last    *model.Usage
	read    model.PromptTokensDetails
	stopped bool
	invalid bool
}

func (ra *relayAttempt) observeChatStreamCacheRead(out model.Outbound, frame *model.InternalLLMResponse, payload []byte) {
	if _, ok := out.(*openaiOutbound.ChatOutbound); !ok || frame.Object == "[DONE]" {
		return
	}
	if ra.inboundType != inbound.InboundTypeOpenAIChat && ra.inboundType != inbound.InboundTypeOpenAIResponse {
		return
	}
	s := &ra.streamCacheRead
	if s.invalid || frame.Object != "chat.completion.chunk" || frame.Error != nil ||
		(s.id != "" && frame.ID != "" && frame.ID != s.id) || len(frame.Choices) > 1 {
		s.invalid = true
		return
	}
	if frame.ID != "" {
		s.id = frame.ID
	}
	if len(frame.Choices) == 1 {
		choice := frame.Choices[0]
		if s.stopped || choice.Index != 0 || (choice.FinishReason != nil && *choice.FinishReason != "stop") {
			s.invalid = true
			return
		}
		s.stopped = choice.FinishReason != nil
	}
	u := frame.Usage
	if u == nil {
		return
	}
	if strings.TrimSpace(frame.ID) == "" || !u.PromptTokensPresent || u.PromptTokens <= 0 ||
		u.AnthropicUsage || u.SeparateCacheInputTokens || u.CacheCreationInputTokensPresent || u.CacheTokensExceedPrompt() ||
		u.CompletionTokens < 0 || u.TotalTokens < u.PromptTokens || u.TotalTokens-u.PromptTokens != u.CompletionTokens ||
		(s.last != nil && (s.last.PromptTokens != u.PromptTokens || s.last.CompletionTokens > u.CompletionTokens)) {
		s.invalid = true
		return
	}
	s.last = u
	if !s.read.CachedTokensPresent && !u.PromptTokensDetails.CachedTokensExplicit() {
		return
	}
	// Usage normalizes several aliases. Never bridge those shapes, or a count
	// inferred from timings/choices, into an OpenAI prompt-inclusive snapshot.
	var raw struct {
		Usage map[string]json.RawMessage `json:"usage"`
	}
	if json.Unmarshal(payload, &raw) != nil || raw.Usage["prompt_tokens"] == nil || raw.Usage["input_tokens"] != nil ||
		raw.Usage["output_tokens"] != nil || raw.Usage["cache_read_input_tokens"] != nil || raw.Usage["input_tokens_details"] != nil ||
		raw.Usage["prompt_cache_hit_tokens"] != nil || raw.Usage["cached_tokens"] != nil {
		s.invalid = true
		return
	}
	if u.CacheReadInputTokensPresent || u.PromptTokensDetails.CachedTokensExplicit() {
		// The compatibility patch can fill even a decoded zero from timings.
		// Only carry a count confirmed by the upstream's actual details block.
		d := u.PromptTokensDetails
		if d == nil || !d.CachedTokensPresent || d.CachedTokens < 0 ||
			json.Unmarshal(raw.Usage["prompt_tokens_details"], &s.read) != nil ||
			!s.read.CachedTokensPresent || s.read.CachedTokens != d.CachedTokens {
			s.invalid = true
		}
	}
}

// The wire has already been delivered. Copy only the missing field into the
// single response used by both usageCacheStats and buildBillingSnapshot.
func (s *chatStreamCacheRead) restore(resp *model.InternalLLMResponse) *model.InternalLLMResponse {
	u := resp.Usage
	if s.invalid || !s.stopped || !s.read.CachedTokensPresent || u == nil || u != s.last || resp.Error != nil ||
		u.CacheReadInputTokensPresent || u.PromptTokensDetails.CachedTokensExplicit() {
		return resp
	}
	var details model.PromptTokensDetails
	if u.PromptTokensDetails != nil {
		details = *u.PromptTokensDetails
	}
	details.CachedTokens, details.CachedTokensPresent = s.read.CachedTokens, true
	usage := *u
	usage.PromptTokensDetails, usage.CacheReadInputTokensPresent = &details, true
	result := *resp
	result.Usage = &usage
	return &result
}

// captureUpstreamDeclaredModel 记录上游自报的模型名(审计用)。
//
// 必须在 model_mapping 的"客户端可见名还原"之前调用: 那一步会把 internalResponse.Model
// 覆盖成 ra.requestModel, 覆盖之后就再也拿不到上游的真名了。纯观测, 不改任何转发字节。
//
// 写的是尝试级字段(首个非空胜出, 流式分片重复回显同一型号): 请求级 metrics 只在
// collectResponse 由「产出最终响应的这次尝试」提交(见 CommitUpstreamDeclaredModel),
// 失败尝试的声明不会挤占后来成功渠道的日志归属(F10)。
func (ra *relayAttempt) captureUpstreamDeclaredModel(resp *model.InternalLLMResponse) {
	if ra == nil || resp == nil {
		return
	}
	name := strings.TrimSpace(resp.UpstreamDeclaredModel)
	if name == "" {
		// Outbounds that declare through Model (OpenAI/Anthropic) keep working;
		// converters that write the audit-only field (Gemini) leave Model alone,
		// so the client-visible body/SSE and the model_mapping rewrite on Model
		// stay exactly as before.
		name = strings.TrimSpace(resp.Model)
	}
	if name == "" || ra.upstreamDeclaredModel != "" {
		return
	}
	ra.upstreamDeclaredModel = name
}

// captureUpstreamIdentity copies system_fingerprint and service_tier before the
// client projection clears the fingerprint on its shallow copy. The fingerprint keeps
// first non-empty inside the attempt; service_tier lets a later terminal event replace
// an earlier transient value. The inbound adapter stores that copy, so this is the
// only place the original values survive for the winning collectResponse.
func (ra *relayAttempt) captureUpstreamIdentity(resp *model.InternalLLMResponse) {
	if ra == nil || resp == nil {
		return
	}
	if ra.upstreamSystemFingerprint == "" {
		if fp := strings.TrimSpace(resp.SystemFingerprint); fp != "" {
			ra.upstreamSystemFingerprint = fp
		}
	}
	if tier := strings.TrimSpace(resp.ServiceTier); tier != "" {
		// Responses 流早期 created/in_progress 常回 auto，最终 response.completed
		// 才是本次结算口径；后来的非空值必须覆盖早期回显。
		ra.upstreamServiceTier = tier
	}
}

// projectClientResponse returns the object the inbound adapter may store.
// It is a shallow copy: Choices, Usage, and other nested pointers stay shared and
// are not rewritten. The upstream copy remains the audit source.
// A non-empty public request name is always written, mapped or not. An empty
// request name leaves Model as the upstream declared it. Nil in, nil out.
func (ra *relayAttempt) projectClientResponse(resp *model.InternalLLMResponse, active ...model.Outbound) *model.InternalLLMResponse {
	if ra == nil || ra.relayRequest == nil || resp == nil {
		return resp
	}
	client := *resp
	if name := strings.TrimSpace(ra.requestModel); name != "" {
		client.Model = name
	}
	keepIdentity := ra.keepNeverResponsesResponseIdentity()
	if !keepIdentity {
		client.SystemFingerprint = ""
	}
	out := ra.outAdapter
	if len(active) != 0 {
		out = active[0]
	} else if ra.responsesDowngradedToChat {
		out = nil // The retry used Chat, not the channel's original Responses adapter.
	}
	if out != nil || ra.responsesDowngradedToChat {
		e := freezeClientEnvelope(ra.c, ra.inboundType, out, resp)
		client.ID, client.Created = e.ID, e.Created
	}
	if !keepIdentity {
		client.ServiceTier = clientServiceTier(ra.inboundType, out, resp.ServiceTier)
	}
	return &client
}

// captureUpstreamEnvelope 记录这次尝试收到的上游回复里几个「号码形态」标识位。
//
// 采集范围（全部是收到回复之后才读到的东西，不改任何出站/下行字节）：
//   - HeaderFamilies：在 forward()/竞速路径收到 2xx 头部时就抄好了，这里不重复；
//   - ResponseID / FirstToolCallID / SignatureClaudeHash：只对 Anthropic 出站路径采，
//     因为只有那条路径上这些值是上游原文——见
//     transformer/outbound/authropic/messages.go 的 TransformResponse（ID: resp.ID）、
//     TransformStream（o.streamID = streamEvent.Message.ID；ToolCall.ID =
//     streamEvent.ContentBlock.ID）。其它出站适配器可能自己重写编号，拿它们当云端
//     线索就是凭空的证据；
//   - ModelSwitchedTo：同一条流里第二个不同的自报模型名。所有协议都记——它说明的
//     是「这条回复内部自相矛盾」，与协议无关。
//
// 采集粒度同 captureUpstreamDeclaredModel：首个非空胜出，流式分片重复回显不算新值。
func (ra *relayAttempt) captureUpstreamEnvelope(resp *model.InternalLLMResponse) {
	if ra == nil || resp == nil {
		return
	}
	env := &ra.upstreamEnvelope
	if ra.channel != nil && ra.channel.Type == outbound.OutboundTypeAnthropic {
		if id := strings.TrimSpace(resp.ID); id != "" && env.ResponseID == "" {
			env.ResponseID = id
		}
		if env.FirstToolCallID == "" {
			env.FirstToolCallID = firstNonEmptyToolCallID(resp)
		}
		if !env.SignatureClaudeHash {
			if sig := responseThinkingSignature(resp); strings.HasPrefix(sig, "claude#") {
				env.SignatureClaudeHash = true
			}
		}
	}

	// 换模型只在「同一条流」内部比：streamFirstDeclaredModel 在每个响应入口被清空
	// （见 handleStreamResponse / handleStreamResponseAsNonStream /
	// handleNonStreamResponseAsStream / handleResponse 开头），所以同一个 attempt 里
	// goto 重试换适配器不会被当成流中途换模型。
	// 取名口径同 captureUpstreamDeclaredModel：先看审计专用字段（Gemini 只写这里），再看 Model。
	name := strings.TrimSpace(resp.UpstreamDeclaredModel)
	if name == "" {
		name = strings.TrimSpace(resp.Model)
	}
	if name != "" {
		switch {
		case ra.streamFirstDeclaredModel == "":
			ra.streamFirstDeclaredModel = name
		case env.ModelSwitchedTo == "" && !sameDeclaredModelName(ra.streamFirstDeclaredModel, name):
			// 只写一次：第三个名字不再覆盖，聚合看的是「换过没有」。
			env.ModelSwitchedTo = name
		}
	}
}

// resetResponseObservationForNewResponse 在每个响应入口清掉上一条回复留下的观测：
// 同一个 attempt 里 goto 重试换适配器会收到第二份回复，编号/签名/换模型/**首字时间**
// 都得从零记，否则上一份回复的观测会被当成这一份的线索。
//
// 为什么首字时间也必须清（2026-11-06 时序修正）：FirstTokenTime 是**尝试级写入、
// 请求级存储**（m.FirstTokenTime 在 metrics.Save 里当作 ftut 落库），而三条聚合路径
// （本文件的 3650 / 3774 两个写入点）都带 IsZero 守卫：只要上一条流已经盖过章，
// 后一条回复就永远盖不上自己的。于是失败那一次的首字留在那里，胜出的这一份回复
// 只贡献 output_tokens，ftut 来自 A、用量来自 B，算出来的“生成窗口”横跨两次尝试。
// 清掉之后，本份回复的写入会自己盖章；没盖章的（纯非流式 handleResponse）保持 0，
// 日志卡片显示中性的「TPS —」，而不是一个错的数。
//
// HeaderFamilies 保留——它在调用本函数之前、收到这一份回复的 2xx 头时就已写好
// （forward() / 竞速路径）。
func (ra *relayAttempt) resetResponseObservationForNewResponse() {
	ra.discardUnpublishedEnvelope()
	ra.upstreamEnvelope = dbmodel.RelayLogUpstreamEnvelope{HeaderFamilies: ra.upstreamEnvelope.HeaderFamilies}
	ra.streamFirstDeclaredModel = ""
	ra.streamCacheRead = chatStreamCacheRead{}
	// Identity is per response, same as the declared model. A goto retry on this
	// attempt must not keep the previous response's fingerprint or service tier.
	// Request-level metrics are untouched until the winning collectResponse.
	ra.upstreamSystemFingerprint = ""
	ra.upstreamServiceTier = ""
	// Declared model is per response too. captureUpstreamDeclaredModel keeps the
	// first non-empty name, so a goto retry on this same attempt would otherwise
	// commit the failed response's name as the winner's C. Request-level metrics
	// stay untouched until the winning collectResponse.
	ra.upstreamDeclaredModel = ""
	// 用量/费用等请求级字段不动：那些是请求的累计，不是“这份回复”的观测。
	// setFirstTokenTime 自带 nil 守卫，这里写零值就是清空。
	ra.setFirstTokenTime(time.Time{})
}

// firstNonEmptyToolCallID 返回响应里第一个非空 tool call id（Message 与 Delta 都看）。
func firstNonEmptyToolCallID(resp *model.InternalLLMResponse) string {
	if resp == nil {
		return ""
	}
	for i := range resp.Choices {
		for _, msg := range []*model.Message{resp.Choices[i].Message, resp.Choices[i].Delta} {
			if msg == nil {
				continue
			}
			for _, toolCall := range msg.ToolCalls {
				if id := strings.TrimSpace(toolCall.ID); id != "" {
					return id
				}
			}
		}
	}
	return ""
}

// responseThinkingSignature 返回响应里第一个非空 thinking 签名原文。
// 只用于判前缀形态，返回值不落库、不出 API。
func responseThinkingSignature(resp *model.InternalLLMResponse) string {
	if resp == nil {
		return ""
	}
	for i := range resp.Choices {
		for _, msg := range []*model.Message{resp.Choices[i].Message, resp.Choices[i].Delta} {
			if msg == nil || msg.ReasoningSignature == nil {
				continue
			}
			if sig := *msg.ReasoningSignature; strings.TrimSpace(sig) != "" {
				return sig
			}
		}
	}
	return ""
}

// sameDeclaredModelName 比对两个自报模型名：先按原样 EqualFold，再去掉所有空白后
// EqualFold（上游分片有时会在名字里塞空格/换行，那不算换模型）。
func sameDeclaredModelName(a, b string) bool {
	if strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b)) {
		return true
	}
	return strings.EqualFold(strings.Join(strings.Fields(a), ""), strings.Join(strings.Fields(b), ""))
}

func paramOverrideValue(ptr *string) string {
	if ptr == nil || *ptr == "" {
		return ""
	}
	return *ptr
}
