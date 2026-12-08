package batchimage

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

// 方案边界：批量生图的候选渠道必须与调用者的方案上下文**取交集**。
//
// 【为什么选渠要看档】批量生图原来只按渠道自己的批处理配置选：谁的延迟低就选谁。
// 于是一把被管理员钉在 VIP 上的 Key，只要提交一个档内模型，就能把活派到 VIP 之外的
// 渠道去——档只约束了「能不能发」，没约束「发到哪」。这里的越权成本是实打实的：
// 那些渠道是别人付钱的额度，批处理一次还占用很久。
//
// 【什么叫「处在方案语义里」】由调用方（handler）解析后随 PlanContext.Required 传进来，
// 三者任一为真：① 这把 Key 自己有方案绑定（管理员把它的档钉死）；② 请求点名了方案头；
// ③ 鉴权出口已经有这次请求的方案解析结果（方案过滤上下文）。此时候选渠道必须严格落在
// 「这一档、这个模型」的合法成员/目标里；档解析不出来就**本地拒绝**（ErrPlanUnavailable），
// 绝不回落到全站渠道——受限 Key 的权限不会因为一次解析失败、主人被撤权或档被停用而变宽。
// 这里刻意不再用 op.AccessPlanExplicitlyHeldByKey 当开关：它同时把「主人被降档」判成
// false，拿它当唯一判据等于让降档当天重新拿回全站候选。
//
// 【真正的无方案】Key 没有任何绑定、也没点名方案（Required=false）时，手里的 plan 只是兜底
// 推导出来的主人主档 / 站点默认，不是管理员给这把 Key 的范围；这时保持存量的全站选渠
// （与 op.AccessPlanSelect 的空绑定分支、relay.selectRouteGroup 的非成员口径一致）。
//
// 【零合法目标 = 全拒】收窄之后，档内没有这个模型的规则、或规则没有可用目标、或与成员的
// 交集为空，一律按空集处理：不许拿全站模型池顶上（聊天入口对显式持有的档也是 404/503）。
//
// 【目标 ∩ 成员】模型规则的目标渠道集合（op.AccessPlanGroupForModel）与档的成员渠道集合
// （plan.MemberChannelIDs）同时存在时取交集：只有既被这一档授权为成员、又被这个模型的目标
// 点名的渠道才合法。成员表为空的老方案没有可交集，按目标表判定（见 op/access_plan_member.go：
// 空成员表不当拒绝理由）。
//
// 【与 /models 列表共用一份判据】列表与选渠各写一套过滤，必然一个说能用一个说不行；
// 更糟的是列表会把「档外渠道承接的模型」公开出去，等于把越权候选摆到用户面前。
// 见 AvailableModels：它和 SelectChannelInPlan 走同一个 gate / scope。

// ErrModelOutsidePlan 表示这次请求在给定的方案上下文里没有合法候选渠道。
//
// 它是**授权边界**，不是渠道故障：客户端不该重试，也不该被提示「上游挂了」。
var ErrModelOutsidePlan = errors.New("batch image: no candidate channel is authorized in the caller's access plan")

// ErrPlanUnavailable 表示这次请求处在方案语义里，但这一档解析不出来（档被停用 / 主档待配置 /
// 鉴权出口那次解析失败）。
//
// 这类请求必须**本地拒绝**：拿不到档就等于拿不到授权范围，回落到全站渠道正是要修的越权。
var ErrPlanUnavailable = errors.New("batch image: the access plan of this api key is unavailable")

// PlanContext 是一次调用携带的方案上下文。
//
// 由 handler 解析（Key 绑定 / 方案头 / 鉴权出口解析结果），选渠与 /models 列表都用它：
// 同一个上下文在两条路径上给出同一个边界，列表里看得到就一定能提交成功。
type PlanContext struct {
	// Plan 是这次请求解析出的档（计价与选渠共用）；nil 表示解析不出来。
	Plan *model.AccessPlan
	// Required 为真表示这次请求确实处在方案语义里：候选渠道必须与这一档、这个模型的合法
	// 成员/目标取交集，Plan 为 nil 时整体拒绝（fail closed）。为假才是真正的「无方案」存量口径。
	Required bool
}

// planScopeMode 是边界的两种状态：不收窄，或只在给定渠道集合里选。
type planScopeMode uint8

const (
	// planScopeOpen 表示这次请求没有被档收窄（真正无方案：无档、无绑定、未点名方案）。
	planScopeOpen planScopeMode = iota
	// planScopeChannels 表示只在 channels 这个集合里选（空集合 = 全拒）。
	planScopeChannels
)

// PlanScope 是一次请求的渠道授权边界。
type PlanScope struct {
	mode     planScopeMode
	channels map[int]struct{}
}

// Enforced 报告这次请求是否真的被档收窄。
func (s PlanScope) Enforced() bool { return s.mode != planScopeOpen }

