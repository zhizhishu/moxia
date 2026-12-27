package model

import (
	"errors"
	"strings"

	"github.com/zhizhishu/moxia/internal/modelcatalog"
)

func (r *InternalLLMRequest) Validate() error {
	if r.Model == "" {
		return errors.New("model is required")
	}

	if r.IsDirectImageModelRequest() && r.N != nil && (*r.N < 1 || *r.N > 10) {
		return errors.New("image count n must be between 1 and 10")
	}

	// 检查是否是 embedding 请求。
	//
	// 🔴 这里必须用 r.IsEmbeddingRequest()，不能重算 `r.EmbeddingInput != nil`。
	// 审计抓到的真实漏洞：IsEmbeddingRequest 修好之后，Validate 自己又按旧判据
	// 算了一遍，于是老的失败面原样存在——chat 客户端带 `"embedding_input": 1`
	// 时，relay.go:419 的渠道筛选放行了，但请求在选渠前就被 relay.go:1195 的
	// Validate 以 "cannot specify both messages and input" 拒成 400。
	// 判据一分为二就是 bug 温床：任何"字段是否存在"的重复推导都会重新引入它。
	isEmbeddingRequest := r.IsEmbeddingRequest()
	isChatRequest := len(r.Messages) > 0

	if isEmbeddingRequest && isChatRequest {
		return errors.New("cannot specify both messages and input")
	}

	// 端点标记缺席时，messages 与 EmbeddingInput 同时出现是真正的"意图不明"
	// （内部构造 / 测试 / 调用方自己拼的请求），照旧报错——这是既有的程序错误信号，
	// 不该为了修 chat 夹带字段那个洞把它放松掉。
	//
	// 但**带端点标记的请求不适用**：标记已经明确说了这是 chat，那么残留的
	// EmbeddingInput 只可能是"客户端在 body 里夹带了一个字段"，不是意图冲突。
	// 这个区分很关键——chat 入站现在会在源头清掉这些字段
	// （inbound/openai/chat.go），这里是第二道防线；两道都不许把正常 chat 拒掉。
	if r.EmbeddingInput != nil && isChatRequest && r.RawAPIFormat == "" {
		return errors.New("cannot specify both messages and input")
	}

	if !isEmbeddingRequest && !isChatRequest && !r.IsPureResponsesCompactionTrigger() {
		return errors.New("either messages or input is required")
	}

	// 验证 embedding 请求
	if isEmbeddingRequest {
		if r.EmbeddingInput.Single == nil && len(r.EmbeddingInput.Multiple) == 0 && len(r.EmbeddingInput.Raw) == 0 {
			return errors.New("input cannot be empty")
		}
	}

	// 验证 chat 请求
	if isChatRequest && len(r.Messages) == 0 {
		return errors.New("messages are required")
	}

	if isChatRequest {
		r.fillMissingToolCallIDsFromToolMessages()
	}

	return nil
}

func (r *InternalLLMRequest) fillMissingToolCallIDsFromToolMessages() {
	for msgIndex := 0; msgIndex < len(r.Messages); msgIndex++ {
		msg := &r.Messages[msgIndex]
		if msg.Role != "assistant" || len(msg.ToolCalls) == 0 {
			continue
		}

		candidates := make([]string, 0, len(msg.ToolCalls))
		for nextIndex := msgIndex + 1; nextIndex < len(r.Messages); nextIndex++ {
			nextMsg := r.Messages[nextIndex]
			if nextMsg.Role != "tool" {
				break
			}
			if nextMsg.ToolCallID == nil || *nextMsg.ToolCallID == "" {
				continue
			}
			candidates = append(candidates, *nextMsg.ToolCallID)
		}

		if len(candidates) == 0 {
			continue
		}

		used := make(map[string]struct{})
		for _, toolCall := range msg.ToolCalls {
			if toolCall.ID == "" {
				continue
			}
			used[toolCall.ID] = struct{}{}
		}

		candidateIndex := 0
		for toolCallIndex := range msg.ToolCalls {
			if msg.ToolCalls[toolCallIndex].ID != "" {
				continue
			}

			for candidateIndex < len(candidates) {
				candidate := candidates[candidateIndex]
				candidateIndex++
				if _, exists := used[candidate]; exists {
					continue
				}
				msg.ToolCalls[toolCallIndex].ID = candidate
				used[candidate] = struct{}{}
				break
			}
		}
	}
}

