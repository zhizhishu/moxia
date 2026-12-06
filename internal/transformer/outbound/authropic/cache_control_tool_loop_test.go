package authropic

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	anthropicModel "github.com/zhizhishu/moxia/internal/transformer/inbound/anthropic"
	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// Task 1A - Opus 5.5 tool-loop cache breakpoints. Every case runs the real chain
// (MessageOutbound.TransformRequest -> convertSystemPrompt / convertMessages from
// messages_system.go -> applyAutomaticCacheControl) and asserts on the marshalled wire
// body, so breakpoints and tool_result fields are checked exactly as sent upstream.
//
// Named acceptance cases: T071 = 2 (system+user), T072 = 2 (system+tool_result),
// T073 = 3 (system + last two tool_result turns), T074 = 3 (system + latest two of three).
// Every other case below is an explicitly named boundary test.

type tlCC struct {
	Type string `json:"type"`
	TTL  string `json:"ttl"`
}

type tlBlock struct {
	Type         string          `json:"type"`
	Text         *string         `json:"text"`
	ToolUseID    *string         `json:"tool_use_id"`
	Content      json.RawMessage `json:"content"`
	IsError      *bool           `json:"is_error"`
	CacheControl *tlCC           `json:"cache_control"`
}

// tlMsg keeps content raw: only a block array can host cache_control.
type tlMsg struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type tlBody struct {
	System   []tlBlock `json:"system"`
	Tools    []tlBlock `json:"tools"`
	Messages []tlMsg   `json:"messages"`
}

func tlSend(t *testing.T, req *model.InternalLLMRequest) []byte {
	t.Helper()
	httpReq, err := (&MessageOutbound{}).TransformRequest(context.Background(), req, "https://api.anthropic.com", "test-key")
	if err != nil {
		t.Fatalf("TransformRequest: %v", err)
	}
	body, err := io.ReadAll(httpReq.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return body
}

func tlParse(t *testing.T, raw []byte) tlBody {
	t.Helper()
	var body tlBody
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode body: %v (body=%s)", err, raw)
	}
	return body
}

func tlDecodeBlocks(raw json.RawMessage) ([]tlBlock, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, false
	}
	var blocks []tlBlock
	if err := json.Unmarshal(trimmed, &blocks); err != nil {
		return nil, false
	}
	return blocks, true
}

// tlBlocksAt decodes the block array of message i.
func tlBlocksAt(t *testing.T, body tlBody, i int) []tlBlock {
	t.Helper()
	if i < 0 || i >= len(body.Messages) {
		t.Fatalf("message %d out of range (%d messages)", i, len(body.Messages))
	}
	blocks, ok := tlDecodeBlocks(body.Messages[i].Content)
	if !ok {
		t.Fatalf("message %d content is not a block array: %s", i, body.Messages[i].Content)
	}
	return blocks
}

// tlRawBlock returns one wire block as a key->raw map, for exact field presence checks.
func tlRawBlock(t *testing.T, raw []byte, msgIdx, blockIdx int) map[string]json.RawMessage {
	t.Helper()
	var top struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatalf("decode raw body: %v", err)
	}
	if msgIdx >= len(top.Messages) {
		t.Fatalf("message %d out of range (%d messages)", msgIdx, len(top.Messages))
	}
	var blocks []map[string]json.RawMessage
	if err := json.Unmarshal(top.Messages[msgIdx].Content, &blocks); err != nil || blockIdx >= len(blocks) {
		t.Fatalf("no block %d in message %d (content=%s, err=%v)", blockIdx, msgIdx, top.Messages[msgIdx].Content, err)
	}
	return blocks[blockIdx]
}

func tlCount(body tlBody) int {
	total := 0
	for _, block := range body.System {
		if block.CacheControl != nil {
			total++
		}
	}
	for _, tool := range body.Tools {
		if tool.CacheControl != nil {
			total++
		}
	}
	for _, msg := range body.Messages {
		blocks, ok := tlDecodeBlocks(msg.Content)
		if !ok {
			continue
		}
		for _, block := range blocks {
			if block.CacheControl != nil {
				total++
			}
		}
	}
	return total
}

func tlMarkedMessages(body tlBody) []int {
	var marked []int
	for i, msg := range body.Messages {
		blocks, ok := tlDecodeBlocks(msg.Content)
		if !ok {
			continue
		}
		for _, block := range blocks {
			if block.CacheControl != nil {
				marked = append(marked, i)
				break
			}
		}
	}
	return marked
}