// AllowsChannel 报告这个渠道是否在档的授权范围内；未收窄时一律允许。
//
// nil 渠道在收窄时一律拒绝：拿不到渠道行时放行等于让边界依赖调用方的 nil 判断。
func (s PlanScope) AllowsChannel(channel *model.Channel) bool {
	if s.mode == planScopeOpen {
		return true
	}
	if channel == nil {
		return false
	}
	_, ok := s.channels[channel.ID]
	return ok
}

// PlanGate 是「这次调用受哪个档约束」的判定结果。
//
// 解析一次、按模型反复问：/models 列表要为一个渠道里的每个模型算边界，每算一次都去重解
// 方案既慢又可能在两次之间变卦。
type PlanGate struct {
	plan     *model.AccessPlan
	enforced bool
}

// ResolvePlanGate 把方案上下文兑成边界判定。
//
// 处在方案语义里（Required）却拿不到档时**回错**（ErrPlanUnavailable），由调用方本地拒绝；
// 不拿全站渠道顶上，也不把「解析失败」当成「没有方案」。
func ResolvePlanGate(planCtx PlanContext) (PlanGate, error) {
	if !planCtx.Required {
		// 真正无方案：手里的档只是兜底推导（主人主档 / 站点默认），不是授权范围，不收窄。
		return PlanGate{}, nil
	}
	if planCtx.Plan == nil || planCtx.Plan.ID <= 0 {
		return PlanGate{}, ErrPlanUnavailable
	}
	return PlanGate{plan: planCtx.Plan, enforced: true}, nil
}

// KeyHasPlanBindings 报告这把 Key 自己有**绑定行**（= 管理员按档限定的受限 Key）。
//
// 【为什么不看 APIKey.AccessPlanIDs 投影】那个投影按「档还在缓存里」逐个跳过：绑定行还在、
// 但档已被删 / 缓存里查不到时它会给出空集合（op.attachAPIKeyAccessPlans 的 continue），把受限
// Key 误判成无方案 Key；随后档又解析不出来，就正好退回全站选渠。这里直接按 api_key_id 做一次
// 索引存在性查询（只读）：悬空绑定同样算「有绑定」。查库失败一律回错，由调用方 fail closed。
func KeyHasPlanBindings(ctx context.Context, apiKeyID int) (bool, error) {
	if apiKeyID <= 0 {
		return false, nil
	}
	handle := db.GetDB()
	if handle == nil {
		return false, fmt.Errorf("batch image: database is not initialized")
	}
	var count int64
	if err := handle.WithContext(ctx).Model(&model.APIKeyAccessPlan{}).
		Where("api_key_id = ?", apiKeyID).Count(&count).Error; err != nil {
		return false, fmt.Errorf("batch image: count access plan bindings of key %d: %w", apiKeyID, err)
	}
	return count > 0, nil
}

// PlanFacts 是 handler 在鉴权边缘能观察到的事实（只描述事实，不写判定）。
type PlanFacts struct {
	// Plan 是这次请求解析出的档（鉴权出口的解析结果优先，否则按严格口径现解）；nil = 没解出来。
	Plan *model.AccessPlan
	// Resolved 表示鉴权出口已经给过这次请求一次方案解析（方案过滤上下文存在）。
	Resolved bool
	// PlanErr 是那次解析的错误。
	PlanErr error
	// KeyBound 表示这把 Key 自己有绑定行（受限 Key）。
	KeyBound bool
	// Named 表示请求点名了方案头（X-Moxia-Plan / X-Moxia-Group）。
	Named bool
	// Held 表示解析出的档此刻仍是「Key 绑定 ∩ 主人当前授权 ∩ 档启用」
	// （op.AccessPlanExplicitlyHeldByKey）；KeyBound 为真时它才有意义。
	Held bool
}

// DecidePlanContext 把事实兑成方案上下文：handler 与选渠 / 列表共同遵守的唯一判定点。
//
// 【VETO 而不是开关】Key 有绑定行时，AccessPlanExplicitlyHeldByKey 的 false 只说明「这一档
// 此刻不该再被这把 Key 用了」——主人被降档或撤权、档被停用、绑定悬空，都算。这不是「这把 Key
// 没有方案」的证据，所以一律 fail closed（ErrPlanUnavailable），绝不退回全站渠道。
// 只有**一条绑定行都没有、也没点名方案**的 Key（真正无方案的存量）才保持全站口径；那种情况
// 手里的 Plan 只是兜底推导（主人主档 / 站点默认），只用于计价倍率，不参与选渠。
func DecidePlanContext(f PlanFacts) (PlanContext, error) {
	if !f.Resolved && !f.KeyBound && !f.Named {
		return PlanContext{Plan: f.Plan}, nil
	}
	if f.Resolved && f.PlanErr != nil {
		return PlanContext{}, ErrPlanUnavailable
	}
	if f.Plan == nil || f.Plan.ID <= 0 {
		return PlanContext{}, ErrPlanUnavailable
	}
	if f.KeyBound && !f.Held {
		return PlanContext{}, ErrPlanUnavailable
	}
	return PlanContext{Plan: f.Plan, Required: true}, nil
}

