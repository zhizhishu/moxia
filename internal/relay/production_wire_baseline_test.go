package relay

// U1（unify-base-1130）：生产出站基线。
//
// 目的：在**正常生产入口**（relay.Handler，relay.go:1562–1754 的 forward、
// 2727–2746 的 copyHeaders、2824–2912 的 sendRequest）采集假上游真正收到的
// method / 完整 path+query / 头（名字、大小写、顺序、取值）/ body 原始字节 /
// 实际流式模式，把它们逐条钉死。U2/U3 要把整装阶段提炼成共用准备、把检测与探针
// 切过去，届时任何一个字节的形状漂移都必须在这里报红——所以这份基线只认「今天
// 生产真的发出去的东西」，不认任何"应该长什么样"。
//
// 采集方式：假上游是 127.0.0.1 上的 http.Server，但用 internal/telemetry 的
// Listener+Handler 包一层，于是能拿到**原始头名序列（顺序 + 大小写）**——net/http
// 的 r.Header 是规范化的 map，抓不到大小写与顺序（同一手法见
// telemetry_outbound_unchanged_test.go，那里用它证明遥测不改出站字节）。
//
// 凭据与域名：渠道 base url 全部是本机假上游，key 全是假 key，请求不碰任何真实上游。
// 本机回环地址对所有"官方 host"判定（isOfficialAnthropicBase /
// isOpenAIOfficialChatBase / isGLMToolStreamingHost ...）都是否，因此走的是中性
// 第三方分支——这正是我们要钉的那条生产形状。
//
// 关于 HTTP→HTTPS 跳转：本文件的七个样本都让假上游直接应答，不走跳转；生产侧
// 「同主机 301 → https 仍按原方法带原 body 重发」由
// helper.DoPreserveMethodRedirect 的既有用例（internal/helper/redirect_test.go）用
// 假 transport 钉住——本文件不为了凑一条跳转样本去接真 HTTPS 上游，也不改生产
// 代码加注入缝。计划里「一次出站尝试可能两次物理 HTTP 请求」的计数属于探针/U3 的
// 验收范围。
//
// TLS face / 代理 / 头序的字节细节不在这里重复抓：ClientHello 与 h2/h1 头序由现有
// 客户端测试钉住（internal/client/tls_faces_test.go、http1_header_order_test.go、
// plain_h1_face_test.go、internal/helper/channel_face_test.go、
// plain_http1_face_test.go）。本文件钉的是**生产入口把面容/身份/头常量喂对了没有**：
// 明文线上头块的三档形态（claude 补 Connection、codex 全小写、其它走 Go 自己的
// 序列化）是同一份 tlsFamilyForDial 判定的产物，与 uTLS 握手用的是同一个 face
// （见 internal/client/header_order.go 与 utls_transport.go 的注释），所以头块形态
// 就是面容在上游可见的等价证据。
//
// 断言口径（U1 现状断言）：
//   - 每族一条用例，必须**恰好一次**上游请求（多一次就说明有换渠道/换 key/救援，
//     基线会被第二次请求的字节掩盖）；
//   - path 与 query 精确到值；认证只允许出现在各自协议的那一处（Anthropic 两个
//     头互斥、OpenAI 系 Bearer、Gemini 走 ?key=），下游客户端带来的 octopus 凭据
//     一个字节都不许出现在上游；
//   - body 只按"明确动态值白名单"以外的路径钉取值（model / stream / max_tokens /
//     思考与身份块的在场），另加"必须出现 / 必须不出现"的文字断言；逐请求现场生成
//     的会话标识（会话 uuid、metadata.user_id、prompt_cache_key、
//     x-codex-turn-metadata 里的时间戳）不参与比较，理由与
//     internal/modeltest/packing_parity_test.go 的白名单相同：真实 CLI 每次也都不同。
//   - 有一处刻意的现状差异，用显式断言留给 U3：生产的 max_tokens 透传调用方自己的
//     值，探针固定 64000（见 TestProbeOutboundFixedChannelKeyAndModel）。TODO-U3：
//     探针切到共用准备后，这条差异要么消失、要么必须经批准进白名单。

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"

	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/relay/balancer"
	"github.com/zhizhishu/octopus/internal/telemetry"
	"github.com/zhizhishu/octopus/internal/transformer/inbound"
	transformermodel "github.com/zhizhishu/octopus/internal/transformer/model"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

const (
	// prodWireClientCredential 是下游客户端带给 octopus 的那把 key（假 key）。
	// ho-by-hop 过滤必须把它挡在上游之外：它出现在任何上游头/路径/body 里都算泄漏。
	prodWireClientCredential = "sk-octopus-client-downstream-not-a-real-key"
	// prodWireChannelKeyA 是渠道自己的假 key：只允许出现在该协议的认证位置。
	prodWireChannelKeyA = "sk-wire-channel-key-a-not-real"
)

// prodWireShot 是一次被假上游截获的生产出站请求。
type prodWireShot struct {
	method     string
	requestURI string      // path + query，原样
	header     http.Header // 实际头取值（名字被 Go 规范化）
	rawNames   []string    // 原始头名：顺序与大小写都是线上字节
	body       []byte
}

// prodWireUpstream 是只记录、按用例回一份固定应答的假上游。
type prodWireUpstream struct {
	mu    sync.Mutex
	shots []prodWireShot
	url   string
}