func tlMarkedToolResults(body tlBody) []string {
	var ids []string
	for _, msg := range body.Messages {
		blocks, ok := tlDecodeBlocks(msg.Content)
		if !ok {
			continue
		}
		for _, block := range blocks {
			if block.Type == "tool_result" && block.CacheControl != nil && block.ToolUseID != nil {
				ids = append(ids, *block.ToolUseID)
			}
		}
	}
	return ids
}

// tlWantCount is the single acceptance gate: exact breakpoint count, never above 4.
func tlWantCount(t *testing.T, body tlBody, want int, scenario string) {
	t.Helper()
	if got := tlCount(body); got != want {
		t.Fatalf("%s: want exactly %d cache_control breakpoints, got %d", scenario, want, got)
	}
	if tlCount(body) > 4 {
		t.Fatalf("%s: exceeded the 4-breakpoint ceiling", scenario)
	}
}

func tlWantEphemeral(t *testing.T, cc *tlCC, where string) {
	t.Helper()
	if cc == nil {
		t.Fatalf("%s: want a cache_control breakpoint, got none", where)
	}
	if cc.Type != "ephemeral" || cc.TTL != "" {
		t.Fatalf("%s: want ephemeral with no ttl, got %#v", where, cc)
	}
}

func tlSameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func tlSameInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func tlBool(v bool) *bool { return &v }

// tlSystem / tlLongUser are above the 4096-char min-chars gate; tlRequest is a long-system
// Opus 5.5 request with automatic cache control on and no explicit breakpoint.
func tlSystem() string   { return strings.Repeat("stable tool-loop system prompt ", 200) }
func tlLongUser() string { return strings.Repeat("long reference document body ", 200) }

func tlRequest(system string) *model.InternalLLMRequest {
	return &model.InternalLLMRequest{
		Model:            "claude-opus-5-5",
		Messages:         []model.Message{{Role: "system", Content: model.MessageContent{Content: stringPtr(system)}}},
		TransformOptions: model.TransformOptions{AnthropicAutoCacheControl: true},
	}
}

func tlUser(text string) model.Message {
	return model.Message{Role: "user", Content: model.MessageContent{Content: stringPtr(text)}}
}

func tlAssistant(text string) model.Message {
	return model.Message{Role: "assistant", Content: model.MessageContent{Content: stringPtr(text)}}
}

func tlCall(id string) model.Message {
	return model.Message{Role: "assistant", ToolCalls: []model.ToolCall{{
		ID:       id,
		Type:     "function",
		Function: model.FunctionCall{Name: "bash", Arguments: `{"command":"git status"}`},
	}}}
}

func tlResult(id string, content *string, isError *bool) model.Message {
	return model.Message{
		Role:            "tool",
		ToolCallID:      stringPtr(id),
		ToolCallIsError: isError,
		Content:         model.MessageContent{Content: content},
	}
}

// T071: long system, plain text conversation, no explicit breakpoint -> exactly 2
// (system prefix + last user turn).
func TestT071LongSystemTextLoopTwoBreakpoints(t *testing.T) {
	req := tlRequest(tlSystem())
	req.Messages = append(req.Messages,
		tlUser("read the transformer package structure first"),
		tlAssistant("read it"),
		tlUser("now write the conclusions down"),
	)

	body := tlParse(t, tlSend(t, req))
	tlWantCount(t, body, 2, "T071 system+user")

	last := body.System[len(body.System)-1]
	tlWantEphemeral(t, last.CacheControl, "T071 system prefix")
	if last.Text == nil || *last.Text != tlSystem() {
		t.Fatalf("T071: prefix must sit on the long system part, got %#v", last.Text)
	}
	lastUser := tlBlocksAt(t, body, 2)
	if len(lastUser) != 1 || lastUser[0].Type != "text" {
		t.Fatalf("T071: want a single text block on the last user turn, got %#v", lastUser)
	}
	tlWantEphemeral(t, lastUser[0].CacheControl, "T071 last user")
	if blocks, ok := tlDecodeBlocks(body.Messages[0].Content); ok {
		for _, block := range blocks {
			if block.CacheControl != nil {
				t.Fatalf("T071: the first user turn must not be marked once system claimed the prefix, got %#v", blocks)
			}
		}
	} else if string(body.Messages[0].Content) != `"read the transformer package structure first"` {
		t.Fatalf("T071: the first user turn must remain untouched when unmarked, got %s", body.Messages[0].Content)
	}
	if marked := tlMarkedMessages(body); !tlSameInts(marked, []int{2}) {
		t.Fatalf("T071: want only message 2 marked, got %v", marked)
	}
}