// ScopeForModel 算出这个模型在档内的候选渠道边界。
//
// 只看缓存里的方案快照（plan.MemberChannelIDs / RouteProfile），不打库：提交路径已经在鉴权
// 出口解析过一次档，没有必要再查一遍。
func (g PlanGate) ScopeForModel(ctx context.Context, modelName string) (PlanScope, error) {
	if !g.enforced || g.plan == nil {
		return PlanScope{}, nil
	}
	group, rule, ok, err := op.AccessPlanGroupForModel(g.plan, modelName, ctx)
	if err != nil {
		return PlanScope{}, err
	}
	members := planMemberChannels(g.plan)
	// 收窄后一律从空集开始：任何一步算不出合法渠道，结果就是「一个都不许」。
	scope := PlanScope{mode: planScopeChannels, channels: make(map[int]struct{})}
	if ok {
		for _, item := range group.Items {
			if item.ChannelID <= 0 {
				continue
			}
			// 目标表与成员表都在时取交集；成员表为空（老方案）时以目标表为准。
			if len(members) > 0 {
				if _, member := members[item.ChannelID]; !member {
					continue
				}
			}
			scope.channels[item.ChannelID] = struct{}{}
		}
		return scope, nil
	}
	if rule != nil {
		// 档内认得这个模型，但此刻没有可用目标渠道：空集合 = 全拒（与聊天入口的 503 同口径）。
		return scope, nil
	}
	// 档内没有这个模型的规则：只用这一档的成员渠道。没有成员 = 空集合 = 全拒，
	// 不再拿「档里没配」当放行理由——那正是受限 Key 回落到全站的口子。
	for channelID := range members {
		scope.channels[channelID] = struct{}{}
	}
	return scope, nil
}

// planMemberChannels 把方案的成员渠道摊成集合（空 = 这一档没有成员表数据）。
func planMemberChannels(plan *model.AccessPlan) map[int]struct{} {
	if plan == nil || len(plan.MemberChannelIDs) == 0 {
		return nil
	}
	members := make(map[int]struct{}, len(plan.MemberChannelIDs))
	for _, channelID := range plan.MemberChannelIDs {
		if channelID > 0 {
			members[channelID] = struct{}{}
		}
	}
	return members
}

// ModelOffer 是 /models 列表里的一项：一个可承接批处理的模型，以及承接它的上游。
type ModelOffer struct {
	Model     string
	Providers []string
}

// AvailableModels 列出这次调用在该方案上下文里真正可用的批处理模型。
//
// 与 SelectChannelInPlan 共用同一套判据（batchImageChannelCandidate 内含档边界），
// 所以「列表里看得到」和「提交时选得中」不会各说各话：档外渠道承接的模型不会出现在
// 这里，档内渠道没声明的模型也不会。
func AvailableModels(ctx context.Context, planCtx PlanContext) ([]ModelOffer, error) {
	gate, err := ResolvePlanGate(planCtx)
	if err != nil {
		return nil, err
	}
	channels, err := op.ChannelList(ctx)
	if err != nil {
		return nil, err
	}

	names := make([]string, 0, 8)
	providers := make(map[string][]string, 8)
	scopes := make(map[string]PlanScope, 8)
	for index := range channels {
		channel := &channels[index]
		if !channel.Enabled || channel.BatchImage == nil {
			continue
		}
		for _, declared := range channel.BatchImage.Models {
			name := strings.TrimSpace(declared)
			if name == "" {
				continue
			}
			scope, cached := scopes[name]
			if !cached {
				if scope, err = gate.ScopeForModel(ctx, name); err != nil {
					return nil, err
				}
				scopes[name] = scope
			}
			if !batchImageChannelCandidate(channel, name, scope) {
				continue
			}
			provider := channel.BatchImageProvider()
			if _, seen := providers[name]; !seen {
				names = append(names, name)
			}
			providers[name] = appendModelProviderOnce(providers[name], provider)
		}
	}

	sort.Strings(names)
	offers := make([]ModelOffer, 0, len(names))
	for _, name := range names {
		offers = append(offers, ModelOffer{Model: name, Providers: providers[name]})
	}
	return offers, nil
}

// appendModelProviderOnce 追加一个上游名，已经在这一项的清单里就跳过。
func appendModelProviderOnce(values []string, provider string) []string {
	for _, value := range values {
		if value == provider {
			return values
		}
	}
	return append(values, provider)
}