// IsEmbeddingRequest returns true if this is an embedding request.
//
// 🔴 必须同时看「端点标记」和「字段」，不能只看字段。
//
// 事故面：入站 chat 适配器是把整个 body 直接 json.Unmarshal 进本结构体的
// （transformer/inbound/openai/chat.go:30-32），而 EmbeddingInput 的
// UnmarshalJSON 对任何非 null JSON 都照单全收（见下方 EmbeddingInput.UnmarshalJSON，
// 它把原始字节塞进 Raw，不校验形状）。于是任何 chat 客户端只要在 body 里多带一个
// 顶层 "embedding_input": <任意非 null>，就会让 EmbeddingInput != nil：
//
//	relay.go:419  IsEmbeddingRequest() && !IsEmbeddingChannelType → 所有 chat 渠道被跳过
//	model.go:364  isEmbeddingRequest && isChatRequest → "cannot specify both messages and input"
//
// 实测复现过：一条正常 chat 请求带上该字段后 IsEmbeddingRequest 与 IsChatRequest
// 同时为真，整条链路直接不可用。这不是理论风险，是客户端能单方面触发的拒绝服务。
//
// 端点标记由各入站适配器设置（embedding 入站置 APIFormatOpenAIEmbedding），
// 是比"字段是否存在"可靠得多的判据。字段仍要判，用于覆盖没有设标记的调用方。
func (r *InternalLLMRequest) IsEmbeddingRequest() bool {
	if r == nil {
		return false
	}
	if r.RawAPIFormat == APIFormatOpenAIEmbedding {
		return true
	}
	// 没设端点标记时（内部构造、测试、模型检测探针）才回落到字段判断。
	// 但若同时带着 messages，那一定是 chat——宁可让 chat 走通，也不要误判。
	if r.RawAPIFormat != "" {
		return false
	}
	return r.EmbeddingInput != nil && len(r.Messages) == 0
}

// IsChatRequest returns true if this is a chat completion request.
func (r *InternalLLMRequest) IsChatRequest() bool {
	return len(r.Messages) > 0
}

// IsPureResponsesCompactionTrigger reports the narrow pure-trigger contract:
// a Responses request whose input was exactly one legal compaction_trigger item
// and no ordinary message. The flag is derived once from the immutable inbound
// input; top-level instructions may still add a system message and must not
// erase the trigger identity. This one predicate is shared by model validation
// and the relay's empty-input check; callers must never fabricate a user message.
func (r *InternalLLMRequest) IsPureResponsesCompactionTrigger() bool {
	if r == nil || !r.ResponsesCompactionTriggerOnly {
		return false
	}
	if r.RawAPIFormat != APIFormatOpenAIResponse {
		return false
	}
	if r.EmbeddingInput != nil {
		return false
	}
	return true
}

// Routing must also protect triggers sent after ordinary history.
func (r *InternalLLMRequest) IsResponsesCompactionTrigger() bool {
	return r != nil && r.RawAPIFormat == APIFormatOpenAIResponse && r.EmbeddingInput == nil &&
		(r.ResponsesCompactionTriggerOnly || r.ResponsesCompactionTrigger)
}

