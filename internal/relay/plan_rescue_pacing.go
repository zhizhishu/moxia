package relay

import (
	"context"
	"net/http"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/relay/retryafter"
	transformermodel "github.com/zhizhishu/moxia/internal/transformer/model"
)

// 档内（显式持有档）自动救援的成员选择。
//
// 显式持有档是硬边界：档外一个候选都不许进（见 shouldReturnToOriginalGroup），所以
// 「救援下一轮打谁」只能由**档内成员自己的可用时刻**决定。旧行为是每 1 秒重选一次档、
// 再打同一批刚失败的成员：一次档内失败被拖成 250s+ 的连发，既是无退避紧循环，也是把
// 同一批渠道按秒炮击。这里的成员规则只有三条：
//
//  1. 档内还有没试过、现在就能发的成员 → 立刻换它（档内健康成员接管，没有延迟）；
//  2. 成员全部试过、也没有任何一个在冷却 → 允许在下一轮复用同一批成员（单成员档也要
//     能反复重试同一个目标）；**等多久不归这里管**，由 rescue_scheduler.go 的名义退避
//     （500ms 起、8s 封顶、有界抖动）决定——这正是「不许每秒重打同一批」的落点；
//  3. 成员正在冷却（熔断/半开、上游 Retry-After 落地的软冷却、Key 的状态冷却窗口）
//     → 报出**最早**那个恢复时刻，由调度器与本轮退避取 max；实际能睡到什么时候仍由
//     既有的救援窗口死线收口。
//
// 救援窗口与停手条件本身一个字都不改（见 rescue_scheduler.go）。
type planRescuePacing struct {
	// wait 是档内最早恢复等待；0 表示没有成员在冷却（或现在就能换人）。
	wait time.Duration
	// retry 为假表示档内没有任何可派发的成员，自动救援到此为止。
	retry bool
	// immediate 为真表示档内还有没试过、此刻就能发的成员：调度器不得再叠本地退避。
	immediate bool
}

// planRescueNext 计算显式持有档下一轮自动救援该怎么走。
//
// attempts 是本请求到目前为止的全部尝试记录（含跳过/熔断跳过）：只要某个成员已经被
// 派发过或被健康检查拒过，它就不再是「没试过的成员」，不会因为「现在可用」被立刻重打。
func planRescueNext(ctx context.Context, group dbmodel.Group, endpoint string, internalRequest *transformermodel.InternalLLMRequest, attempts []dbmodel.ChannelAttempt, metrics ...*RelayMetrics) planRescuePacing {
	if len(group.Items) == 0 {
		return planRescuePacing{}
	}
	tried := attemptedChannelIDs(attempts)
	// earliest 是本档所有「在冷却」的成员里最早的恢复时刻；0 = 没有成员在冷却。
	var earliest time.Duration
	type member struct {
		channel *dbmodel.Channel
		item    dbmodel.GroupItem
	}
	members := make([]member, 0, len(group.Items))
	for _, item := range group.Items {
		channel, err := op.ChannelGet(item.ChannelID, ctx)
		if err != nil || channel == nil || !channel.Enabled {
			// 停用/取不到的成员既不能试也不能等。
			continue
		}
		if len(metrics) > 0 && metrics[0] != nil {
			eligible := metrics[0].withoutAuthRefusals(channel)
			if eligible != channel && len(eligible.GetAllEnabledChannelKeys()) == 0 {
				continue
			}
			channel = eligible
		}
		members = append(members, member{channel, item})
	}
	for _, m := range members {
		channel, item := m.channel, m.item
		var wait time.Duration
		if len(members) == 1 && channel.ResolveCircuitMode() == dbmodel.CircuitModeGentle {
			// No peer can take over. Only a provider stop adds a channel-wide floor;
			// key health, auth quarantine and the scheduler's upstream floor remain.
			wait = max(balancer.LastCandidateRiskWait(channel.ID), planMemberKeyRecoveryWait(channel, item, endpoint, internalRequest))
		} else {
			wait = planMemberRecoveryWait(channel, item, endpoint, internalRequest)
		}
		if wait <= 0 {
			if _, seen := tried[item.ChannelID]; !seen {
				// 档内还有一条没试过、现在就能发的成员：立刻换过去。
				return planRescuePacing{retry: true, immediate: true}
			}
			// 渠道试过但管理员在窗口内换了 Key（禁用失败的、启用新的）：这条渠道对
			// 本请求而言还有从没派发过的可用 Key，重打它不是炮击同一批——这正是
			// 救援四条里「换 Key 再试」的档内形态，立刻再试。
			if planMemberHasUntriedKey(channel, item.ChannelID, attempts) {
				return planRescuePacing{retry: true, immediate: true}
			}
			// 试过、也不在冷却、又没有新 Key：复用同一批成员可以，但必须等调度器的
			// 名义退避，绝不在这里直接放行。
			continue
		}
		if earliest == 0 || wait < earliest {
			earliest = wait
		}
	}
	if len(members) == 0 {
		// 档内一条能派的成员都没有（全停用/取不到）：没有可重放的目标，停手。
		return planRescuePacing{}
	}
	if earliest > 0 {
		if earliest > retryafter.MaxWait {
			// 上游明确恢复时间的最长冷却仍是 1 小时（救援四条第三条）。
			earliest = retryafter.MaxWait
		}
		return planRescuePacing{wait: earliest, retry: true}
	}
	// 成员全部试过且都不在冷却：允许复用，等多久交给调度器的退避。
	return planRescuePacing{retry: true}
}

