package modeltest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/zhizhishu/octopus/internal/helper"
	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/relay"
	"github.com/zhizhishu/octopus/internal/relay/balancer"
	transformermodel "github.com/zhizhishu/octopus/internal/transformer/model"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
	"github.com/zhizhishu/octopus/internal/utils/log"
)

func (r *modelRunner) testChannelKey(ctx context.Context, channel *dbmodel.Channel, key dbmodel.ChannelKey, upstreamModel string) (int, *transformermodel.InternalLLMResponse, error) {
	internalRequest := r.internalRequest(upstreamModel)
	// 嵌入探针没有任何 chat 形状：下面的渠道形状分支（思考预算、claude body shape、
	// responses 强制流式、codex 指纹）对它一律不适用——嵌入请求带 Stream 会被出站
	// 直接拒收，带指纹字段则属于"嵌入流量碰指纹路径"，是明确红线。
	embeddingProbe := internalRequest.IsEmbeddingRequest()
	// 模型校验探针可自带输出预算，仅在非 Anthropic 渠道覆盖。
	// Anthropic 渠道保持 claude-cli 的 64000（见 probeMaxTokens 字段注释）。
	// 真正落值由共用准备完成（relay.ProbeOutboundShape.MaxOutputTokens）：传 0 就是
	// 不干预，Anthropic 上形状自己的预算因此不会被探针覆盖。
	probeBudget := 0
	if r.probeMaxTokens > 0 && channel.Type != outbound.OutboundTypeAnthropic && !embeddingProbe {
		probeBudget = r.probeMaxTokens
	}
	// 探针索要 extended thinking（签名验真用）。用显式的 enabled 形态：它自洽于
	// AnthropicThinking 一个字段，不牵连 output_config/effort，也不依赖 1M adaptive
	// 那条路径。rawThinking 的优先级高于 adaptive，所以放在 1M 分支之后不会失效。
	//
	// adaptive-only 模型（opus-4-7+/opus-5*/sonnet-5*/haiku-5*/fable-5/mythos-5，见
	// transformermodel.ClaudeEffortCapabilityFor）对 enabled+budget_tokens 一律 400，
	// 探针在这些模型上改发 adaptive + display=omitted（与真 Claude Code 黄金形状一致）。
	// omitted 仍返回带 signature 的 thinking 块（正文为空）；回放只靠签名解封。
	// effort=high 让模型在一道简单题上也大概率真的思考，拿得到签名。
	if r.probeThinking && channel.Type == outbound.OutboundTypeAnthropic {
		if transformermodel.ClaudeEffortCapabilityFor(upstreamModel).NoManual {
			// Match the measured Claude Code golden shape (relay/claude_shape_body.go
			// claudeCLIShapeThinking; Claude Code 2.1.316 print/-p path). display:omitted
			// still returns a thinking block with signature (text empty); the signature
			// probe round-trips that pair. summarized is also CLI-legal (interactive /
			// showThinkingSummaries / --thinking-display) but is not the golden capture.
			internalRequest.AnthropicThinking = json.RawMessage(`{"type":"adaptive","display":"omitted"}`)
			internalRequest.AnthropicOutputConfig = json.RawMessage(`{"effort":"high"}`)
		} else {
			internalRequest.AnthropicThinking = json.RawMessage(
				fmt.Sprintf(`{"type":"enabled","budget_tokens":%d}`, probeThinkingBudget))
		}
	}
	// 探针自带多轮会话（签名回放）。仅 Anthropic 渠道——回放的对象就是 Claude 自己。
	if len(r.probeMessages) > 0 && channel.Type == outbound.OutboundTypeAnthropic {
		internalRequest.Messages = r.probeMessages
	}
	// 渠道指纹的 profile 只在这里解一次：Codex 探针的 installation id 就取它，与 relay
	// 转发路径是同一个 channel profile。
	fp := resolveFingerprint(channel)
	if channel.Type == outbound.OutboundTypeAnthropic && !embeddingProbe {
		// Claude model -> Claude Code probe (tools). Gate on the model actually being a
		// Claude model so a non-Claude model sharing an Anthropic channel is never
		// touched; codex/gpt models get the codex probe shape instead, other models
		// get nothing. Simple model-family judgement, no collateral damage.
		//
		// 第三个参数显式声明「探针是普通客户端」：签名探针会自带 thinking 形状，而共用
		// 准备用 isNativeAnthropicClaudeShape 判断调用方是不是原生 CLI，光有 thinking
		// 不算证明；探针的四个工具是探针自己的输入，不能被那条判断连带清掉。
		// 同一个 helper 可重复调用（已有 tools 就原样返回）。
		transformermodel.ApplyClaudeCodeFallbackTools(internalRequest, shouldApplyChannelCloak(channel.Cloak), true)
		if shouldApplyChannelCloak(channel.Cloak) {
			// 检测侧只留探测预算（白名单第 1 条）：Anthropic 渠道按 claude-cli 的
			// 64000 预算，与测试页选了哪个入站端点无关。thinking / output_config（含
			// effort）/ context_management / safeguards / metadata.user_id / 流式形态
			// 全部由共用准备按生产口径补齐（U3 step 4）。
			maxTokens := int64(anthropicProbeMaxTokens)
			internalRequest.MaxTokens = &maxTokens
		}
	}
	if !embeddingProbe && modelTestUsesCodexFingerprint(channel, r.request.Endpoint) {
		prepareCodexModelTestRequest(internalRequest, channel.Type, fp)
	}

	endpoint, err := normalizeEndpoint(r.request.Endpoint)
	if err != nil {
		return 0, nil, err
	}
	// ── 渠道闸门：同一个发送边界持票（U3 第 3 片）──────────────────────────────
	//
	// 独立直测与固定探针不走 relay 的 attempt 循环，这次真实尝试的准入就由本函数
	// 自己过：与生产同一个闸门、同一个计数点（见 balancer/channel_gate.go），票也由
	// 这条发送边界全程持有。
	//
	//   - 先取票再准备：下面 PrepareProbeOutbound 里的适配器/参数/client 任一构建
	//     失败、或发送前就取消，都只 Release 未封口的预占（并发位归还，RPM/TPM
	//     名额按 seq 退还），一次都没出门；
	//   - 真正发之前才 Seal：字节出门后名额不退，成败/超时都计数；
	//   - 收尾 defer Release：响应解析完毕、body 关闭、取消、panic 都经过它。
	//
	// 占不到不是渠道故障，而是「此刻发不出去」：返回本包既有的本地限流归因
	// （ErrChannelGateBusy，状态码沿用 relay channel_rate_limited 的 429），调用方
	// 按既有排队重试（hlwy／红队）。断路器探测那边因为 probeRequestSent 仍是 false，
	// 归因落在「没出门」上，不产生渠道失败样本。
	//
	// TPM 的估算输入按生产口径取入站原始请求体字节数：探针是合成请求，本来没有
	// 入站 body（RawInboundBodyBytes 为 0），所以这里不预占输入名额；TPM 上限的判定
	// 仍看窗口里已有的计量。排队也留在调用方（本边界 maxWait=0，不在这里等）。
	releaseGate, gateReason := balancer.AdmitChannelGate(ctx, channel.ID, channel.MaxConcurrent, channel.RPMLimit, channel.TPMLimit, 0, 0, nil)
	if gateReason != "" {
		if releaseGate != nil {
			releaseGate.Release()
		}
		return http.StatusTooManyRequests, nil, fmt.Errorf("%w：%s", ErrChannelGateBusy, gateReason)
	}
	if releaseGate != nil {
		defer releaseGate.Release()
	}
	// ── 出站准备只有一份（U3 第 2 片）────────────────────────────────────────
	//
	// 从这里往下不再有检测自己的第二套整装：已解析模型的整形、适配器选择（含嵌入
	// 分支）、URL/转换、强制流式判定、参数覆盖、wire 头、TLS 面容与直连／代理 client
	// 全由 relay.PrepareProbeOutbound 用生产同一份实现完成。检测侧只交探针本来就有的
	// 形状输入（自带输出预算与会话种子维度）；题目、条件观察、判定与诊断留在本包。
	//
	// 适配器必须用准备产物里的那一个解码：client 与 header 都是按同一渠道配置选的，
	// 分开重建就会变成"准备用 A、发送用 B"。
	//
	// ProbeOutboundShape 只带预算与会话种子两个维度；探针自己的 instructions／四工具
	// 留由本包的 prepareCodexModelTestRequest 注入（U3 step 4 已把剩下的重复整形交回
	// 共用准备，本包不再有第二份 thinking／output_config／context_management／safeguards
	// 与 codex include／reasoning／history input／turn metadata）。
	prepared, err := relay.PrepareProbeOutbound(ctx, channel, key, upstreamModel, endpoint.inbound, internalRequest, relay.ProbeOutboundShape{
		MaxOutputTokens: probeBudget,
		UserID:          r.request.UserID,
		APIKeyID:        r.request.APIKeyID,
	})
	if err != nil {
		return 0, nil, err
	}
	if prepared.Request != nil && prepared.Request.URL != nil {
		r.result.UpstreamPath = prepared.Request.URL.EscapedPath()
		if r.result.UpstreamPath == "" {
			r.result.UpstreamPath = prepared.Request.URL.Path
		}
	}
	// 实际出站 stream 形态以准备产物为准（生产同一段 decideOutboundUpstreamStream），
	// 是这台渠道上真正会发出去的流式标记，而不是调用方的原始意图。
	r.result.IsStream = prepared.Stream

	// 条件观察点：此刻 prepared.Request 已经吸收了参数覆盖、wire header 与 TLS face，
	// 正是即将发出的最终请求；proto 与实际出站一致。观察器只经 GetBody 读克隆体，
	// 不消费 Body，且只有调用方通过 ctx 显式 opt-in 时才读取（无 observer 时连
	// GetBody 都不碰）。用原始的 Ask ctx，保证 opt-in 沿调用链传递。
	observeFinalOutboundConditions(ctx, probeProtocolOf(channel.Type), prepared.Request)

	// 字节出门口：封口后 RPM/TPM 名额不再退还（与生产 attempt 的 Seal 同一语义），
	// 紧接着才是「已经发出去」——断路器探测的归因靠这个标记区分“渠道没应答”
	// 和我们自己把请求构建坏了（见 modelRunner 的 probeRequestSent 注释）。
	releaseGate.Seal()
	r.probeRequestSent = true
	response, err := helper.DoPreserveMethodRedirect(prepared.HTTPClient, prepared.Request)
	if err != nil {
		if r.captureProbeFailure {
			// 同一字段组的另一半：请求已发出但没拿到响应。只存错误对象，供断路器探测
			// 跑 relay 的既有传输判定（见 modelRunner 的 captureProbeFailure 注释）。
			r.lastProbeError = err
		}
		return 0, nil, fmt.Errorf("send request: %w", err)
	}
	defer response.Body.Close()

	// Mirror relay.handleResponse: our outbound advertises the genuine claude-cli
	// Accept-Encoding, which Go's transport does not auto-decompress, so both a
	// compressed success body and a compressed error body must be decoded here.
	// Skipping it made a 400 read as raw br/zstd bytes in the UI instead of the
	// provider's actual reason.
	if err := relay.UnwrapResponseEncoding(response); err != nil {
		log.Warnf("model test: failed to decode upstream response body: %v", err)
	}

	if response.StatusCode < 200 || response.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(response.Body, upstreamBodyLimit))
		// 断路器探测需要上游原文才能跑 relay 的同一套 typed 归因（见 modelRunner
		// 的 captureProbeFailure 注释）。这里只抄一份有界副本，不改变下面的报错路径。
		if r.captureProbeFailure {
			r.lastProbeFailure = &probeUpstreamFailure{
				StatusCode:       response.StatusCode,
				Body:             append([]byte(nil), body...),
				RetryAfterHeader: response.Header.Get("Retry-After"),
			}
		}
		code, message := upstreamErrorSummary(body)
		if message == "" {
			message = string(body)
		}
		if message == "" {
			message = http.StatusText(response.StatusCode)
		}
		if code != "" {
			r.result.ErrorCode = code
		}
		return response.StatusCode, nil, fmt.Errorf("upstream status %d: %s", response.StatusCode, message)
	}

	// 2xx：顺手抄下响应头的**名字**命中的基础设施家族类别（x-amz* → aws 等）。
	// 只看头名、不留原值，供探针的来源判断（behavior/provenance.go）。
	// 放在状态码判定之后，而非收到回应时立刻抄：非 2xx 的头来自网关/前置层，
	// 不是模型后端的证据。
	r.lastHeaderFamilies = dbmodel.ClassifyUpstreamHeaderFamilies(response.Header)

	var parsed *transformermodel.InternalLLMResponse
	if prepared.Stream {
		parsed, err = transformModelTestStreamWithEnvelope(ctx, prepared.Adapter, response, &r.lastStreamEnvelope)
	} else {
		parsed, err = prepared.Adapter.TransformResponse(ctx, response)
	}
	if err != nil {
		return response.StatusCode, nil, fmt.Errorf("parse response: %w", err)
	}
	if parsed == nil {
		return response.StatusCode, parsed, fmt.Errorf("upstream returned no chat choices")
	}
	if embeddingProbe {
		// 嵌入端点不返回 choices：只有 data[].embedding。接受口径按 IsEmbeddingResponse
		// 判（而不是 chat choices），且不做"正文非空"检查——1024 维向量里本来就没有文字。
		if !parsed.IsEmbeddingResponse() {
			return response.StatusCode, parsed, fmt.Errorf("upstream returned no embedding data")
		}
		return response.StatusCode, parsed, nil
	}
	if !parsed.IsChatResponse() {
		return response.StatusCode, parsed, fmt.Errorf("upstream returned no chat choices")
	}
	if responsePreview(parsed) == "" && !parsedHasReasoningContent(parsed) {
		// Non-streaming twin of the check in transformModelTestStream: the upstream
		// answered successfully but carried no text. Keep both messages aligned so the
		// same real cause (usually a max_tokens stop before the first content token)
		// doesn't read as two unrelated failures in the UI.
		return response.StatusCode, parsed, fmt.Errorf("upstream returned a response without any content or reasoning text")
	}
	return response.StatusCode, parsed, nil
}

