package authropic

import (
	"encoding/json"
	"strings"

	"github.com/samber/lo"

	anthropicModel "github.com/zhizhishu/octopus/internal/transformer/inbound/anthropic"
	"github.com/zhizhishu/octopus/internal/transformer/model"
)

const claudeBillingHeaderPrefix = "x-anthropic-billing-header:"

// Named Claude CLI fingerprint constants observed on a genuine claude-cli request.
// ClaudeCLIVersion is the SINGLE source of the client version: internal/model declares
// DefaultClaudeCLIVersion = authropic.ClaudeCLIVersion and builds the CLI user-agent from
// it (this package is the source; internal/model already depends on it transitively, so
// the reference introduces no import cycle). relay's TestClaudeFingerprintVersionConsistency
// additionally pins the billing cc_version ↔ user-agent pair.
const (
	ClaudeCLIVersion       = "2.1.301"
	ClaudeCLIVersionSuffix = "e44" // captured build suffix of a real claude-cli billing cc_version (2.1.301.e44)
)

// claudeBillingHeaderText returns the Claude CLI billing-header system block.
// Real Claude Code requests carry this as the first system text block; upstream
// relays (e.g. the relay) use it to recognise a genuine Claude CLI client, so
// omitting it gets the request risk-rejected (429/503 before the business layer).
func claudeBillingHeaderText() string {
	return claudeBillingHeaderPrefix +
		" cc_version=" + ClaudeCLIVersion + "." + ClaudeCLIVersionSuffix +
		"; cc_entrypoint=sdk-cli;"
}

// claudeAgentIdentityText is the Claude Code agent-identity system block. Real
// Claude Code sends it as the second system block (after the billing header).
// Upstream relays (e.g. the relay) route by it: a request whose system carries the
// billing header but NOT this genuine agent identity is risk-rejected (429/503)
// before the business layer, so non-CLI clients get it injected to reach the
// serving pool while real CLI requests pass through unchanged.
const claudeAgentIdentityText = "You are a Claude agent, built on Anthropic's Claude Agent SDK."

func systemPromptHasClaudeAgentIdentity(parts []anthropicModel.SystemPromptPart) bool {
	for _, p := range parts {
		if strings.Contains(p.Text, "built on Anthropic's Claude Agent SDK") {
			return true
		}
	}
	return false
}

// requestKeepsMidConversationSystem reports whether the client asked for the
// mid-conversation-system beta (claude CLI 2.1.28x sends
// "mid-conversation-system-2026-04-07" and then places a role:system message
// INSIDE messages, after the user turn — packet-verified 2026-09-24: golden
// messages = [user, system(env)] with a 3-block top-level system array). Only
// then does the outbound keep such messages in place; without the beta the
// historical hoist-into-system-array behavior is kept (safe for chat clients
// whose interleaved system messages Anthropic would otherwise reject).
func requestKeepsMidConversationSystem(req *model.InternalLLMRequest) bool {
	for _, beta := range req.TransformOptions.AnthropicBetas {
		if strings.HasPrefix(strings.TrimSpace(beta), "mid-conversation-system") {
			return true
		}
	}
	return false
}

