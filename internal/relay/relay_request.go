package relay

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strings"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// marshalJSONNoHTMLEscape serialises a request body the way the client's own JSON
// serialiser does. Go's json.Marshal rewrites <, > and & as \u003c / \u003e / \u0026, so a
// relayed body carrying markup, a shell `&&` or an HTML snippet leaves with different
// bytes than the client produced — a body-shape delta on exactly the large real-world
// requests where it matters. Matches the same guard already used on the Anthropic
// outbound path (outbound/authropic MessageOutbound.TransformRequest).
func marshalJSONNoHTMLEscape(value any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// upstreamRequestBodyLogEnabled 报告是否把真实出站请求体额外记进日志。
// 默认关（0/false）：每条多存一份 body，存储成本与请求体同量级。
func upstreamRequestBodyLogEnabled() bool {
	raw, err := op.SettingGetInt(dbmodel.SettingKeyUpstreamRequestBodyLog)
	if err != nil {
		return false
	}
	return raw != 0
}

// snapshotOutboundRequestBody 取一份出站请求体快照，并把 Body 原样重挂回去。
//
// 🔴 必须重挂：outboundRequest.Body 是一次性 reader，读完就没内容可发——
// ApplyParamOverride 里的 restoreBody 也是同一套做法（Body + GetBody +
// ContentLength 三件一起补）。少补任何一个，请求要么发空体，要么 panic。
//
// 🔴 读失败必须返回 error 让调用方**中止这次尝试**，不能只 warn 后继续发：
// 此时 Body 已被部分消费，再发出去必然是一个残缺请求体。
//
// 只在开关打开时调用，关闭时零开销（不读 body）。
func snapshotOutboundRequestBody(req *http.Request) ([]byte, error) {
	if req == nil || req.Body == nil {
		return nil, nil
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read outbound request body: %w", err)
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(body)), nil
	}
	req.ContentLength = int64(len(body))
	return body, nil
}

// ApplyParamOverride applies a channel's top-level JSON body overrides while
// preserving the original request when either JSON document is invalid. A null
// override removes the key, matching the production relay contract.
func ApplyParamOverride(req *http.Request, overrideJSON *string) error {
	return applyParamOverrideForRequest(req, overrideJSON, nil)
}

// applyParamOverrideForRequest 是 ApplyParamOverride 加一个请求感知的例外：嵌入出站报文里
// 不允许出现 stream。EmbeddingOutbound 只发固定五键（model/input/dimensions/
// encoding_format/user），它的 TransformStream 直接报错，而 param_override 能写任意
// top-level 键——配 {"stream":true} 会让 wire 上出现一次「内部仍记非流、实际带 stream:true」
// 的嵌入请求（上游按流式回 SSE 时这条非流路径只会失败）。所以嵌入请求只摘掉这一个键，
// 其余覆盖照旧生效；internalRequest 为 nil 时与非嵌入请求逐字走原语义。
func applyParamOverrideForRequest(req *http.Request, overrideJSON *string, internalRequest *model.InternalLLMRequest) error {
	if req == nil || req.Body == nil || overrideJSON == nil || strings.TrimSpace(*overrideJSON) == "" {
		return nil
	}

	originalBody, err := io.ReadAll(req.Body)
	if err != nil {
		return fmt.Errorf("failed to read request body for param_override: %w", err)
	}
	restoreBody := func(body []byte) {
		req.Body = io.NopCloser(bytes.NewReader(body))
		req.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(body)), nil
		}
		req.ContentLength = int64(len(body))
	}

	var bodyMap map[string]any
	if err := json.Unmarshal(originalBody, &bodyMap); err != nil {
		log.Warnf("failed to unmarshal request body: %v, skipping param_override", err)
		restoreBody(originalBody)
		return nil
	}
	var overrideMap map[string]any
	if err := json.Unmarshal([]byte(*overrideJSON), &overrideMap); err != nil {
		log.Warnf("failed to unmarshal param_override: %v, skipping", err)
		restoreBody(originalBody)
		return nil
	}

	// 嵌入报文没有 stream 字段：只摘这一个键，其它 param_override 照旧生效。
	if internalRequest != nil && internalRequest.IsEmbeddingRequest() {
		delete(overrideMap, "stream")
	}

	applyParamOverrideMap(bodyMap, overrideMap)
	modifiedBody, err := marshalJSONNoHTMLEscape(bodyMap)
	if err != nil {
		log.Warnf("failed to marshal modified body: %v, skipping param_override", err)
		restoreBody(originalBody)
		return nil
	}
	restoreBody(modifiedBody)
	return nil
}