// planMemberRecoveryWait 返回这个成员「下一次真的能发出去」还要等多久；0 表示现在就能发。
//
// 取该成员所有可用 Key 里最早的那一个：只要有一条 Key 既没熔断、也没在软冷却/状态冷却里，
// 这个成员此刻就能派发。
func planMemberRecoveryWait(channel *dbmodel.Channel, item dbmodel.GroupItem, endpoint string, internalRequest *transformermodel.InternalLLMRequest) time.Duration {
	if channel == nil {
		return planRescueIdleWait()
	}
	if channel.ResolveCircuitMode() == dbmodel.CircuitModeDirect {
		// 直连档失败时压根不记 circuit/runtime 健康状态（见 relay.go 的
		// recordChannelHealth 口径），它永远「现在就能发」。gentle 也带着旧的
		// DisableCircuitBreaker=true，但它不是直连：按旧布尔判会把 gentle 的休息/
		// 软冷却整段跳过，所以一律认 ResolveCircuitMode() 的真实档位。
		return 0
	}
	var rest time.Duration
	if channel.ResolveCircuitMode() == dbmodel.CircuitModeGentle {
		if v := balancer.ProtectionState(channel.ID); v.State == dbmodel.ChannelProtectionResting || v.State == dbmodel.ChannelProtectionRiskStop {
			rest = max(0, time.Until(time.UnixMilli(v.UntilMs)))
		}
	}
	return max(rest, planMemberKeyRecoveryWait(channel, item, endpoint, internalRequest))
}

func planMemberKeyRecoveryWait(channel *dbmodel.Channel, item dbmodel.GroupItem, endpoint string, internalRequest *transformermodel.InternalLLMRequest) time.Duration {
	keys := channel.GetAllEnabledChannelKeys()
	if len(keys) == 0 {
		// 一条可用 Key 都没有：不是「现在可用」，按现有熔断基础冷却的时间再来看。
		return planRescueIdleWait()
	}
	capability := routingCapabilityKey(internalRequest, channel)
	nowSec := time.Now().Unix()
	var best time.Duration
	for _, key := range keys {
		wait := planKeyRecoveryWait(channel.ID, key, item.ModelName, endpoint, capability, nowSec)
		if wait <= 0 {
			return 0
		}
		if best == 0 || wait < best {
			best = wait
		}
	}
	return best
}

