package balancer

import (
	"sort"
	"strconv"
	"sync/atomic"

	"github.com/zhizhishu/moxia/internal/model"
)

// 方案作用域：同一把 Key、同一个模型在 VIP 与 SVIP 下并发时共用渠道池（例如 #96/#89/#41
// 同时是两档的候选）。粘性会话键与轮询游标如果只按「Key + 模型」算，两条方案就会互相顶掉
// 对方的会话保持、共用一个轮询起点 —— 现场表现是「VIP 的会话被 SVIP 抢到另一条渠道」和
// 「两条方案的轮流顺序一路错位」。
//
// 方案 ID 只进**本包内部的 map 键**，绝不动 clientSessionKey 的值本身：那个值还要合成上游
// 指纹/会话身份（claude/codex fingerprint、raw responses），出站字节必须零变化。
const planScopeKeyPrefix = "plan:"

// PlanStickySessionKey 把客户端会话键收成「方案作用域」里的粘性键。
//
// planID <= 0（非方案路由：模型池、渠道测试、内部调用）原样返回入参，粘性 map 的键逐字节
// 与改动前一致 —— 所有旧分组、旧测试的行为不变。方案路由下加 "plan:<id>:" 前缀：不同档的
// 键必然不同，同一档内的行为与改动前完全一样（clientSessionKey 为空时就是 "plan:<id>"，
// 仍然按「Key + 模型 + 这一档」整档共用一个粘性记录）。
func PlanStickySessionKey(planID int, clientSessionKey string) string {
	if planID <= 0 {
		return clientSessionKey
	}
	scope := planScopeKeyPrefix + strconv.Itoa(planID)
	if clientSessionKey == "" {
		return scope
	}
	return scope + ":" + clientSessionKey
}

// StickySessionKey 返回这个迭代器所属分组作用域里的粘性键。
//
// 读、写粘性必须走同一个键：NewIteratorWithSession 按方案作用域读，relay 的写入点也必须
// 按方案作用域写，否则两边对不上，填充优先（全程粘性）会退化成每次重新选路。
// nil 安全：救援/回退路径上 relay 可能拿到空迭代器。
func (it *Iterator) StickySessionKey(clientSessionKey string) string {
	if it == nil {
		return clientSessionKey
	}
	return PlanStickySessionKey(it.planID, clientSessionKey)
}

// planRoundRobinCounterKey 是方案轮询游标在 roundRobinCounters 里的键：planID <= 0 时就是
// 原来的成员签名（旧分组逐字节兼容），否则前面加 "plan:<id>|"。
func planRoundRobinCounterKey(planID int, items []model.GroupItem) string {
	signature := roundRobinSignature(items)
	if planID <= 0 {
		return signature
	}
	return planScopeKeyPrefix + strconv.Itoa(planID) + "|" + signature
}

// planRoundRobinCounterForItems 取「这一档 · 这一级候选」的轮询计数器：VIP 与 SVIP 在同一个
// 渠道集合上各推进各的起点，互不干扰。planID <= 0 时落到的键与 roundRobinCounterForItems
// 完全相同，所以非方案路由不会多出任何计数器。
func planRoundRobinCounterForItems(planID int, items []model.GroupItem) *uint64 {
	counter := new(uint64)
	actual, _ := roundRobinCounters.LoadOrStore(planRoundRobinCounterKey(planID, items), counter)
	return actual.(*uint64)
}

// planRotateLevelScoped 轮流一级：同一硬层的候选按「方案作用域」的游标整体旋转（这一级的成员
// 顺序由调用方给，PlanRotate.Candidates 已经按数字 / ChannelID 排好）。
//
// 计数器按这一级的**全部成员**（含暂时不能用的）取，所以某个渠道临时不能用时，其余渠道的轮流
// 节奏不会被打乱。planID <= 0 落到旧分组的同一张计数器（planRoundRobinCounterKey 在 planID 0
// 时就是 roundRobinSignature），非方案路由的轮流逐字节不变。
func planRotateLevelScoped(planID int, level []model.GroupItem) []model.GroupItem {
	if len(level) <= 1 {
		return append([]model.GroupItem(nil), level...)
	}
	start := int((atomic.AddUint64(planRoundRobinCounterForItems(planID, level), 1) - 1) % uint64(len(level)))
	healthy := make([]model.GroupItem, 0, len(level))
	unhealthy := make([]model.GroupItem, 0)
	for offset := 0; offset < len(level); offset++ {
		item := level[(start+offset)%len(level)]
		if planRotateHealthy(item) {
			healthy = append(healthy, item)
		} else {
			unhealthy = append(unhealthy, item)
		}
	}
	sort.SliceStable(unhealthy, func(i, j int) bool { return spreadTier(unhealthy[i]) < spreadTier(unhealthy[j]) })
	return append(healthy, unhealthy...)
}
