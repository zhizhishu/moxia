package relay

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/zhizhishu/octopus/internal/relay/requestaudit"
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
