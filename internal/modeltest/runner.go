package modeltest

import (
	"context"
	"fmt"
	"sync"
	"time"

	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/transformer/inbound"
	transformermodel "github.com/zhizhishu/octopus/internal/transformer/model"
	"github.com/zhizhishu/octopus/internal/utils/log"
	"github.com/zhizhishu/octopus/internal/utils/safe"
)

const (
	defaultPromptSentinel = "Reply with exactly OK."
	// 180s for every endpoint (was 30s): a thinking/reasoning model (glm-5.2 "战损版" /
	// deepseek-reasoner) spends its first many seconds emitting a reasoning preamble
	// before any content token, so a 30s connectivity probe routinely died as "context
	// deadline exceeded 30.00s" on a channel that actually works. Unified with the
	// Anthropic default (both 180s) so a channel/model test never times out on a slow
	// first token regardless of endpoint, while staying under maxTimeoutSeconds. Only the
	// connectivity test uses this; real relay requests are governed by the client context.
	defaultTimeoutSeconds                  = 180
	defaultAnthropicMessagesTimeoutSeconds = 180
	maxTimeoutSeconds                      = 300
	maxConcurrency                         = 20
	defaultTestConcurrency                 = 4
	maxModels                              = 100
	// Probe token budgets. Non-Anthropic endpoints send a flat 256: enough room for a
	// reasoning model to finish its preamble and still emit a content token, without
	// needing to guess from the model NAME whether it thinks (vanity/mapped names made
	// that guess wrong — see the maxTokens comment in buildInternalRequest).
	// Anthropic mirrors real claude-cli's 64000 instead, since a tiny probe budget is
	// itself a non-CLI tell on that wire.
	defaultProbeMaxTokens       = 256
	anthropicProbeMaxTokens     = 64000
	upstreamBodyLimit           = 32 * 1024
	defaultClaudeUserAgent      = dbmodel.DefaultClaudeHeaderUserAgent
	defaultClaudePackageVersion = dbmodel.DefaultClaudeHeaderPackageVersion
	defaultClaudeRuntimeVersion = dbmodel.DefaultClaudeHeaderRuntimeVersion
	defaultClaudeOS             = dbmodel.DefaultClaudeHeaderOS
	defaultClaudeArch           = "x64"
	defaultClaudeTimeout        = "600"
	defaultClaudeOneMillionBeta = transformermodel.AnthropicOneMillionBeta
	defaultCodexUserAgent       = dbmodel.DefaultCodexHeaderUserAgent
	defaultCodexBetaFeatures    = dbmodel.DefaultCodexHeaderBetaFeatures
	defaultCodexOriginator      = "codex_cli_rs"
	defaultCodexInstructions    = "You are Codex, a coding agent based on GPT-5. You and the user share one workspace. Answer directly and do not call tools unless the user asks for workspace inspection or file changes."
	// embeddingTestEndpointName 是嵌入探针的端点名（channel test 与模型校验探针共用）。
	// 它不是一个 chat 形状：没有 messages/stream/思考，出站只有 model+input。
	embeddingTestEndpointName = "openai_embeddings"
	// imageGenerationTestEndpointName 是图片生成端点的端点名。它同样不是一个 chat
	// 形状：没有 messages/stream/思考，出站只有 model+prompt+n+size，而且它的测试
	// 必须走 relay 的真转发实现（见 image_channel.go），不能走本包
	// "自建 request → 出站适配器 transform" 那条路。
	imageGenerationTestEndpointName = "openai_images_generations"
	// streamImageGenerationTestEndpointName 是「流式出图」端点的名字（next-1129 第 10 件）。
	//
	// 它不是 imageGenerationTestEndpointName 的 stream 开关，而是一个**独立端点**：
	// 非流式出图的判定口径是「整份 JSON 里有没有 data[] 图片」，流式出图的判定口径
	// 是「SSE 帧里累积出几张图、首图多久到」，两者不能共用一套判定（见
	// image_stream_channel.go 顶部的口径说明）。独立端点 = 用户点哪个测哪个，
	// 老端点发出的字节与判定一个都不变。
	streamImageGenerationTestEndpointName = "openai_images_generations_stream"
)