func newProdWireUpstream(t *testing.T, reply func(http.ResponseWriter)) *prodWireUpstream {
	t.Helper()
	upstream := &prodWireUpstream{}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听假上游失败: %v", err)
	}
	srv := &http.Server{
		ConnContext: telemetry.ConnContext,
		Handler: telemetry.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, errRead := io.ReadAll(r.Body)
			if errRead != nil {
				t.Errorf("读取上游请求体失败: %v", errRead)
			}
			names, ok := telemetry.RawHeaderNames(r)
			if !ok {
				t.Errorf("假上游拿不到原始头名顺序: %s %s", r.Method, r.URL.RequestURI())
			}
			upstream.mu.Lock()
			upstream.shots = append(upstream.shots, prodWireShot{
				method:     r.Method,
				requestURI: r.URL.RequestURI(),
				header:     r.Header.Clone(),
				rawNames:   append([]string(nil), names...),
				body:       body,
			})
			upstream.mu.Unlock()
			reply(w)
		})),
	}
	go func() { _ = srv.Serve(telemetry.Listener{Listener: ln}) }()
	t.Cleanup(func() { _ = srv.Close() })
	upstream.url = "http://" + ln.Addr().String()
	return upstream
}

func (u *prodWireUpstream) baseURL() string { return u.url }

func (u *prodWireUpstream) captured() []prodWireShot {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]prodWireShot(nil), u.shots...)
}

// prodWireCase 是一个渠道族下的生产出站基线单元。
type prodWireCase struct {
	name string
	// channel 是被测渠道；BaseUrls / Keys 由用例填充（都指向本机假上游、假凭据）。
	channel dbmodel.Channel
	// inboundType / inboundPath / inboundBody 是下游客户端发给 octopus 的请求。
	inboundType inbound.InboundType
	inboundPath string
	inboundBody string
	// reply 是假上游对这一次出站请求的应答（SSE 或 JSON，按协议给）。
	reply func(http.ResponseWriter)
	// wantPath / wantQuery 是上游 URL 的精确形状（query 为空表示必须没有 query）。
	wantPath  string
	wantQuery map[string]string
	// wantWireFamily 是明文头块形态：claude（补 Connection、Host 规范大小写）/
	// codex（头名全小写、无 Connection）/ go（Go 自己的序列化，Host 在最前）。
	wantWireFamily string
	// wantAuthHeader / wantAuthValue 是被允许携带渠道 key 的那一处认证。
	wantAuthHeader string
	wantAuthValue  string
	// wantExtraAuthHeaders 是另外还必须带着同一把渠道 key 的头（Anthropic 在
	// cloak 关时回到"两个头都发"的历史形状）。
	wantExtraAuthHeaders map[string]string
	// wantNoAuthHeaders 是该协议下必须**不**出现的认证头（头名互斥）。
	wantNoAuthHeaders []string
	// wantUA 是必须出现的 User-Agent 取值（用 model 包的常量，不抄字符串）。
	wantUA string
	// wantCodexPair 表示 Originator 必须与 User-Agent 首段配对（codex 身份）。
	wantCodexPair bool
	// wantRawNames 是必须出现的原始头名（大小写敏感）。
	wantRawNames []string
	// wantNoRawNamesFold 是必须不出现的原始头名（大小写不敏感）。
	wantNoRawNamesFold []string
	// wantNoRawNames 是必须不出现的原始头名（大小写敏感）。
	wantNoRawNames []string
	// wantBodyPaths 是 body 里必须精确等于该值的路径：叶子路径比起取值，容器路径
	// 比种类标记（prodWireObjectValue / prodWireArrayValue）。
	wantBodyPaths map[string]string
	// wantBodyPresent 是 body 里必须出现（取值与种类都不钉）的路径。
	wantBodyPresent []string
	// wantBodyAbsent 是 body 里必须不出现的路径（叶子、对象、数组一视同仁）。
	wantBodyAbsent []string
	// wantBodyIncludes / wantBodyExcludes 是 body 原文里必须出现 / 必须不出现的片段。
	wantBodyIncludes []string
	wantBodyExcludes []string
	// wantHeaderValueHas 是某头取值里必须包含的片段（例如 1M beta 标记）。
	wantHeaderValueHas map[string]string
	// wantDownstreamSSE 表示下游拿到的是 SSE（否则必须是单份 JSON）。
	wantDownstreamSSE bool
	// wantDownstreamText 是下游响应原文里必须出现的片段（终态 / 内容）。
	wantDownstreamText []string
}

