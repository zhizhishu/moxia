package batchimage

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// 渠道选择。
//
// 【为什么选渠在这一层而不是复用 relay 的迭代器】relay 的迭代器是围绕"一次 HTTP
// 请求、同步等上游"设计的：它按请求上下文挑渠道、当场拿 key 发请求、失败当场换
// 下一个。批处理完全不同——提交要立刻返回、真正干活是几分钟后、期间渠道可能被
// 停用。硬套那个迭代器会把"失败换渠道"的语义带进来，而批处理的"换渠道"意味着
// 上游换了一家、批次句柄作废，是另一回事。
//
// 【所以选渠的规则很窄】只在**提交那一刻**选一次，把 channel_id / channel_key_id
// 钉在任务行上，之后整条生命周期都用同一个渠道。中途渠道挂了就如实失败退款，
// 而不是偷偷换一家重跑（那会让用户拿到两家上游混在一起的图，且钱没法算）。

// 选渠的错误。
var (
	// ErrNoChannelAvailable 表示当前没有任何渠道能接这批活。
	ErrNoChannelAvailable = errors.New("no channel available for batch image")
	// ErrModelNotEnabled 表示没有渠道声明承接这个模型。
	ErrModelNotEnabled = errors.New("no channel enables this model for batch image")
)

// dbChannelResolver 是 ChannelResolver 的生产实现。
type dbChannelResolver struct{}

// defaultResolver 是包级默认实现（不持有状态，可以共享）。
var defaultResolver ChannelResolver = dbChannelResolver{}

// Resolve 按 id 取渠道与密钥。
func (dbChannelResolver) Resolve(ctx context.Context, channelID, channelKeyID int) (*model.Channel, *model.ChannelKey, error) {
	if channelID <= 0 {
		return nil, nil, fmt.Errorf("batch image: invalid channel id %d", channelID)
	}
	channel, err := op.ChannelGet(channelID, ctx)
	if err != nil {
		return nil, nil, err
	}
	if channel == nil {
		return nil, nil, fmt.Errorf("batch image: channel %d not found", channelID)
	}
	if !channel.Enabled {
		return nil, nil, fmt.Errorf("batch image: channel %d is disabled", channelID)
	}
	if channelKeyID <= 0 {
		return channel, nil, nil
	}
	for index := range channel.Keys {
		if channel.Keys[index].ID == channelKeyID {
			// 刻意用**值拷贝**返回：调用方拿到的是快照，不会在我们不知情时
			// 被别处改掉（channel 对象活在缓存里，会被其它请求并发更新）。
			key := channel.Keys[index]
			return channel, &key, nil
		}
	}
	return nil, nil, fmt.Errorf("batch image: key %d not found on channel %d", channelKeyID, channelID)
}

// Selection 是一次选渠的结果。
type Selection struct {
	Channel    *model.Channel
	ChannelKey *model.ChannelKey
	// Provider 是这个渠道配置的批处理上游。
	Provider string
	// UpstreamModel 是映射之后真正发给上游的模型名。
	UpstreamModel string
}

// SelectChannel 为一次提交挑渠道，**不带任何方案上下文**（内部直调 / 回归测试用）。
//
// 面向用户的提交必须走 SelectChannelInPlan：没有方案上下文时不会收窄，被管理员钉在某一档上的
// Key 就能把活派到档外渠道（见 plan_scope.go 的文件头）。
func SelectChannel(ctx context.Context, modelName string) (*Selection, error) {
	return SelectChannelInPlan(ctx, PlanContext{}, modelName)
}

// SelectChannelInPlan 与 SelectChannel 相同，但候选渠道必须先过方案边界。
//
// planCtx 是这次请求的方案上下文（handler 解析：Key 绑定 / 方案头 / 鉴权出口解析结果）。
// 处在方案语义里（Required）时，候选只能落在这一档、这个模型的合法成员/目标交集内；档解析
// 不出来回 ErrPlanUnavailable，收窄后没有候选回 ErrModelOutsidePlan，两者都**绝不**回落到
// 全站渠道。真正无方案（Required=false）时才保持 SelectChannel 的存量全站口径。
func SelectChannelInPlan(ctx context.Context, planCtx PlanContext, modelName string) (*Selection, error) {
	gate, err := ResolvePlanGate(planCtx)
	if err != nil {
		return nil, err
	}
	channels, err := op.ChannelList(ctx)
	if err != nil {
		return nil, err
	}
	scope, err := gate.ScopeForModel(ctx, strings.TrimSpace(modelName))
	if err != nil {
		return nil, err
	}
	return selectChannel(channels, modelName, scope)
}