// applyParamOverrideMap 把渠道 param_override 合并进出站请求体：
//   - 非 null 值：覆盖/新增该键（原有语义，等价于 maps.Copy）。
//   - null 值：删除该键，用于剥离某些上游渠道不支持的参数。
//
// 例如某些第三方 /responses 中转不认 max_output_tokens，配
// {"max_output_tokens": null} 即可在发出前把该字段整个删掉，而不是发一个
// 显式 null（后者对拒绝该参数存在的上游仍会 400）。对齐参考项目 new-api
// param_override 的 delete 操作语义。
func applyParamOverrideMap(body, override map[string]any) {
	for k, v := range override {
		if v == nil {
			delete(body, k)
		} else {
			body[k] = v
		}
	}
}

func cloneInternalRequestForRetry(req *model.InternalLLMRequest) *model.InternalLLMRequest {
	if req == nil {
		return nil
	}
	clone := *req
	if req.StreamOptions != nil {
		streamOptions := *req.StreamOptions
		clone.StreamOptions = &streamOptions
	}
	clone.Messages = append([]model.Message(nil), req.Messages...)
	clone.Tools = append([]model.Tool(nil), req.Tools...)
	clone.Include = append([]string(nil), req.Include...)
	clone.Modalities = append([]string(nil), req.Modalities...)
	clone.AnthropicKeyOrder = append([]string(nil), req.AnthropicKeyOrder...)
	clone.ResponsesKeyOrder = append([]string(nil), req.ResponsesKeyOrder...)
	clone.TransformOptions.AnthropicBetas = append([]string(nil), req.TransformOptions.AnthropicBetas...)
	clone.RawRequest = append([]byte(nil), req.RawRequest...)
	clone.ExtraBody = cloneRawJSONMessage(req.ExtraBody)
	clone.Thinking = cloneRawJSONMessage(req.Thinking)
	clone.ChatTemplateKwargs = cloneRawJSONMessage(req.ChatTemplateKwargs)
	clone.PromptCacheOptions = cloneRawJSONMessage(req.PromptCacheOptions)
	clone.AnthropicContextManagement = cloneRawJSONMessage(req.AnthropicContextManagement)
	clone.AnthropicThinking = cloneRawJSONMessage(req.AnthropicThinking)
	clone.AnthropicOutputConfig = cloneRawJSONMessage(req.AnthropicOutputConfig)
	clone.AnthropicExtraTopLevel = cloneRawJSONMessageMap(req.AnthropicExtraTopLevel)
	clone.ResponsesInputRaw = cloneRawJSONMessage(req.ResponsesInputRaw)
	clone.ResponsesToolsRaw = cloneRawJSONMessages(req.ResponsesToolsRaw)
	clone.ResponsesToolChoiceRaw = cloneRawJSONMessage(req.ResponsesToolChoiceRaw)
	clone.ResponsesTextRaw = cloneRawJSONMessage(req.ResponsesTextRaw)
	clone.ClientMetadata = cloneRawJSONMessage(req.ClientMetadata)
	if req.Metadata != nil {
		clone.Metadata = maps.Clone(req.Metadata)
	}
	if req.LogitBias != nil {
		clone.LogitBias = maps.Clone(req.LogitBias)
	}
	if req.TransformerMetadata != nil {
		clone.TransformerMetadata = maps.Clone(req.TransformerMetadata)
	}
	return &clone
}

func internalRequestPrefersStream(req *model.InternalLLMRequest) bool {
	return req != nil && req.Stream != nil && *req.Stream
}

func firstTokenDurationSince(firstToken time.Time, startedAt time.Time) time.Duration {
	if firstToken.IsZero() || startedAt.IsZero() || firstToken.Before(startedAt) {
		return 0
	}
	return firstToken.Sub(startedAt)
}