// T072: the tool loop right after a single tool_result -> exactly 2 (system prefix +
// tool_result). Covers both a normal result and an empty one (content "" + is_error).
func TestT072ToolLoopSingleToolResultTwoBreakpoints(t *testing.T) {
	t.Run("normal result", func(t *testing.T) {
		req := tlRequest(tlSystem())
		req.Messages = append(req.Messages,
			tlUser("run git status"),
			tlCall("toolu_a"),
			tlResult("toolu_a", stringPtr("clean"), nil),
		)

		body := tlParse(t, tlSend(t, req))
		tlWantCount(t, body, 2, "T072 system+tool_result")

		blocks := tlBlocksAt(t, body, 2)
		if len(blocks) != 1 || blocks[0].Type != "tool_result" {
			t.Fatalf("T072: want a single tool_result block, got %#v", blocks)
		}
		tlWantEphemeral(t, blocks[0].CacheControl, "T072 tool_result block")
		if got := tlMarkedToolResults(body); !tlSameStrings(got, []string{"toolu_a"}) {
			t.Fatalf("T072: want only toolu_a marked, got %v", got)
		}
	})

	t.Run("empty result keeps every field", func(t *testing.T) {
		req := tlRequest(tlSystem())
		req.Messages = append(req.Messages,
			tlUser("run that command"),
			tlCall("toolu_01"),
			tlResult("toolu_01", stringPtr(""), tlBool(true)),
		)

		raw := tlSend(t, req)
		body := tlParse(t, raw)
		tlWantCount(t, body, 2, "T072 empty tool_result")

		blocks := tlBlocksAt(t, body, 2)
		if len(blocks) != 1 || blocks[0].Type != "tool_result" {
			t.Fatalf("T072: want a single tool_result block, got %#v", blocks)
		}
		result := blocks[0]
		if result.ToolUseID == nil || *result.ToolUseID != "toolu_01" {
			t.Fatalf("T072: want tool_use_id toolu_01 intact, got %#v", result.ToolUseID)
		}
		if result.IsError == nil || !*result.IsError {
			t.Fatalf("T072: want is_error=true intact, got %#v", result.IsError)
		}
		if string(result.Content) != `""` {
			t.Fatalf("T072: want the empty tool_result content to stay empty, got %s", result.Content)
		}
		tlWantEphemeral(t, result.CacheControl, "T072 outer tool_result block")

		fields := tlRawBlock(t, raw, 2, 0)
		if _, ok := fields["text"]; ok {
			t.Fatalf("T072: no text field may be invented on a tool_result, got %s", fields["text"])
		}
		for _, key := range []string{"tool_use_id", "type", "content", "is_error", "cache_control"} {
			if _, ok := fields[key]; !ok {
				t.Fatalf("T072: want field %q preserved on the marked tool_result", key)
			}
		}
	})
}

// T073: two tool_result turns -> exactly 3 (system + the last two tool_result turns).
func TestT073ToolLoopLastTwoToolResultsThreeBreakpoints(t *testing.T) {
	req := tlRequest(tlSystem())
	req.Messages = append(req.Messages,
		tlUser("fix this bug"),
		tlCall("toolu_a"),
		tlResult("toolu_a", stringPtr("failure one"), nil),
		tlCall("toolu_b"),
		tlResult("toolu_b", stringPtr("failure two"), nil),
	)

	body := tlParse(t, tlSend(t, req))
	tlWantCount(t, body, 3, "T073 system+last two tool_result")
	if got := tlMarkedToolResults(body); !tlSameStrings(got, []string{"toolu_a", "toolu_b"}) {
		t.Fatalf("T073: want the last two tool_results marked, got %v", got)
	}
	if marked := tlMarkedMessages(body); !tlSameInts(marked, []int{2, 4}) {
		t.Fatalf("T073: want message 2 and the newest message 4 marked, got %v", marked)
	}
}