var defaultPromptCounter uint64

type testEndpoint struct {
	name      string
	apiFormat transformermodel.APIFormat
	inbound   inbound.InboundType
	path      func(string) string
}

type routeSelection struct {
	group     dbmodel.Group
	plan      *dbmodel.AccessPlan
	rule      *dbmodel.AccessRouteRule
	routeUsed bool
}

type requestIdentity struct {
	userID int
	apiKey *dbmodel.APIKey
}

type modelRunner struct {
	request dbmodel.ModelTestRequest
	result  dbmodel.ModelTestResult
	attempt int
	// probeMaxTokens 是模型校验探针自带的输出预算要求（0 = 不干预，走原有默认）。
	//
	// 只对**非 Anthropic 渠道**生效。Anthropic 渠道的探针出站必须保持真
	// claude-cli 的 64000 预算，那是出站形状契约的一部分，题面需求不能凌驾于它；
	// 其余渠道不模拟 CLI，max_tokens 没有形状含义，让探针按内容长度要预算才能
	// 避免"复述不完"被误判成"记错内容"（glitch 探针需要 1536，默认 256 会截断）。
	//
	// 零值路径保持逐字节不变。
	probeMaxTokens int
	// probeMessages 非空时取代内置的单轮 user 消息（仅 Anthropic 渠道生效）。
	//
	// 签名回放探针必须发多轮：assistant 轮带上一次 harvest 拿到的 thinking 密文，
	// user 轮要求把推理逐字复述。真 claude-cli 本来就会发多轮对话历史，所以这
	// 不构成非 CLI 特征，形状安全。
	probeMessages []transformermodel.Message
	// probeThinking 要求本轮开启 extended thinking，用于取回 thinking.signature。
	//
	// 真 claude-cli 在用户开启思考时发的就是 {"type":"enabled","budget_tokens":N}，
	// 这是合法的客户端行为，不是凭空多出来的字段。默认 false = 沿用既有的
	// {"type":"disabled"}（普通轮的真 CLI 形态）。
	probeThinking bool
	// relayOutbound：本次测试的出站走 relay 正常转发链路（RelaySender 经
	// HandlerForChannelTest 进程内入口直指定渠道），不再用 testChannelKey 自建
	// 探针出站。渠道测试（RunChannel，directChannel 路径）为 true；模型测试页的
	// 路由路径（Run，按用户身份试路由）保持探针出站不变。
	relayOutbound bool
	// lastHeaderFamilies 是本次出站收到 2xx 回复时抄下的响应头家族类别
	// （只读头名，见 model.ClassifyUpstreamHeaderFamilies）。
	//
	// 它只用于行为审计的来源判断（behavior/provenance.go），不落库、不下发；
	// 非 2xx 不抄：错误页的头来自网关/前置层，不能当模型后端的证据。
	lastHeaderFamilies []string
	// lastStreamEnvelope 是流式回复里的上游编号原文（旁路，见 transformModelTestStreamWithEnvelope）。
	// 非流式回复的编号由 adapter.TransformResponse 直接放在 parsed 上，这里留空。
	lastStreamEnvelope modelTestStreamEnvelope
	// captureProbeFailure 让 testChannelKey 在非 2xx 分支上额外抄一份**原始失败观测**
	// （状态码、有界响应体、Retry-After 头）到 lastProbeFailure。
	//
	// 只有断路器探测（circuit_probe.go）会置真：它要按 relay 同一套 typed 判定
	// （400/422 请求体拒收、429/5xx、上游 Retry-After）归因，而那条判定的输入正是
	// 上游原文，不是渲染后给人看的错误串。零值 false = 不抄、不额外分配，渠道检测
	// 与模型校验的既有路径逐字节不变。
	captureProbeFailure bool
	lastProbeFailure    *probeUpstreamFailure
	// lastProbeError 存的是“请求已发出但没拿到响应”那个错误**对象本身**（不是它的文本）：
	// 断路器探测只拿它去跑 relay 的既有传输判定，不把它渲染进任何返回值。
	lastProbeError error
	// probeRequestSent 记录本次 testChannelKey 是否真的把请求发了出去（调用
	// helper.DoPreserveMethodRedirect 之前置真）。只给断路器探测归因用：连发都没
	// 发出去的失败（构请求 / 参数覆盖 / 客户端构造）是我们自己的问题，不算渠道故障。
	probeRequestSent bool
}

