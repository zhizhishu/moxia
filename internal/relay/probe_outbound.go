package relay

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// ProbeOutboundShape 是检测侧唯一能影响出站形状的输入，只装探针本来就有的东西：自带
// 输出预算、Codex 的固定 instructions 与四工具，以及会话 ID 种子需要的用户／Key 两个
// 维度。题目、判定、诊断和结算不在这里——那些由检测侧保留。
type ProbeOutboundShape struct {
	// MaxOutputTokens 是探针要求的输出预算（0 = 不干预，沿用整形后的默认）。Anthropic
	// 渠道的真 CLI 形状自己钉死预算，调用方在那种渠道上不要传。
	MaxOutputTokens int
	// CodexInstructions 是探针固定的 instructions。只在请求原本没有任何 instruction
	// 时补成首条 system 消息——探针给形状，不覆盖调用方已经写进去的东西。
	CodexInstructions string
	// CodexTools 是探针固定的四工具；只在请求既没有 Tools 也没有 ResponsesToolsRaw 时注入。
	CodexTools []model.Tool
	// UserID / APIKeyID 只喂会话 ID 种子（claudeFingerprintSessionID /
	// defaultCodexSessionID / prompt cache key），不参与计费、路由与诊断。
	UserID   int
	APIKeyID int
}

// PreparedProbeOutbound 是一次检测出站准备的产物：真正要发的请求、与它配套的 HTTP
// client（直连或渠道代理）、本次选中的出站 adapter，以及序列化后实际发往上游的 stream
// 形态。这几项必须整份使用：client 是按同一渠道配置选的，adapter 还要用来解码这次响应，
// 分开重建就会变成「准备用 A、发送用 B」。
type PreparedProbeOutbound struct {
	Request    *http.Request
	HTTPClient *http.Client
	Adapter    model.Outbound
	Stream     bool
}

