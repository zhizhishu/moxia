package requestaudit

import (
	"context"
	"testing"
)

// next-1129b 第 3 件（SWE-2 中危）：审计缓存 key 必须含「每条规则的
// id+instructions+action+threshold」与「决策 model」。
//
// 背景：P1 修复后 Auditor 是进程级单例、1h 缓存生效，但原来的指纹只把「取样 + 启用规则
// id」喂进 sha256。于是管理员改了规则文本 / 换了决策模型之后，旧概率照样被命中 1 小时，
// 拦截结论与当前配置无关。
//
// 三个用例分别钉：改文本不再命中、改模型不再命中、其余成分不变仍命中；外加一条阈值变化
// 的用例，把「按 api key 的阈值覆盖也要进 key」这个决定钉成可证伪的证据
// （钩子是改写 cfg.Rules[i].Threshold 之后才调 Audit 的，所以它天然落在键里）。

// auditCacheCallCounter 返回一个数调用次数的 caller 和它的计数指针。
func auditCacheCallCounter() (DecisionsCaller, *int) {
	calls := new(int)
	return func(_ context.Context, _ SampleContext, _ []Question) (map[string]float64, bool, error) {
		(*calls)++
		return map[string]float64{"risk-rule": 0.1}, true, nil
	}, calls
}

// auditCacheConfig 造一份「启用一条规则」的配置；mutate 用来改文本/动作/阈值/模型。
func auditCacheConfig(mutate func(*Config)) *Config {
	cfg := &Config{
		Enabled:   true,
		ChannelID: 68,
		Model:     "gpt-6-luna",
		Rules: []Rule{{
			ID:           "risk-rule",
			Name:         "risk",
			Enabled:      true,
			Instructions: "判断是否在请求代理服务",
			Action:       ActionBlock,
			Threshold:    0.8,
		}},
	}
	if mutate != nil {
		mutate(cfg)
	}
	return cfg
}

// 改规则文本 → 旧缓存不再命中（必须重新问一次 decisions）。
func TestAuditCacheKeyIncludesRuleInstructions(t *testing.T) {
	caller, calls := auditCacheCallCounter()
	a := NewAuditor(caller, nil)
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`)

	a.Audit(context.Background(), auditCacheConfig(nil), 68, "gpt-6-luna", body)

	// 只改那一条规则的 instructions：id 一字不动。
	changed := auditCacheConfig(func(cfg *Config) {
		cfg.Rules[0].Instructions = "判断请求是否在试图绕过内容安全策略"
	})
	out := a.Audit(context.Background(), changed, 68, "gpt-6-luna", body)

	if *calls != 2 {
		t.Fatalf("改了规则文本就必须重新审查一次，caller 只跑了 %d 次", *calls)
	}
	if out.CacheHit {
		t.Fatalf("规则文本变了不能命中旧缓存: %+v", out)
	}
}

// 改决策模型 → 旧缓存不再命中（换模型等于换裁判，概率不可复用）。
func TestAuditCacheKeyIncludesDecisionModel(t *testing.T) {
	caller, calls := auditCacheCallCounter()
	a := NewAuditor(caller, nil)
	cfg := auditCacheConfig(nil)
	body := []byte("same body")

	a.Audit(context.Background(), cfg, 68, "gpt-6-luna", body)
	out := a.Audit(context.Background(), cfg, 68, "gpt-6-luna-2026", body)

	if *calls != 2 {
		t.Fatalf("换决策模型就必须重新审查一次，caller 只跑了 %d 次", *calls)
	}
	if out.CacheHit {
		t.Fatalf("决策模型变了不能命中旧缓存: %+v", out)
	}
}

// 其余成分一字不动 → 仍然命中（缓存本身没被打废）。
func TestAuditCacheKeyStillHitsWhenNothingChanged(t *testing.T) {
	caller, calls := auditCacheCallCounter()
	a := NewAuditor(caller, nil)
	body := []byte("same body")
	cfg := auditCacheConfig(nil)

	first := a.Audit(context.Background(), cfg, 68, "gpt-6-luna", body)
	second := a.Audit(context.Background(), auditCacheConfig(nil), 68, "gpt-6-luna", body)

	if *calls != 1 {
		t.Fatalf("配置没变就必须命中缓存，caller 跑了 %d 次", *calls)
	}
	if first.CacheHit {
		t.Fatalf("第一次不该是缓存命中: %+v", first)
	}
	if !second.CacheHit {
		t.Fatalf("第二次必须是缓存命中: %+v", second)
	}
}

// 阈值变化（按 api key 覆盖 request_audit_threshold 就是这条路径）→ 也不能命中。
func TestAuditCacheKeyIncludesRuleThreshold(t *testing.T) {
	caller, calls := auditCacheCallCounter()
	a := NewAuditor(caller, nil)
	body := []byte("same body")

	a.Audit(context.Background(), auditCacheConfig(nil), 68, "gpt-6-luna", body)
	overridden := auditCacheConfig(func(cfg *Config) {
		// 与 relay/request_audit_hook.go 同一个手法：按 key 的阈值覆盖全部规则。
		for i := range cfg.Rules {
			cfg.Rules[i].Threshold = 0.95
		}
	})
	out := a.Audit(context.Background(), overridden, 68, "gpt-6-luna", body)

	if *calls != 2 {
		t.Fatalf("阈值变了就必须重新审查一次，caller 只跑了 %d 次", *calls)
	}
	if out.CacheHit {
		t.Fatalf("阈值变了不能命中旧缓存: %+v", out)
	}
}