func convertSystemPrompt(req *model.InternalLLMRequest) *anthropicModel.SystemPrompt {
	keepMid := requestKeepsMidConversationSystem(req)
	var systemMessages []model.Message
	for _, msg := range req.Messages {
		if msg.Role != "system" {
			if keepMid {
				// With the mid-conversation beta only the LEADING system run belongs
				// to the top-level array; anything after the first non-system message
				// stays in messages (see convertMessages).
				break
			}
			continue
		}
		systemMessages = append(systemMessages, msg)
	}

	parts := make([]anthropicModel.SystemPromptPart, 0, len(systemMessages)+1)
	for _, msg := range systemMessages {
		parts = append(parts, anthropicModel.SystemPromptPart{
			Type:         "text",
			Text:         lo.FromPtr(msg.Content.Content),
			CacheControl: convertCacheControl(msg.CacheControl),
		})
	}

	// Cloak disabled (channel cloak mode "never"): do not synthesize the Claude CLI
	// billing-header / agent-identity blocks. Pass the client's own system blocks
	// through untouched so non-the relay Anthropic-compatible upstreams (e.g. domestic
	// GLM/DeepSeek anthropic endpoints) never receive injected Claude identity. A
	// genuine Claude CLI client's own billing/identity blocks (sent as system messages)
	// still flow through here; only octopus's synthetic injection is skipped.
	if req.TransformOptions.SuppressClaudeIdentity {
		if len(parts) == 0 {
			return nil
		}
		return &anthropicModel.SystemPrompt{MultiplePrompts: parts}
	}

	// Prepend the Claude CLI billing-header system block when the client did not
	// already send one (genuine Claude CLI puts it as the first system block, so
	// real CLI requests pass through unchanged; non-CLI clients get it injected).
	if len(parts) == 0 || !strings.HasPrefix(strings.TrimSpace(parts[0].Text), claudeBillingHeaderPrefix) {
		parts = append([]anthropicModel.SystemPromptPart{{
			Type: "text",
			Text: claudeBillingHeaderText(),
		}}, parts...)
	}

	// Ensure the genuine Claude Code agent-identity block as well. Keep it right after
	// the billing header (the order real Claude Code uses); inject only when missing
	// so authentic CLI requests are untouched.
	if !systemPromptHasClaudeAgentIdentity(parts) {
		identity := anthropicModel.SystemPromptPart{Type: "text", Text: claudeAgentIdentityText}
		if len(parts) > 0 {
			parts = append([]anthropicModel.SystemPromptPart{parts[0], identity}, parts[1:]...)
		} else {
			parts = append(parts, identity)
		}
	}

	return &anthropicModel.SystemPrompt{
		MultiplePrompts: parts,
	}
}

// filterOutResponsesCustomTools removes OpenAI Responses custom (freeform) tool
// calls — and the tool_result messages paired to them — from the history before
// it is encoded for a Claude upstream. Anthropic has no freeform-tool concept:
// tool_use.input must be a JSON object, so a custom tool's freeform payload
// cannot be represented. Rather than send Claude a tool_use with an empty "{}"
// input (which makes the model "forget" the call and can desync tool_use /
// tool_result pairing into a 400), the custom call and its result are dropped
// together. Standard function tool calls are untouched. Mirrors axonhub's
// FilterOutResponseCustomToolMessages.
func filterOutResponsesCustomTools(messages []model.Message) []model.Message {
	// Pass 1: collect every custom tool call id up front. Collecting before we
	// filter means a tool_result that appears BEFORE its custom tool call
	// (out-of-order / dirty history) is still recognized as an orphan and dropped,
	// instead of being encoded for Claude without a matching tool_use (which the
	// API rejects with a 400). A single forward pass could not see the later call.
	//
	// Non-empty ids go into `removed` for precise pairing. An id-less custom call is
	// tracked separately (hasIDlessCustom): Pass 2 strips EVERY custom tool_use,
	// including id-less ones, so an id-less custom call would otherwise leave its
	// id-less tool_result behind as an orphan → Claude 400. Blanket-dropping id-less
	// tool_results in that case is safe because a legitimate function tool_result
	// always carries a concrete id (both the OpenAI and internal models assign one);
	// an id-less tool_result can only be the paired result of an id-less custom call.
	// (axonhub matches by concrete id only and thus leaves this orphan; oct does not.)
	removed := make(map[string]struct{})
	hasIDlessCustom := false
	for _, msg := range messages {
		for _, tc := range msg.ToolCalls {
			if tc.Type == model.ToolCallTypeCustom {
				if tc.ID != "" {
					removed[tc.ID] = struct{}{}
				} else {
					hasIDlessCustom = true
				}
			}
		}
	}
	if len(removed) == 0 && !hasIDlessCustom {
		return messages
	}

	// Pass 2: drop the custom tool calls and their paired tool_results.
	filtered := make([]model.Message, 0, len(messages))
	for _, msg := range messages {
		if msg.Role == "tool" && msg.ToolCallID != nil {
			id := *msg.ToolCallID
			if id != "" {
				if _, ok := removed[id]; ok {
					continue
				}
			} else if hasIDlessCustom {
				// Orphan-avoidance for the id-less custom call stripped below.
				continue
			}
		}

		if len(msg.ToolCalls) == 0 {
			filtered = append(filtered, msg)
			continue
		}

		kept := make([]model.ToolCall, 0, len(msg.ToolCalls))
		for _, tc := range msg.ToolCalls {
			if tc.Type == model.ToolCallTypeCustom {
				continue
			}
			kept = append(kept, tc)
		}

		cloned := msg
		cloned.ToolCalls = kept
		// Drop an assistant turn that carried nothing but the stripped custom
		// tool call, so we don't encode an empty message.
		if isEmptyAfterCustomToolFilter(cloned) {
			continue
		}
		filtered = append(filtered, cloned)
	}

	return filtered
}