// prodWireBaselineCases 覆盖计划要求的六个渠道族：cloak 开/关的 Anthropic、
// 带 1M/thinking 的 Claude、Codex Responses、OpenAI Chat、Gemini、embeddings。
// 其中 cloak 关的 Anthropic 与 Gemini、embeddings 是明确的非流式样本，
// Anthropic·cloak 开与 Codex Responses 是终态清楚的 SSE 样本。
func prodWireBaselineCases() []prodWireCase {
	const (
		claudeModel = "claude-opus-4-8"
		codexModel  = "gpt-5.6-sol"
		chatModel   = "gpt-5.2-chat"
		geminiModel = "gemini-2.5-pro"
		embedModel  = "text-embedding-3-small"
	)

	claudeIdentityIncludes := []string{
		"x-anthropic-billing-header:",
		"built on Anthropic's Claude Agent SDK",
	}

	return []prodWireCase{
		{
			// cloak 开（默认 auto）的 Anthropic：头、TLS face、body 身份块全开。
			name:        "anthropic_cloak_on_stream",
			channel:     dbmodel.Channel{Type: outbound.OutboundTypeAnthropic, Model: claudeModel},
			inboundType: inbound.InboundTypeAnthropic,
			inboundPath: "/v1/messages",
			inboundBody: `{"model":"wire/claude-route","max_tokens":64,"stream":true,` +
				`"messages":[{"role":"user","content":"ping"}]}`,
			reply:          prodWireAnthropicSSEReply,
			wantPath:       "/v1/messages",
			wantQuery:      map[string]string{"beta": "true"},
			wantWireFamily: "claude",
			// 真 claude-cli 指向代理/转发时只发 authorization：出站带着渠道 key 的
			// Bearer，就不许再有 X-Api-Key（认证互斥）。
			wantAuthHeader:    "Authorization",
			wantAuthValue:     "Bearer " + prodWireChannelKeyA,
			wantNoAuthHeaders: []string{"X-Api-Key"},
			wantUA:            dbmodel.DefaultClaudeHeaderUserAgent,
			wantRawNames: []string{
				"Accept", "Authorization", "Content-Type", "Connection", "Host",
				"anthropic-beta", "anthropic-version", "x-app", "X-Stainless-OS",
			},
			wantNoRawNames: []string{
				"Anthropic-Beta", "Anthropic-Version", "X-App", "X-Api-Key", "X-Stainless-Os",
			},
			wantBodyPaths: map[string]string{
				"$.model":      claudeModel,
				"$.stream":     "true",
				"$.max_tokens": "64", // 现状：生产透传调用方自己的预算（TODO-U3：探针是 64000）
				// 生产给非 CLI 调用方补 Claude Code 工具表（ApplyClaudeCodeFallbackTools）：
				// 位置必须在、种类必须是数组；具体条目不在本条钉（TODO-U3 与探针的 4 工具对齐）。
				"$.tools": prodWireArrayValue,
			},
			wantBodyIncludes:   claudeIdentityIncludes,
			wantDownstreamSSE:  true,
			wantDownstreamText: []string{"message_stop", "OK"},
		},
		{
			// cloak 关（never）的 Anthropic：不许合成 Claude CLI 身份，但必须补一个
			// 干净的通用身份（不是裸 Go UA），认证回到"两个头都发"的历史形状。
			name: "anthropic_cloak_off_nonstream",
			channel: dbmodel.Channel{
				Type:  outbound.OutboundTypeAnthropic,
				Model: claudeModel,
				Cloak: dbmodel.ChannelCloak{Mode: "never"},
			},
			inboundType: inbound.InboundTypeAnthropic,
			inboundPath: "/v1/messages",
			inboundBody: `{"model":"wire/claude-plain-route","max_tokens":64,"stream":false,` +
				`"messages":[{"role":"user","content":"ping"}]}`,
			reply:     prodWireAnthropicJSONReply,
			wantPath:  "/v1/messages",
			wantQuery: map[string]string{},
			// 路径规则（/messages）仍排 claude 头块：cloak 关只关身份，不改头序。
			wantWireFamily: "claude",
			// 非官方 base 的适配器两个认证头都发，cloak 关时不再收敛成一个。
			wantAuthHeader:       "Authorization",
			wantAuthValue:        "Bearer " + prodWireChannelKeyA,
			wantExtraAuthHeaders: map[string]string{"X-Api-Key": prodWireChannelKeyA},
			wantUA:               dbmodel.DefaultGenericUA,
			// 不合成 CLI 身份头：anthropic-beta 删除（没有 1M 时），x-app 不出现。
			wantNoRawNames:     []string{"Anthropic-Beta", "x-app", "X-App"},
			wantNoRawNamesFold: []string{"Anthropic-Beta"},
			wantBodyPaths: map[string]string{
				"$.model":  claudeModel,
				"$.stream": "false",
			},
			wantBodyExcludes:   claudeIdentityIncludes,
			wantDownstreamSSE:  false,
			wantDownstreamText: []string{"OK"},
		},
		{
			// 带 1M/thinking 的 Claude：渠道 1M 开关打开，客户端显式要思考。
			// 生产会为 cloaked Anthropic 强制上游流式（客户端这一侧仍是非流），
			// 1M 以 anthropic-beta 里 context-1m-2025-08-07 的位置出现。
			name: "anthropic_one_million_thinking",
			channel: dbmodel.Channel{
				Type:               outbound.OutboundTypeAnthropic,
				Model:              claudeModel,
				AnthropicContext1M: true,
			},
			inboundType: inbound.InboundTypeAnthropic,
			inboundPath: "/v1/messages",
			inboundBody: `{"model":"wire/claude-1m-route","max_tokens":2048,"stream":false,` +
				`"thinking":{"type":"enabled","budget_tokens":1024},` +
				`"messages":[{"role":"user","content":"ping"}]}`,
			reply:             prodWireAnthropicSSEReply,
			wantPath:          "/v1/messages",
			wantQuery:         map[string]string{"beta": "true"},
			wantWireFamily:    "claude",
			wantAuthHeader:    "Authorization",
			wantAuthValue:     "Bearer " + prodWireChannelKeyA,
			wantNoAuthHeaders: []string{"X-Api-Key"},
			wantUA:            dbmodel.DefaultClaudeHeaderUserAgent,
			wantRawNames:      []string{"anthropic-beta", "anthropic-version", "x-app", "Connection"},
			wantHeaderValueHas: map[string]string{
				"anthropic-beta": transformermodel.AnthropicOneMillionBeta,
			},
			wantBodyPaths: map[string]string{
				"$.model":      claudeModel,
				"$.stream":     "true", // 客户端非流，cloak 强制上游流式
				"$.max_tokens": "2048",
				// 客户端显式要的思考块原样上行：它是个**对象**（内含 type / budget_tokens），
				// 不是字符串也不是数组——这是 U1 只收叶子路径时漏掉的那条父路径。
				"$.thinking": prodWireObjectValue,
				"$.tools":    prodWireArrayValue,
			},
			wantBodyIncludes:   claudeIdentityIncludes,
			wantDownstreamSSE:  false, // 客户端要的是非流：上游 SSE 被聚合成单份 JSON
			wantDownstreamText: []string{"OK"},
		},
		{
			// Codex Responses：CLI 身份全套（UA/Originator 配对、头名全小写、
			// 无 Accept-Encoding），上游被强制流式，终态 response.completed + [DONE]。
			name:              "codex_responses_stream",
			channel:           dbmodel.Channel{Type: outbound.OutboundTypeOpenAIResponse, Model: codexModel},
			inboundType:       inbound.InboundTypeOpenAIResponse,
			inboundPath:       "/v1/responses",
			inboundBody:       `{"model":"wire/codex-route","input":"ping","stream":true}`,
			reply:             prodWireResponsesSSEReply,
			wantPath:          "/v1/responses",
			wantQuery:         map[string]string{},
			wantWireFamily:    "codex",
			wantAuthHeader:    "Authorization",
			wantAuthValue:     "Bearer " + prodWireChannelKeyA,
			wantNoAuthHeaders: []string{"X-Api-Key"},
			wantUA:            dbmodel.DefaultCodexHeaderUserAgent,
			wantCodexPair:     true,
			wantRawNames:      []string{"originator", "user-agent", "authorization", "content-type", "host", "content-length"},
			wantBodyPaths: map[string]string{
				"$.model":  codexModel,
				"$.stream": "true",
			},
			wantBodyPresent: []string{"$.instructions"},
			// 生产补的是 CLI 完整默认 agent 上下文；探针带自己的 instructions + 4 工具
			// （白名单第 4 条）。TODO-U3：两条路并到共用准备后这条差异必须重新定案。
			wantBodyIncludes:   []string{"You are Codex"},
			wantDownstreamSSE:  true,
			wantDownstreamText: []string{"response.completed", "[DONE]"},
		},
		{
			// OpenAI Chat（通用身份）：最普通的转发形状，头块走 Go 自己的序列化。
			name:              "openai_chat_nonstream",
			channel:           dbmodel.Channel{Type: outbound.OutboundTypeOpenAIChat, Model: chatModel},
			inboundType:       inbound.InboundTypeOpenAIChat,
			inboundPath:       "/v1/chat/completions",
			inboundBody:       `{"model":"wire/chat-route","messages":[{"role":"user","content":"ping"}]}`,
			reply:             prodWireChatReply,
			wantPath:          "/v1/chat/completions",
			wantQuery:         map[string]string{},
			wantWireFamily:    "go",
			wantAuthHeader:    "Authorization",
			wantAuthValue:     "Bearer " + prodWireChannelKeyA,
			wantNoAuthHeaders: []string{"X-Api-Key", "Originator"},
			wantUA:            dbmodel.DefaultGenericUA,
			wantNoRawNames:    []string{"anthropic-beta", "anthropic-version", "x-app", "Connection", "originator"},
			wantBodyPaths: map[string]string{
				"$.model": chatModel,
			},
			wantBodyAbsent:     []string{"$.stream"},
			wantDownstreamSSE:  false,
			wantDownstreamText: []string{"OK"},
		},
		{
			// Gemini：认证走查询参数（?key=），body/URL 里都不许有 auth 头。
			name:           "gemini_nonstream",
			channel:        dbmodel.Channel{Type: outbound.OutboundTypeGemini, Model: geminiModel},
			inboundType:    inbound.InboundTypeOpenAIChat,
			inboundPath:    "/v1/chat/completions",
			inboundBody:    `{"model":"wire/gemini-route","messages":[{"role":"user","content":"ping"}]}`,
			reply:          prodWireGeminiReply,
			wantPath:       "/v1beta/models/" + geminiModel + ":generateContent",
			wantQuery:      map[string]string{"key": prodWireChannelKeyA},
			wantWireFamily: "go",
			// Gemini 没有认证头：key 只在 query 里。
			wantAuthHeader:    "",
			wantNoAuthHeaders: []string{"Authorization", "X-Api-Key", "Originator"},
			wantUA:            dbmodel.DefaultGenericUA,
			wantNoRawNames:    []string{"anthropic-beta", "anthropic-version", "x-app", "Connection", "originator"},
			// Gemini 报文里没有 model 字段：模型名只在上游 URL 的路径里。
			wantBodyPaths: map[string]string{
				"$.contents[0].role":          "user",
				"$.contents[0].parts[0].text": "ping",
			},
			wantDownstreamSSE:  false,
			wantDownstreamText: []string{"OK"},
		},
		{
			// embeddings：an Anthropic 渠道勾了 embeddings 能力位。生产对嵌入流量
			// 提前退出（不套 CLI 头、不戴 TLS face、不强制流式），出站只有嵌入报文。
			// 这条用例因此同时钉住"嵌入不碰指纹路径"这条红线在 wire 上的表现。
			name: "embeddings_no_cli_face",
			channel: dbmodel.Channel{
				Type:         outbound.OutboundTypeAnthropic,
				Model:        embedModel,
				Capabilities: []string{dbmodel.CapabilityEmbeddings},
			},
			inboundType:       inbound.InboundTypeOpenAIEmbedding,
			inboundPath:       "/v1/embeddings",
			inboundBody:       `{"model":"wire/embed-route","input":"ping"}`,
			reply:             prodWireEmbeddingReply,
			wantPath:          "/v1/embeddings",
			wantQuery:         map[string]string{},
			wantWireFamily:    "go",
			wantAuthHeader:    "Authorization",
			wantAuthValue:     "Bearer " + prodWireChannelKeyA,
			wantNoAuthHeaders: []string{"X-Api-Key"},
			wantUA:            dbmodel.DefaultGenericUA,
			// 嵌入流量不碰指纹路径：一个 Claude 身份头都不许出现。
			wantNoRawNamesFold: []string{"anthropic-beta", "anthropic-version", "x-app", "originator"},
			wantBodyPaths: map[string]string{
				"$.model": embedModel,
				"$.input": "ping",
			},
			wantBodyAbsent:     []string{"$.messages", "$.stream"},
			wantDownstreamText: []string{"embedding"},
		},
	}
}

