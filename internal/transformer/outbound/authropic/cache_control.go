package authropic

import (
	"strings"

	anthropicModel "github.com/zhizhishu/moxia/internal/transformer/inbound/anthropic"
)

const (
	anthropicAutoCacheControlMinChars      = 4096
	anthropicAutoCacheControlHaikuMinChars = 8192
)

func applyAutomaticCacheControl(req *anthropicModel.MessageRequest) {
	if req == nil || countCacheControls(req) > 0 {
		return
	}

	minChars := autoCacheControlMinChars(req.Model)

	// Prefix breakpoint (system -> tools -> first user message), gated by min-chars.
	// This anchors the cache at the front of the request so the stable prefix is reused.
	// markFirstUserMessageCacheControl reports the message index it marked (or -1) so the
	// sliding breakpoints below can avoid double-marking the same block.
	prefixHit := false
	prefixUserIdx := -1
	if markSystemCacheControl(req, minChars) || markToolsCacheControl(req, minChars) {
		prefixHit = true
	} else if prefixUserIdx = markFirstUserMessageCacheControl(req, minChars); prefixUserIdx >= 0 {
		prefixHit = true
	}

	// Sliding breakpoints only make sense once a cacheable prefix exists: their value is
	// that the long prefix in front of them gets cached for the next turn (leapfrog). If
	// no prefix breakpoint was placed (nothing met min-chars), the request is too small to
	// be worth caching at all, so skip them — adding a lone breakpoint to a tiny request
	// just pays the write premium for nothing.
	if !prefixHit {
		return
	}

	// Mark up to the last two user messages. They don't need a min-chars gate of their
	// own — what matters is the cached prefix ahead of them.
	// Anthropic allows at most 4 cache_control breakpoints; prefix(1) + sliding(<=2) = <=3.
	markSlidingUserCacheControls(req, prefixUserIdx)
}

// markSlidingUserCacheControls walks the message list backwards and marks the user
// messages that can host a breakpoint: one for a short conversation (< 4 messages),
// two once the conversation has at least 4 messages (so the second-newest turn also
// leapfrogs the cached prefix). Anthropic allows at most 4 breakpoints in total and the
// prefix already claimed one, so prefix(1) + sliding(<=2) <= 4 always holds.
//
// Two rules make this safe on a tool loop:
//   - only user turns are tried (tool results arrive as user messages, an assistant
//     turn can never host a sliding breakpoint);
//   - a user turn that cannot host a breakpoint (empty string content, an empty text
//     block, only thinking / redacted_thinking / unknown blocks) does NOT abort the
//     walk — the next user turn further forward still sits behind the same cached
//     prefix, so keep walking until the target is met or the prefix is reached.
//
// prefixUserIdx (-1 when the prefix breakpoint landed on system/tools) is the message
// already claimed by markFirstUserMessageCacheControl: everything from there forward is
// covered by the prefix, so reaching it stops the walk instead of re-marking it.
func markSlidingUserCacheControls(req *anthropicModel.MessageRequest, prefixUserIdx int) {
	if req == nil {
		return
	}
	target := 1
	if len(req.Messages) >= 4 {
		target = 2
	}

	marked := 0
	for i := len(req.Messages) - 1; i >= 0 && marked < target; i-- {
		if i == prefixUserIdx {
			return
		}
		if req.Messages[i].Role != "user" {
			continue
		}
		if markMessageContentCacheControl(&req.Messages[i].Content) {
			marked++
		}
	}
}

func autoCacheControlMinChars(model string) int {
	if strings.Contains(strings.ToLower(model), "haiku") {
		return anthropicAutoCacheControlHaikuMinChars
	}
	return anthropicAutoCacheControlMinChars
}

func autoCacheControl() *anthropicModel.CacheControl {
	return &anthropicModel.CacheControl{Type: "ephemeral"}
}

func countCacheControls(req *anthropicModel.MessageRequest) int {
	count := 0
	if req.System != nil {
		for _, part := range req.System.MultiplePrompts {
			if part.CacheControl != nil {
				count++
			}
		}
	}
	for _, tool := range req.Tools {
		if tool.CacheControl != nil {
			count++
		}
	}
	for _, msg := range req.Messages {
		for _, block := range messageContentBlocks(msg.Content) {
			if block.CacheControl != nil {
				count++
			}
		}
	}
	return count
}

func markSystemCacheControl(req *anthropicModel.MessageRequest, minChars int) bool {
	if req.System == nil {
		return false
	}

	if req.System.Prompt != nil {
		text := *req.System.Prompt
		if len(text) < minChars {
			return false
		}
		req.System = &anthropicModel.SystemPrompt{
			MultiplePrompts: []anthropicModel.SystemPromptPart{{
				Type:         "text",
				Text:         text,
				CacheControl: autoCacheControl(),
			}},
		}
		return true
	}

	if len(req.System.MultiplePrompts) == 0 || systemPromptTextLen(req.System) < minChars {
		return false
	}
	for i := len(req.System.MultiplePrompts) - 1; i >= 0; i-- {
		if req.System.MultiplePrompts[i].Text == "" {
			continue
		}
		req.System.MultiplePrompts[i].CacheControl = autoCacheControl()
		return true
	}
	return false
}

