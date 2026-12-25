package authropic

import (
	"encoding/json"
	"strings"

	anthropicModel "github.com/zhizhishu/moxia/internal/transformer/inbound/anthropic"
	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// convertToAnthropicRequest converts internal LLM request to Anthropic format
func convertToAnthropicRequest(req *model.InternalLLMRequest) *anthropicModel.MessageRequest {
	result := &anthropicModel.MessageRequest{
		Model:       model.NormalizeAnthropicModelAlias(req.Model),
		Temperature: req.Temperature,
		TopP:        req.TopP,
		TopK:        req.TopK,
		Stream:      req.Stream,
		MaxTokens:   resolveMaxTokens(req),
		System:      convertSystemPrompt(req),
	}

	if req.ServiceTier != nil {
		result.ServiceTier = *req.ServiceTier
	}
	if len(req.AnthropicContextManagement) > 0 {
		result.ContextManagement = append(json.RawMessage(nil), req.AnthropicContextManagement...)
	}
	if len(req.AnthropicExtraTopLevel) > 0 {
		extra := make(map[string]json.RawMessage, len(req.AnthropicExtraTopLevel))
		for key, value := range req.AnthropicExtraTopLevel {
			if len(value) > 0 {
				extra[key] = append(json.RawMessage(nil), value...)
			}
		}
		if len(extra) > 0 {
			result.Extra = extra
		}
	}
	// Rebuild the outbound member order from the real CLI's shape rather than replaying the
	// downstream client's order. A non-CLI client emits its own order (often alphabetical),
	// and replaying it leaks a non-CLI byte shape upstream. Members outside the canonical
	// list keep their encoded order and are appended by reorderTopLevelMembers, so no key is
	// ever dropped.
	result.KeyOrder = append([]string(nil), canonicalAnthropicRequestKeyOrder...)
	rawThinkingPreserved := false
	if thinking, ok := decodeAnthropicThinking(req.AnthropicThinking); ok {
		result.Thinking = thinking
		rawThinkingPreserved = true
	}
	if outputConfig, ok := decodeAnthropicOutputConfig(req.AnthropicOutputConfig); ok {
		result.OutputConfig = outputConfig
	}

	if req.Metadata != nil && req.Metadata["user_id"] != "" {
		result.Metadata = &anthropicModel.AnthropicMetadata{UserID: req.Metadata["user_id"]}
	}

	// Convert messages
	result.Messages = convertMessages(req)

	// Convert tools
	if len(req.Tools) > 0 {
		result.Tools = convertTools(req.Tools)
	} else if req.AnthropicToolsPresent || req.ToolsPresent {
		result.ForceEmptyTools = true
	}

	// Convert tool choice and parallel tool-use preference. This keeps Claude
	// agent/MCP calls faithful when requests arrive from OpenAI/Gemini formats.
	if toolChoice := convertToolChoice(req.ToolChoice, req.ParallelToolCalls, len(req.Tools) > 0); toolChoice != nil {
		result.ToolChoice = toolChoice
	}

	// Convert stop sequences
	if req.Stop != nil {
		result.StopSequences = convertStopSequences(req.Stop)
	}

	// Convert thinking/reasoning
	//
	// 🔴 "none"/"off" 是**关闭意图**，不是预算档位。
	//
	// 曾经这里只看 `!= ""`，于是 none/off 一路走到 getThinkingBudget，在
	// EffortBudget 表里查不到就落到 EffortBudgetDefault(32768)，再被 max_tokens
	// 夹到 maxTokens-1 —— 客户端明确说"别思考"，发出去的却是
	// {"type":"enabled","budget_tokens":<顶格>}，正好反了。实测确认过：
	// none/off/minimal 在 max_tokens=8192 下都产出 enabled+8191。
	//
	// 修法照参考项目的做法：关闭是一个**独立模式**，走专门的分支，不进预算换算。
	// 参考项目 disableThinking(): thinking.type = "disabled"（或型号声明的
	// disable_type），并删掉 output_config.effort——不能只把预算置 0，Anthropic
	// 没有"预算 0 的 enabled"这种合法请求。
	//
	// 注意 disabled 放在最前面：它优先级高于 adaptive，否则管理员开的
	// adaptive 会把客户端的"关"覆盖掉。
	//
	// 🔴 adaptive-only 模型（见 model.ClaudeEffortCapabilityFor）：thinking 的合法形态由
	// **出站模型**决定，不由客户端协议决定。opus-5-5 这类模型对 enabled+budget_tokens 与
	// disabled 一律 400（sub2api: "claude-opus-5-5 requires adaptive thinking; omit thinking
	// or use thinking.type=adaptive and output_config.effort"）。所以转换路径上：
	//   - 「关」在不能关的模型上降到最低可表达档：adaptive + effort low（-p 打印模式画像）；
	//     sonnet-5-5：伪装时同样 adaptive+omitted+low（真 CLI 从不发 between_tools）；
	//     cloak=never 仍可用 between_tools（API 合法、非 CLI 体）。
	//   - 「开」在不收手动预算的模型上走 adaptive + output_config.effort，
	//     effort 取客户端显式档位，否则由预算换算（model.ClaudeAdaptiveEffortFromBudget）。
	// 伪装形状 = -p 打印模式画像：{"type":"adaptive","display":"omitted"} + output_config.effort。
	thinkingCapability := model.ClaudeEffortCapabilityFor(req.Model)
	if !rawThinkingPreserved && model.IsEffortOff(req.ReasoningEffort) {
		switch {
		case thinkingCapability.DisableAsBetweenTools && req.TransformOptions.SuppressClaudeIdentity:
			// cloak=never: API "off" form for sonnet-5-5; real CLI never sends this.
			result.Thinking = &anthropicModel.Thinking{Type: anthropicModel.ThinkingTypeBetweenTools}
			setAnthropicOutputEffort(result, anthropicModel.EffortLow)
		case thinkingCapability.DisableAsBetweenTools, thinkingCapability.NoDisable:
			result.Thinking = claudeAdaptiveThinking(req)
			setAnthropicOutputEffort(result, anthropicModel.EffortLow)
		default:
			result.Thinking = &anthropicModel.Thinking{Type: anthropicModel.ThinkingTypeDisabled}
			// 只清 effort；format（结构化输出）和 Extra（未识别的原始字段）不是
			// 思考意图的一部分，不能替客户端丢掉。全空时才整个摘掉 output_config。
			if result.OutputConfig != nil {
				result.OutputConfig.Effort = ""
				if len(result.OutputConfig.Format) == 0 && len(result.OutputConfig.Extra) == 0 {
					result.OutputConfig = nil
				}
			}
		}
	} else if !rawThinkingPreserved && !req.AdaptiveThinking && thinkingCapability.NoManual &&
		(req.ReasoningEffort != "" || (req.ReasoningBudget != nil && *req.ReasoningBudget > 0)) {
		// 转换路径 + 不收手动预算的模型：enabled+budget_tokens 必 400，改发 adaptive。
		// 显式档位优先（minimal 视作 low），认不出档位时才用预算换算；都没有就只发
		// adaptive（模型按自身默认 effort 跑），不拿一个非法 effort 去撞 400。
		result.Thinking = claudeAdaptiveThinking(req)
		effort := anthropicOutputEffort(req.ReasoningEffort)
		if model.CanonicalEffort(req.ReasoningEffort) == "minimal" {
			effort = anthropicModel.EffortLow
		}
		if effort != "" {
			effort = model.ClampClaudeEffort(req.Model, effort)
		} else if req.ReasoningBudget != nil {
			effort = model.ClaudeAdaptiveEffortFromBudget(req.Model, *req.ReasoningBudget)
		}
		if effort != "" {
			setAnthropicOutputEffort(result, effort)
		}
	} else if !rawThinkingPreserved && req.ReasoningEffort != "" {
		if req.AdaptiveThinking {
			result.Thinking = claudeAdaptiveThinking(req)
			if result.OutputConfig == nil {
				// 🔴 effort 必须过 anthropicOutputEffort 归一化，不能原样写。
				// 这个字段在 Anthropic 侧是**枚举**，收到不认识的值整条请求 400，
				// 而报错来自上游 —— 排查时看着像上游抽风，其实是我们的锅。
				// 原来这里直接写 req.ReasoningEffort：`LOW`/`X-HIGH` 这种语义
				// 完全合法只是拼法不同的值会被枚举挡掉，`ultra`/`turbo` 这种
				// 自造词更是必 400。归一化后不认识的值返回空，宁可不发 effort
				// （adaptive 仍然成立），也不拿用户的请求去撞 400。
				if effort := anthropicOutputEffort(req.ReasoningEffort); effort != "" {
					result.OutputConfig = &anthropicModel.OutputConfig{Effort: effort}
				}
			}
		} else if budget := getThinkingBudget(req.ReasoningEffort, req.ReasoningBudget, result.MaxTokens); budget != nil {
			// budget 为 nil 表示这条请求装不下合法的思考预算（max_tokens 太小），
			// 此时**整个 thinking 都不发**。只把 budget_tokens 置空会发出
			// {"type":"enabled"} —— 「开了思考但没给预算」同样是非法请求，
			// 等于把一个 400 换成另一个 400。
			result.Thinking = &anthropicModel.Thinking{
				Type:         anthropicModel.ThinkingTypeEnabled,
				BudgetTokens: budget,
			}
		}
	}

	// Native /v1/messages from a caller positively known NOT to be a Claude Code CLI: a raw
	// {"type":"enabled","budget_tokens":N} is a guaranteed 400 on an adaptive-only model, so
	// rewrite it to adaptive + output_config.effort (budget -> effort, the client's own effort
	// wins if it sent one). A CLI-shaped caller (or any caller the relay did not classify,
	// e.g. model tests) is never touched: ClaudeNonCLICaller is false for them, so the body
	// stays byte-identical to what the CLI sent. Raw disabled is handled in TransformRequest
	// (rewriteNativeDisabledForNoDisableModel) because the official-base drop lives there.
	if rawThinkingPreserved && req.TransformOptions.ClaudeNonCLICaller && thinkingCapability.NoManual &&
		result.Thinking != nil && result.Thinking.Type == anthropicModel.ThinkingTypeEnabled {
		budget := result.Thinking.BudgetTokens
		result.Thinking = claudeAdaptiveThinking(req)
		if (result.OutputConfig == nil || result.OutputConfig.Effort == "") && budget != nil {
			if effort := model.ClaudeAdaptiveEffortFromBudget(req.Model, *budget); effort != "" {
				setAnthropicOutputEffort(result, effort)
			}
		}
	}

	// Cross-protocol structured output: when an OpenAI client requested
	// json_schema structured output and there is no native Anthropic
	// output_config to honor (Claude Code's own output_config always wins and is
	// never overwritten), map the schema onto Anthropic's output_config.format so
	// the structured-output intent survives the OpenAI -> Anthropic hop.
	//
	// effort and format live on the SAME object and are allowed to coexist, so
	// this must merge rather than test for nil: the adaptive branch above may
	// already have created OutputConfig to carry effort, and the old `== nil`
	// guard then threw the format away — structured output silently stopped
	// working for any client that asked for both.
	if format, ok := anthropicOutputFormatFromResponseFormat(req.ResponseFormat); ok {
		if result.OutputConfig == nil {
			result.OutputConfig = &anthropicModel.OutputConfig{Format: format}
		} else if len(result.OutputConfig.Format) == 0 {
			result.OutputConfig.Format = format
		}
	}

	if req.TransformOptions.AnthropicAutoCacheControl {
		applyAutomaticCacheControl(result)
	}

	// context_management we injected ourselves (clear_thinking_20251015) is only legal while
	// thinking is enabled or adaptive; Anthropic answers 400 "`clear_thinking_20251015`
	// strategy requires `thinking` to be enabled or adaptive" otherwise. Copy CLIProxyAPI
	// injectClaudeCodeContextManagement: drop our own copy when the final thinking is off.
	if req.TransformOptions.ClaudeContextManagementInjected &&
		(result.Thinking == nil || !model.ClaudeThinkingAcceptsClearThinking(string(result.Thinking.Type))) {
		result.ContextManagement = nil
	}

	// When thinking is enabled, Anthropic rejects custom temperature / top_p with
	// 400 "temperature cannot be specified when thinking is enabled".
	// between_tools (sonnet-5-5's "off") is included: that model rejects any non-default
	// temperature / top_p regardless of thinking mode (sub2api validateClaude55Request,
	// new-api strictSampling), so keeping them only trades one 400 for another.
	if result.Thinking != nil && (result.Thinking.Type == "enabled" || result.Thinking.Type == "adaptive" ||
		result.Thinking.Type == anthropicModel.ThinkingTypeBetweenTools) {
		result.Temperature = nil
		result.TopP = nil
	}

	return result
}

// rewriteNativeDisabledForNoDisableModel turns a native raw {"type":"disabled"} into the
// model's own "off" spelling on a model that cannot turn thinking off (opus-5-5, fable-5,
// mythos-5, sonnet-5-5 ...). Upstreams answer 400 for disabled there.
//
// Cloaked (-p print-mode profile): adaptive + display omitted + effort low — what real
// Claude Code 2.1.316 sends for think-off on those models (never between_tools).
// cloak=never + sonnet-5-5: between_tools + effort low (API form; not a CLI body).
//
// Scope, all required:
//   - the thinking object is the caller's raw native one (conversion paths already pick the
//     per-model form in convertToAnthropicRequest; this never sees those);
//   - the relay positively marked the caller non-CLI (TransformOptions.ClaudeNonCLICaller):
//     a CLI-shaped or unclassified caller (model tests included) stays byte-identical;
//   - non-official base: the caller (TransformRequest) only reaches here when the official
//     api.anthropic.com drop-disabled rule did not apply, so that behaviour is unchanged.
//
// Effort low overrides any effort the caller paired with disabled ("off" must not become
// "adaptive at high"); low is CLI-producible (--effort low) and satisfies sonnet-5-5's
// "high or below when off" limit. temperature / top_p are dropped: adaptive and
// between_tools both reject non-default sampling on these models (sub2api
// validateClaude55Request / new-api strictSampling).
func rewriteNativeDisabledForNoDisableModel(request *model.InternalLLMRequest, result *anthropicModel.MessageRequest) {
	if request == nil || result == nil || result.Thinking == nil ||
		result.Thinking.Type != anthropicModel.ThinkingTypeDisabled ||
		!request.TransformOptions.ClaudeNonCLICaller || !rawJSONPresent(request.AnthropicThinking) {
		return
	}
	capability := model.ClaudeEffortCapabilityFor(request.Model)
	switch {
	case capability.DisableAsBetweenTools && request.TransformOptions.SuppressClaudeIdentity:
		result.Thinking = &anthropicModel.Thinking{Type: anthropicModel.ThinkingTypeBetweenTools}
	case capability.DisableAsBetweenTools, capability.NoDisable:
		result.Thinking = claudeAdaptiveThinking(request)
	default:
		return
	}
	setAnthropicOutputEffort(result, anthropicModel.EffortLow)
	result.Temperature = nil
	result.TopP = nil
}

// setAnthropicOutputEffort sets output_config.effort, creating output_config when absent and
// otherwise merging into it (format / unknown members a client sent are kept).
func setAnthropicOutputEffort(result *anthropicModel.MessageRequest, effort string) {
	if result.OutputConfig == nil {
		result.OutputConfig = &anthropicModel.OutputConfig{Effort: effort}
		return
	}
	result.OutputConfig.Effort = effort
}

// claudeAdaptiveThinking is the adaptive thinking object the outbound synthesizes.
// Cloaked channels use the "-p print-mode profile": {"type":"adaptive","display":"omitted"}
// — byte-identical to Claude Code 2.1.281 golden captures and 2.1.316 -p text/json
// (see relay/claude_adaptive_display.md). That profile does NOT send
// thinking-display-updates / redact-thinking betas, so "updates" must never be
// synthesized here (rule: never emit a display value without its matching beta).
// cloak=never keeps plain {"type":"adaptive"} — no CLI body members.
func claudeAdaptiveThinking(req *model.InternalLLMRequest) *anthropicModel.Thinking {
	t := &anthropicModel.Thinking{Type: anthropicModel.ThinkingTypeAdaptive}
	if req != nil && !req.TransformOptions.SuppressClaudeIdentity {
		t.Display = "omitted"
	}
	return t
}

// anthropicOutputFormatFromResponseFormat converts an OpenAI-style json_schema
// anthropicOutputEffort 把任意写法的思考档位压成 Anthropic `output_config.effort`
// 认的枚举值；不认识的值返回空字符串（调用方据此"不发这个字段"）。
//
// 【为什么要归一化，而不是原样透传】这个字段在 Anthropic 侧是枚举，
// 收到不认识的值整条请求 400。而客户端侧的写法五花八门：
//   - 大小写：`LOW` / `High`
//   - 分隔符别名：`x-high` / `x_high` / `extra-high`（语义都是 xhigh）
//   - 带空白：`" high "`
//   - 纯自造：`ultra` / `turbo` / `highish`
//
// 前三种是**合法的意图、只是拼法不同**，必须收下并规范化；第四种必须挡掉 ——
// 原样发出去等于拿用户的请求去撞一个必然的 400，而且报错来自上游，
// 排查时看不出是我们的问题。
//
// 复用 transformer/model 的 CanonicalEffort：它已经处理了大小写、分隔符剥离和
// 同义别名折叠（`x-high`/`extra-high` => `xhigh`），与 codex 那条归一化路径
// 是同一套规则，避免两处对"同一个词"给出不同理解。
//
// 返回值域严格取自 OutputConfig.Effort 的枚举：low / medium / high / max，
// 外加 xhigh —— Claude CLI 2.1.28x 之后认这个更细的强档（见
// model.SettingKeyClaudeCLIReasoningEffort 的校验注释）。
func anthropicOutputEffort(raw string) string {
	switch model.CanonicalEffort(raw) {
	case "low":
		return "low"
	case "medium":
		return "medium"
	case "high":
		return "high"
	case "xhigh":
		return "xhigh"
	case "max":
		return "max"
	default:
		// 含空串、`auto`、`off`（off 由 IsEffortOff 那一支单独处理，走 disabled）、
		// 以及一切不认识的写法。不发 effort 比发一个非法值安全。
		return ""
	}
}

// response_format into the Anthropic output_config.format shape
// ({"type":"json_schema","name":...,"schema":...}). It returns ok=false for nil,
// non-json_schema, or empty/unparseable schemas so the caller leaves
// output_config untouched. The internal ResponseFormat.JSONSchema arrives in two
// shapes: the OpenAI Chat wrapper {"name","schema","strict"} and the OpenAI
// Responses bare schema object; both are normalized here.
func anthropicOutputFormatFromResponseFormat(rf *model.ResponseFormat) (json.RawMessage, bool) {
	if rf == nil || rf.Type != "json_schema" || !rawJSONPresent(rf.JSONSchema) {
		return nil, false
	}

	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(rf.JSONSchema, &decoded); err != nil || decoded == nil {
		return nil, false
	}

	format := map[string]json.RawMessage{
		"type": json.RawMessage(`"json_schema"`),
	}

	// Chat-style wrapper carries the actual schema under "schema" alongside an
	// optional "name". Responses-style payloads are the bare schema object.
	if schema, ok := decoded["schema"]; ok && rawJSONPresent(schema) {
		format["schema"] = append(json.RawMessage(nil), schema...)
		if name, ok := decoded["name"]; ok && rawJSONPresent(name) {
			format["name"] = append(json.RawMessage(nil), name...)
		}
	} else {
		format["schema"] = append(json.RawMessage(nil), rf.JSONSchema...)
	}

	raw, err := anthropicModel.EncodeJSONNoHTMLEscape(format)
	if err != nil {
		return nil, false
	}
	return raw, true
}

func decodeAnthropicThinking(raw json.RawMessage) (*anthropicModel.Thinking, bool) {
	if !rawJSONPresent(raw) {
		return nil, false
	}
	var thinking anthropicModel.Thinking
	if err := json.Unmarshal(raw, &thinking); err != nil || strings.TrimSpace(thinking.Type) == "" {
		return nil, false
	}
	return &thinking, true
}

func decodeAnthropicOutputConfig(raw json.RawMessage) (*anthropicModel.OutputConfig, bool) {
	if !rawJSONPresent(raw) {
		return nil, false
	}
	var outputConfig anthropicModel.OutputConfig
	if err := json.Unmarshal(raw, &outputConfig); err != nil {
		return nil, false
	}
	return &outputConfig, true
}

func rawJSONPresent(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed != "" && trimmed != "null"
}

func convertToolChoice(tc *model.ToolChoice, parallelToolCalls *bool, hasTools bool) *anthropicModel.ToolChoice {
	var result *anthropicModel.ToolChoice
	if tc != nil {
		if tc.ToolChoice != nil {
			switch strings.ToLower(*tc.ToolChoice) {
			case "auto":
				result = &anthropicModel.ToolChoice{Type: "auto"}
			case "none":
				result = &anthropicModel.ToolChoice{Type: "none"}
			case "required", "any":
				result = &anthropicModel.ToolChoice{Type: "any"}
			}
		} else if tc.NamedToolChoice != nil {
			toolType := strings.ToLower(tc.NamedToolChoice.Type)
			name := strings.TrimSpace(tc.NamedToolChoice.Function.Name)
			if name != "" && (toolType == "" || toolType == "function" || toolType == "tool") {
				result = &anthropicModel.ToolChoice{
					Type: "tool",
					Name: &name,
				}
			}
		}
	}

	if parallelToolCalls != nil && (result != nil || hasTools) {
		if result == nil {
			result = &anthropicModel.ToolChoice{Type: "auto"}
		}
		disable := !*parallelToolCalls
		result.DisableParallelToolUse = &disable
	}

	return result
}

func resolveMaxTokens(req *model.InternalLLMRequest) int64 {
	var maxtoken int64 = 1
	switch {
	case req.MaxTokens != nil:
		maxtoken = *req.MaxTokens
	case req.MaxCompletionTokens != nil:
		maxtoken = *req.MaxCompletionTokens
	default:
		maxtoken = 8192
	}
	if maxtoken < 1 {
		maxtoken = 1
	}
	return maxtoken
}