// TestProductionOutboundWireBaseline 是生产出站字节的基线：逐族跑真实 Handler，
// 假上游照单全收，基线上的每一条都必须成立。
func TestProductionOutboundWireBaseline(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayKeyRetryDB(t)
	balancer.ResetChannelGates()
	t.Cleanup(balancer.ResetChannelGates)

	for _, tc := range prodWireBaselineCases() {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			upstream := newProdWireUpstream(t, tc.reply)

			channel := tc.channel
			channel.Name = "wire-baseline-" + tc.name
			channel.Enabled = true
			channel.Priority = 1
			channel.BaseUrls = []dbmodel.BaseUrl{{URL: upstream.baseURL()}}
			channel.Keys = []dbmodel.ChannelKey{{Enabled: true, ChannelKey: prodWireChannelKeyA}}
			// 客户端的模型名与上游模型名不同：映射必须在生产路径上生效，
			// 基线钉的是映射之后真正写进 body / URL 的那个名字。
			channel.ModelMapping = map[string]string{inboundModelOf(tc.inboundBody): channel.Model}
			if err := op.ChannelCreate(&channel, ctx); err != nil {
				t.Fatalf("创建渠道失败: %v", err)
			}

			status, body := doProdWireRequest(tc)
			checkProdWireDownstream(t, tc, status, body)

			shots := upstream.captured()
			if len(shots) != 1 {
				t.Fatalf("一次生产转发必须恰好打一次上游（多一次就是换 key/换渠道/救援把基线字节盖掉了），实际 %d 次", len(shots))
			}
			checkProdWireShot(t, tc, shots[0])
		})
	}

	// 防止裸发：脱敏扫描限额以上必须 fail closed，假上游一次都不能被调用。
	t.Run("redaction_failure_never_sends", func(t *testing.T) {
		upstream := newProdWireUpstream(t, prodWireChatReply)
		if err := op.SettingSetString(dbmodel.SettingKeyRedactEnabled, "true"); err != nil {
			t.Fatalf("打开脱敏总开关失败: %v", err)
		}
		t.Cleanup(func() { _ = op.SettingSetString(dbmodel.SettingKeyRedactEnabled, "false") })

		channel := dbmodel.Channel{
			Name:          "wire-baseline-redact",
			Type:          outbound.OutboundTypeOpenAIChat,
			Enabled:       true,
			Priority:      1,
			Model:         "gpt-5.2-chat",
			BaseUrls:      []dbmodel.BaseUrl{{URL: upstream.baseURL()}},
			Keys:          []dbmodel.ChannelKey{{Enabled: true, ChannelKey: prodWireChannelKeyA}},
			ModelMapping:  map[string]string{"wire/redact-route": "gpt-5.2-chat"},
			RedactEnabled: true,
			RedactFlags:   "HPSIBEG",
		}
		if err := op.ChannelCreate(&channel, ctx); err != nil {
			t.Fatalf("创建渠道失败: %v", err)
		}

		// 超过扫描限额一个字节：guard 在任何扫描之前就拒，绝不允许裸发原文。
		padding := strings.Repeat("a", redactMaxScanBytes+1)
		requestBody := `{"model":"wire/redact-route","stream":false,"messages":[{"role":"user","content":"` + padding + `"}]}`
		status, body := doProdWireRequest(prodWireCase{
			inboundType: inbound.InboundTypeOpenAIChat,
			inboundPath: "/v1/chat/completions",
			inboundBody: requestBody,
		})
		if status != http.StatusRequestEntityTooLarge {
			t.Fatalf("超限 body 必须按 %d 拒绝，实际 %d: %s", http.StatusRequestEntityTooLarge, status, body)
		}
		if !strings.Contains(body, redactBodyTooLargeCode) {
			t.Fatalf("客户端必须拿到明确的 %q，实际: %s", redactBodyTooLargeCode, body)
		}
		if shots := upstream.captured(); len(shots) != 0 {
			t.Fatalf("脱敏失败必须 fail closed：假上游收到了 %d 次请求", len(shots))
		}
	})
}

