package modeltest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/modelverify"
	"github.com/zhizhishu/moxia/internal/relay"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	"github.com/zhizhishu/moxia/internal/utils/xurl"
)

func (r *modelRunner) tryChannel(ctx context.Context, channel *dbmodel.Channel, upstreamModel string, respectEnabled bool) bool {
	channelName := channelDisplayName(channel)
	if channel == nil {
		r.recordAttempt(0, 0, channelName, upstreamModel, "", dbmodel.AttemptSkipped, 0, 0, "channel is nil")
		return false
	}
	if respectEnabled && !channel.Enabled {
		r.recordAttempt(channel.ID, 0, channelName, upstreamModel, "", dbmodel.AttemptSkipped, 0, 0, "channel disabled")
		return false
	}
	if r.request.TestUpstreamEndpoint {
		selected, err := channelForTestEndpoint(channel, r.request.Endpoint)
		if err != nil {
			r.recordAttempt(channel.ID, 0, channelName, upstreamModel, "", dbmodel.AttemptSkipped, 0, 0, err.Error())
			r.result.Error = err.Error()
			return false
		}
		channel = selected
	}
	// 图片端点：交给真链路（relay.ImagesHandler）发，不走下面的自建请求路径。
	// 放在能力位判定之前，是因为图片没有能力位，它的准入是"渠道类型能不能接图片"
	// （在 tryImageChannel 里按 relay 的同一判据判）。
	if isImageTestEndpoint(r.request.Endpoint) {
		if channel.Type == outbound.OutboundTypeCustomOpenAIChat {
			if _, ok, err := xurl.ParseEndpointOverride(channel.OpenAIImagesPath); err != nil || !ok {
				r.recordAttempt(channel.ID, 0, channelName, upstreamModel, "", dbmodel.AttemptSkipped, 0, 0, relay.CustomChannelNoFullURLReason)
				return false
			}
		}
		return r.tryImageChannel(ctx, channel, upstreamModel)
	}
	// 能力位判定：空 Capabilities 的存量渠道退回按渠道类型判定，行为不变。
	// 准入按"本次要测什么"判，不能是 OR：一个普通 Chat 渠道测**嵌入**端点时，
	// relay 侧并不会调度它（能力位没有 embeddings），这里若放行就会测出一条
	// 生产走不通的"可用"，那是假绿灯。
	isEmbeddingTest := isEmbeddingTestEndpoint(r.request.Endpoint)
	if isEmbeddingTest && channel.Type == outbound.OutboundTypeCustomOpenAIChat {
		if _, ok, err := xurl.ParseEndpointOverride(channel.OpenAIEmbeddingsPath); err != nil || !ok {
			r.recordAttempt(channel.ID, 0, channelName, upstreamModel, "", dbmodel.AttemptSkipped, 0, 0, relay.CustomChannelNoFullURLReason)
			return false
		}
	}
	if isEmbeddingTest {
		if !channel.SupportsCapability(dbmodel.CapabilityEmbeddings) {
			r.recordAttempt(channel.ID, 0, channelName, upstreamModel, "", dbmodel.AttemptSkipped, 0, 0, "channel does not declare the embeddings capability")
			return false
		}
	} else if isDecisionsTestEndpoint(r.request.Endpoint) {
		// 显式选中的审计端点必须排在类型兜底（systemone / 8 / 9）**前面**：在一个
		// 决策渠道上选 decisions，要探的是 /v1/decisions，不是回落到 /v1/systemone。
		return r.tryDecisionsChannel(ctx, channel, upstreamModel)
	} else if isModerationTestEndpoint(r.request.Endpoint) {
		return r.tryModerationChannel(ctx, channel, upstreamModel)
	} else if channel.Type == outbound.OutboundTypeSystemOne {
		// 决策渠道测不通聊天报文。这里发一封最小的 systemone 探针。
		return r.trySystemOneChannel(ctx, channel, upstreamModel)
	} else if isSystemOneTestEndpoint(r.request.Endpoint) {
		// 显式选了 systemone 却仍不是类型 7（custom 的派生副本已是类型 7）：不发请求。
		reason := "only a systemone channel can be tested with the systemone probe"
		if channel.Type == outbound.OutboundTypeCustomOpenAIChat {
			reason = relay.CustomChannelNoFullURLReason
		}
		r.recordAttempt(channel.ID, 0, channelName, upstreamModel, "", dbmodel.AttemptSkipped, 0, 0, reason)
		return false
	} else if strings.TrimSpace(r.request.Endpoint) == "" {
		// 类型 8/9 只在**没选端点**时按类型走自己的审计探针。显式端点一律落到下面
		// 的 !IsChatChannelType 闸门，绝不静默改投到另一条（审计或聊天）路径；这个
		// switch 不匹配时空端点也照样落那道闸，不会被这段分支放过去。
		switch channel.Type {
		case outbound.OutboundTypeOpenAIDecisions:
			return r.tryDecisionsChannel(ctx, channel, upstreamModel)
		case outbound.OutboundTypeOpenAIModeration:
			return r.tryModerationChannel(ctx, channel, upstreamModel)
		}
	}
	if !isEmbeddingTest && !outbound.IsChatChannelType(channel.Type) {
		r.recordAttempt(channel.ID, 0, channelName, upstreamModel, "", dbmodel.AttemptSkipped, 0, 0, fmt.Sprintf("channel type %d does not support model connectivity tests", channel.Type))
		return false
	}
	if strings.TrimSpace(channel.GetBaseUrl()) == "" {
		r.recordAttempt(channel.ID, 0, channelName, upstreamModel, "", dbmodel.AttemptSkipped, 0, 0, "channel has no base url")
		return false
	}

	// Match production's key policy: bypass cooldown only when the channel disables
	// its circuit breaker, without admitting disabled or empty keys.
	var keys []dbmodel.ChannelKey
	// NewRelaySender owns the throttled cooldown admission for relay checks.
	// Asking twice would consume the only fallback slot before dispatch.
	if channel.DisableCircuitBreaker || r.relayOutbound {
		keys = channel.GetAllEnabledChannelKeys()
	} else {
		keys = channel.GetAvailableChannelKeys()
	}
	if len(keys) == 0 {
		r.recordAttempt(channel.ID, 0, channelName, upstreamModel, "", dbmodel.AttemptSkipped, 0, 0, "no available key")
		return false
	}

	// 出站适配器由共用准备（relay.PrepareProbeOutbound）按请求形态与渠道类型选，这里
	// 只保留准入：渠道类型本身没有出厂适配器时照旧跳过（U3 第 2 片删掉了本地的
	// modelTestOutboundAdapter，嵌入那半的选型归共用准备）。
	if outbound.Get(channel.Type) == nil {
		r.recordAttempt(channel.ID, 0, channelName, upstreamModel, "", dbmodel.AttemptSkipped, 0, 0, fmt.Sprintf("unsupported channel type: %d", channel.Type))
		return false
	}
	if !r.ensureProxyConnectivity(ctx, channel, upstreamModel) {
		return false
	}

	// 渠道测试（directChannel 路径）走 relay 正常转发链路（HandlerForChannelTest
	// 进程内入口直指定本渠道）：上游指纹/形状/cloak/闸门/日志与生产完全一致；
	// key 的选择与 429 换 key 重试由 relay 按生产口径完成，attempts/耗时/费用
	// 落转发日志（request_source=model_test）。
	if r.relayOutbound {
		return r.tryChannelViaRelay(ctx, channel, upstreamModel)
	}

	for _, key := range keys {
		started := time.Now()
		status, parsed, err := r.testChannelKey(ctx, channel, key, upstreamModel)
		duration := int(time.Since(started).Milliseconds())
		if err == nil {
			r.succeed(channel, key, upstreamModel, status, duration, parsed)
			return true
		}
		// 本地渠道闸门拒绝（并发位/RPM/TPM 满，见 testChannelKey 的持票段）：一次都
		// 没发到上游，既不是这把 key 的错，也不是渠道的失败样本——按 Skip 记账，
		// 并整轮停下。闸门按渠道计数，换下一把 key 照样被拦，所以不走上游 429 的
		// 换 key 口径。
		if IsChannelGateBusy(err) {
			r.recordAttempt(channel.ID, key.ID, channelName, upstreamModel, "", dbmodel.AttemptSkipped, status, duration, err.Error())
			r.result.Error = err.Error()
			r.result.StatusCode = status
			return false
		}
		r.recordAttempt(channel.ID, key.ID, channelName, upstreamModel, r.result.UpstreamPath, dbmodel.AttemptFailed, status, duration, err.Error())
		r.result.Error = err.Error()
		r.result.StatusCode = status
		if status != http.StatusTooManyRequests {
			break
		}
	}
	return false
}

