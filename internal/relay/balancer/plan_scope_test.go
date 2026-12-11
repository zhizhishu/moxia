package balancer

import (
	"sync"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
)

// 方案作用域隔离的单测：VIP 与 SVIP 并发时共用渠道池，粘性会话键与轮询游标必须各算各的，
// 而「没有方案」（planID <= 0）必须与改动前逐字节一致 —— 旧分组、旧测试一行都不能变。

func TestPlanStickySessionKeyKeepsLegacyKeyWithoutPlan(t *testing.T) {
	cases := []struct {
		name    string
		planID  int
		session string
		want    string
	}{
		{"no plan, no session", 0, "", ""},
		{"no plan, session untouched", 0, "oct:abc", "oct:abc"},
		{"negative plan id is not a plan", -3, "oct:abc", "oct:abc"},
		{"plan, no session", 7, "", "plan:7"},
		{"plan with session", 7, "oct:abc", "plan:7:oct:abc"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := PlanStickySessionKey(tc.planID, tc.session); got != tc.want {
				t.Fatalf("PlanStickySessionKey(%d, %q) = %q, want %q", tc.planID, tc.session, got, tc.want)
			}
		})
	}
}

// 不同档的键必须不同，同一档的键必须稳定：粘性写入与读取靠这两条对上。
func TestPlanStickySessionKeySeparatesPlans(t *testing.T) {
	vip := PlanStickySessionKey(11, "oct:abc")
	svip := PlanStickySessionKey(12, "oct:abc")
	if vip == svip {
		t.Fatalf("VIP and SVIP resolved to the same sticky key %q", vip)
	}
	if again := PlanStickySessionKey(11, "oct:abc"); again != vip {
		t.Fatalf("same plan/session produced two keys: %q vs %q", vip, again)
	}
	if vip == "oct:abc" {
		t.Fatalf("plan scope must not degrade to the bare session key")
	}
}

// nil 迭代器原样返回客户端会话键：relay 的救援/回退路径可能没有迭代器，不能 panic。
func TestIteratorStickySessionKeyNilSafe(t *testing.T) {
	var it *Iterator
	if got := it.StickySessionKey("oct:abc"); got != "oct:abc" {
		t.Fatalf("nil iterator StickySessionKey = %q, want the raw session key", got)
	}
}

func TestIteratorStickySessionKeyFollowsGroupPlanID(t *testing.T) {
	globalSession = sync.Map{}
	prev := sessionKeepTimeDefault
	defer func() { sessionKeepTimeDefault = prev }()
	sessionKeepTimeDefault = func() int { return 300 }

	// 同一硬层两条渠道（ChannelPriority 都是 0、Priority 都是 1）。FillFirst 在优先级全等时
	// 按 ChannelID 升序定格（sortByRoutingPriority 的稳定尾键），自然顺序是 [89, 96]；粘性只在
	// SameRoutingTier 为真的同一硬层内提前。所以「粘住 96」才能被观察到——96 天然排第二。
	items := []model.GroupItem{
		{ChannelID: 96, ModelName: "m", Priority: 1, RoutingStats: healthyStats()},
		{ChannelID: 89, ModelName: "m", Priority: 1, RoutingStats: healthyStats()},
	}
	vipGroup := model.Group{Mode: model.GroupModeFillFirst, PlanRoute: true, AccessPlanID: 11, Items: items}
	svipGroup := model.Group{Mode: model.GroupModeFillFirst, PlanRoute: true, AccessPlanID: 12, Items: items}
	plainGroup := model.Group{Mode: model.GroupModeFillFirst, Items: items}

	if got, want := NewIteratorWithSession(vipGroup, 9, "m", "s", true).StickySessionKey("s"), "plan:11:s"; got != want {
		t.Fatalf("VIP iterator sticky key = %q, want %q", got, want)
	}
	if got, want := NewIteratorWithSession(plainGroup, 9, "m", "s", true).StickySessionKey("s"), "s"; got != want {
		t.Fatalf("non-plan iterator sticky key = %q, want %q (legacy key)", got, want)
	}

	// 在 VIP 作用域粘住自然顺序里排第二的 96：SVIP 与无方案迭代器必须还从自然的 89 开头。
	// 这就是作用域的判别点：planID=0（旧键）时三个迭代器共用裸 clientSessionKey，SVIP 会读到
	// 同一条记录并被带到 96，下面两条断言就会挂。
	vipKey := NewIteratorWithSession(vipGroup, 9, "m", "s", true).StickySessionKey("s")
	SetStickyWithSessionKey(9, "m", vipKey, 96, 960)
	if got := firstChannelID(NewIteratorWithSession(svipGroup, 9, "m", "s", true)); got != 89 {
		t.Fatalf("SVIP iterator was steered by VIP sticky: first channel %d, want 89 (natural first of the tier)", got)
	}
	if got := firstChannelID(NewIteratorWithSession(plainGroup, 9, "m", "s", true)); got != 89 {
		t.Fatalf("plan sticky leaked into the non-plan group: first channel %d, want 89 (natural first of the tier)", got)
	}
	vipIter := NewIteratorWithSession(vipGroup, 9, "m", "s", true)
	if got := firstChannelID(vipIter); got != 96 {
		t.Fatalf("VIP sticky was not honored inside its own scope: first channel %d, want 96 (the sticky channel)", got)
	}
	if !vipIter.IsStickyChannelKey(96, 960) {
		t.Fatalf("VIP sticky key id was not preserved")
	}
}