func cloneRawJSONMessage(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	out := make([]byte, len(raw))
	copy(out, raw)
	return out
}

// attemptBase 是「这一轮客户端真正要什么」的不可变快照，供每次
// channel / key / 重试尝试还原共享的 internalRequest。
//
// 为什么需要它：多个下游适配层会**就地**改写共享 internalRequest
// （codex_shape 为兼容 GPT-5.6 改 ReasoningEffort；chat outbound 的
// applyReasoningProjection 改成 "minimal" 或归一值；responses 桥接清
// PreviousResponseID）。这些改写只对「那一跳」成立。如果不还原，首跳为兼容
// 而改的值会骑到下一跳：客户端说"别思考"，首跳 codex 改成 low 失败后，
// 次跳 Qwen 会按 low 真的开思考——日志里 reasoning_effort 还显示 none，
// 用户完全看不出来。
type attemptBase struct {
	messages              []model.Message
	previousResponseID    *string
	responsesInputRaw     json.RawMessage
	responsesInstructions *string
	serviceTier           *string
	promptCacheKey        *string
	clientMetadata        json.RawMessage
	reasoningEffort       string
	reasoningBudget       *int64
	thinking              json.RawMessage
	enableThinking        *bool
	thinkingBudget        *int64
	adaptiveThinking      bool
	// Claude/Claude Code 的 bodyshape 成员。ensureClaudeCLIShapeTopLevelKeys 和
	// applyClaudeDefaultEffort 会**就地**往共享 internalRequest 上补这些
	// 成员(只补空缺),它们表达的是「这一跳的渠道要被看成真 CLI」。不还原就会骑到下一跳:
	// 首跳 Anthropic+cloak 补了 thinking/output_config/safeguards,次跳是 cloak=never 的
	// 国产上游时这些东西照样发出去——对一个明确要求「别冒充 Claude」的渠道注入了伪造身份。
	anthropicThinking          json.RawMessage
	anthropicContextManagement json.RawMessage
	anthropicOutputConfig      json.RawMessage
	anthropicExtraTopLevel     map[string]json.RawMessage
	// anthropicOneMillionBeta 是渠道级 opt-in(relay.go 里 `if channel.AnthropicContext1M`
	// 只置 true,从不置回 false),所以首跳的 1M 标记会留在共享请求上,次跳即使渠道没开
	// AnthropicContext1M 也会发 context-1m beta 头/模型别名。
	anthropicOneMillionBeta bool
}

// captureAttemptBase 快照「这一轮客户端真正要什么」。构造必须集中在这里:调用点自己
// 拼字面量时,新增字段忘了加就只是少还原一项,测试也发现不了(字段有默认零值,看起来一切正常)。
func captureAttemptBase(internalRequest *model.InternalLLMRequest) attemptBase {
	if internalRequest == nil {
		return attemptBase{}
	}
	base := attemptBase{
		messages:                   append([]model.Message(nil), internalRequest.Messages...),
		serviceTier:                internalRequest.ServiceTier,
		promptCacheKey:             internalRequest.PromptCacheKey,
		clientMetadata:             cloneRawJSONMessage(internalRequest.ClientMetadata),
		reasoningEffort:            internalRequest.ReasoningEffort,
		reasoningBudget:            internalRequest.ReasoningBudget,
		thinking:                   cloneRawJSONMessage(internalRequest.Thinking),
		enableThinking:             internalRequest.EnableThinking,
		thinkingBudget:             internalRequest.ThinkingBudget,
		adaptiveThinking:           internalRequest.AdaptiveThinking,
		anthropicThinking:          cloneRawJSONMessage(internalRequest.AnthropicThinking),
		anthropicContextManagement: cloneRawJSONMessage(internalRequest.AnthropicContextManagement),
		anthropicOutputConfig:      cloneRawJSONMessage(internalRequest.AnthropicOutputConfig),
		anthropicExtraTopLevel:     cloneRawJSONMessageMap(internalRequest.AnthropicExtraTopLevel),
		anthropicOneMillionBeta:    internalRequest.TransformOptions.AnthropicOneMillionBeta,
	}

	// The responses history bridges (chat / Anthropic) and codex shape clear
	// PreviousResponseID / ResponsesInputRaw on the SHARED internalRequest once they
	// inline a prior turn's history. Capture the client's originals so every
	// retry/failover attempt is rebuilt from the real request rather than a
	// context-stripped one — without this, a 2nd attempt sees a nil previous_response_id,
	// skips the bridge entirely, and silently forwards only the incremental turn.
	base.previousResponseID = internalRequest.PreviousResponseID
	base.responsesInputRaw = cloneRawJSONMessage(internalRequest.ResponsesInputRaw)
	// baseResponsesInstructions is the attempt-start copy of the Responses top-level
	// instructions. applyInboundRedaction rewrites it to placeholders on the SHARED
	// internalRequest, so each attempt/key/transient retry must be rebuilt from this
	// original (pointer kept verbatim: nil stays nil, suppressCodexHoistedContext's
	// non-nil "" sentinel stays non-nil) — otherwise a failed attempt's placeholder
	// instructions ride into the next channel's session, whose flags may not cover the
	// token (audit #5).
	base.responsesInstructions = internalRequest.ResponsesInstructions
	return base
}

