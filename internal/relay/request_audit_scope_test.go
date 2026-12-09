package relay

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
	"github.com/zhizhishu/moxia/internal/requestctx"
)

func scopeCfg(scope string, ids []int) *requestaudit.Config {
	return &requestaudit.Config{
		Enabled:    true,
		ChannelID:  68,
		Model:      "test-audit-model",
		Scope:      scope,
		ChannelIDs: ids,
		Rules:      []requestaudit.Rule{{ID: "r1", Enabled: true, Instructions: "x", Action: "block", Threshold: 0.5}},
	}
}

// 关闭不审（12:16-5.1）：scope off / disabled / 旧配置（无 scope）都不造计划。
func TestPlanNilWhenOffOrDisabled(t *testing.T) {
	if p := newRequestAuditPlan(scopeCfg(requestaudit.ScopeOff, nil), 1); p != nil {
		t.Fatal("scope off must produce nil plan (no audit)")
	}
	if p := newRequestAuditPlan(&requestaudit.Config{Enabled: false, Scope: requestaudit.ScopeGlobal}, 1); p != nil {
		t.Fatal("disabled must produce nil plan")
	}
	if p := newRequestAuditPlan(scopeCfg("", nil), 1); p != nil {
		t.Fatal("legacy empty scope must read as off")
	}
	if p := newRequestAuditPlan(nil, 1); p != nil {
		t.Fatal("nil config must produce nil plan")
	}
}

// 全局全审 / 指定渠道只审该渠道（12:16-5.2/5.3），计划层真值表。
func TestPlanAuditsChannelByScope(t *testing.T) {
	g := newRequestAuditPlan(scopeCfg(requestaudit.ScopeGlobal, nil), 1)
	if g == nil {
		t.Fatal("global scope must produce a plan")
	}
	for _, id := range []int{1, 2, 999} {
		if !g.auditsChannel(id) {
			t.Fatalf("global scope must audit channel %d (covers chat/images/raw independent entries)", id)
		}
	}
	c := newRequestAuditPlan(scopeCfg(requestaudit.ScopeChannels, []int{7}), 1)
	if !c.auditsChannel(7) {
		t.Fatal("listed channel must be audited")
	}
	if c.auditsChannel(8) {
		t.Fatal("unlisted channel must NOT be audited")
	}
}

// 范围外零开销（12:16-5.3 反面 + 救援首审前提）：范围外渠道不调取样、不消耗结论，
// 所以救援从未指定渠道换到指定渠道时，指定渠道上发生的是「首次」审查。
func TestOutOfScopeChannelSkipsSampleAndKeepsConclusionOpen(t *testing.T) {
	p := newRequestAuditPlan(scopeCfg(requestaudit.ScopeChannels, []int{7}), 1)
	sampled := false
	blocked := p.blocksChannel(context.Background(), 8, func() requestaudit.RequestInput {
		sampled = true
		return requestaudit.RequestInput{Body: []byte("x")}
	})
	if blocked {
		t.Fatal("out-of-scope channel must never block")
	}
	if sampled {
		t.Fatal("out-of-scope channel must not even read the body sample")
	}
	p.mu.Lock()
	done := p.done
	p.mu.Unlock()
	if done {
		t.Fatal("out-of-scope channel must not consume the per-request conclusion, so rescue into an in-scope channel still performs the FIRST audit")
	}
}

// 同请求换渠道复用结论（12:16-5.5）：结论已出后，任何范围内渠道直接复用，不再问决策模型。
// 这里直接预置 done/outcome（等价于第一次判定已发生），验证复用方向：
// blocked=true 的命中结论在换到另一个范围内渠道后依然命中——调用方据此结束请求。
func TestConclusionReusedAcrossChannelsWithinSameRequest(t *testing.T) {
	p := newRequestAuditPlan(scopeCfg(requestaudit.ScopeGlobal, nil), 1)
	p.mu.Lock()
	p.done = true
	p.outcome = requestaudit.Outcome{Audited: true, Blocked: true}
	p.mu.Unlock()

	sampled := false
	if !p.blocksChannel(context.Background(), 42, func() requestaudit.RequestInput {
		sampled = true
		return requestaudit.RequestInput{Body: []byte("x")}
	}) {
		t.Fatal("reused blocked conclusion must block the next in-scope channel")
	}
	if sampled {
		t.Fatal("reused conclusion must not re-sample or re-audit")
	}

	p2 := newRequestAuditPlan(scopeCfg(requestaudit.ScopeGlobal, nil), 1)
	p2.mu.Lock()
	p2.done = true
	p2.outcome = requestaudit.Outcome{Audited: true, Blocked: false}
	p2.mu.Unlock()
	if p2.blocksChannel(context.Background(), 42, nil) {
		t.Fatal("reused non-blocked conclusion must not block")
	}
}