// doProdWireRequest 走正常生产入口（relay.Handler）发一条下游请求。
func doProdWireRequest(tc prodWireCase) (int, string) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, tc.inboundPath, strings.NewReader(tc.inboundBody))
	req.Header.Set("Content-Type", "application/json")
	// 下游凭据用一个假 key：它只属于 octopus，绝不许出现在上游任何字节里。
	req.Header.Set("Authorization", "Bearer "+prodWireClientCredential)
	req.Header.Set("User-Agent", "wire-baseline-client/1.0")
	c.Request = req
	c.Set("api_key_id", 0)
	c.Set("user_id", 0)
	c.Set("request_ip", "127.0.0.1")
	Handler(tc.inboundType, c)
	return rec.Code, rec.Body.String()
}

// checkProdWireDownstream 钉下游看到的结果：状态码、流式形态与终态/内容。
func checkProdWireDownstream(t *testing.T, tc prodWireCase, status int, body string) {
	t.Helper()
	if status != http.StatusOK {
		t.Fatalf("生产转发必须成功，实际 %d: %s", status, body)
	}
	if tc.wantDownstreamSSE {
		if !strings.Contains(body, "data:") {
			t.Fatalf("下游应当收到 SSE，实际: %s", body)
		}
	} else {
		if strings.Contains(body, "data:") {
			t.Fatalf("下游应当收到单份 JSON，实际却是 SSE: %s", body)
		}
		trimmed := strings.TrimSpace(body)
		if trimmed == "" || !json.Valid([]byte(trimmed)) {
			t.Fatalf("下游应当收到合法 JSON，实际: %s", body)
		}
	}
	for _, want := range tc.wantDownstreamText {
		if !strings.Contains(body, want) {
			t.Fatalf("下游响应里缺少 %q，实际: %s", want, body)
		}
	}
}