func isEmptyAfterCustomToolFilter(msg model.Message) bool {
	if len(msg.ToolCalls) > 0 {
		return false
	}
	if msg.Content.Content != nil && *msg.Content.Content != "" {
		return false
	}
	if len(msg.Content.MultipleContent) > 0 {
		return false
	}
	if msg.Refusal != "" || msg.ToolCallID != nil || msg.FunctionCall != nil ||
		msg.ReasoningContent != nil || msg.Reasoning != nil || msg.ReasoningSignature != nil ||
		msg.Audio != nil || len(msg.Images) > 0 {
		return false
	}
	return true
}

func convertMessages(req *model.InternalLLMRequest) []anthropicModel.MessageParam {
	filteredMessages := filterOutResponsesCustomTools(req.Messages)
	messages := make([]anthropicModel.MessageParam, 0, len(filteredMessages))
	processedIndexes := make(map[int]bool)
	keepMid := requestKeepsMidConversationSystem(req)
	seenNonSystem := false

	for _, msg := range filteredMessages {
		if msg.Role == "system" {
			// The leading system run is hoisted into the top-level system array by
			// convertSystemPrompt. A system message AFTER the first non-system message
			// is a mid-conversation system message: with the mid-conversation-system
			// beta (genuine claude CLI shape) it must stay in messages at its original
			// position — hoisting it rewrites the message list AND grows the system
			// array, both visible shape deltas vs a real CLI request.
			if !keepMid || !seenNonSystem {
				continue
			}
		} else {
			seenNonSystem = true
		}

		converted := convertSingleMessage(msg, filteredMessages, processedIndexes)
		// Re-emit a per-message output_config the client attached (claude CLI
		// 2.1.28x per-turn effort on mid-conversation system messages).
		if len(msg.AnthropicMessageOutputConfig) > 0 {
			for i := range converted {
				converted[i].OutputConfig = append(json.RawMessage(nil), msg.AnthropicMessageOutputConfig...)
			}
		}
		for _, convertedMsg := range converted {
			// Anthropic API 要求消息角色必须交替出现（user/assistant/user/assistant）。
			// 当 OpenAI 格式的多个连续 tool 消息被各自转换为独立的 user 消息时，
			// 会产生连续的同角色消息，需要合并以避免 "Improperly formed request" 错误。
			// 同协议调用方(Anthropic -> Anthropic)不合并: 它自己发的边界就是它要的边界, 合并会改它的
			// 字节。合并只服务跨协议场景(见上面注释)。
			if n := len(messages); n > 0 && messages[n-1].Role == convertedMsg.Role && !req.TransformOptions.FromAnthropicInbound {
				last := &messages[n-1]
				mergedBlocks := append(contentToBlocks(last.Content), contentToBlocks(convertedMsg.Content)...)
				if convertedMsg.Role == "assistant" {
					mergedBlocks = reorderAssistantBlocks(mergedBlocks)
				}
				last.Content = anthropicModel.MessageContent{MultipleContent: mergedBlocks}
			} else {
				messages = append(messages, convertedMsg)
			}
		}
	}

	return messages
}

// contentToBlocks 将 MessageContent 统一展开为 MessageContentBlock 切片。
func contentToBlocks(c anthropicModel.MessageContent) []anthropicModel.MessageContentBlock {
	if len(c.MultipleContent) > 0 {
		// 返回副本，避免后续 append 污染原 slice
		return append([]anthropicModel.MessageContentBlock(nil), c.MultipleContent...)
	}
	if c.Content != nil && *c.Content != "" {
		return []anthropicModel.MessageContentBlock{{Type: "text", Text: c.Content}}
	}
	return nil
}

// anthropicAssistantBlockRank groups an assistant content block into the ordering
// class Anthropic requires: thinking / redacted_thinking must lead, plain content
// (text, image, ...) follows, and every tool_use must trail. Anthropic rejects an
// assistant message whose content array puts text after tool_use with
// "assistant message N contains text after tool_use".
func anthropicAssistantBlockRank(block anthropicModel.MessageContentBlock) int {
	switch block.Type {
	case "thinking", "redacted_thinking":
		return 0
	case "tool_use", "server_tool_use":
		return 2
	default:
		return 1
	}
}

