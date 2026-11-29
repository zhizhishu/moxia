package modeltest

// U1（unify-base-1130）：固定 Key 探针的出站基线。
//
// 计划要求（unify-base-1130-plan.md「U1 · 生产基线和探针基线」）：固定 Key 对照用
// **一渠道两把假 Key、映射源与直连模型名不同**，清楚证明
//   1. 选的是指定的那一把 Key（探针取渠道第一把可用 Key，不随机、不轮换）；
//   2. 探针**只出站一次**（不换 Key 重试、不换渠道、不走救援）；
//   3. 模型**不二次映射**（调用方给的已经是上游模型名，探针原样写进 body）；
//   4. Anthropic 渠道的检测预算固定 64000；
//   5. cloaked Codex 探针带着自己的 instructions 与**精确四个**工具；
//   6. 默认不夹带生产计费与救援（探针不落生产转发日志、只发一次）。
//
// 采集方式沿用本包既有手法（fingerprint_probe_shape_test.go 的 rawCaptureServer）：
// 自建 TCP 上游，逐行读原始请求头（顺序 + 大小写都是线上字节）与 body。探针是
// modeltest 自己的发送实现（runner.go 的 testChannelKey），这里钉的正是它今天真正
// 发出去的东西——U3 把探针切到 relay 的共用出站准备后，本文件必须继续通过，或者
// 差异经批准进白名单。
//
// TODO-U3：本文件与 internal/relay/production_wire_baseline_test.go 有两条刻意的
// 现状差异——探针固定 max_tokens=64000（生产透传调用方自己的值）、探针带自己的
// instructions + 4 工具（生产补 Claude/Codex CLI 的完整工具表）。U3 合到共用准备时
// 这两条要么消失、要么必须显式进白名单。

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/zhizhishu/octopus/internal/db"
	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/modelverify"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

const (
	// probeFixedKeyA 是渠道上的第一把假 Key：探针必须选它。
	probeFixedKeyA = "sk-probe-fixed-key-a-not-real"
	// probeFixedKeyB 是第二把假 Key：探针一次尝试，绝不许用它。
	probeFixedKeyB = "sk-probe-fixed-key-b-not-real"
	// probeFixedPrompt 是固定题面（不走 defaultPromptSentinel，免得被随机出题替换）。
	probeFixedPrompt = "probe fixed key baseline: answer with exactly OK."
)

// probeFixedKeyCase 是一个渠道族下的固定 Key 探针基线单元。
type probeFixedKeyCase struct {
	name string
	// channelType / cloakMode 决定出站身份（cloak 开＝CLI 身份全开）。
	channelType outbound.OutboundType
	cloakMode   string
	endpoint    string
	// routeSource 是渠道 ModelMapping 的映射源（客户端会写的名字），故意与
	// directModel 不同：证明探针不会拿它做第二次映射。
	routeSource string
	// directModel 是调用方直接交给探针的上游模型名。
	directModel string
	// decoyMappedModel 是"探针若又映射一次"会出现的名字，任何位置都不许出现。
	decoyMappedModel string
	// reply 返回一整份 HTTP 响应（探针默认流式，所以是 SSE）。
	reply func(string) string
	// wantRequestLine 是上游请求行（path + query 精确到值）。
	wantRequestLine string
	// wantWireFamily 是明文头块形态：claude / codex / go。
	wantWireFamily string
	// wantMaxTokens 是 body 里必须等于该值的 max_tokens（"" 表示不校验）。
	wantMaxTokens string
	// wantInstructions 表示 body 必须带探针自己的 instructions。
	wantInstructions bool
	// wantTools 是 body 里必须精确出现的工具名（顺序即数组顺序）。
	wantTools []string
}

func probeFixedKeyCases() []probeFixedKeyCase {
	return []probeFixedKeyCase{
		{
			// Anthropic 渠道（cloak auto）：claude-cli 身份 + 固定 64000 预算。
			name:             "anthropic_cloaked",
			channelType:      outbound.OutboundTypeAnthropic,
			endpoint:         "anthropic_messages",
			routeSource:      "probe/claude-route",
			directModel:      "claude-opus-4-8",
			decoyMappedModel: "wire-should-never-be-mapped-twice",
			reply:            fpAnthropicSSE,
			wantRequestLine:  "POST /v1/messages?beta=true HTTP/1.1",
			wantWireFamily:   "claude",
			wantMaxTokens:    "64000",
		},
		{
			// Codex Responses 渠道（cloak auto）：codex 身份 + 探针自己的
			// instructions 与精确四个工具。
			name:             "codex_cloaked",
			channelType:      outbound.OutboundTypeOpenAIResponse,
			endpoint:         "openai_responses",
			routeSource:      "probe/codex-route",
			directModel:      "gpt-5.6-sol",
			decoyMappedModel: "wire-should-never-be-mapped-twice",
			reply:            fpResponsesSSE,
			wantRequestLine:  "POST /v1/responses HTTP/1.1",
			wantWireFamily:   "codex",
			wantInstructions: true,
			wantTools: []string{
				"shell_command",
				"update_plan",
				"request_user_input",
				"view_image",
			},
		},
	}
}