// 救援换到未指定渠道：未指定渠道从不审（即使结论已存在，复用也只发生在范围内渠道）。
func TestUnlistedChannelNeverBlockedEvenWithExistingConclusion(t *testing.T) {
	p := newRequestAuditPlan(scopeCfg(requestaudit.ScopeChannels, []int{7}), 1)
	p.mu.Lock()
	p.done = true
	p.outcome = requestaudit.Outcome{Audited: true, Blocked: true}
	p.mu.Unlock()
	if p.blocksChannel(context.Background(), 8, nil) {
		t.Fatal("out-of-scope channel must never be blocked, even when a blocked conclusion exists")
	}
}

// 全局覆盖独立转发入口（12:16-5.3 含图片/raw）：源码守卫——各独立入口必须真的挂了审查钩子。
func TestIndependentEntriesWireAuditHook(t *testing.T) {
	entries := map[string][]string{
		"images.go":        {"loadRequestAuditPlan", "blocksChannel"},
		"images_async.go":  {"loadRequestAuditPlan"},
		"raw_protocol.go":  {"loadRequestAuditPlan"},
		"videos.go":        {"loadRequestAuditPlan"},
		"midjourney.go":    {"loadRequestAuditPlan"},
	}
	for file, needles := range entries {
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		for _, needle := range needles {
			if !strings.Contains(string(body), needle) {
				t.Fatalf("%s does not reference %s: independent entry not wired for audit scope", file, needle)
			}
		}
	}
}

// realtime 语音不在范围钩子里——帧级拦截是另一件事，但这条例外必须在源码里写明理由，
// 不许悄悄漏掉（grok_realtime.go 的注释即裁定书）。
func TestRealtimeExclusionIsDocumented(t *testing.T) {
	body, err := os.ReadFile("grok_realtime.go")
	if err != nil {
		t.Fatalf("read grok_realtime.go: %v", err)
	}
	if !strings.Contains(string(body), "request_audit_hook.go") {
		t.Fatal("grok_realtime.go must document why realtime is outside the audit scope hook")
	}
}

// ── Track 4：范围多了一维「方案」，gate 必须按 (planID, channelID) 判 ──

// planScopeCfg 是带方案维度范围的请求级配置（渠道 7 恒在包含侧，便于对照）。
func planScopeCfg(scope string, mutate func(*requestaudit.Config)) *requestaudit.Config {
	cfg := scopeCfg(scope, []int{7})
	if mutate != nil {
		mutate(cfg)
	}
	return cfg
}

// 计划层：planID 只影响「方案维度」的规则，旧渠道维（planID=0）语义一字不改。
func TestPlanAuditsTargetByPlanAndChannel(t *testing.T) {
	cfg := planScopeCfg(requestaudit.ScopeChannels, func(c *requestaudit.Config) {
		c.PlanChannels = []requestaudit.PlanChannelTarget{{PlanID: 11, ChannelID: 8}}
		c.ExcludeChannelIDs = []int{9}
	})
	p := newRequestAuditPlan(cfg, 1)
	if p == nil {
		t.Fatal("channels scope with includes must produce a plan")
	}
	// 没方案（planID=0）：只有渠道维规则生效。
	if !p.auditsChannel(7) {
		t.Fatal("channel_ids must audit channel 7 without any plan")
	}
	if p.auditsChannel(8) || p.auditsChannel(9) {
		t.Fatal("plan+channel pair and exclusions must not fire without a plan")
	}
	// 绑定方案 11 后：pair 命中、排除命中。
	bound := p.bindPlan(nil, &dbmodel.AccessPlan{ID: 11})
	if bound != p {
		t.Fatal("bindPlan must return the same snapshot")
	}
	if !bound.auditsChannel(8) {
		t.Fatal("plan 11 channel 8 must be audited by plan_channels")
	}
	if bound.auditsChannel(9) {
		t.Fatal("excluded channel 9 must not be audited under plan 11")
	}
	// 另一个方案：pair 不命中（同一渠道在不同方案下区分得开）。
	other := newRequestAuditPlan(planScopeCfg(requestaudit.ScopeChannels, func(c *requestaudit.Config) {
		c.ChannelIDs = nil
		c.PlanChannels = []requestaudit.PlanChannelTarget{{PlanID: 11, ChannelID: 8}}
	}), 1)
	other.bindPlan(nil, &dbmodel.AccessPlan{ID: 12})
	if other.auditsChannel(8) {
		t.Fatal("SVIP plan 12 must not inherit the VIP plan+channel target")
	}
}