// T074: three tool_result turns -> exactly 3 (system + the latest two; the oldest stays
// unmarked, which is what makes the sliding window "latest two" rather than any two).
func TestT074ToolLoopLatestTwoToolResultsThreeBreakpoints(t *testing.T) {
	req := tlRequest(tlSystem())
	req.Messages = append(req.Messages,
		tlUser("run three commands"),
		tlCall("toolu_a"),
		tlResult("toolu_a", stringPtr("one"), nil),
		tlCall("toolu_b"),
		tlResult("toolu_b", stringPtr("two"), nil),
		tlCall("toolu_c"),
		tlResult("toolu_c", stringPtr("three"), nil),
	)

	body := tlParse(t, tlSend(t, req))
	tlWantCount(t, body, 3, "T074 system+latest two tool_result")
	if got := tlMarkedToolResults(body); !tlSameStrings(got, []string{"toolu_b", "toolu_c"}) {
		t.Fatalf("T074: want only the latest two tool_results marked, got %v", got)
	}
	if marked := tlMarkedMessages(body); !tlSameInts(marked, []int{4, 6}) {
		t.Fatalf("T074: want messages 4 and 6 marked, got %v", marked)
	}
}

// Boundary: parallel tool calls share one MessageIndex, so the messages_system.go merge
// chain folds them into ONE user turn; only its last block may host the breakpoint.
func TestAutoCacheControlToolLoopMergedParallelToolResults(t *testing.T) {
	index := 0
	req := tlRequest(tlSystem())
	req.Messages = append(req.Messages,
		tlUser("run both commands"),
		model.Message{Role: "assistant", ToolCalls: []model.ToolCall{
			{ID: "toolu_a", Type: "function", Function: model.FunctionCall{Name: "bash", Arguments: `{"command":"ls"}`}},
			{ID: "toolu_b", Type: "function", Function: model.FunctionCall{Name: "bash", Arguments: `{"command":"pwd"}`}},
		}},
		model.Message{Role: "tool", MessageIndex: &index, ToolCallID: stringPtr("toolu_a"), Content: model.MessageContent{Content: stringPtr("file list")}},
		model.Message{Role: "tool", MessageIndex: &index, ToolCallID: stringPtr("toolu_b"), Content: model.MessageContent{Content: stringPtr("workdir")}},
	)

	body := tlParse(t, tlSend(t, req))
	tlWantCount(t, body, 2, "merged parallel tool_results")

	blocks := tlBlocksAt(t, body, 2)
	if len(blocks) != 2 || blocks[0].Type != "tool_result" || blocks[1].Type != "tool_result" {
		t.Fatalf("want both tool_results merged into one user turn, got %#v", blocks)
	}
	if blocks[0].CacheControl != nil {
		t.Fatalf("only the last block of a message may host the breakpoint")
	}
	tlWantEphemeral(t, blocks[1].CacheControl, "last merged tool_result")
	if got := tlMarkedToolResults(body); !tlSameStrings(got, []string{"toolu_b"}) {
		t.Fatalf("want only toolu_b marked, got %v", got)
	}
}

// Boundary: image and document blocks are legal breakpoint hosts (not only text).
func TestAutoCacheControlToolLoopMultimodalImageAndDocument(t *testing.T) {
	req := tlRequest(tlSystem())
	req.Messages = append(req.Messages,
		tlUser("look at these assets first"),
		tlAssistant("ok"),
		model.Message{Role: "user", Content: model.MessageContent{MultipleContent: []model.MessageContentPart{
			{Type: "image_url", ImageURL: &model.ImageURL{URL: "data:image/png;base64,iVBORw0KGgo="}},
		}}},
		tlAssistant("got it"),
		model.Message{Role: "user", Content: model.MessageContent{MultipleContent: []model.MessageContentPart{
			{Type: "text", Text: stringPtr("this is the spec")},
			{Type: "file", File: &model.File{Filename: "spec.pdf", FileData: "JVBERi0xLjQK", MediaType: "application/pdf"}},
		}}},
	)

	body := tlParse(t, tlSend(t, req))
	tlWantCount(t, body, 3, "multimodal image+document")

	imageBlocks := tlBlocksAt(t, body, 2)
	if len(imageBlocks) != 1 || imageBlocks[0].Type != "image" {
		t.Fatalf("want the image-only turn to stay a single image block, got %#v", imageBlocks)
	}
	tlWantEphemeral(t, imageBlocks[0].CacheControl, "image block")

	docBlocks := tlBlocksAt(t, body, 4)
	if len(docBlocks) != 2 || docBlocks[0].Type != "text" || docBlocks[1].Type != "document" {
		t.Fatalf("want [text, document] on the last turn, got %#v", docBlocks)
	}
	if docBlocks[0].CacheControl != nil {
		t.Fatalf("the reverse walk must pick the later document block, not the text block")
	}
	tlWantEphemeral(t, docBlocks[1].CacheControl, "document block")
}