// probeThinkingBudget 探针索要的思考预算。
//
// 取得足够大以保证思考块及其签名完整产出（签名是思考块的一部分，
// 预算过小可能只拿到截断的思考、取不到签名），又远小于 Anthropic 渠道
// 64000 的输出上限，不会挤压正文。harvest 与 replay 两轮共用。
const probeThinkingBudget = 8000

func Run(ctx context.Context, req dbmodel.ModelTestRequest) (dbmodel.ModelTestResponse, error) {
	return run(ctx, req, nil)
}

func RunChannel(ctx context.Context, channel dbmodel.Channel, req dbmodel.ModelTestRequest) (dbmodel.ModelTestResponse, error) {
	req.ChannelID = 0
	req.AccessPlanSlug = ""
	req.APIKeyID = 0
	req.UserID = 0
	req.AuditLog = false
	return run(ctx, req, &channel)
}

func run(ctx context.Context, req dbmodel.ModelTestRequest, directChannel *dbmodel.Channel) (dbmodel.ModelTestResponse, error) {
	identity, err := resolveRequestIdentity(ctx, &req)
	if err != nil {
		return dbmodel.ModelTestResponse{}, err
	}

	models := normalizeModels(req)
	if len(models) == 0 {
		return dbmodel.ModelTestResponse{}, fmt.Errorf("at least one model is required")
	}
	if len(models) > maxModels {
		return dbmodel.ModelTestResponse{}, fmt.Errorf("too many models: maximum is %d", maxModels)
	}

	concurrency := req.Concurrency
	if concurrency <= 0 {
		// Multi-model channel tests used to default to 1 (fully sequential), which made
		// a Claude channel with dozens of models take minutes. Default to a small bounded
		// fan-out instead; callers can still pin it via req.Concurrency (capped below).
		concurrency = defaultTestConcurrency
	}
	if concurrency > maxConcurrency {
		concurrency = maxConcurrency
	}
	if concurrency > len(models) {
		concurrency = len(models)
	}

	started := time.Now()
	results := make([]dbmodel.ModelTestResult, len(models))
	jobs := make(chan int)
	var wg sync.WaitGroup

	for worker := 0; worker < concurrency; worker++ {
		wg.Add(1)
		safe.SafeGo("modeltest-worker", func() {
			defer wg.Done()
			for index := range jobs {
				results[index] = runOne(ctx, req, models[index], identity, directChannel)
			}
		})
	}

	for index := range models {
		jobs <- index
	}
	close(jobs)
	wg.Wait()

	summary := dbmodel.ModelTestSummary{
		Total:      len(results),
		DurationMs: int(time.Since(started).Milliseconds()),
	}
	for _, result := range results {
		if result.Success {
			summary.Success++
		} else {
			summary.Failed++
		}
		if req.AuditLog {
			if err := addAuditLog(ctx, req, result, identity); err != nil {
				log.Warnf("failed to save model test audit log: %v", err)
			}
		}
	}

	return dbmodel.ModelTestResponse{
		Summary: summary,
		Results: results,
	}, nil
}