// 全局减整方案：global + exclude_plan_ids 在计划层生效（发包前判定仍走同一个 gate）。
func TestPlanGlobalMinusExcludedPlan(t *testing.T) {
	cfg := planScopeCfg(requestaudit.ScopeGlobal, func(c *requestaudit.Config) {
		c.ChannelIDs = nil
		c.ExcludePlanIDs = []int{12}
	})
	p := newRequestAuditPlan(cfg, 1)
	p.bindPlan(nil, &dbmodel.AccessPlan{ID: 12})
	if p.auditsChannel(7) {
		t.Fatal("excluded plan must not be audited under global")
	}
	vip := newRequestAuditPlan(cfg, 1)
	vip.bindPlan(nil, &dbmodel.AccessPlan{ID: 11})
	if !vip.auditsChannel(7) {
		t.Fatal("a non-excluded plan must stay audited under global")
	}
}

// bindPlan 只读已解析的方案：鉴权出口的那份优先（同 Key 才算），否则用选路结果；
// 两者都没有就是 0（无方案），绝不自己再解一次档。
func TestBindPlanReadsResolvedPlanOnly(t *testing.T) {
	newPlan := func() *requestAuditPlan {
		return newRequestAuditPlan(planScopeCfg(requestaudit.ScopeChannels, func(c *requestaudit.Config) {
			c.ChannelIDs = nil
			c.PlanIDs = []int{11}
		}), 0)
	}
	_, c := newPathTestGin(http.MethodPost, "/v1/chat/completions", "{}") // api_key_id=0
	c.Set(requestctx.AccessPlanResolutionContextKey, requestctx.AccessPlanResolution{APIKeyID: 0, PlanID: 11})
	if p := newPlan().bindPlan(c, nil); p.planID != 11 || !p.auditsChannel(7) {
		t.Fatalf("resolved plan from the auth exit must be used: planID=%d", p.planID)
	}
	// 解析结果属于别的 Key：不认，退回选路结果。
	otherKey := newPlan()
	c.Set(requestctx.AccessPlanResolutionContextKey, requestctx.AccessPlanResolution{APIKeyID: 99, PlanID: 11})
	if p := otherKey.bindPlan(c, &dbmodel.AccessPlan{ID: 12}); p.planID != 12 {
		t.Fatalf("a resolution for another key must be ignored, got planID=%d", p.planID)
	}
	// 解析失败的那份也不认（不能把失败当无方案去 match 别的规则）。
	failed := newPlan()
	c.Set(requestctx.AccessPlanResolutionContextKey, requestctx.AccessPlanResolution{APIKeyID: 0, PlanID: 11, Err: os.ErrPermission})
	if p := failed.bindPlan(c, &dbmodel.AccessPlan{ID: 12}); p.planID != 12 {
		t.Fatalf("a failed resolution must not be used, got planID=%d", p.planID)
	}
	// 两者都没有：保持 0（只走渠道维规则），且第二次 bind 不改已落下的值。
	none := newPlan()
	if p := none.bindPlan(c, nil); p.planID != 0 {
		t.Fatalf("no resolved plan must keep planID=0, got %d", p.planID)
	}
	pinned := none.bindPlan(nil, &dbmodel.AccessPlan{ID: 11})
	if p := pinned.bindPlan(nil, &dbmodel.AccessPlan{ID: 12}); p.planID != 11 {
		t.Fatalf("bindPlan must set the plan only once, got %d", p.planID)
	}
}

