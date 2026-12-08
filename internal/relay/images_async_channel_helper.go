package relay

import (
	"fmt"
	"strings"

	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// 异步生图的渠道准入（D-IMG-P1-4）。
//
// 同步 /v1/images/* 对 Gemini 原生渠道有专门适配（images.go 里的 geminiImagesAttempt：
// Imagen predict / generateContent 两种形状，key 走查询串、请求体是 Gemini 自己的
// 结构）。异步执行器只有一条重放出口 ImageTaskRunUpstream，它构造的是 OpenAI 兼容的
// /images/{generations,edits} JSON 请求；把一条原生 Gemini 渠道的任务交给它，等于拿
// 错的路径 + 错的请求体去打上游 —— 必错，而且要先扣钱、等一轮后台执行才暴露。
//
// 所以异步在**受理时**就明确拒绝（此时还没预扣、没落任务行、没发上游），给用户一句
// 能照做的说明；而不是先回 202，再让一条注定失败的任务花掉一次上游配额。
func ImageTaskChannelSupportsAsyncReplay(channelType outbound.OutboundType) bool {
	if channelType == outbound.OutboundTypeGemini {
		// 原生 Gemini：同步路径有适配，异步重放器没有。要支持得先给执行器补一套
		// Gemini 请求/响应适配，不属于"最小安全修复"。
		return false
	}
	return isImagesEndpointCompatibleChannelType(channelType)
}

// imageTaskNativeChannelSkipReason 是选路审计里记的原因（运维在日志里看得懂）。
const imageTaskNativeChannelSkipReason = "native gemini image channel is not replayable by async image tasks"

// imageTaskNativeChannelUnsupportedMessage 是给客户端的拒绝说明。
//
// 与 imageModelPriceNotConfiguredMessage 同一个口径：说清是哪个模型、用户下一步该做什么，
// 中英各一句（这个网关的报错对两种语言的客户端都要能读懂）。
func imageTaskNativeChannelUnsupportedMessage(modelName string) string {
	name := strings.TrimSpace(modelName)
	return fmt.Sprintf("模型 %s 当前只能走 Gemini 原生图像渠道，异步生图还不支持原生 Gemini 渠道；"+
		"请改用同步的 /v1/images/generations（或 /v1/images/edits）端点，或为该模型配置一个 OpenAI 兼容的图片渠道。"+
		"model %s is only routable to a native Gemini image channel, which async image tasks cannot replay yet; "+
		"use the synchronous /v1/images/generations (or /v1/images/edits) endpoint, or point the model at an OpenAI-compatible image channel.", name, name)
}