// reorderAssistantBlocks restores the Anthropic-required block order for a merged
// assistant message while keeping each class internally stable.
//
// Merging is what makes this necessary: the Responses inbound splits one upstream
// turn into several assistant messages (a function_call item and a message item
// each become their own message), and convertMessages concatenates consecutive
// same-role messages to satisfy Anthropic's role-alternation rule. Concatenating
// [text, tool_use] with [text] yields [text, tool_use, text], which Anthropic
// rejects. Mirrors the reordering CLIProxyAPI applies for the same upstream
// constraint (antigravity_claude_request.go: thinking first, content next,
// function calls last).
func reorderAssistantBlocks(blocks []anthropicModel.MessageContentBlock) []anthropicModel.MessageContentBlock {
	if len(blocks) < 2 {
		return blocks
	}

	needsReorder := false
	previousRank := anthropicAssistantBlockRank(blocks[0])
	for _, block := range blocks[1:] {
		rank := anthropicAssistantBlockRank(block)
		if rank < previousRank {
			needsReorder = true
			break
		}
		previousRank = rank
	}
	if !needsReorder {
		return blocks
	}

	reordered := make([]anthropicModel.MessageContentBlock, 0, len(blocks))
	for targetRank := 0; targetRank <= 2; targetRank++ {
		for _, block := range blocks {
			if anthropicAssistantBlockRank(block) == targetRank {
				reordered = append(reordered, block)
			}
		}
	}
	return reordered
}

func convertSingleMessage(msg model.Message, allMessages []model.Message, processedIndexes map[int]bool) []anthropicModel.MessageParam {
	switch msg.Role {
	case "tool":
		return convertToolMessage(msg, allMessages, processedIndexes)
	case "user":
		if msg.MessageIndex != nil && processedIndexes[*msg.MessageIndex] {
			return nil
		}
		return convertUserMessage(msg)
	case "assistant":
		return convertAssistantMessage(msg)
	case "system":
		// Mid-conversation system message (genuine claude CLI with the
		// mid-conversation-system beta sends role:system inside messages).
		// Emitted in place with its own cache_control; only reached when
		// convertMessages decided to keep it.
		return []anthropicModel.MessageParam{{Role: "system", Content: buildMessageContent(msg)}}
	default:
		return nil
	}
}

func convertToolMessage(msg model.Message, allMessages []model.Message, processedIndexes map[int]bool) []anthropicModel.MessageParam {
	if msg.MessageIndex == nil {
		return []anthropicModel.MessageParam{{
			Role: "user",
			Content: anthropicModel.MessageContent{
				MultipleContent: []anthropicModel.MessageContentBlock{convertToolResultBlock(msg)},
			},
		}}
	}

	if processedIndexes[*msg.MessageIndex] {
		return nil
	}

	var toolMsgs []model.Message
	for _, m := range allMessages {
		if m.Role == "tool" && m.MessageIndex != nil && *m.MessageIndex == *msg.MessageIndex {
			toolMsgs = append(toolMsgs, m)
		}
	}

	if len(toolMsgs) == 0 {
		return nil
	}

	contentBlocks := make([]anthropicModel.MessageContentBlock, 0, len(toolMsgs))
	for _, tm := range toolMsgs {
		contentBlocks = append(contentBlocks, convertToolResultBlock(tm))
	}

	// Merge the associated user message content (if any) into the same Anthropic user message.
	// In Anthropic Messages, tool_result blocks live inside a user message's content array.
	// Our internal format represents tool results as separate "tool" role messages, but the
	// original Anthropic request may also include additional user content alongside tool_result.
	if userMsg := findUserMessageByIndex(allMessages, *msg.MessageIndex); userMsg != nil {
		userContent := buildMessageContent(*userMsg)
		contentBlocks = append(contentBlocks, contentToBlocks(userContent)...)
	}

	processedIndexes[*msg.MessageIndex] = true

	return []anthropicModel.MessageParam{{
		Role:    "user",
		Content: anthropicModel.MessageContent{MultipleContent: contentBlocks},
	}}
}

func findUserMessageByIndex(allMessages []model.Message, messageIndex int) *model.Message {
	for i := range allMessages {
		m := &allMessages[i]
		if m.Role == "user" && m.MessageIndex != nil && *m.MessageIndex == messageIndex {
			return m
		}
	}
	return nil
}
