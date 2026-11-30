package modeltest

import (
	"encoding/json"
	"testing"

	"github.com/zhizhishu/octopus/internal/modelverify"
	"github.com/zhizhishu/octopus/internal/transformer/inbound"
)

// deepseek-detect-1201：DeepSeek 官方 v4 系默认开思考（effort=high），探针不带
// 思考意图时上游自己开，reasoning 吃光输出预算、正文采空 → 检测不出来。GLM 已在
// Chat 分支修过一次（probeGLMThinkingModel→reasoning_effort=none），这里把同一个
// 关闭意图推广到 DeepSeek v4/flash，并给 Responses / Anthropic 两个分支补上对应的
// 关思考形状：
//   - Chat：reasoning_effort="none"（出站分族转换：DeepSeek 的 wantOff 分支两个字段
//     都发——thinking + reasoning_effort，见 chat.go:605-609；GLM 由 applyGLMThinking
//     单独转成 thinking 并清掉 effort，见 chat.go:855-878）；
//   - Responses：reasoning={"effort":"none"}（同协议出站原样发 reasoning.effort，
//     跨协议到 Chat 出站才按模型族投影成 thinking）；
//   - Anthropic：thinking={"type":"disabled"}（第三方同协议中转原样转发已解码的
//     thinking；官方端点移除该字段，省略即等于不思考；跨协议到 Chat 出站不会因此
//     关思考——这条路径不走本构造器的 Chat 分支）。
// 约束（全部是回归点）：
//   - creativeThinking（鹈鹕创作档）优先，不被覆盖；
//   - Claude 型号行为一字不变（三分支都不注入，显式 Thinking 仍是 enabled+1024）；
//   - Chat 分支旧的 GLM/zai 判定不收窄（zai/claude-sonnet-4 仍命中）；
//   - 厂商前缀只是路由，不是型号语义：判定看末段实际型号名，zai/sonnet-4 这类
//     「前缀 + Claude 短别名」与 zai/deepseek-reasoner 这类「前缀 + 常开思考型号」
//     在 Responses/Anthropic 新增分支里一律不注入；
//   - 自带思考（reasoner / *thinking* / deepseek-r<数字>）与不在能力名单的
//     deepseek-chat 不注入；R 系判定先于 v4 前缀判定；
//   - Chat 入站体不自行携带 thinking 字段（形状与真实客户端一致）。
// 本文件静态编写，未在本机运行（环境约束禁止 go test）。