// planKeyRecoveryWait 取一条 Key 的剩余冷却：熔断/半开剩余、软冷却（上游 Retry-After 或
// 暂态退避落地的那个）、Key 状态冷却窗口，三者取最大。0 表示这条 Key 现在就能发。
func planKeyRecoveryWait(channelID int, key dbmodel.ChannelKey, modelName, endpoint, capability string, nowSec int64) time.Duration {
	var wait time.Duration
	if tripped, remaining := balancer.IsTrippedScoped(channelID, key.ID, modelName, endpoint, capability); tripped {
		if remaining <= 0 {
			// 半开：已经有一次探测在飞，它的结论一轮内就回来。
			remaining = time.Second
		}
		wait = remaining
	}
	if soft := time.Duration(balancer.SnapshotKeyRuntime(channelID, key.ID, modelName).CooldownRemainingMs) * time.Millisecond; soft > wait {
		wait = soft
	}
	if window := planKeyCooldownWindowWait(key, nowSec); window > wait {
		wait = window
	}
	return wait
}

// planKeyCooldownWindowWait 与 model 包里 GetAvailableChannelKeys 的 Key 状态冷却窗口同口径
// （keyCooldownWindow 未导出，这里按同一张表复算剩余时间）：401 隔离更久，429/瞬态 5xx 短冷却。
func planKeyCooldownWindowWait(key dbmodel.ChannelKey, nowSec int64) time.Duration {
	var window time.Duration
	switch key.StatusCode {
	case http.StatusUnauthorized:
		window = dbmodel.ChannelKeyAuthErrorCooldown
	case http.StatusTooManyRequests:
		window = dbmodel.ChannelKeyCooldown
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout, 520, 529:
		window = dbmodel.ChannelKeyTransientCooldown
	default:
		return 0
	}
	if key.LastUseTimeStamp <= 0 {
		return 0
	}
	elapsed := nowSec - key.LastUseTimeStamp
	if elapsed >= int64(window/time.Second) {
		return 0
	}
	return window - time.Duration(elapsed)*time.Second
}

// planRescueIdleWait 是「成员此刻不可用、又拿不到明确恢复时刻」时的等待：沿用现有熔断
// 基础冷却（默认 30s，受管理员设置与上限约束），绝不按秒重打。
func planRescueIdleWait() time.Duration {
	if wait := balancer.GetCooldown(1); wait > 0 {
		return wait
	}
	return time.Second
}

// attemptedChannelIDs 收集本请求已经派发过或已被健康检查拒过的渠道 ID。口径与
// excludeAttemptedChannels 一致：任何一条带渠道 ID 的尝试都算「试过了」。
func attemptedChannelIDs(attempts []dbmodel.ChannelAttempt) map[int]struct{} {
	tried := make(map[int]struct{}, len(attempts))
	for _, attempt := range attempts {
		if attempt.ChannelID != 0 {
			tried[attempt.ChannelID] = struct{}{}
		}
	}
	return tried
}

// planMemberHasUntriedKey 判断这条已经派发过的渠道现在是否还有**本请求从没用过**的
// 可用 Key：救援窗口内管理员换掉失败的 Key（禁旧启新）后，渠道 ID 没变、但候发 Key
// 集合变了——按渠道级「试过」把它排除会把换 Key 救援直接堵死（档内只剩这一条成员时
// 尤其如此：救援四条里的换 Key 再试一次都走不到）。
//
// 口径保守：历史尝试没带 Key ID（ChannelKeyID=0，例如健康检查拒发那一档）时无法证明
// 哪条 Key 用过，只有当当前可用的 Key 一条都不在「已知的已试 Key」集合里、且已知集合
// 非空时才算有新 Key；完全没有任何 Key 级记录时按没有新 Key 处理（退回渠道级口径，
// 不多发一次冤枉请求）。
func planMemberHasUntriedKey(channel *dbmodel.Channel, channelID int, attempts []dbmodel.ChannelAttempt) bool {
	if channel == nil {
		return false
	}
	triedKeys := make(map[int]struct{})
	keyEvidence := false
	for _, attempt := range attempts {
		if attempt.ChannelID != channelID {
			continue
		}
		if attempt.ChannelKeyID != 0 {
			triedKeys[attempt.ChannelKeyID] = struct{}{}
			keyEvidence = true
		}
	}
	if !keyEvidence {
		return false
	}
	for _, key := range channel.GetAllEnabledChannelKeys() {
		if key.ID == 0 {
			continue
		}
		if _, seen := triedKeys[key.ID]; !seen {
			return true
		}
	}
	return false
}
