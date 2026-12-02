package modeltest

import (
	"encoding/json"
	"strings"

	"github.com/google/uuid"
	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/relay"
	transformermodel "github.com/zhizhishu/octopus/internal/transformer/model"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

func shouldApplyChannelCloak(cloak dbmodel.ChannelCloak) bool {
	return relay.ShouldApplyChannelCloak(cloak)
}

func modelTestUsesCodexFingerprint(channel *dbmodel.Channel, endpointName string) bool {
	if channel == nil || !shouldApplyChannelCloak(channel.Cloak) {
		return false
	}
	// A genuine codex outbound (OutboundTypeOpenAIResponse, type=1) ALWAYS gets the
	// X-Openai-Internal-Codex-Responses-Lite header injected by applyHeaderDefaults
	// regardless of the inbound test endpoint (the UI's "channel test" button defaults
	// to openai_chat, not openai_responses). The paired reasoning.context=all_turns
	// field must therefore be set on every endpoint too — otherwise the Lite header
	// is sent without its body-field pair and the upstream 400s with the same
	// `requires reasoning.context to be all_turns` the relay path used to 400 on.
	// The chat/custom-chat outbound types below only get the Lite header on the
	// openai_responses endpoint, so they keep the endpoint gate.
	if channel.Type == outbound.OutboundTypeOpenAIResponse {
		return true
	}
	endpoint, err := normalizeEndpoint(endpointName)
	if err != nil || endpoint.name != "openai_responses" {
		return false
	}
	switch channel.Type {
	case outbound.OutboundTypeOpenAIChat, outbound.OutboundTypeCustomOpenAIChat:
		return true
	default:
		return false
	}
}

// prepareCodexModelTestRequest 只补探针自己的 Codex 形状输入。检测侧留的是探针本来就有的
// 东西：会话种子（prompt_cache_key + window id + installation id）和它自己的
// instructions／四工具／tool_choice。include、store、fast mode、默认与归一后的思考强度、
// reasoning.context、parallel_tool_calls、history input、turn metadata 全部由共用准备
// （relay.PrepareProbeOutbound → applyResolvedModelOutboundShaping →
// relay.prepareCodexRequestShape）按生产口径补齐，这里不再有第二份（U3 step 4）。
func prepareCodexModelTestRequest(req *transformermodel.InternalLLMRequest, channelType outbound.OutboundType, fp resolvedFingerprint) {
	if req == nil {
		return
	}
	// 会话种子：一次探针就是一个固定会话，prompt_cache_key 与 window id 同源，installation
	// id 取渠道 profile（与 relay 转发路径是同一个设备）。turn metadata 不在本地拼——
	// 共用准备会给缺失项补上真 codex serde 键序的那一份。
	sessionID := ""
	if req.PromptCacheKey != nil {
		sessionID = strings.TrimSpace(*req.PromptCacheKey)
	}
	if sessionID == "" {
		sessionID = uuid.NewString()
		req.PromptCacheKey = &sessionID
	}
	if len(req.ClientMetadata) == 0 {
		metadata := map[string]any{
			"x-codex-installation-id": fp.CodexInstallationID(),
			"x-codex-window-id":       sessionID + ":0",
		}
		req.ClientMetadata, _ = json.Marshal(metadata)
	}
	if channelType != outbound.OutboundTypeOpenAIResponse {
		return
	}
	prepareCodexModelTestShape(req)
}

// prepareCodexModelTestShape 只落探针自己的 Responses 形状：自己的 instructions、精确
// 四个工具、tool_choice=auto。其余 codex body 整形同样归共用准备。
func prepareCodexModelTestShape(req *transformermodel.InternalLLMRequest) {
	if req == nil {
		return
	}
	// 探针的 instructions 走显式的顶层 ResponsesInstructions，而不是合成一条 system 消息：
	// 共用准备里的 codex 整形（relay.prepareCodexRequestShape）把「raw input 已是 codex
	// 形状 + Messages 里带 instruction」判成客户端自包含请求，会按真 CLI 口径把 Messages
	// 派生的 instructions/tools 抑制掉；探针的四个工具是顶层 req.Tools，不是派生量，不能
	// 被那条抑制连带清掉（U1 基线：cloaked codex 探针带自己的 instructions 与精确四个
	// 工具）。Responses 协议本来就允许把 instructions 显式放在顶层。
	if req.ResponsesInstructions == nil && !modelTestMessagesContainInstruction(req.Messages) {
		instructions := defaultCodexInstructions
		req.ResponsesInstructions = &instructions
	}
	if len(req.Tools) == 0 && len(req.ResponsesToolsRaw) == 0 {
		req.Tools = defaultCodexModelTestTools()
	}
	// tool_choice 还是探针自己的：真 codex CLI 会在顶层带它，而探针没有客户端可以继承。
	if req.ToolChoice == nil && len(req.ResponsesToolChoiceRaw) == 0 && len(req.Tools) > 0 {
		choice := "auto"
		req.ToolChoice = &transformermodel.ToolChoice{ToolChoice: &choice}
	}
}

func modelTestMessagesContainInstruction(messages []transformermodel.Message) bool {
	for _, msg := range messages {
		switch strings.TrimSpace(msg.Role) {
		case "system", "developer":
			return true
		}
	}
	return false
}

func defaultCodexModelTestTools() []transformermodel.Tool {
	return []transformermodel.Tool{
		codexModelTestTool("shell_command", "Runs a Powershell command (Windows) and returns its output.", `{"type":"object","additionalProperties":false,"properties":{"command":{"type":"string"}},"required":["command"]}`),
		codexModelTestTool("update_plan", "Updates the task plan.", `{"type":"object","additionalProperties":false,"properties":{"plan":{"type":"array","items":{"type":"object"}}},"required":["plan"]}`),
		codexModelTestTool("request_user_input", "Request user input and wait for the response.", `{"type":"object","additionalProperties":false,"properties":{"questions":{"type":"array","items":{"type":"object"}}},"required":["questions"]}`),
		codexModelTestTool("view_image", "View a local image from the filesystem.", `{"type":"object","additionalProperties":false,"properties":{"path":{"type":"string"}},"required":["path"]}`),
	}
}

func codexModelTestTool(name, description, parameters string) transformermodel.Tool {
	strict := false
	return transformermodel.Tool{
		Type: "function",
		Function: transformermodel.Function{
			Name:        name,
			Description: description,
			Parameters:  json.RawMessage(parameters),
			Strict:      &strict,
		},
	}
}
