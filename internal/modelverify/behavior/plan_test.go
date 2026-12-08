package behavior

import "testing"

// TestPlannedRequestsAreReal 钉死每项检查的计划请求数——前端展示用，不许猜。
func TestPlannedRequestsAreReal(t *testing.T) {
	cases := map[ProbeID]int{
		ProbeLiveness:    1,
		ProbeTokenDelta:  2,
		ProbeFingerprint: 6,
	}
	for id, want := range cases {
		if got := PlannedRequests(id); got != want {
			t.Fatalf("%s requests = %d, want %d", id, got, want)
		}
	}
	// 退役探针一律 0：不再注册，也就没有计划请求。
	for _, id := range []ProbeID{"identity", "glitch", "echo_rewrite", "context_canary",
		"signature", "system_prompt", "tokenizer_id", "tokenizer_baseline"} {
		if got := PlannedRequests(id); got != 0 {
			t.Fatalf("退役探针 %s 的计划请求数应为 0, 得到 %d", id, got)
		}
	}
}

// TestDefaultMatchesQuick 默认集合 = 快速集合：连通 + 用量差分，共 3 次请求。
func TestDefaultMatchesQuick(t *testing.T) {
	def := DefaultProbes()
	quick := QuickProbeIDs()
	if len(def) != len(quick) {
		t.Fatalf("Default = %v, Quick = %v", def, quick)
	}
	for i := range def {
		if def[i] != quick[i] {
			t.Fatalf("Default[%d] = %s, Quick[%d] = %s", i, def[i], i, quick[i])
		}
	}
	plan := PlanFor("openai-chat", "gpt-4o")
	if n := SumPlannedRequests(plan, quick); n != 3 {
		t.Fatalf("快速方案应共 3 次请求, 得到 %d", n)
	}
}

// TestFullAddsFingerprint 全面方案在快速集合上加指纹（1 + 2 + 6）：共 9 次请求。
func TestFullAddsFingerprint(t *testing.T) {
	full := FullProbeIDs()
	want := []ProbeID{ProbeLiveness, ProbeTokenDelta, ProbeFingerprint}
	if len(full) != len(want) {
		t.Fatalf("Full = %v, want %v", full, want)
	}
	for i := range want {
		if full[i] != want[i] {
			t.Fatalf("Full[%d] = %s, want %s", i, full[i], want[i])
		}
	}
	plan := PlanFor("anthropic-messages", "claude-opus-4")
	if n := SumPlannedRequests(plan, full); n != 9 {
		t.Fatalf("全面方案应共 9 次请求, 得到 %d", n)
	}
}

// TestPlanForAllApplicable 现存三项对任意协议/型号都适用，没有灰置项。
func TestPlanForAllApplicable(t *testing.T) {
	for _, tc := range []struct{ protocol, model string }{
		{"openai-chat", "gpt-4o"},
		{"anthropic-messages", "claude-opus-4"},
	} {
		plan := PlanFor(tc.protocol, tc.model)
		if len(plan) != 3 {
			t.Fatalf("%s/%s: plan = %+v, want 3 entries", tc.protocol, tc.model, plan)
		}
		for _, p := range plan {
			if !p.Applicable || p.Requests == 0 {
				t.Fatalf("%s/%s: %s 应适用且有请求数: %+v", tc.protocol, tc.model, p.ID, p)
			}
			if p.ReferenceOnly || p.Advanced {
				t.Fatalf("%s/%s: %s 不应再是参考/高级项: %+v", tc.protocol, tc.model, p.ID, p)
			}
		}
	}
}