// checkProdWireShot 逐条核对假上游收到的那一次生产出站请求。
func checkProdWireShot(t *testing.T, tc prodWireCase, shot prodWireShot) {
	t.Helper()

	if shot.method != http.MethodPost {
		t.Fatalf("上游方法应为 POST，实际 %s", shot.method)
	}
	path, query := splitProdWireRequestURI(t, shot.requestURI)
	if path != tc.wantPath {
		t.Fatalf("上游 path = %q，基线是 %q（完整 %q）", path, tc.wantPath, shot.requestURI)
	}
	if !prodWireQueryEqual(query, tc.wantQuery) {
		t.Fatalf("上游 query = %v，基线是 %v（完整 %q）", query, tc.wantQuery, shot.requestURI)
	}
	if family := prodWireFamily(shot.rawNames); family != tc.wantWireFamily {
		t.Fatalf("明文头块形态 = %s，基线是 %s（原始头名 %v）", family, tc.wantWireFamily, shot.rawNames)
	}

	// —— 认证形状：只允许出现在该协议的那一处 ——
	if tc.wantAuthHeader != "" {
		if got := shot.header.Get(tc.wantAuthHeader); got != tc.wantAuthValue {
			t.Fatalf("认证头 %s = %q，基线是 %q", tc.wantAuthHeader, got, tc.wantAuthValue)
		}
	}
	for name, want := range tc.wantExtraAuthHeaders {
		if got := shot.header.Get(name); got != want {
			t.Fatalf("认证头 %s = %q，基线是 %q", name, got, want)
		}
	}
	for _, name := range tc.wantNoAuthHeaders {
		if got := shot.header.Get(name); got != "" {
			t.Fatalf("这个协议的认证必须互斥：不该出现的头 %s = %q", name, got)
		}
	}

	// —— 身份：UA 与 Originator 必须成对，且就是模型/渠道该有的那一对 ——
	if tc.wantUA != "" {
		if got := shot.header.Get("User-Agent"); got != tc.wantUA {
			t.Fatalf("User-Agent = %q，基线是 %q", got, tc.wantUA)
		}
	}
	if tc.wantCodexPair {
		ua := shot.header.Get("User-Agent")
		originator := shot.header.Get("Originator")
		if want := dbmodel.CodexOriginatorFromUserAgent(ua); originator != want || originator == "" {
			t.Fatalf("codex 的 UA/Originator 必须配对：UA=%q 应配 %q，实际 %q", ua, want, originator)
		}
	}

	// —— 头名的大小写与顺序（线上字节）——
	for _, name := range tc.wantRawNames {
		if !prodWireRawHas(shot.rawNames, name) {
			t.Fatalf("原始头名里缺少 %q（大小写敏感），实际 %v", name, shot.rawNames)
		}
	}
	for _, name := range tc.wantNoRawNames {
		if prodWireRawHas(shot.rawNames, name) {
			t.Fatalf("原始头名里不该出现 %q，实际 %v", name, shot.rawNames)
		}
	}
	for _, name := range tc.wantNoRawNamesFold {
		if prodWireRawHasFold(shot.rawNames, name) {
			t.Fatalf("原始头名里不该出现 %q（大小写不敏感），实际 %v", name, shot.rawNames)
		}
	}
	if family := prodWireFamily(shot.rawNames); family == "claude" {
		// 真 claude-cli 的明文腿由它自己的 HTTP 栈补 Connection/Host/Accept-Encoding，
		// 顺序是 业务头 → Connection → Host → Accept-Encoding → Content-Length。
		connection, host := prodWireRawIndex(shot.rawNames, "Connection"), prodWireRawIndex(shot.rawNames, "Host")
		acceptEncoding, contentLength := prodWireRawIndex(shot.rawNames, "Accept-Encoding"), prodWireRawIndex(shot.rawNames, "Content-Length")
		if connection < 0 || host < 0 || connection > host {
			t.Fatalf("claude 头块的尾部顺序不对（Connection 必须在 Host 之前），实际 %v", shot.rawNames)
		}
		if acceptEncoding >= 0 && contentLength >= 0 && acceptEncoding > contentLength {
			t.Fatalf("claude 头块里 Accept-Encoding 必须在 Content-Length 之前，实际 %v", shot.rawNames)
		}
	}
	if family := prodWireFamily(shot.rawNames); family == "codex" {
		// 真 codex（reqwest/hyper）从不发 Accept-Encoding：少了它才是对的。
		if prodWireRawHasFold(shot.rawNames, "Accept-Encoding") {
			t.Fatalf("codex 出站不许带 Accept-Encoding，实际 %v", shot.rawNames)
		}
	}

	// —— 头取值片段（例如 1M beta 标记）——
	for name, want := range tc.wantHeaderValueHas {
		if got := shot.header.Get(name); !strings.Contains(got, want) {
			t.Fatalf("头 %s = %q 里缺少 %q", name, got, want)
		}
	}

	// —— body ——
	index := prodWireBodyIndex(t, shot.body)
	for path, want := range tc.wantBodyPaths {
		got, ok := index[path]
		if !ok {
			t.Fatalf("body 缺少 %s（基线 %s=%s），实际路径 %v", path, path, want, prodWirePaths(index))
		}
		if got != want {
			t.Fatalf("body %s = %q，基线是 %q", path, got, want)
		}
	}
	for _, path := range tc.wantBodyPresent {
		if _, ok := index[path]; !ok {
			t.Fatalf("body 必须出现 %s，实际路径 %v", path, prodWirePaths(index))
		}
	}
	for _, path := range tc.wantBodyAbsent {
		if got, ok := index[path]; ok {
			t.Fatalf("body 不该出现 %s（实际 %q）", path, got)
		}
	}
	for _, want := range tc.wantBodyIncludes {
		if !bytes.Contains(shot.body, []byte(want)) {
			t.Fatalf("body 里缺少 %q\nbody=%s", want, shot.body)
		}
	}
	for _, banned := range tc.wantBodyExcludes {
		if bytes.Contains(shot.body, []byte(banned)) {
			t.Fatalf("body 里不该出现 %q\nbody=%s", banned, shot.body)
		}
	}

	// —— 凭据边界：渠道 key 只在认证位置，下游 octopus 凭据一个字节都不许外泄 ——
	if bytes.Contains(shot.body, []byte(prodWireChannelKeyA)) {
		t.Fatalf("渠道 key 出现在出站 body 里（这是凭据泄漏而不是形状差异）")
	}
	if bytes.Contains(shot.body, []byte(prodWireClientCredential)) ||
		strings.Contains(shot.requestURI, prodWireClientCredential) {
		t.Fatalf("下游客户端的 octopus 凭据泄漏到了上游（body 或 URL）")
	}
	for name, values := range shot.header {
		for _, value := range values {
			if strings.Contains(value, prodWireClientCredential) {
				t.Fatalf("下游客户端的 octopus 凭据泄漏到了上游头 %s", name)
			}
		}
	}
}