func (r *InternalLLMRequest) ClearHelpFields() {
	for i, msg := range r.Messages {
		msg.ClearHelpFields()
		r.Messages[i] = msg
	}

	r.ExtraBody = nil
	r.Include = nil
	r.PreviousResponseID = nil
	r.ClientMetadata = nil
	r.AnthropicContextManagement = nil
	r.AnthropicThinking = nil
	r.AnthropicOutputConfig = nil
	r.AnthropicToolsPresent = false
	r.AnthropicExtraTopLevel = nil
	r.AnthropicKeyOrder = nil
	r.ResponsesKeyOrder = nil
	r.ResponsesInstructions = nil
	r.ResponsesInputRaw = nil
	r.ResponsesToolsRaw = nil
	r.ResponsesToolsPresent = false
	r.ResponsesToolChoiceRaw = nil
	r.ResponsesTextRaw = nil
}

func (r *InternalLLMRequest) IsImageGenerationRequest() bool {
	if r == nil {
		return false
	}
	if r.IsDirectImageModelRequest() || r.HasImageGenerationTool() {
		return true
	}
	for _, modality := range r.Modalities {
		if strings.EqualFold(strings.TrimSpace(modality), "image") {
			return true
		}
	}
	return false
}

func (r *InternalLLMRequest) IsDirectImageModelRequest() bool {
	return r != nil && isImageGenerationModelName(r.Model)
}

func (r *InternalLLMRequest) HasImageGenerationTool() bool {
	if r == nil {
		return false
	}
	for _, tool := range r.Tools {
		if tool.ImageGeneration != nil || strings.EqualFold(strings.TrimSpace(tool.Type), "image_generation") {
			return true
		}
	}
	return false
}

func isImageGenerationModelName(name string) bool {
	if metadata, ok := modelcatalog.Lookup(name); ok && metadata.ImageGeneration {
		return true
	}
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return false
	}
	return strings.Contains(name, "gpt-image") ||
		strings.Contains(name, "gpt-4o-image") ||
		strings.Contains(name, "chatgpt-image") ||
		strings.Contains(name, "image2") ||
		strings.Contains(name, "image-2") ||
		strings.HasPrefix(name, "dall-e") ||
		strings.Contains(name, "/dall-e") ||
		IsImagenModel(name) ||
		strings.HasPrefix(name, "flux-") ||
		strings.Contains(name, "/flux-") ||
		strings.HasPrefix(name, "flux.1-") ||
		strings.Contains(name, "/flux.1-") ||
		strings.Contains(name, "qwen-image") ||
		strings.Contains(name, "seedream") ||
		isGeminiImageGenerationModelName(name) ||
		isGrokImageGenerationModelName(name)
}

func isGeminiImageGenerationModelName(name string) bool {
	base := name[strings.LastIndex(name, "/")+1:]
	if base == "gemini-nano-banana-3" || base == "gemini-nano-banana-2.1" {
		return true
	}
	return strings.Contains(name, "gemini-") &&
		(strings.Contains(name, "-image") || strings.Contains(name, "image-generation"))
}

func isGrokImageGenerationModelName(name string) bool {
	return strings.Contains(name, "grok-imagine-image") ||
		strings.Contains(name, "grok-2-image")
}

// IsImagenModel reports whether the model name refers to a Google Imagen model
// (served via the Gemini :predict endpoint), as opposed to a Gemini image model
// (served via :generateContent). This is the single source of truth shared by
// the image-generation request detection here and the Gemini images bridge in
// the relay package, so Imagen vs Gemini-image routing stays consistent.
//
// It matches both the canonical hyphenated form (e.g. "imagen-4.0-generate-001",
// "models/imagen-3.0") and hyphen-less variants some routers expose (e.g.
// "imagen", "imagen4"). A leading path segment such as "models/" or a vendor
// prefix like "google/" is tolerated.
func IsImagenModel(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return false
	}
	// Strip a leading path/vendor prefix so "models/imagen-3.0" and
	// "google/imagen-4" are detected the same as a bare "imagen-4".
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
	}
	if strings.Contains(name, "imagen-") {
		return true
	}
	return strings.HasPrefix(name, "imagen")
}