// 计数器键：没有方案时就是原来的成员签名（旧分组用同一张计数器），有方案时按档分开。
func TestPlanRoundRobinCounterKeyScoping(t *testing.T) {
	items := []model.GroupItem{
		{ChannelID: 96, ModelName: "m"},
		{ChannelID: 89, ModelName: "m"},
	}
	legacy := roundRobinSignature(items)
	if got := planRoundRobinCounterKey(0, items); got != legacy {
		t.Fatalf("planID 0 counter key = %q, want the legacy signature %q", got, legacy)
	}
	vipKey := planRoundRobinCounterKey(11, items)
	svipKey := planRoundRobinCounterKey(12, items)
	if vipKey == svipKey || vipKey == legacy || svipKey == legacy {
		t.Fatalf("counter keys collapsed: legacy=%q vip=%q svip=%q", legacy, vipKey, svipKey)
	}
}

// 同层轮询游标互不影响：推进 VIP 的起点不动 SVIP 的起点。
func TestPlanRotateCursorIsPerPlan(t *testing.T) {
	resetPlanRouteState()
	level := []model.GroupItem{
		{ChannelID: 96, ModelName: "m", Priority: 1, RoutingStats: healthyStats()},
		{ChannelID: 89, ModelName: "m", Priority: 1, RoutingStats: healthyStats()},
		{ChannelID: 41, ModelName: "m", Priority: 1, RoutingStats: healthyStats()},
	}
	// SVIP 的第一次是这一级的第一条（顺序由调用方给），先把它记下来。
	if got := planRotateLevelScoped(12, level)[0].ChannelID; got != 96 {
		t.Fatalf("fixture: SVIP first rotation = %d, want 96", got)
	}
	for round := 0; round < 5; round++ {
		_ = planRotateLevelScoped(11, level)
	}
	if got := planRotateLevelScoped(12, level)[0].ChannelID; got != 89 {
		t.Fatalf("SVIP cursor after one own turn = %d, want 89 (VIP turns must not advance it)", got)
	}
	if got := planRotateLevelScoped(11, level)[0].ChannelID; got != 41 {
		t.Fatalf("VIP cursor after five own turns = %d, want 41", got)
	}
}

// planID 0 必须走回旧路径：planRotateLevelScoped(0, …) 与 roundRobinCounterForItems 共用同一张计数器。
func TestPlanRotateLevelZeroSharesLegacyCursor(t *testing.T) {
	resetPlanRouteState()
	level := []model.GroupItem{
		{ChannelID: 96, ModelName: "m", Priority: 1, RoutingStats: healthyStats()},
		{ChannelID: 89, ModelName: "m", Priority: 1, RoutingStats: healthyStats()},
	}
	if got, want := planRoundRobinCounterKey(0, level), roundRobinSignature(level); got != want {
		t.Fatalf("planID 0 counter key = %q, want the legacy signature %q", got, want)
	}
	// 同一个 *uint64：非方案路由推进的就是旧分组用的那张计数器，没有第二套起点。
	if planRoundRobinCounterForItems(0, level) != roundRobinCounterForItems(level) {
		t.Fatalf("planID 0 must share the legacy rotation cursor")
	}
	if got := planRotateLevelScoped(0, level)[0].ChannelID; got != 96 {
		t.Fatalf("legacy first rotation = %d, want 96", got)
	}
	if got := planRotateLevelScoped(0, level)[0].ChannelID; got != 89 {
		t.Fatalf("legacy rotation cursor did not advance by one: got %d after one turn, want 89", got)
	}
}

// 方案轮询的整条路径：VIP 与 SVIP 在同一个「同一数字」候选层上各自按顺序轮流，互不串游标。
func TestPlanRotateKeepsVIPAndSVIPCursorsIndependent(t *testing.T) {
	resetPlanRouteState()
	items := []model.GroupItem{
		{ChannelID: 96, ModelName: "m", Priority: 1, RoutingStats: healthyStats()},
		{ChannelID: 89, ModelName: "m", Priority: 1, RoutingStats: healthyStats()},
		{ChannelID: 41, ModelName: "m", Priority: 1, RoutingStats: healthyStats()},
	}
	vipGroup := model.Group{Mode: model.GroupModeSpread, PlanRoute: true, AccessPlanID: 11, Items: items}
	svipGroup := model.Group{Mode: model.GroupModeSpread, PlanRoute: true, AccessPlanID: 12, Items: items}

	// PlanRotate 在同一级里按渠道 ID 升序排好：41 → 89 → 96 轮流。
	if got := GetBalancerForGroup(vipGroup).Candidates(items)[0].ChannelID; got != 41 {
		t.Fatalf("VIP first turn = %d, want 41", got)
	}
	if got := GetBalancerForGroup(svipGroup).Candidates(items)[0].ChannelID; got != 41 {
		t.Fatalf("SVIP first turn = %d, want 41 (its own cursor starts at the same place)", got)
	}
	for round := 0; round < 2; round++ {
		GetBalancerForGroup(vipGroup).Candidates(items)
	}
	if got := GetBalancerForGroup(svipGroup).Candidates(items)[0].ChannelID; got != 89 {
		t.Fatalf("SVIP rotation after VIP turns = %d, want 89 (VIP turns must not advance it)", got)
	}
	if got := GetBalancerForGroup(vipGroup).Candidates(items)[0].ChannelID; got != 41 {
		t.Fatalf("VIP rotation after three own turns = %d, want 41", got)
	}
}

func firstChannelID(it *Iterator) int {
	if it == nil || !it.Next() {
		return 0
	}
	return it.Item().ChannelID
}