// splitProdWireRequestURI 把上游请求目标拆成 path 与 query 两段。
func splitProdWireRequestURI(t *testing.T, requestURI string) (string, map[string]string) {
	t.Helper()
	path, rawQuery := requestURI, ""
	if index := strings.Index(requestURI, "?"); index >= 0 {
		path, rawQuery = requestURI[:index], requestURI[index+1:]
	}
	query := map[string]string{}
	for _, pair := range strings.Split(rawQuery, "&") {
		if pair == "" {
			continue
		}
		key, value, _ := strings.Cut(pair, "=")
		decodedKey, errKey := url.QueryUnescape(key)
		decodedValue, errValue := url.QueryUnescape(value)
		if errKey != nil || errValue != nil {
			t.Fatalf("上游 query 解不开: %q", requestURI)
		}
		query[decodedKey] = decodedValue
	}
	return path, query
}

func prodWireQueryEqual(got, want map[string]string) bool {
	if len(got) != len(want) {
		return false
	}
	for key, value := range want {
		if got[key] != value {
			return false
		}
	}
	return true
}

// prodWireFamily 把原始头名收成三档（判据同 plain_http1_face_test.go 的 classifyPlainWire）：
//   - claude：claudeHTTP1WireHeaderOrder 会补齐 Connection 并把 Host 排到后面；
//   - codex：codexHTTP1WireHeaderOrder 把每个头名都写成小写，且没有 Connection；
//   - go：没有任何面表命中，Go 自己的序列化（Host 在最前，无 Connection）。
func prodWireFamily(rawNames []string) string {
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

func prodWireRawHas(names []string, want string) bool {
	return prodWireRawIndex(names, want) >= 0
}

func prodWireRawIndex(names []string, want string) int {
	for i, name := range names {
		if name == want {
			return i
		}
	}
	return -1
}

func prodWireRawHasFold(names []string, want string) bool {
	for _, name := range names {
		if strings.EqualFold(name, want) {
			return true
		}
	}
	return false
}

// 容器路径在索引里的取值标记：对象与数组本身没有标量取值，用一个与真实取值不可能
// 混淆的标记代替，于是“路径在不在”与“容器是对象还是数组”两件事都能钉。
const (
	prodWireObjectValue = "<object>"
	prodWireArrayValue  = "<array>"
)

// prodWireBodyIndex 把出站 body 展开成 "JSON 路径 → 取值" 的索引（数组下标写进路径）。
// 每个路径都进索引：**父路径（容器）与叶子路径同等待遇**，叶子记取值，对象记
// prodWireObjectValue、数组记 prodWireArrayValue。
//
// 为什么父路径也要收（U1 修正）：只收叶子时，基线里写 "$.thinking"（对象）永远查不到
// （能查到的只有 "$.thinking.type"），而 wantBodyAbsent 里写 "$.messages"（数组）
// 则无论 body 有没有 messages 都会被判成“不出现”—— 缺席断言成了空话。收了父路径，
// “路径存在”只剩一种含义，present / absent / 取值三类断言才对同一份 body 说同一套话；
// 容器种类也因此能被钉死（thinking 必须是对象、tools 必须是数组），比只钉某个子字段
// 更能锁住出站线格式。
//
// 只用来钉"明确不动态"的字段；逐请求现场生成的会话标识一律不放进断言。
func prodWireBodyIndex(t *testing.T, body []byte) map[string]string {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	index := map[string]string{}
	var walk func(path string) error
	walk = func(path string) error {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		switch value := tok.(type) {
		case json.Delim:
			switch value {
			case '{':
				index[path] = prodWireObjectValue
				for dec.More() {
					keyTok, errKey := dec.Token()
					if errKey != nil {
						return errKey
					}
					key, _ := keyTok.(string)
					if errWalk := walk(path + "." + key); errWalk != nil {
						return errWalk
					}
				}
				_, errClose := dec.Token()
				return errClose
			case '[':
				index[path] = prodWireArrayValue
				for i := 0; dec.More(); i++ {
					if errWalk := walk(fmt.Sprintf("%s[%d]", path, i)); errWalk != nil {
						return errWalk
					}
				}
				_, errClose := dec.Token()
				return errClose
			}
		case string:
			index[path] = value
		case json.Number:
			index[path] = value.String()
		case bool:
			index[path] = strconv.FormatBool(value)
		case nil:
			index[path] = "null"
		}
		return nil
	}
	if err := walk("$"); err != nil {
		t.Fatalf("出站 body 不是合法 JSON: %v\n%s", err, body)
	}
	return index
}

func prodWirePaths(index map[string]string) []string {
	paths := make([]string, 0, len(index))
	for path := range index {
		paths = append(paths, path)
	}
	return paths
}

// TestProdWireBodyIndexPathSemantics 钉住 U1 修正后的路径枚举语义：父路径（容器）和
// 叶子路径都在索引里，容器带种类标记。它不跑生产转发，只防"路径枚举又退回只收叶子"
// 把那两条基线重新变成永远查不到的断言。
func TestProdWireBodyIndexPathSemantics(t *testing.T) {
	index := prodWireBodyIndex(t, []byte(`{"thinking":{"type":"enabled","budget_tokens":1024},`+
		`"tools":[{"name":"shell"}],"stream":true,"empty":{},"list":[]}`))

	want := map[string]string{
		"$":                        prodWireObjectValue,
		"$.thinking":               prodWireObjectValue,
		"$.thinking.type":          "enabled",
		"$.thinking.budget_tokens": "1024",
		"$.tools":                  prodWireArrayValue,
		"$.tools[0]":               prodWireObjectValue,
		"$.tools[0].name":          "shell",
		"$.stream":                 "true",
		"$.empty":                  prodWireObjectValue,
		"$.list":                   prodWireArrayValue,
	}
	for path, wantValue := range want {
		got, ok := index[path]
		if !ok {
			t.Fatalf("路径索引缺少 %s，实际路径 %v", path, prodWirePaths(index))
		}
		if got != wantValue {
			t.Fatalf("路径 %s = %q，期望 %q", path, got, wantValue)
		}
	}
	if len(index) != len(want) {
		t.Fatalf("路径索引应恰好 %d 条，实际 %d 条：%v", len(want), len(index), prodWirePaths(index))
	}
	// 缺席断言对容器必须真能红：body 里没有 messages，索引就不许凭空给出一条。
	if got, ok := index["$.messages"]; ok {
		t.Fatalf("body 里没有 $.messages，索引却给了 %q", got)
	}
}

// inboundModelOf 从下游请求体里取出客户端写的模型名（用例用它建映射源）。
func inboundModelOf(body string) string {
	var payload struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		return ""
	}
	return payload.Model
}