// 源码守卫：每个入口（主链 + 图片/异步/raw/视频/MJ）都必须把已解析的方案补设一次，
// 且 gate 必须问 AuditsTarget(planID, channelID)。漏一个入口就等于那一类流量没有方案范围。
func TestEveryAuditEntryBindsResolvedPlan(t *testing.T) {
	for _, file := range []string{"relay_entry.go", "images.go", "images_async.go", "raw_protocol.go", "videos.go", "midjourney.go"} {
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		if !strings.Contains(string(body), ".bindPlan(c, routeResult.AccessPlan)") {
			t.Fatalf("%s does not bind the resolved access plan: plan scope would be skipped", file)
		}
	}
	gate := ""
	for _, file := range []string{"request_audit_hook.go", "request_audit_plan_scope.go"} {
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		gate += string(body)
	}
	if !strings.Contains(gate, "AuditsTarget(p.planID, channelID)") {
		t.Fatal("the audit gate must ask AuditsTarget(p.planID, channelID): plan scope would be ignored")
	}
}

// 真跑一次发包前判定（不是只看范围函数）：同一渠道、不同请求方案下一审一不审，
// 不在范围时不读样本也不问决策模型，在范围内确实进审核并拦住。
// 决策模型用既有手法注入（照 policy_replay_acceptance_test.go:195-200 的 requestAuditor 替换）。
func TestBlocksChannelHonoursPlanScope(t *testing.T) {
	previous := requestAuditor
	calls := 0
	requestAuditor = requestaudit.NewAuditor(func(context.Context, requestaudit.SampleContext, []requestaudit.Question) (map[string]float64, bool, error) {
		calls++
		return map[string]float64{"plan-rule": 0.95}, true, nil
	}, nil)
	t.Cleanup(func() { requestAuditor = previous })

	cfg := &requestaudit.Config{
		Enabled:      true,
		ChannelID:    68,
		Model:        "plan-scope-audit-model",
		Scope:        requestaudit.ScopeChannels,
		PlanChannels: []requestaudit.PlanChannelTarget{{PlanID: 11, ChannelID: 7}},
		Rules: []requestaudit.Rule{{
			ID: "plan-rule", Name: "plan rule", Enabled: true, Instructions: "Rate the fixture.",
			Action: requestaudit.ActionBlock, Threshold: 0.8,
		}},
	}

	// 不在范围：同渠道 7，但请求落在方案 12。样本闭包一次都不该被调，决策模型也不该被问。
	outOfScope := newRequestAuditPlan(cfg, 1).bindPlan(nil, &dbmodel.AccessPlan{ID: 12})
	sampled := false
	if outOfScope.blocksChannel(context.Background(), 7, func() requestaudit.RequestInput {
		sampled = true
		return requestaudit.RequestInput{Body: []byte("fixture content")}
	}) {
		t.Fatal("plan 12 must not audit channel 7: the plan+channel target is VIP plan 11 only")
	}
	if sampled {
		t.Fatal("out-of-scope candidate must not even read the sample")
	}
	if calls != 0 {
		t.Fatalf("out-of-scope candidate must not call the decision model, calls=%d", calls)
	}
	outOfScope.mu.Lock()
	done := outOfScope.done
	outOfScope.mu.Unlock()
	if done {
		t.Fatal("out-of-scope candidate must not consume the per-request conclusion")
	}

	// 在范围：方案 11 + 渠道 7，确实读样本 → 调一次决策模型 → 命中 block。
	inScope := newRequestAuditPlan(cfg, 1).bindPlan(nil, &dbmodel.AccessPlan{ID: 11})
	if !inScope.blocksChannel(context.Background(), 7, auditSampleOf([]byte("fixture content"))) {
		t.Fatal("plan 11 channel 7 must be audited and blocked by the fixture verdict")
	}
	if calls != 1 {
		t.Fatalf("in-scope candidate must call the decision model exactly once, calls=%d", calls)
	}
}