func systemPromptTextLen(system *anthropicModel.SystemPrompt) int {
	if system == nil {
		return 0
	}
	if system.Prompt != nil {
		return len(*system.Prompt)
	}
	total := 0
	for _, part := range system.MultiplePrompts {
		total += len(part.Text)
	}
	return total
}

func markToolsCacheControl(req *anthropicModel.MessageRequest, minChars int) bool {
	if len(req.Tools) == 0 || toolsTextLen(req.Tools) < minChars {
		return false
	}
	// Deferred tools are loaded later; only the active prefix can host a breakpoint.
	for i := len(req.Tools) - 1; i >= 0; i-- {
		if deferLoading := req.Tools[i].DeferLoading; deferLoading != nil && *deferLoading {
			continue
		}
		req.Tools[i].CacheControl = autoCacheControl()
		return true
	}
	return false
}

func toolsTextLen(tools []anthropicModel.Tool) int {
	total := 0
	for _, tool := range tools {
		total += len(tool.Name)
		total += len(tool.Description)
		total += len(tool.InputSchema)
	}
	return total
}

// markFirstUserMessageCacheControl marks the first user message whose text meets the
// min-chars threshold. It returns the index of the marked message, or -1 if none qualified
// (or the chosen block had no cacheable text). The index lets the sliding breakpoints skip
// a block that's already been marked as the prefix breakpoint.
func markFirstUserMessageCacheControl(req *anthropicModel.MessageRequest, minChars int) int {
	for i := range req.Messages {
		if req.Messages[i].Role != "user" || messageContentTextLen(req.Messages[i].Content) < minChars {
			continue
		}
		if markMessageContentCacheControl(&req.Messages[i].Content) {
			return i
		}
		return -1
	}
	return -1
}

// isCacheableMessageBlock reports whether a content block can legally carry
// cache_control. Anthropic rejects a breakpoint on an empty text block, and a
// thinking / redacted_thinking block is per-turn state rather than part of the
// reusable prefix, so neither may be marked. tool_result, image and document blocks
// are all legal hosts. Unknown block types are refused instead of optimistically
// marked: a breakpoint on a block the API does not accept would turn a working
// request into a 400.
func isCacheableMessageBlock(block anthropicModel.MessageContentBlock) bool {
	switch block.Type {
	case "text":
		return block.Text != nil && *block.Text != ""
	case "tool_result", "image", "document":
		return true
	case "thinking", "redacted_thinking":
		return false
	default:
		return false
	}
}

// markMessageContentCacheControl puts a cache_control breakpoint on the last block of a
// message that can host one, and reports whether it marked anything.
//
// A string content that is empty is NOT promoted: turning it into a text block would
// emit {"type":"text","text":"","cache_control":{...}}, i.e. invent an empty block the
// caller never sent and Anthropic rejects anyway. Arrays are searched in reverse so the
// breakpoint lands as late as possible (the cached prefix stays as long as possible),
// skipping blocks that already carry a breakpoint so an explicit TTL is never overwritten.
// A tool_result is marked on the outer block, leaving tool_use_id / content (even an empty
// "" content) / is_error exactly as converted.
func markMessageContentCacheControl(content *anthropicModel.MessageContent) bool {
	if content == nil {
		return false
	}
	if content.Content != nil {
		if *content.Content == "" {
			return false
		}
		text := *content.Content
		content.Content = nil
		content.MultipleContent = []anthropicModel.MessageContentBlock{{
			Type:         "text",
			Text:         &text,
			CacheControl: autoCacheControl(),
		}}
		return true
	}
	for i := len(content.MultipleContent) - 1; i >= 0; i-- {
		block := &content.MultipleContent[i]
		if block.CacheControl != nil || !isCacheableMessageBlock(*block) {
			continue
		}
		block.CacheControl = autoCacheControl()
		return true
	}
	return false
}

func messageContentTextLen(content anthropicModel.MessageContent) int {
	total := 0
	if content.Content != nil {
		total += len(*content.Content)
	}
	for _, block := range content.MultipleContent {
		if block.Type == "text" && block.Text != nil {
			total += len(*block.Text)
		}
	}
	return total
}

func messageContentBlocks(content anthropicModel.MessageContent) []anthropicModel.MessageContentBlock {
	if len(content.MultipleContent) > 0 {
		return content.MultipleContent
	}
	if content.Content == nil {
		return nil
	}
	return []anthropicModel.MessageContentBlock{{Type: "text", Text: content.Content}}
}
