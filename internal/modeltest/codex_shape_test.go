package modeltest

import (
	"reflect"
	"testing"

	dbmodel "github.com/zhizhishu/octopus/internal/model"
	transformermodel "github.com/zhizhishu/octopus/internal/transformer/model"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

// resolvedFingerprint with no profile returns the global setting value for every getter,
// so a zero-value fp is the right shape for these unit tests (we do not exercise the
// fingerprint profile code paths here, only the probe's own codex shape inputs).
func zeroFP() resolvedFingerprint { return resolvedFingerprint{} }

// U3 step 4：检测侧只剩探针自己的 codex 形状输入——会话种子、自己的 instructions、
// 精确四个工具、tool_choice。include / store / fast mode / reasoning 归一 /
// reasoning.context / parallel_tool_calls / history input / turn metadata 全部由共用准备
// （relay.PrepareProbeOutbound → relay.prepareCodexRequestShape）按生产口径补齐，这些行为
// 的生产侧测试在 internal/relay（codex_shape / codex_reasoning_* /
// codex_parallel_tool_calls）。本文件钉两件事：探针自己的那几项还在，且本包不再自己写
// 第二份共用整形。

func TestPrepareCodexModelTestKeepsProbeInstructionsToolsAndChoice(t *testing.T) {
	req := &transformermodel.InternalLLMRequest{Model: "gpt-5.6-sol"}
	prepareCodexModelTestRequest(req, outbound.OutboundTypeOpenAIResponse, zeroFP())

	if req.ResponsesInstructions == nil || *req.ResponsesInstructions != defaultCodexInstructions {
		t.Fatalf("探针必须带自己的 instructions，实际 %#v", req.ResponsesInstructions)
	}
	names := make([]string, 0, len(req.Tools))
	for _, tool := range req.Tools {
		names = append(names, tool.Function.Name)
	}
	want := []string{"shell_command", "update_plan", "request_user_input", "view_image"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("探针工具必须精确是 %v，实际 %v", want, names)
	}
	if req.ToolChoice == nil || req.ToolChoice.ToolChoice == nil || *req.ToolChoice.ToolChoice != "auto" {
		t.Fatalf("探针必须带 tool_choice=auto，实际 %#v", req.ToolChoice)
	}
}

// 共用准备负责的部分本包一个都不许自己写：写了就是第二份实现，也正是 U3 §4 要收回的
// 重复整形。这里把「探针形状落完后这些字段仍然为空」钉死。
func TestPrepareCodexModelTestLeavesSharedShapingUntouched(t *testing.T) {
	req := &transformermodel.InternalLLMRequest{Model: "gpt-5.6-sol"}
	prepareCodexModelTestRequest(req, outbound.OutboundTypeOpenAIResponse, zeroFP())

	if len(req.Include) != 0 {
		t.Fatalf("include 归共用准备（reasoning.encrypted_content），本包不该自己加：%v", req.Include)
	}
	if req.Store != nil {
		t.Fatalf("store 归共用准备（强制 false），本包不该自己写：%#v", req.Store)
	}
	if req.ServiceTier != nil {
		t.Fatalf("fast mode 的 service_tier 归共用准备，本包不该自己写：%#v", req.ServiceTier)
	}
	if req.ReasoningEffort != "" || req.ReasoningContext != "" {
		t.Fatalf("reasoning 归一归共用准备，本包不该自己写：effort=%q context=%q", req.ReasoningEffort, req.ReasoningContext)
	}
	if req.ParallelToolCalls != nil {
		t.Fatalf("parallel_tool_calls 归共用准备，本包不该自己写：%#v", req.ParallelToolCalls)
	}
	if len(req.ResponsesInputRaw) != 0 {
		t.Fatalf("history input 归共用准备，本包不该自己合成：%s", req.ResponsesInputRaw)
	}
}

// 会话种子仍留在检测侧：一次探针就是一个固定会话（prompt_cache_key + window id +
// 渠道 profile 的 installation id）。turn metadata 不在这里——共用准备会补。
func TestPrepareCodexModelTestKeepsSessionSeed(t *testing.T) {
	req := &transformermodel.InternalLLMRequest{Model: "gpt-5.6-sol"}
	prepareCodexModelTestRequest(req, outbound.OutboundTypeOpenAIResponse, zeroFP())

	if req.PromptCacheKey == nil || *req.PromptCacheKey == "" {
		t.Fatalf("探针必须固定一个会话 id，实际 %#v", req.PromptCacheKey)
	}
	if len(req.ClientMetadata) == 0 {
		t.Fatal("探针必须带会话种子 client_metadata")
	}
}

// 探针的 Responses 形状只在 codex 出站（type=1）上成立；chat 渠道拿到的是自己的会话
// 种子，但不注入 responses 专属的 instructions／工具（与共用整形的渠道类型门一致）。
func TestPrepareCodexModelTestSkipsResponsesShapeForChatChannel(t *testing.T) {
	req := &transformermodel.InternalLLMRequest{Model: "gpt-5.6-sol"}
	prepareCodexModelTestRequest(req, outbound.OutboundTypeOpenAIChat, zeroFP())

	if req.PromptCacheKey == nil || *req.PromptCacheKey == "" {
		t.Fatal("会话种子与渠道类型无关")
	}
	if req.ResponsesInstructions != nil || len(req.Tools) != 0 || req.ToolChoice != nil {
		t.Fatalf("chat 渠道不该注入 responses 探针形状：instructions=%#v tools=%d choice=%#v",
			req.ResponsesInstructions, len(req.Tools), req.ToolChoice)
	}
}

// modelTestUsesCodexFingerprint gates whether runOne calls prepareCodexModelTestRequest.
// The gate MUST agree with applyHeaderDefaults about whether the Lite header will be added
// — otherwise the header goes out without its paired body fields and the upstream 400s
// with the same `requires reasoning.context to be all_turns` the relay path used to 400 on.
//
// The web UI's "channel test" button defaults to the openai_chat endpoint, NOT
// openai_responses. applyHeaderDefaults adds the Lite header to a type=1 codex channel
// regardless of endpoint, so modelTestUsesCodexFingerprint must return true for a
// type=1 channel on every endpoint too. (Chat/CustomChat outbound types only get the
// Lite header on openai_responses, so they keep the endpoint gate.)

func TestModelTestUsesCodexFingerprintCodexChannelOnAnyEndpoint(t *testing.T) {
	// ch1=GPT-CPA-生图 (type=1, cloak mode="" treated as auto) reproducibly 400ed on
	// the web "channel test" button because the UI defaulted to openai_chat and the
	// gate returned false, so reasoning.context was never set even though the Lite
	// header was added. This test pins the fix: type=1 + cloak auto + openai_chat =>
	// true (and the same for openai_responses / anthropic_messages / empty).
	cases := []struct {
		name     string
		endpoint string
	}{
		{"openai_chat_default", "openai_chat"},
		{"openai_responses", "openai_responses"},
		{"anthropic_messages", "anthropic_messages"},
		{"empty_endpoint", ""},
	}
	ch := &dbmodel.Channel{
		Type:  outbound.OutboundTypeOpenAIResponse,
		Cloak: dbmodel.ChannelCloak{Mode: "", ProfileID: 1}, // mirrors production ch1
	}
	for _, c := range cases {
		if got := modelTestUsesCodexFingerprint(ch, c.endpoint); !got {
			t.Fatalf("type=1 codex channel must use codex fingerprint on endpoint %q, got false", c.endpoint)
		}
	}
}

func TestModelTestUsesCodexFingerprintChatChannelOnlyOnResponsesEndpoint(t *testing.T) {
	// A type=0/Custom OpenAIChat channel only gets the Lite header on the
	// openai_responses endpoint (applyHeaderDefaults gates it that way), so the gate
	// must agree: true on openai_responses, false on openai_chat / anthropic_messages.
	ch := &dbmodel.Channel{
		Type:  outbound.OutboundTypeOpenAIChat,
		Cloak: dbmodel.ChannelCloak{Mode: "auto"},
	}
	if got := modelTestUsesCodexFingerprint(ch, "openai_responses"); !got {
		t.Fatalf("type=0 chat channel on openai_responses endpoint must use codex fingerprint, got false")
	}
	if got := modelTestUsesCodexFingerprint(ch, "openai_chat"); got {
		t.Fatalf("type=0 chat channel on openai_chat endpoint must NOT use codex fingerprint, got true")
	}
	if got := modelTestUsesCodexFingerprint(ch, "anthropic_messages"); got {
		t.Fatalf("type=0 chat channel on anthropic_messages endpoint must NOT use codex fingerprint, got true")
	}
}

func TestModelTestUsesCodexFingerprintSkipsWhenCloakNever(t *testing.T) {
	// cloak=never means applyHeaderDefaults returns early without adding the Lite
	// header, so the gate MUST also return false on every endpoint to avoid sending
	// reasoning.context without the paired header (the inverse mismatch).
	ch := &dbmodel.Channel{
		Type:  outbound.OutboundTypeOpenAIResponse,
		Cloak: dbmodel.ChannelCloak{Mode: "never"},
	}
	if got := modelTestUsesCodexFingerprint(ch, "openai_responses"); got {
		t.Fatalf("cloak=never codex channel must NOT use codex fingerprint on openai_responses, got true")
	}
	if got := modelTestUsesCodexFingerprint(ch, "openai_chat"); got {
		t.Fatalf("cloak=never codex channel must NOT use codex fingerprint on openai_chat, got true")
	}
}

func TestModelTestUsesCodexFingerprintSkipsNonCodexChannelTypes(t *testing.T) {
	// A Gemini or Anthropic channel never gets the codex Lite header, so the gate
	// must return false on every endpoint regardless of cloak mode.
	for _, chType := range []outbound.OutboundType{
		outbound.OutboundTypeAnthropic,
		outbound.OutboundTypeGemini,
	} {
		ch := &dbmodel.Channel{Type: chType, Cloak: dbmodel.ChannelCloak{Mode: "auto"}}
		if got := modelTestUsesCodexFingerprint(ch, "openai_responses"); got {
			t.Fatalf("channel type %d must NOT use codex fingerprint on openai_responses, got true", chType)
		}
		if got := modelTestUsesCodexFingerprint(ch, "openai_chat"); got {
			t.Fatalf("channel type %d must NOT use codex fingerprint on openai_chat, got true", chType)
		}
	}
}