// Boundary: empty string content is never promoted into an empty text block; the walk
// steps past it to a legal user turn and stops at the prefix breakpoint.
func TestAutoCacheControlToolLoopEmptyStringContentWalk(t *testing.T) {
	t.Run("falls back to a legal user turn", func(t *testing.T) {
		req := tlRequest(tlSystem())
		req.Messages = append(req.Messages,
			tlUser("first question: count the modules"),
			tlAssistant("counted"),
			tlUser(""),
		)

		body := tlParse(t, tlSend(t, req))
		tlWantCount(t, body, 2, "empty string content")

		var value string
		if err := json.Unmarshal(body.Messages[2].Content, &value); err != nil || value != "" {
			t.Fatalf(`want the empty string to stay "content":"", got %s (err=%v)`, body.Messages[2].Content, err)
		}
		if marked := tlMarkedMessages(body); !tlSameInts(marked, []int{0}) {
			t.Fatalf("want the walk to fall back to user turn 0, got %v", marked)
		}
	})

	t.Run("stops at the prefix breakpoint", func(t *testing.T) {
		req := &model.InternalLLMRequest{
			Model: "claude-opus-5-5",
			Messages: []model.Message{
				tlUser(tlLongUser()),             // 0 - prefix breakpoint
				tlAssistant("ok"),                // 1
				tlUser(""),                       // 2 - not markable
				tlAssistant("ok"),                // 3
				tlUser("latest question"),        // 4 - sliding breakpoint
			},
			TransformOptions: model.TransformOptions{AnthropicAutoCacheControl: true},
		}

		body := tlParse(t, tlSend(t, req))
		tlWantCount(t, body, 2, "prefix stop")
		if marked := tlMarkedMessages(body); !tlSameInts(marked, []int{0, 4}) {
			t.Fatalf("want the prefix (0) plus the newest user turn (4), got %v", marked)
		}
	})
}

// Boundary (helper contract): thinking / redacted_thinking / unknown never host a
// breakpoint; the reverse walk skips them and marks the last legal block instead.
func TestIsCacheableMessageBlockRejectsThinkingAndUnknown(t *testing.T) {
	text := "hello"
	empty := ""
	cases := []struct {
		block anthropicModel.MessageContentBlock
		want  bool
	}{
		{anthropicModel.MessageContentBlock{Type: "text", Text: &text}, true},
		{anthropicModel.MessageContentBlock{Type: "text", Text: &empty}, false},
		{anthropicModel.MessageContentBlock{Type: "text"}, false},
		{anthropicModel.MessageContentBlock{Type: "tool_result", ToolUseID: stringPtr("toolu_01")}, true},
		{anthropicModel.MessageContentBlock{Type: "image"}, true},
		{anthropicModel.MessageContentBlock{Type: "document"}, true},
		{anthropicModel.MessageContentBlock{Type: "thinking", Thinking: stringPtr("t"), Signature: stringPtr("sig")}, false},
		{anthropicModel.MessageContentBlock{Type: "redacted_thinking", Data: "opaque"}, false},
		{anthropicModel.MessageContentBlock{Type: "tool_use", ID: "toolu_01"}, false},
		{anthropicModel.MessageContentBlock{Type: "server_tool_result"}, false},
	}
	for _, tt := range cases {
		if got := isCacheableMessageBlock(tt.block); got != tt.want {
			t.Errorf("isCacheableMessageBlock(%q) = %v, want %v", tt.block.Type, got, tt.want)
		}
	}

	content := anthropicModel.MessageContent{MultipleContent: []anthropicModel.MessageContentBlock{
		{Type: "text", Text: &text},
		{Type: "thinking", Thinking: stringPtr("t"), Signature: stringPtr("sig")},
	}}
	if !markMessageContentCacheControl(&content) || content.MultipleContent[0].CacheControl == nil {
		t.Fatalf("want the text block marked when a thinking block trails it")
	}
	if content.MultipleContent[1].CacheControl != nil {
		t.Fatalf("a thinking block must never host cache_control")
	}

	for _, only := range [][]anthropicModel.MessageContentBlock{
		{{Type: "redacted_thinking", Data: "opaque"}},
		{{Type: "tool_use", ID: "toolu_01"}},
		{{Type: "thinking", Thinking: stringPtr("t"), Signature: stringPtr("sig")}},
	} {
		c := anthropicModel.MessageContent{MultipleContent: only}
		if markMessageContentCacheControl(&c) || len(c.MultipleContent) != 1 {
			t.Fatalf("want no breakpoint and no synthesized block on %#v", only)
		}
	}

	emptyContent := ""
	c := anthropicModel.MessageContent{Content: &emptyContent}
	if markMessageContentCacheControl(&c) || c.Content == nil || *c.Content != "" || len(c.MultipleContent) != 0 {
		t.Fatalf("empty string content must stay untouched, got %#v", c)
	}
}