// selectChannel 是两条导出入口共用的实现。
//
// 规则（按顺序）：
//  1. 渠道启用、且配置了 batch_image；
//  2. 渠道类型与上游协议不矛盾（gemini_api 要 Gemini 型渠道）；
//  3. 渠道声明承接这个模型（BatchImage.Models）；
//  4. 渠道在方案边界内（PlanScope 收窄时）；
//  5. 渠道有可用的 key；
//  6. 在合格的候选里，选 key 延迟最低的（与 GetBaseUrl 的口径一致：延迟低=更快）。
//
// 【为什么按延迟选而不是轮询】批处理是长时间占用，一次选错要错几十分钟。
// 延迟在这里是个粗糙但真实的健康信号；轮询会把活派给正在恢复的渠道。
func selectChannel(channels []model.Channel, modelName string, scope PlanScope) (*Selection, error) {
	modelName = strings.TrimSpace(modelName)
	if modelName == "" {
		return nil, fmt.Errorf("batch image: empty model")
	}

	type candidate struct {
		channel *model.Channel
		key     model.ChannelKey
		delay   int
	}
	var candidates []candidate
	var sawProviderChannel bool
	// scoped 数「过了方案边界、也确实是这个模型的批处理渠道」的条数：
	// 用它区分「档里根本没有合法候选」与「有候选但 key 全在冷却」。
	var scoped int

	for index := range channels {
		channel := &channels[index]
		if !channel.Enabled || channel.BatchImage == nil {
			continue
		}
		if !model.IsSupportedBatchImageProvider(channel.BatchImageProvider()) {
			continue
		}
		sawProviderChannel = true

		if !batchImageChannelCandidate(channel, modelName, scope) {
			continue
		}
		scoped++

		keys := channel.GetAvailableChannelKeys()
		if len(keys) == 0 {
			// 全部 key 都在冷却时用 last-resort 那档：批处理是低频操作，
			// 一次冷却不该让用户几分钟都提交不了。
			keys = channel.GetAvailableChannelKeysLastResort()
		}
		if len(keys) == 0 {
			continue
		}
		// 延迟取渠道 BaseURL 的健康延迟（与 GetBaseUrl 同一口径）。
		// 这是选渠唯一的排序依据：批处理一次占用很久，把活派给正在恢复的渠道
		// 会让用户等几十分钟才失败。
		delay := channelBaseDelay(channel)
		for _, key := range keys {
			candidates = append(candidates, candidate{
				channel: channel,
				key:     key,
				delay:   delay,
			})
		}
	}

	if len(candidates) == 0 {
		if scope.Enforced() && scoped == 0 {
			// 收窄后一个候选都不剩：如实说「档里没有」，不回落到档外渠道。
			return nil, fmt.Errorf("%w: %s", ErrModelOutsidePlan, modelName)
		}
		if sawProviderChannel {
			return nil, fmt.Errorf("%w: %s", ErrModelNotEnabled, modelName)
		}
		return nil, ErrNoChannelAvailable
	}

	// 稳定排序：延迟相同就按渠道 id 排，保证同样的输入选出同样的渠道
	// （否则每次提交飘到不同渠道，排查时对不上）。
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].delay != candidates[j].delay {
			return candidates[i].delay < candidates[j].delay
		}
		return candidates[i].channel.ID < candidates[j].channel.ID
	})

	best := candidates[0]
	key := best.key
	return &Selection{
		Channel:       best.channel,
		ChannelKey:    &key,
		Provider:      best.channel.BatchImageProvider(),
		UpstreamModel: upstreamModelFor(best.channel, modelName),
	}, nil
}

// batchImageChannelCandidate 报告这个渠道能不能承接这个模型的批处理，且是否在方案边界内。
//
// 【为什么单独抽出来】选渠（selectChannel）与 /models 列表（AvailableModels）必须用
// 同一套判据：两处各写一份，迟早一个说能用一个说不行。方案边界也在这里判，
// 所以「列表里看得到」必然意味着「提交时选得中」。
func batchImageChannelCandidate(channel *model.Channel, modelName string, scope PlanScope) bool {
	if channel == nil || !channel.Enabled || channel.BatchImage == nil {
		return false
	}
	provider := channel.BatchImageProvider()
	if !model.IsSupportedBatchImageProvider(provider) {
		return false
	}
	if !channel.BatchImageSupportsModel(modelName) {
		return false
	}
	// gemini_api 要求渠道本身的类型也是 Gemini：批处理走的是 Gemini 的原生协议，
	// 挂在一个 OpenAI 兼容渠道上等于用错误的 baseURL/密钥去谈 Gemini 协议。
	if provider == model.BatchImageProviderGeminiAPI &&
		channel.Type != outbound.OutboundTypeGemini {
		return false
	}
	// Vertex 只要求有 key（服务账号 JSON）和桶，与渠道 type 无关：
	// 它访问的是 aiplatform，不是 generativelanguage。
	return scope.AllowsChannel(channel)
}

// upstreamModelFor 把客户端模型名过一遍渠道映射（选渠与索引共用同一口径）。
func upstreamModelFor(channel *model.Channel, modelName string) string {
	if channel == nil {
		return modelName
	}
	if mapped, ok := channel.ModelMapping[modelName]; ok && strings.TrimSpace(mapped) != "" {
		return strings.TrimSpace(mapped)
	}
	return modelName
}

// channelBaseDelay 返回渠道里最低的 BaseURL 延迟（没有配置时返回 0）。
//
// 与 GetBaseUrl 的口径一致：0 表示"没有测量数据"，按最优先处理——
// 没测过的地址通常比一个测出来很慢的地址更值得试。
func channelBaseDelay(channel *model.Channel) int {
	if channel == nil || len(channel.BaseUrls) == 0 {
		return 0
	}
	best := 0
	bestSet := false
	for _, baseURL := range channel.BaseUrls {
		if baseURL.URL == "" {
			continue
		}
		if !bestSet || baseURL.Delay < best {
			best = baseURL.Delay
			bestSet = true
		}
	}
	return best
}

// DefaultResolver 返回生产用的渠道解析器（不持有状态，可以共享）。
func DefaultResolver() ChannelResolver {
	return defaultResolver
}