// restore 把共享 internalRequest 还原到「这一轮客户端真正要什么」。
// model 由各调用点自己决定（有的要还原成请求名，有的要还原成映射名）。
func (b *attemptBase) restore(internalRequest *model.InternalLLMRequest, requestModel string) {
	internalRequest.Model = requestModel
	internalRequest.Messages = append([]model.Message(nil), b.messages...)
	internalRequest.PreviousResponseID = b.previousResponseID
	internalRequest.ResponsesInputRaw = cloneRawJSONMessage(b.responsesInputRaw)
	internalRequest.ResponsesInstructions = b.responsesInstructions
	internalRequest.ServiceTier = b.serviceTier
	// Derive from this channel's profile, never the last hop's auto key or
	// its synthesized Codex window (also a session-key fallback).
	internalRequest.PromptCacheKey = b.promptCacheKey
	internalRequest.ClientMetadata = cloneRawJSONMessage(b.clientMetadata)
	internalRequest.ReasoningEffort = b.reasoningEffort
	internalRequest.ReasoningBudget = b.reasoningBudget
	internalRequest.Thinking = cloneRawJSONMessage(b.thinking)
	internalRequest.EnableThinking = b.enableThinking
	internalRequest.ThinkingBudget = b.thinkingBudget
	internalRequest.AdaptiveThinking = b.adaptiveThinking
	// Claude 的 bodyshape 成员同样是「只对那一跳成立」的改写,必须还原。
	//
	// 注意 SuppressClaudeIdentity **不在这里**: applyTransformOptionsWithInboundSetter
	// 每一跳都把它**重新赋值**(relay.go 里 `= !shouldApplyChannelCloak(...)`,无条件下发)
	// 所以它自己就是自愈的;把它并进这一组反而会被这里的旧值盖掉,让 cloak=never 的渠道
	// 重新收到伪造的 Claude 身份。AnthropicAutoCacheControl 同理(每跳先置 false)。
	internalRequest.AnthropicThinking = cloneRawJSONMessage(b.anthropicThinking)
	internalRequest.AnthropicContextManagement = cloneRawJSONMessage(b.anthropicContextManagement)
	internalRequest.AnthropicOutputConfig = cloneRawJSONMessage(b.anthropicOutputConfig)
	internalRequest.AnthropicExtraTopLevel = cloneRawJSONMessageMap(b.anthropicExtraTopLevel)
	internalRequest.TransformOptions.AnthropicOneMillionBeta = b.anthropicOneMillionBeta
}

func cloneRawJSONMessageMap(in map[string]json.RawMessage) map[string]json.RawMessage {
	if in == nil {
		return nil
	}
	out := make(map[string]json.RawMessage, len(in))
	for k, v := range in {
		out[k] = cloneRawJSONMessage(v)
	}
	return out
}

func cloneRawJSONMessages(items []json.RawMessage) []json.RawMessage {
	if len(items) == 0 {
		return nil
	}
	out := make([]json.RawMessage, 0, len(items))
	for _, item := range items {
		out = append(out, cloneRawJSONMessage(item))
	}
	return out
}