// isEmbeddingTestEndpoint 判断端点名是否为嵌入端点。空值按默认端点（openai_chat）
// 处理，与 NewProbeSender 的默认语义一致。
func isEmbeddingTestEndpoint(endpoint string) bool {
	normalized, err := normalizeEndpoint(endpoint)
	if err != nil {
		return false
	}
	return normalized.name == embeddingTestEndpointName
}

func (r *modelRunner) internalRequest(upstreamModel string) *transformermodel.InternalLLMRequest {
	prompt := strings.TrimSpace(r.request.Prompt)
	if prompt == "" || prompt == defaultPromptSentinel {
		prompt = nextDefaultModelTestPrompt()
	}
	stream := false
	streamExplicit := r.request.Stream != nil
	if streamExplicit {
		stream = *r.request.Stream
	}

	endpoint, _ := normalizeEndpoint(r.request.Endpoint)
	if endpoint.name == embeddingTestEndpointName {
		// 嵌入端点走的是完全不同的出站形状：只有 model + input（可选的 dimensions/
		// encoding_format），没有 messages/tools/思考，不设 max_tokens，也不强制流式
		// （EmbeddingOutbound 只认 EmbeddingInput，TransformStream 直接报错）。所以
		// 这里提前返回，下面的 chat/claude/codex 形状逻辑一律不参与——这也保证嵌入
		// 探针永不碰任何指纹路径（与 relay 侧对嵌入流量的处理一致）。
		probeInput := prompt
		return &transformermodel.InternalLLMRequest{
			Model:          upstreamModel,
			EmbeddingInput: &transformermodel.EmbeddingInput{Single: &probeInput},
			RawAPIFormat:   endpoint.apiFormat,
		}
	}
	// Anthropic test must mirror a genuine claude-cli request byte-shape, not a
	// lightweight probe: 64000 max_tokens (a tiny 8 is a glaring non-CLI tell),
	// streamed, and NO temperature field at all (real claude-cli omits it; sending
	// temperature:0 is a tell).
	//
	// Every other endpoint gets a flat 256-token budget. It used to be 8, widened to
	// 256 only for models whose NAME matched a thinking-model keyword list — but a
	// channel's model name is arbitrary (ModelMapping routes vanity names like
	// "stealth/ox-alpha" to a reasoning upstream), so the list silently missed them
	// and they burned the 8-token budget on reasoning before emitting any content.
	// That surfaced as a bogus "upstream stream ended without any content". A name
	// can't tell us whether a model thinks; giving every probe enough room can. The
	// probe prompt is one arithmetic question, so 256 costs nothing measurable.
	maxTokens := int64(defaultProbeMaxTokens)
	if endpoint.name == "anthropic_messages" {
		// 测试页"真开真关"：显式给了 stream 就听它的；但 claude-cli body shape(64000) 始终保留。
		if !streamExplicit {
			stream = true
		}
		maxTokens = int64(anthropicProbeMaxTokens)
	}
	// Streaming-first for EVERY probe endpoint (chat / responses / claude / gemini)
	// unless the caller pinned Stream explicitly. Real relay traffic to these channels
	// streams, and a non-streaming probe forces a thinking model (glm/deepseek/...) to
	// buffer its entire reasoning+content server-side before returning one JSON blob —
	// which routinely blows the connectivity timeout as "context deadline exceeded".
	// Streaming lets the first content token arrive incrementally (transformModelTestStream
	// accepts reasoning-only too) and mirrors production. Safe on every endpoint: the
	// Gemini outbound flips to :streamGenerateContent + alt=sse when Stream is set, and if
	// any upstream ignores the flag and answers with plain JSON, transformModelTestStream
	// falls back to a normal parse. (Anthropic also sets stream=true above for its body
	// shape; openai_responses is additionally force-streamed on a responses channel.)
	if !streamExplicit {
		stream = true
	}
	internalRequest := &transformermodel.InternalLLMRequest{
		Model: upstreamModel,
		Messages: []transformermodel.Message{{
			Role: "user",
			Content: transformermodel.MessageContent{
				Content: &prompt,
			},
		}},
		MaxTokens:    &maxTokens,
		Stream:       &stream,
		RawAPIFormat: endpoint.apiFormat,
	}
	if endpoint.name == "anthropic_messages" &&
		(transformermodel.AnthropicModelWantsOneMillionBeta(upstreamModel) || transformermodel.AnthropicModelWantsOneMillionBeta(r.result.RequestModel)) {
		// 1M 是探针自己索要的 beta（检测请求没有入站 anthropic-beta 头可继承）；渠道侧
		// 的 AnthropicContext1M 由共用准备按生产口径补，这里不重复。
		internalRequest.TransformOptions.AnthropicOneMillionBeta = true
	}
	// thinking / output_config 故意留空：探测请求在这里只交题面、预算和流式意图，
	// 「不思考」或「默认思考强度」的写法由共用准备按生产口径落（U3 step 4）。
	// 签名探针要的思考形状是它自己的输入，由 testChannelKey 补。
	return internalRequest
}

func nextDefaultModelTestPrompt() string {
	n := atomic.AddUint64(&defaultPromptCounter, 1)
	seed := uint64(time.Now().UnixNano()) ^ (n * 0x9e3779b97f4a7c15)
	left := 1000 + int(seed%9000)
	right := 1000 + int((seed/9000)%9000)
	return fmt.Sprintf("请只回答算式结果，不要解释：%d + %d = ?", left, right)
}