// Boundary: explicit breakpoints (1..4) pass through byte-identically, explicit TTL is
// preserved, and with the option off the body carries no cache_control at all.
func TestAutoCacheControlExplicitBreakpointsPassThrough(t *testing.T) {
	for markers := 1; markers <= 4; markers++ {
		autoOn := tlSend(t, tlExplicitRequest(markers, ""))
		offReq := tlExplicitRequest(markers, "")
		offReq.TransformOptions.AnthropicAutoCacheControl = false
		autoOff := tlSend(t, offReq)

		if !bytes.Equal(autoOn, autoOff) {
			t.Fatalf("%d explicit breakpoints: want untouched body\n on=%s\noff=%s", markers, autoOn, autoOff)
		}
		if got := tlCount(tlParse(t, autoOn)); got != markers {
			t.Fatalf("want exactly %d explicit breakpoints on the wire, got %d", markers, got)
		}
	}

	body := tlParse(t, tlSend(t, tlExplicitRequest(1, "1h")))
	if got := tlCount(body); got != 1 {
		t.Fatalf("want the single explicit breakpoint to be the only one, got %d", got)
	}
	if cc := body.System[len(body.System)-1].CacheControl; cc == nil || cc.Type != "ephemeral" || cc.TTL != "1h" {
		t.Fatalf("want the explicit ephemeral/1h breakpoint preserved, got %#v", cc)
	}
}

// Boundary: auto cache control off leaves the tool-loop body byte-identical to a
// request that never asked for it, with no cache_control anywhere.
func TestAutoCacheControlDisabledLeavesToolLoopBodyUntouched(t *testing.T) {
	build := func() *model.InternalLLMRequest {
		req := tlRequest(tlSystem())
		req.Messages = append(req.Messages,
			tlUser("run git status"),
			tlCall("toolu_a"),
			tlResult("toolu_a", stringPtr(""), tlBool(true)),
		)
		req.TransformOptions.AnthropicAutoCacheControl = false
		return req
	}
	autoOff := tlSend(t, build())
	if bytes.Contains(autoOff, []byte("cache_control")) {
		t.Fatalf("auto off must leave no cache_control in the body, got %s", autoOff)
	}

	noOptions := build()
	noOptions.TransformOptions = model.TransformOptions{}
	if baseline := tlSend(t, noOptions); !bytes.Equal(autoOff, baseline) {
		t.Fatalf("auto off must be a no-op:\n off=%s\nbaseline=%s", autoOff, baseline)
	}
}

// tlExplicitRequest builds an Opus 5.5 tool loop that already carries `markers` (1..4)
// explicit client breakpoints across system / tool / user / assistant.
func tlExplicitRequest(markers int, ttl string) *model.InternalLLMRequest {
	cc := func() *model.CacheControl { return &model.CacheControl{Type: "ephemeral", TTL: ttl} }
	req := &model.InternalLLMRequest{
		Model:            "claude-opus-5-5",
		TransformOptions: model.TransformOptions{AnthropicAutoCacheControl: true},
	}

	system := model.Message{Role: "system", Content: model.MessageContent{Content: stringPtr(tlSystem())}}
	if markers >= 1 {
		system.CacheControl = cc()
	}
	req.Messages = append(req.Messages, system)

	if markers >= 2 {
		req.Tools = []model.Tool{{
			Type:         "function",
			Function:     model.Function{Name: "bash", Description: "run a command", Parameters: []byte(`{"type":"object"}`)},
			CacheControl: cc(),
		}}
	}

	user := tlUser("run git status")
	if markers >= 3 {
		user.CacheControl = cc()
	}
	req.Messages = append(req.Messages, user, tlCall("toolu_a"), tlResult("toolu_a", stringPtr("clean"), nil))

	if markers >= 4 {
		assistant := tlAssistant("the command already ran")
		assistant.CacheControl = cc()
		req.Messages = append(req.Messages, assistant)
	}

	return req
}