// PrepareProbeOutbound 是模型检测／探针的出站准备入口（U3 第 1 片）：把一份「上游模型
// 已选定」的内部请求做成与生产转发同形的待发请求，返回请求、HTTP client、本次 adapter
// 和实际出站 stream。
//
// 它复用的都是生产实现，不另起一份拷贝：
//   - 已解析模型的整形：applyResolvedModelOutboundShaping（生产 applyChannelOutboundShaping
//     的第二阶段）；
//   - 适配器选择与嵌入分支：outboundAdapterFor；
//   - URL 与转换：transformOutboundAttempt / channelOutboundBaseURL；
//   - 强制流式判定：decideOutboundUpstreamStream（生产 prepareOutboundAttempt 的同一段）；
//   - 参数覆盖：applyParamOverrideForRequest（生产同一入口，嵌入请求摘掉 stream）；
//   - 头：嵌入走 ApplyGenericChannelHeaders，其余走 ApplyChannelWireHeaders；
//   - 直连／代理 client：prepareOutboundHTTPClient（含头名小写与 TLS 面容）。
//
// 边界：
//   - 上游模型由 upstreamModel 指定，**不再**跑渠道 model_mapping：探针给的已经是上游名，
//     二次映射会把名字改坏（U3 护桩 TestU3DirectRunnerAndFixedProbeKeepTheirKeyPolicy
//     用 ModelMapping 陷阱钉住这一点）；
//   - 历史桥接、previous_response_id 游标、加密推理内容、脱敏和 body 日志上下文仍归生产
//     caller——它们只对多轮转发成立，探针是一次独占的合成请求；
//   - 题目、条件观察、判定、诊断和结算不在这里。
//
// req 必须由本次调用独占（整形就地改写它），返回的 PreparedProbeOutbound 也必须整份使用。
func PrepareProbeOutbound(
	ctx context.Context,
	channel *dbmodel.Channel,
	key dbmodel.ChannelKey,
	upstreamModel string,
	inboundType inbound.InboundType,
	req *model.InternalLLMRequest,
	shape ProbeOutboundShape,
) (PreparedProbeOutbound, error) {
	if channel == nil {
		return PreparedProbeOutbound{}, fmt.Errorf("prepare probe outbound: channel is nil")
	}
	if req == nil {
		return PreparedProbeOutbound{}, fmt.Errorf("prepare probe outbound: request is nil")
	}
	upstreamModel = strings.TrimSpace(upstreamModel)
	if upstreamModel == "" {
		return PreparedProbeOutbound{}, fmt.Errorf("prepare probe outbound: upstream model is empty")
	}
	// 上游模型在这一步之前已经选好（选渠道先于准备），所以这里只是把它钉住；映射由生产
	// 的 applyModelMapping 在解析阶段做，检测不再做第二次。
	req.Model = upstreamModel

	ra := &relayAttempt{
		relayRequest: &relayRequest{
			c:               syntheticClientContext(false),
			internalRequest: req,
			inboundType:     inboundType,
			requestModel:    upstreamModel,
			apiKeyID:        shape.APIKeyID,
			userID:          shape.UserID,
		},
		channel: channel,
	}
	// 检测没有真实客户端会话：调用方连用户／Key 种子维度都没有时，会话 ID 若走匿名
	// 随机兜底，同一渠道同一 Key 的每次检测出站都长得不一样——既不是生产形状（真实
	// CLI 同一台安装复用会话），也让基准与探针无从对照。按渠道+Key 给确定性种子，
	// 与 claudeFingerprintSessionID 的用户/Key 分支一样走 SHA1 派生。
	if shape.UserID == 0 && shape.APIKeyID == 0 {
		ra.clientSessionKey = fmt.Sprintf("probe:%d:%d", channel.ID, key.ID)
	}

	// 嵌入探针没有任何 chat 形状：EmbeddingOutbound 直接拒收 stream，指纹字段也不该出现在
	// 嵌入流量上（同 applyHeaderDefaults / outboundTLSFace 里的嵌入例外）。生产 embedding
	// 走整形只是空转形状字段，检测侧明确不做，保持基线行为。
	embedding := req.IsEmbeddingRequest()
	if !embedding {
		applyProbeOutboundShape(req, shape)
		if err := ra.applyResolvedModelOutboundShaping(false); err != nil {
			return PreparedProbeOutbound{}, err
		}
	}

	adapter := outboundAdapterFor(req, channel.Type)
	if adapter == nil {
		return PreparedProbeOutbound{}, fmt.Errorf("prepare probe outbound: unsupported channel type %d", channel.Type)
	}

	decision := ra.decideOutboundUpstreamStream(adapter, ra.shouldPreferAnthropicNonStreamUpstream())

	// 顺序与生产一致：转换（含 URL/query）→ 参数覆盖 → wire 头 → 直连／代理 client。
	// 参数覆盖后才是真正上线的 body，所以头必须落在它之后、client 之前。
	outboundRequest, err := transformOutboundAttempt(ctx, adapter, channel, key.ChannelKey, req)
	if err != nil {
		return PreparedProbeOutbound{}, fmt.Errorf("prepare probe outbound: failed to create request: %w", err)
	}
	if err := applyParamOverrideForRequest(outboundRequest, channel.ParamOverride, req); err != nil {
		return PreparedProbeOutbound{}, err
	}
	if embedding {
		ApplyGenericChannelHeaders(outboundRequest, channel)
	} else {
		ApplyChannelWireHeaders(outboundRequest, ChannelWireHeaderOptions{
			Channel:         channel,
			InboundType:     inboundType,
			InternalRequest: req,
			ClaudeSessionID: ra.claudeFingerprintSessionID(),
		})
	}
	preparedRequest, httpClient, err := prepareOutboundHTTPClient(outboundRequest, channel, ra.outboundTLSFace())
	if err != nil {
		return PreparedProbeOutbound{}, fmt.Errorf("prepare probe outbound: failed to get http client: %w", err)
	}
	return PreparedProbeOutbound{
		Request:    preparedRequest,
		HTTPClient: httpClient,
		Adapter:    adapter,
		Stream:     decision.stream,
	}, nil
}

// applyProbeOutboundShape 把检测侧本来就有的形状输入落进内部请求。每项都只在请求自身
// 没有该字段时补——探针给形状，不给判定，覆盖调用方显式写下的字段会造出自相矛盾的请求。
func applyProbeOutboundShape(req *model.InternalLLMRequest, shape ProbeOutboundShape) {
	if req == nil {
		return
	}
	if shape.MaxOutputTokens > 0 {
		budget := int64(shape.MaxOutputTokens)
		req.MaxTokens = &budget
	}
	if instructions := strings.TrimSpace(shape.CodexInstructions); instructions != "" &&
		req.ResponsesInstructions == nil && !messagesContainInstruction(req.Messages) {
		content := instructions
		req.Messages = append([]model.Message{{
			Role:    "system",
			Content: model.MessageContent{Content: &content},
		}}, req.Messages...)
	}
	if len(shape.CodexTools) > 0 && len(req.Tools) == 0 && len(req.ResponsesToolsRaw) == 0 && !req.ResponsesToolsPresent {
		req.Tools = append([]model.Tool(nil), shape.CodexTools...)
	}
}