// Only explicit fixed-channel tests opt into compatibility semantics. Special
// endpoints have already been dispatched above.
func (r *modelRunner) tryChannelViaRelay(ctx context.Context, channel *dbmodel.Channel, upstreamModel string) bool {
	channelName := channelDisplayName(channel)
	sender, err := NewRelaySender(*channel, upstreamModel, r.request.Endpoint)
	if err != nil {
		r.recordAttempt(channel.ID, 0, channelName, upstreamModel, "", dbmodel.AttemptSkipped, 0, 0, err.Error())
		r.result.Error = err.Error()
		return false
	}
	prompt := strings.TrimSpace(r.request.Prompt)
	if prompt == "" || prompt == defaultPromptSentinel {
		prompt = nextDefaultModelTestPrompt()
	}
	started := time.Now()
	if r.request.TestUpstreamEndpoint && !isEmbeddingTestEndpoint(r.request.Endpoint) {
		return r.checkCompatibility(ctx, sender, prompt)
	}
	status, parsed, sendErr := sender.Send(ctx, modelverify.Ask{Prompt: prompt})
	end := time.Now()
	duration := int(end.Sub(started).Milliseconds())
	if sendErr == nil {
		r.succeed(channel, dbmodel.ChannelKey{}, upstreamModel, status, duration, parsed)
		return true
	}
	var statusErr *modelverify.UpstreamStatusError
	if errors.As(sendErr, &statusErr) {
		status = statusErr.Status
	}
	r.recordAttempt(channel.ID, 0, channelName, upstreamModel, "", dbmodel.AttemptFailed, status, duration, sendErr.Error())
	r.result.Error = sendErr.Error()
	r.result.StatusCode = status
	return false
}