func buildProbeBody(t *testing.T, s *RelaySender, ask modelverify.Ask) map[string]json.RawMessage {
	t.Helper()
	spec, err := s.buildRelayRequest(ask)
	if err != nil {
		t.Fatalf("%s 构造入站请求失败: %v", s.requestModel, err)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(spec.body, &body); err != nil {
		t.Fatalf("%s 入站请求体不是 JSON 对象: %v（body=%s）", s.requestModel, err, spec.body)
	}
	return body
}

// probeThinkingObject 读出 body[key] 这个 JSON 对象；不存在时 ok=false。
func probeThinkingObject(t *testing.T, body map[string]json.RawMessage, key string) (map[string]any, bool) {
	t.Helper()
	raw, ok := body[key]
	if !ok {
		return nil, false
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("%s = %s 不是 JSON 对象: %v", key, raw, err)
	}
	return obj, true
}

func assertNoThinkingFields(t *testing.T, label string, body map[string]json.RawMessage) {
	t.Helper()
	for _, key := range []string{"reasoning_effort", "reasoning", "thinking"} {
		if raw, ok := body[key]; ok {
			t.Fatalf("%s 不得注入思考字段 %s: %s", label, key, raw)
		}
	}
}

// TestRelayProbeDisableThinkingChat 默认开思考的 chat 上游必须被显式压灭。
func TestRelayProbeDisableThinkingChat(t *testing.T) {
	for _, model := range []string{
		"deepseek-v4-pro",
		"deepseek-flash-0901",
		"openrouter/deepseek-v4-pro", // 厂商前缀同属 isDeepSeekThinkingCapable 口径
		"glm-4.6",
		"zai-glm-5-3",
	} {
		t.Run(model, func(t *testing.T) {
			s := relayShapeSender(inbound.InboundTypeOpenAIChat)
			s.requestModel = model
			body := buildProbeBody(t, s, modelverify.Ask{Prompt: "回复 OK"})
			if got := readJSONString(t, body["reasoning_effort"]); got != "none" {
				t.Fatalf("%s reasoning_effort = %q, want none（否则上游自己开思考、正文采空）", model, got)
			}
			if raw, ok := body["thinking"]; ok {
				t.Fatalf("%s chat 入站体不该自行携带 thinking（由出站按模型族翻译）: %s", model, raw)
			}
		})
	}
}

// TestRelayProbeDisableThinkingCrossNaming 交叉命名回归：Chat 的旧 GLM/zai 判定
// 不收窄（zai/claude-sonnet-4 在 Chat 上仍然命中），但 Responses/Anthropic 的
// **新增**注入必须排除 Claude 家族。
func TestRelayProbeDisableThinkingCrossNaming(t *testing.T) {
	t.Run("chat_legacy_glm_leg_unchanged", func(t *testing.T) {
		for _, model := range []string{"zai/claude-sonnet-4", "glm/claude-sonnet-4"} {
			s := relayShapeSender(inbound.InboundTypeOpenAIChat)
			s.requestModel = model
			body := buildProbeBody(t, s, modelverify.Ask{Prompt: "回复 OK"})
			if got := readJSONString(t, body["reasoning_effort"]); got != "none" {
				t.Fatalf("%s chat reasoning_effort = %q, want none（旧 GLM/zai 判定不得收窄）", model, got)
			}
		}
	})
	t.Run("responses_excludes_claude", func(t *testing.T) {
		s := relayShapeSender(inbound.InboundTypeOpenAIResponse)
		s.requestModel = "zai/claude-sonnet-4"
		assertNoThinkingFields(t, "responses zai/claude-sonnet-4", buildProbeBody(t, s, modelverify.Ask{Prompt: "回复 OK"}))
	})
	t.Run("anthropic_excludes_claude", func(t *testing.T) {
		s := relayShapeSender(inbound.InboundTypeAnthropic)
		s.requestModel = "zai/claude-sonnet-4"
		assertNoThinkingFields(t, "anthropic zai/claude-sonnet-4", buildProbeBody(t, s, modelverify.Ask{Prompt: "回复 OK"}))
	})
}

// TestRelayProbeDisableThinkingVendorPrefix 厂商前缀只是路由，不是型号语义：
// 判定必须看末段实际型号名。
//   - zai/sonnet-4 这类「前缀 + Claude 短别名」在 IsClaudeCodeModel 上会漏，
//     但 Responses/Anthropic 的新增注入必须排除它；
//   - zai/deepseek-reasoner 会先命中 "zai" 前缀，常开思考排除必须先于 GLM 判定；
//   - Chat 分支保留旧 GLM/zai 判定（这些名字仍写 reasoning_effort="none"）；
//     出站对 "zai/..." 全名同样命中 isGLMModel，applyGLMThinking（chat.go:855-878）
//     先把 none 转成 thinking:{"type":"disabled"} 再清空 effort —— 上游实际收到
//     thinking disabled。这是本轮改动之前就有的既有行为，不是本轮引入的回归，
//     这里只做 pin；
//   - 前缀 + 确认支持开关的 v4 型号仍然关思考（能力名单按**末段**实际型号名，
//     中间路由段不构成能力证据）。
func TestRelayProbeDisableThinkingVendorPrefix(t *testing.T) {
	newBranches := []struct {
		name        string
		inboundType inbound.InboundType
	}{
		{"responses", inbound.InboundTypeOpenAIResponse},
		{"anthropic", inbound.InboundTypeAnthropic},
	}
	t.Run("claude_short_alias_behind_prefix_excluded", func(t *testing.T) {
		for _, model := range []string{"zai/sonnet-4", "openrouter/sonnet-4-5", "zai/haiku-4-5"} {
			for _, br := range newBranches {
				s := relayShapeSender(br.inboundType)
				s.requestModel = model
				assertNoThinkingFields(t, model+" 的 "+br.name+" 分支",
					buildProbeBody(t, s, modelverify.Ask{Prompt: "回复 OK"}))
			}
		}
	})
	t.Run("always_thinking_behind_prefix_excluded", func(t *testing.T) {
		for _, model := range []string{"zai/deepseek-reasoner", "zai/deepseek-r1", "zai/deepseek-r2-pro"} {
			for _, br := range newBranches {
				s := relayShapeSender(br.inboundType)
				s.requestModel = model
				assertNoThinkingFields(t, model+" 的 "+br.name+" 分支",
					buildProbeBody(t, s, modelverify.Ask{Prompt: "回复 OK"}))
			}
		}
	})
	t.Run("chat_legacy_glm_leg_still_wins", func(t *testing.T) {
		// Chat 分支按约定保留旧 GLM/zai 判定：这些名字仍写 reasoning_effort="none"。
		// 注意出站**不是**"自行剥离"："zai/..." 全名同样命中 isGLMModel，
		// applyGLMThinking（chat.go:855-878）先把 none 转成 thinking:{"type":"disabled"}
		// 再清空 effort，上游实际收到 thinking disabled。这是本轮之前就有的既有
		// 行为（不是本次回归），这里只做 pin。
		for _, model := range []string{"zai/sonnet-4", "zai/deepseek-reasoner"} {
			s := relayShapeSender(inbound.InboundTypeOpenAIChat)
			s.requestModel = model
			body := buildProbeBody(t, s, modelverify.Ask{Prompt: "回复 OK"})
			if got := readJSONString(t, body["reasoning_effort"]); got != "none" {
				t.Fatalf("%s chat reasoning_effort = %q, want none（旧 GLM/zai 判定保留）", model, got)
			}
		}
	})
	t.Run("capable_alias_behind_prefix_still_disabled", func(t *testing.T) {
		for _, br := range newBranches {
			s := relayShapeSender(br.inboundType)
			s.requestModel = "zai/deepseek-v4-pro"
			body := buildProbeBody(t, s, modelverify.Ask{Prompt: "回复 OK"})
			if br.inboundType == inbound.InboundTypeOpenAIResponse {
				reasoning, ok := probeThinkingObject(t, body, "reasoning")
				if !ok {
					t.Fatalf("zai/deepseek-v4-pro 的 responses 分支必须带 reasoning: %v", body)
				}
				if effort, _ := reasoning["effort"].(string); effort != "none" {
					t.Fatalf("zai/deepseek-v4-pro reasoning.effort = %v, want none", reasoning["effort"])
				}
				continue
			}
			thinking, ok := probeThinkingObject(t, body, "thinking")
			if !ok {
				t.Fatalf("zai/deepseek-v4-pro 的 anthropic 分支必须带 thinking: %v", body)
			}
			if typ, _ := thinking["type"].(string); typ != "disabled" {
				t.Fatalf("zai/deepseek-v4-pro thinking.type = %v, want disabled", thinking["type"])
			}
		}
	})
}

// TestRelayProbeDisableThinkingResponses Responses 分支写 reasoning.effort=none。
func TestRelayProbeDisableThinkingResponses(t *testing.T) {
	for _, model := range []string{"deepseek-v4-pro", "glm-4.6", "zai-glm-5-3"} {
		t.Run(model, func(t *testing.T) {
			s := relayShapeSender(inbound.InboundTypeOpenAIResponse)
			s.requestModel = model
			body := buildProbeBody(t, s, modelverify.Ask{Prompt: "回复 OK"})
			reasoning, ok := probeThinkingObject(t, body, "reasoning")
			if !ok {
				t.Fatalf("%s Responses 探针必须带 reasoning 关思考意图, body=%v", model, body)
			}
			if effort, _ := reasoning["effort"].(string); effort != "none" {
				t.Fatalf("%s reasoning.effort = %v, want none", model, reasoning["effort"])
			}
		})
	}
}

// TestRelayProbeDisableThinkingAnthropic Anthropic 分支写 thinking.type=disabled。
func TestRelayProbeDisableThinkingAnthropic(t *testing.T) {
	for _, model := range []string{"deepseek-v4-pro", "glm-4.6", "zai-glm-5-3"} {
		t.Run(model, func(t *testing.T) {
			s := relayShapeSender(inbound.InboundTypeAnthropic)
			s.requestModel = model
			body := buildProbeBody(t, s, modelverify.Ask{Prompt: "回复 OK"})
			thinking, ok := probeThinkingObject(t, body, "thinking")
			if !ok {
				t.Fatalf("%s Anthropic 探针必须带 thinking 关思考意图, body=%v", model, body)
			}
			if typ, _ := thinking["type"].(string); typ != "disabled" {
				t.Fatalf("%s thinking.type = %v, want disabled", model, thinking["type"])
			}
			if _, ok := thinking["budget_tokens"]; ok {
				t.Fatalf("%s 关闭形态绝不能带 budget_tokens: %v", model, thinking)
			}
		})
	}
}

// TestRelayProbeDisableThinkingCreativeWins 创作档（鹈鹕）优先，关思考不覆盖它。
func TestRelayProbeDisableThinkingCreativeWins(t *testing.T) {
	t.Run("chat_medium", func(t *testing.T) {
		for _, model := range []string{"deepseek-v4-pro", "glm-4.6"} {
			s := relayShapeSender(inbound.InboundTypeOpenAIChat)
			s.requestModel = model
			s.SetCreativeThinkingDefaults(true)
			body := buildProbeBody(t, s, modelverify.Ask{Prompt: "画一只鹈鹕"})
			if got := readJSONString(t, body["reasoning_effort"]); got != "medium" {
				t.Fatalf("%s creative reasoning_effort = %q, want medium", model, got)
			}
		}
	})
	t.Run("responses_medium", func(t *testing.T) {
		s := relayShapeSender(inbound.InboundTypeOpenAIResponse)
		s.requestModel = "deepseek-v4-pro"
		s.SetCreativeThinkingDefaults(true)
		body := buildProbeBody(t, s, modelverify.Ask{Prompt: "画一只鹈鹕"})
		reasoning, ok := probeThinkingObject(t, body, "reasoning")
		if !ok {
			t.Fatalf("creative Responses 必须带 reasoning: %v", body)
		}
		if effort, _ := reasoning["effort"].(string); effort != "medium" {
			t.Fatalf("creative reasoning.effort = %v, want medium", reasoning["effort"])
		}
	})
	t.Run("anthropic_unchanged", func(t *testing.T) {
		// SetCreativeThinkingDefaults 的契约是 Anthropic 保持现状；关思考也不许
		// 反过来给创作档塞 thinking disabled。
		s := relayShapeSender(inbound.InboundTypeAnthropic)
		s.requestModel = "deepseek-v4-pro"
		s.SetCreativeThinkingDefaults(true)
		body := buildProbeBody(t, s, modelverify.Ask{Prompt: "画一只鹈鹕"})
		if raw, ok := body["thinking"]; ok {
			t.Fatalf("creative Anthropic 分支不该带 thinking: %s", raw)
		}
	})
}

// TestRelayProbeDisableThinkingRespectsExplicitAsk 探针显式要思考时不得被压灭。
func TestRelayProbeDisableThinkingRespectsExplicitAsk(t *testing.T) {
	t.Run("responses_explicit_no_injection", func(t *testing.T) {
		s := relayShapeSender(inbound.InboundTypeOpenAIResponse)
		s.requestModel = "deepseek-v4-pro"
		body := buildProbeBody(t, s, modelverify.Ask{Prompt: "hi", Thinking: true})
		if raw, ok := body["reasoning"]; ok {
			t.Fatalf("ask.Thinking 为真时不得写关思考 reasoning: %s", raw)
		}
	})
	t.Run("anthropic_explicit_enabled", func(t *testing.T) {
		s := relayShapeSender(inbound.InboundTypeAnthropic)
		s.requestModel = "deepseek-v4-pro"
		body := buildProbeBody(t, s, modelverify.Ask{Prompt: "hi", Thinking: true})
		thinking, ok := probeThinkingObject(t, body, "thinking")
		if !ok {
			t.Fatalf("ask.Thinking 为真必须带 thinking: %v", body)
		}
		if typ, _ := thinking["type"].(string); typ != "enabled" {
			t.Fatalf("thinking.type = %v, want enabled", thinking["type"])
		}
		if budget, _ := thinking["budget_tokens"].(float64); int(budget) != 1024 {
			t.Fatalf("budget_tokens = %v, want 1024", thinking["budget_tokens"])
		}
	})
}

// TestRelayProbeDisableThinkingClaudeUnchanged Claude 型号三分支行为一字不变。
func TestRelayProbeDisableThinkingClaudeUnchanged(t *testing.T) {
	branches := []struct {
		name        string
		inboundType inbound.InboundType
	}{
		{"chat", inbound.InboundTypeOpenAIChat},
		{"responses", inbound.InboundTypeOpenAIResponse},
		{"anthropic", inbound.InboundTypeAnthropic},
	}
	for _, model := range []string{"claude-sonnet-4", "opus-5-5"} {
		for _, br := range branches {
			t.Run(model+"_"+br.name, func(t *testing.T) {
				s := relayShapeSender(br.inboundType)
				s.requestModel = model
				assertNoThinkingFields(t, model+" 的 "+br.name+" 分支", buildProbeBody(t, s, modelverify.Ask{Prompt: "回复 OK"}))
			})
		}
	}
	// Claude 显式要思考：仍是 enabled + 1024（与改动前完全一致）。
	t.Run("claude_anthropic_explicit", func(t *testing.T) {
		s := relayShapeSender(inbound.InboundTypeAnthropic)
		s.requestModel = "claude-sonnet-4"
		body := buildProbeBody(t, s, modelverify.Ask{Prompt: "hi", Thinking: true})
		thinking, ok := probeThinkingObject(t, body, "thinking")
		if !ok {
			t.Fatalf("claude 显式思考必须带 thinking: %v", body)
		}
		if typ, _ := thinking["type"].(string); typ != "enabled" {
			t.Fatalf("thinking.type = %v, want enabled", thinking["type"])
		}
		if budget, _ := thinking["budget_tokens"].(float64); int(budget) != 1024 {
			t.Fatalf("budget_tokens = %v, want 1024", budget)
		}
	})
}

// TestRelayProbeDisableThinkingRSeriesOverlap R 系判定必须先于 v4 前缀判定：
// deepseek-r1-router/deepseek-v4-pro 同时命中 "/deepseek-v4" 与出站的
// deepseek-r\d+（chat.go:367），出站 isDeepSeekReasonerModel 会先清空
// ReasoningEffort 并返回（chat.go:579-583），所以注入了也是被静默吞掉 → 一律不注入。
func TestRelayProbeDisableThinkingRSeriesOverlap(t *testing.T) {
	branches := []struct {
		name        string
		inboundType inbound.InboundType
	}{
		{"chat", inbound.InboundTypeOpenAIChat},
		{"responses", inbound.InboundTypeOpenAIResponse},
		{"anthropic", inbound.InboundTypeAnthropic},
	}
	for _, model := range []string{"deepseek-r1-router/deepseek-v4-pro", "deepseek-r2"} {
		for _, br := range branches {
			t.Run(model+"_"+br.name, func(t *testing.T) {
				s := relayShapeSender(br.inboundType)
				s.requestModel = model
				assertNoThinkingFields(t, model+" 的 "+br.name+" 分支", buildProbeBody(t, s, modelverify.Ask{Prompt: "回复 OK"}))
			})
		}
	}
}

// TestRelayProbeDisableThinkingLegacyDeepSeekUntouched 自带思考/不在能力名单的
// DeepSeek 型号不得注入任何思考字段：发了不是被剥离就是 400。
func TestRelayProbeDisableThinkingLegacyDeepSeekUntouched(t *testing.T) {
	branches := []struct {
		name        string
		inboundType inbound.InboundType
	}{
		{"chat", inbound.InboundTypeOpenAIChat},
		{"responses", inbound.InboundTypeOpenAIResponse},
		{"anthropic", inbound.InboundTypeAnthropic},
	}
	for _, model := range []string{
		"deepseek-chat",     // 不在 isDeepSeekThinkingCapable，chat.go:589-593 会清 reasoning_effort
		"deepseek-r1",       // 自带思考
		"deepseek-reasoner", // 自带思考
		"deepseek-v4-thinking",
	} {
		for _, br := range branches {
			t.Run(model+"_"+br.name, func(t *testing.T) {
				s := relayShapeSender(br.inboundType)
				s.requestModel = model
				assertNoThinkingFields(t, model+" 的 "+br.name+" 分支", buildProbeBody(t, s, modelverify.Ask{Prompt: "回复 OK"}))
			})
		}
	}
}

// TestRelayProbeDisableThinkingChatRespectsExplicitAsk Chat 的**新增** DeepSeek 分支
// 必须尊重 ask.Thinking（探针显式要思考时不写 none）；GLM 的旧口径按约定不动。
func TestRelayProbeDisableThinkingChatRespectsExplicitAsk(t *testing.T) {
	t.Run("deepseek_explicit_thinking_no_injection", func(t *testing.T) {
		s := relayShapeSender(inbound.InboundTypeOpenAIChat)
		s.requestModel = "deepseek-v4-pro"
		body := buildProbeBody(t, s, modelverify.Ask{Prompt: "hi", Thinking: true})
		if raw, ok := body["reasoning_effort"]; ok {
			t.Fatalf("deepseek 显式要思考时 Chat 分支不得写 reasoning_effort: %s", raw)
		}
	})
	t.Run("glm_legacy_has_no_ask_thinking_guard", func(t *testing.T) {
		// GLM 的旧 Chat 口径从来不看 ask.Thinking，本轮按约定保留（改它即是回归）。
		s := relayShapeSender(inbound.InboundTypeOpenAIChat)
		s.requestModel = "glm-4.6"
		body := buildProbeBody(t, s, modelverify.Ask{Prompt: "hi", Thinking: true})
		if got := readJSONString(t, body["reasoning_effort"]); got != "none" {
			t.Fatalf("glm 旧口径 reasoning_effort = %q, want none（旧行为保留）", got)
		}
	})
}

// TestRelayProbeDisableThinkingRouteSegmentNotCapability 中间路由段不是型号证据：
// router/deepseek-v4-route/deepseek-chat 的实际型号是普通 deepseek-chat（不支持思考
// 开关），按末段判定 → 三分支都不注入；末段真是 v4/flash 的仍然关思考。
func TestRelayProbeDisableThinkingRouteSegmentNotCapability(t *testing.T) {
	branches := []struct {
		name        string
		inboundType inbound.InboundType
	}{
		{"chat", inbound.InboundTypeOpenAIChat},
		{"responses", inbound.InboundTypeOpenAIResponse},
		{"anthropic", inbound.InboundTypeAnthropic},
	}
	for _, br := range branches {
		t.Run("not_capable_"+br.name, func(t *testing.T) {
			s := relayShapeSender(br.inboundType)
			s.requestModel = "router/deepseek-v4-route/deepseek-chat"
			assertNoThinkingFields(t, "router/deepseek-v4-route/deepseek-chat 的 "+br.name+" 分支",
				buildProbeBody(t, s, modelverify.Ask{Prompt: "回复 OK"}))
		})
	}
	t.Run("capable_last_segment_still_disabled", func(t *testing.T) {
		s := relayShapeSender(inbound.InboundTypeOpenAIResponse)
		s.requestModel = "router/my-route/deepseek-v4-pro"
		body := buildProbeBody(t, s, modelverify.Ask{Prompt: "回复 OK"})
		reasoning, ok := probeThinkingObject(t, body, "reasoning")
		if !ok {
			t.Fatalf("router/my-route/deepseek-v4-pro 必须带 reasoning: %v", body)
		}
		if effort, _ := reasoning["effort"].(string); effort != "none" {
			t.Fatalf("reasoning.effort = %v, want none", reasoning["effort"])
		}
	})
}
