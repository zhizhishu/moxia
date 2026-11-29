package relay

import (
	"context"
	"net/http"

	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/transformer/model"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

// outbound_request.go 是普通转发（relay.go forward）与渠道竞速（race.go）共用的
// 单次出站准备底座（unify-base U2 第 1 步）。只收拢两边逐字重复的纯函数：
// URL 决策与「仅在一次变换内生效」的 TransformRequest 调用。选路、重试、计账、
// 竞速胜负仍归各调用点；行为必须字节级不变。

// channelOutboundBaseURL 决定这次尝试打向哪个 base URL。规则与重构前
// relayAttempt.outboundBaseURL 完全一致：
//   - 自定义渠道（type 6）的地址是最终请求地址：不拼聊天路径，也不拼嵌入路径；
//     绝对地址覆盖（ParseEndpointOverride）仍然生效，嵌入判断留在分支内，
//     「勾了 embeddings 且配了绝对嵌入地址」不会被聊天地址盖掉。
//   - 嵌入判断必须在其它渠道类型判断之前：否则勾了 embeddings、又配了
//     openai_embeddings_path 的渠道会把嵌入请求打到聊天地址上。
func channelOutboundBaseURL(channel *dbmodel.Channel, req *model.InternalLLMRequest) string {
	if channel == nil {
		return ""
	}
	if channel.Type == outbound.OutboundTypeCustomOpenAIChat {
		embedding := req != nil && req.IsEmbeddingRequest()
		return channel.VerbatimRequestBaseURL(embedding)
	}
	if req != nil && req.IsEmbeddingRequest() {
		return channel.GetOpenAIEmbeddingsBaseUrl()
	}
	return channel.GetBaseUrl()
}

// transformOutboundAttempt 以已选 adapter 和 Key 做单次 TransformRequest。
// VerbatimUpstreamURL 只在这一次变换内置位（自定义渠道的嵌入适配器看到它就不再
// 拼接 /v1/embeddings），返回前恢复原值，下一跳渠道不会继承。临时字段
// （Stream/Messages/游标/instructions/Stop）的捕获与回滚仍由调用点持有——
// 那里牵着脱敏与重试语义，不在本函数范围内。
func transformOutboundAttempt(
	ctx context.Context,
	adapter model.Outbound,
	channel *dbmodel.Channel,
	key string,
	req *model.InternalLLMRequest,
) (*http.Request, error) {
	previousVerbatim := req.TransformOptions.VerbatimUpstreamURL
	if channel != nil {
		req.TransformOptions.VerbatimUpstreamURL = channel.Type == outbound.OutboundTypeCustomOpenAIChat
	}
	outboundRequest, err := adapter.TransformRequest(ctx, req, channelOutboundBaseURL(channel, req), key)
	req.TransformOptions.VerbatimUpstreamURL = previousVerbatim
	return outboundRequest, err
}