// TestProbeOutboundFixedChannelKeyAndModel 是固定 Key 探针的出站基线。
func TestProbeOutboundFixedChannelKeyAndModel(t *testing.T) {
	for _, tc := range probeFixedKeyCases() {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			ctx := setupModelTestDB(t)
			srv := newRawCaptureServer(t, func(int) string { return tc.reply("OK") })

			channel := dbmodel.Channel{
				Name:    "probe-fixed-" + tc.name,
				Type:    tc.channelType,
				Enabled: true,
				Model:   tc.directModel,
				Cloak:   dbmodel.ChannelCloak{Mode: tc.cloakMode},
				BaseUrls: []dbmodel.BaseUrl{
					{URL: srv.url()},
				},
				// 一渠道两把假 Key：探针取第一把可用 Key，且只尝试一次。
				Keys: []dbmodel.ChannelKey{
					{Enabled: true, ChannelKey: probeFixedKeyA},
					{Enabled: true, ChannelKey: probeFixedKeyB},
				},
				// 映射源（客户端名）→ 上游名，另加一条"上游名→诱饵"的反向陷阱：
				// 探针若对已经映射过的名字再映射一次，body 里就会出现诱饵。
				ModelMapping: map[string]string{
					tc.routeSource:      tc.directModel,
					tc.directModel:      tc.decoyMappedModel,
					tc.decoyMappedModel: tc.directModel,
				},
			}
			if err := op.ChannelCreate(&channel, ctx); err != nil {
				t.Fatalf("创建渠道失败: %v", err)
			}
			stored, err := op.ChannelGet(channel.ID, ctx)
			if err != nil {
				t.Fatalf("回读渠道失败: %v", err)
			}

			// 固定 Key 探针：模型名由调用方直接给（已经是上游名）。
			sender, err := NewProbeSender(*stored, tc.directModel, tc.endpoint)
			if err != nil {
				t.Fatalf("创建固定 Key 探针失败: %v", err)
			}
			response, err := sender.Ask(ctx, modelverify.Ask{Prompt: probeFixedPrompt})
			if err != nil {
				t.Fatalf("探针没跑通: %v", err)
			}
			if !strings.Contains(response.Content, "OK") {
				t.Fatalf("探针没解析出上游回答，实际 %q", response.Content)
			}

			// —— 探针一次尝试：不换 Key、不换渠道、不走救援 ——
			captured := srv.captured()
			if len(captured) != 1 {
				t.Fatalf("固定 Key 探针必须只出站一次（换 Key/救援会把基线字节盖掉），实际 %d 次", len(captured))
			}
			request := captured[0]

			if request.requestLine != tc.wantRequestLine {
				t.Fatalf("上游请求行 = %q，基线是 %q", request.requestLine, tc.wantRequestLine)
			}
			if family := probeWireFamily(request.headerNames()); family != tc.wantWireFamily {
				t.Fatalf("明文头块形态 = %s，基线是 %s（原始头名 %v）", family, tc.wantWireFamily, request.headerNames())
			}

			// —— 指定的那一把 Key：只出现在认证头里，另一把一次都不许出现 ——
			if got := probeRawHeader(request, "authorization"); got != "Bearer "+probeFixedKeyA {
				t.Fatalf("认证头必须是指定的第一把 Key，实际 Authorization = %q", got)
			}
			if got := probeRawHeader(request, "x-api-key"); got != "" {
				t.Fatalf("cloaked 渠道只发 Authorization（认证互斥），不该出现 x-api-key = %q", got)
			}
			if strings.Contains(string(request.body), probeFixedKeyA) {
				t.Fatalf("Key 只能出现在认证头，不许进请求体")
			}
			for _, line := range request.headers {
				if strings.Contains(line, probeFixedKeyB) {
					t.Fatalf("探针用了第二把 Key（说明它不止一次尝试）: %s", line)
				}
			}
			if strings.Contains(request.requestLine, probeFixedKeyB) {
				t.Fatalf("第二把 Key 出现在上游 URL 里: %s", request.requestLine)
			}

			// —— 模型不二次映射：body 里就是调用方给的上游名 ——
			skeleton := jsonSkeleton(t, request.body)
			if !hasPrefixLine(skeleton, "$.model="+tc.directModel) {
				t.Fatalf("body 的 model 必须是直连上游名 %q（不二次映射），实际骨架 %v", tc.directModel, skeleton)
			}
			for _, banned := range []string{tc.routeSource, tc.decoyMappedModel} {
				if strings.Contains(string(request.body), banned) {
					t.Fatalf("body 里出现了不该有的模型名 %q（映射源或二次映射的诱饵）\nbody=%s", banned, request.body)
				}
			}
			// 探针默认流式（真 CLI 也流式），这条同时是"上游被请求流式"的证据。
			if !hasPrefixLine(skeleton, "$.stream=true") {
				t.Fatalf("探针必须按 CLI 形状请求流式，实际骨架 %v", skeleton)
			}
			if tc.wantMaxTokens != "" && !hasPrefixLine(skeleton, "$.max_tokens="+tc.wantMaxTokens) {
				t.Fatalf("Anthropic 检测预算必须固定 %s（生产是透传调用方自己的值，TODO-U3），实际骨架 %v", tc.wantMaxTokens, skeleton)
			}
			if tc.wantInstructions {
				if !hasPrefixLine(skeleton, "$.instructions=") {
					t.Fatalf("cloaked Codex 探针必须带自己的 instructions，实际骨架 %v", skeleton)
				}
				if !probeBodyHasText(request.body, defaultCodexInstructions) {
					t.Fatalf("instructions 必须是探针自己的那一份，实际 body=%s", request.body)
				}
			}
			if len(tc.wantTools) > 0 {
				// 精确四个工具：多一个、少一个、换一个都算形状漂移。
				for index, name := range tc.wantTools {
					want := "$.tools[" + strconv.Itoa(index) + "].name=" + name
					if !hasPrefixLine(skeleton, want) {
						t.Fatalf("探针工具表第 %d 个必须是 %q，实际骨架 %v", index+1, name, skeleton)
					}
				}
				if hasPrefixLine(skeleton, "$.tools["+strconv.Itoa(len(tc.wantTools))+"]") {
					t.Fatalf("探针工具必须**精确 %d 个**，实际多了第 %d 个：%v", len(tc.wantTools), len(tc.wantTools)+1, skeleton)
				}
				// 上面两条断言读的是 jsonSkeleton 的叶子行：工具若是个空对象/空数组，
				// 就没有 "$.tools[i].name" 这一行，挤在末尾的空容器条目会看不见。
				// 数组长度不看元素内容，所以再钉一条条数（U1 自查：不让本用例侥幸绿）。
				var toolEnvelope struct {
					Tools []json.RawMessage `json:"tools"`
				}
				if err := json.Unmarshal(request.body, &toolEnvelope); err != nil {
					t.Fatalf("拆解探针 body 的 tools 失败: %v\nbody=%s", err, request.body)
				}
				if len(toolEnvelope.Tools) != len(tc.wantTools) {
					t.Fatalf("探针工具必须**精确 %d 个**（含空容器条目也算），实际 %d 个", len(tc.wantTools), len(toolEnvelope.Tools))
				}
			}

			// —— 默认不夹带生产计费：探针不落生产转发日志 ——
			var relayLogs int64
			if err := db.GetDB().Model(&dbmodel.RelayLog{}).Count(&relayLogs).Error; err != nil {
				t.Fatalf("统计转发日志失败: %v", err)
			}
			if relayLogs != 0 {
				t.Fatalf("固定 Key 探针不许夹带生产计费：转发日志应为 0 条，实际 %d 条", relayLogs)
			}
		})
	}
}