// —— 假上游的固定应答（每一族一份，终态明确）——

func prodWireChatReply(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"id":"chatcmpl-wire","object":"chat.completion","created":1,"model":"gpt-5.2-chat",`+
		`"choices":[{"index":0,"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}],`+
		`"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`)
}

func prodWireGeminiReply(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"OK"}]},"finishReason":"STOP"}],`+
		`"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":1,"totalTokenCount":4},"modelVersion":"gemini-2.5-pro"}`)
}

func prodWireEmbeddingReply(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.5,0.25]}],`+
		`"model":"text-embedding-3-small","usage":{"prompt_tokens":2,"total_tokens":2}}`)
}

func prodWireAnthropicJSONReply(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"id":"msg_wire","type":"message","role":"assistant","model":"claude-opus-4-8",`+
		`"content":[{"type":"text","text":"OK"}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":1}}`)
}

// prodWireAnthropicSSEReply 是终态清楚的 Anthropic 流：message_stop 收尾。
func prodWireAnthropicSSEReply(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = io.WriteString(w,
		"event: message_start\n"+
			`data: {"type":"message_start","message":{"id":"msg_wire","type":"message","role":"assistant","model":"claude-opus-4-8","content":[],"usage":{"input_tokens":3,"output_tokens":0}}}`+"\n\n"+
			"event: content_block_start\n"+
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`+"\n\n"+
			"event: content_block_delta\n"+
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"OK"}}`+"\n\n"+
			"event: content_block_stop\n"+
			`data: {"type":"content_block_stop","index":0}`+"\n\n"+
			"event: message_delta\n"+
			`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`+"\n\n"+
			"event: message_stop\n"+
			`data: {"type":"message_stop"}`+"\n\n")
}

// prodWireResponsesSSEReply 是终态清楚的 Codex Responses 流：response.completed + [DONE]。
func prodWireResponsesSSEReply(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = io.WriteString(w,
		`data: {"type":"response.created","response":{"id":"resp_wire","object":"response","created_at":123,"model":"gpt-5.6-sol","status":"in_progress","output":[]}}`+"\n\n"+
			`data: {"type":"response.output_text.delta","delta":"OK"}`+"\n\n"+
			`data: {"type":"response.completed","response":{"id":"resp_wire","object":"response","created_at":123,"model":"gpt-5.6-sol","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"OK"}]}],"usage":{"input_tokens":2,"input_tokens_details":{"cached_tokens":0},"output_tokens":1,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":3}}}`+"\n\n"+
			"data: [DONE]\n\n")
}