// probeRawHeader 在原始头行里按名字（大小写不敏感）取第一个值。
func probeRawHeader(request rawRequest, name string) string {
	for _, line := range request.headers {
		headerName, value, ok := strings.Cut(line, ":")
		if !ok || !strings.EqualFold(strings.TrimSpace(headerName), name) {
			continue
		}
		return strings.TrimSpace(value)
	}
	return ""
}

// probeWireFamily 判明文头块形态（与 relay 侧同一判据）：claude 补 Connection，
// codex 头名全小写，其它是 Go 自己的序列化（Host 在最前）。
func probeWireFamily(rawNames []string) string {
	hasConnection, allLower, hasLowerHost := false, len(rawNames) > 0, false
	for _, name := range rawNames {
		if name == "Connection" {
			hasConnection = true
		}
		if name != strings.ToLower(name) {
			allLower = false
		}
		if name == "host" {
			hasLowerHost = true
		}
	}
	switch {
	case hasConnection:
		return "claude"
	case allLower && hasLowerHost:
		return "codex"
	case len(rawNames) > 0 && rawNames[0] == "Host":
		return "go"
	default:
		return "other"
	}
}

// probeBodyHasText 判断 body 原文里是否带着某段文字（instructions 这类长句用）。
func probeBodyHasText(body []byte, want string) bool {
	return want != "" && strings.Contains(string(body), want)
}
