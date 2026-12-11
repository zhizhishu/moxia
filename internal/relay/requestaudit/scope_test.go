package requestaudit

import (
	"testing"

	"github.com/zhizhishu/moxia/internal/policyscope"
)

// 范围三档真值表（用户 11-28 12:16 第 5 条）：关闭不审；全局全审；指定渠道只审该渠道。
func TestAuditScopeTruthTable(t *testing.T) {
	cases := []struct {
		name      string
		scope     string
		channelIDs []int
		inScope   []int
		outScope  []int
	}{
		{"off audits nothing", ScopeOff, nil, nil, []int{1, 2, 99}},
		{"empty scope reads as off (legacy)", "", nil, nil, []int{1, 2, 99}},
		{"unknown scope reads as off", "bogus", nil, nil, []int{1, 2, 99}},
		{"global audits everything", ScopeGlobal, nil, []int{1, 2, 99}, nil},
		{"channels audits only listed", ScopeChannels, []int{7, 8}, []int{7, 8}, []int{1, 9}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{Enabled: true, Scope: tc.scope, ChannelIDs: tc.channelIDs}
			for _, id := range tc.inScope {
				if !cfg.AuditsChannel(id) {
					t.Fatalf("channel %d should be audited in scope %q", id, tc.scope)
				}
			}
			for _, id := range tc.outScope {
				if cfg.AuditsChannel(id) {
					t.Fatalf("channel %d must NOT be audited in scope %q", id, tc.scope)
				}
			}
		})
	}
}

// 指定渠道但列表为空：等于谁都不审（服务端校验本应挡住，这里钉住读取侧口径）。
func TestChannelsScopeEmptyListAuditsNothing(t *testing.T) {
	cfg := &Config{Enabled: true, Scope: ScopeChannels, ChannelIDs: nil}
	if cfg.AuditsChannel(1) {
		t.Fatal("empty channel list must audit nothing")
	}
}

// channel_ids 归一化在解析层：负数/零/重复被过滤，非法 scope 直接拒收。
func TestParseConfigNormalizesChannelIDs(t *testing.T) {
	raw := `{"enabled":true,"channel_id":68,"model":"m","scope":"channels","channel_ids":[-1,0,3,3,5],"rules":[{"id":"r1","enabled":true,"instructions":"x","action":"block","threshold":0.5}]}`
	cfg, err := ParseConfig(raw)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(cfg.ChannelIDs) != 2 || cfg.ChannelIDs[0] != 3 || cfg.ChannelIDs[1] != 5 {
		t.Fatalf("channel_ids not normalized: %v", cfg.ChannelIDs)
	}
	if _, err := ParseConfig(`{"enabled":true,"scope":"bogus"}`); err == nil {
		t.Fatal("bogus scope must be rejected at parse time")
	}
}

// ── Track 4：方案维度范围（plan_ids / plan_channels / 三种 exclude） ──

// VIP=11、SVIP=12，业务渠道 7 同时属于两档：只看渠道分不出「VIP 的 7」和「SVIP 的 7」，
// 方案维度存在的意义就是这一条。
func planScopeCfg(scope string, mutate func(*Config)) *Config {
	cfg := &Config{Enabled: true, Scope: scope}
	if mutate != nil {
		mutate(cfg)
	}
	return cfg
}

func TestAuditsTargetPlanAndChannelDimensions(t *testing.T) {
	t.Run("plan_ids audits every channel of that plan only", func(t *testing.T) {
		cfg := planScopeCfg(ScopeChannels, func(c *Config) { c.PlanIDs = []int{11} })
		for _, channelID := range []int{7, 8, 99} {
			if !cfg.AuditsTarget(11, channelID) {
				t.Fatalf("plan 11 channel %d must be audited", channelID)
			}
			if cfg.AuditsTarget(12, channelID) {
				t.Fatalf("SVIP 12 channel %d must NOT be audited by a VIP-only plan rule", channelID)
			}
			if cfg.AuditsTarget(0, channelID) {
				t.Fatalf("channel %d without a plan must NOT match a plan rule", channelID)
			}
		}
	})
	t.Run("plan_channels separates the same channel across plans", func(t *testing.T) {
		cfg := planScopeCfg(ScopeChannels, func(c *Config) {
			c.PlanChannels = []PlanChannelTarget{{PlanID: 11, ChannelID: 7}}
		})
		if !cfg.AuditsTarget(11, 7) {
			t.Fatal("VIP's channel 7 must be audited")
		}
		if cfg.AuditsTarget(12, 7) {
			t.Fatal("SVIP's channel 7 must NOT be audited by a VIP plan+channel target")
		}
		if cfg.AuditsTarget(11, 8) {
			t.Fatal("another channel in the same plan must NOT be audited by a plan+channel target")
		}
	})
	t.Run("channel_ids stays plan agnostic", func(t *testing.T) {
		cfg := planScopeCfg(ScopeChannels, func(c *Config) { c.ChannelIDs = []int{7} })
		for _, planID := range []int{0, 11, 12} {
			if !cfg.AuditsTarget(planID, 7) {
				t.Fatalf("plan %d: channel_ids must audit channel 7 regardless of the plan", planID)
			}
		}
		if cfg.AuditsTarget(11, 9) {
			t.Fatal("unlisted channel must NOT be audited")
		}
	})
	t.Run("include union of the three sources", func(t *testing.T) {
		cfg := planScopeCfg(ScopeChannels, func(c *Config) {
			c.ChannelIDs = []int{7}
			c.PlanIDs = []int{11}
			c.PlanChannels = []PlanChannelTarget{{PlanID: 12, ChannelID: 8}}
		})
		for _, target := range []struct{ planID, channelID int }{{11, 9}, {12, 8}, {12, 7}, {0, 7}} {
			if !cfg.AuditsTarget(target.planID, target.channelID) {
				t.Fatalf("plan %d channel %d must be audited by the include union", target.planID, target.channelID)
			}
		}
		for _, target := range []struct{ planID, channelID int }{{12, 9}, {13, 9}, {0, 8}} {
			if cfg.AuditsTarget(target.planID, target.channelID) {
				t.Fatalf("plan %d channel %d must NOT be audited", target.planID, target.channelID)
			}
		}
	})
}

// global 也能被负规则扣掉：整方案 / 整渠道 / 方案内的这个渠道，三种粒度都要生效。
func TestAuditsTargetGlobalMinusExclusions(t *testing.T) {
	t.Run("exclude whole plan", func(t *testing.T) {
		cfg := planScopeCfg(ScopeGlobal, func(c *Config) { c.ExcludePlanIDs = []int{12} })
		if cfg.AuditsTarget(12, 7) {
			t.Fatal("excluded plan must not be audited even under global")
		}
		if !cfg.AuditsTarget(11, 7) || !cfg.AuditsTarget(0, 7) {
			t.Fatal("other plans and plan-less traffic must stay audited under global")
		}
	})
	t.Run("exclude whole channel", func(t *testing.T) {
		cfg := planScopeCfg(ScopeGlobal, func(c *Config) { c.ExcludeChannelIDs = []int{9} })
		if cfg.AuditsTarget(11, 9) {
			t.Fatal("excluded channel must not be audited under any plan")
		}
		if !cfg.AuditsTarget(11, 7) {
			t.Fatal("other channels must stay audited under global")
		}
	})
	t.Run("exclude plan channel pair", func(t *testing.T) {
		cfg := planScopeCfg(ScopeGlobal, func(c *Config) {
			c.ExcludePlanChannels = []PlanChannelTarget{{PlanID: 11, ChannelID: 7}}
		})
		if cfg.AuditsTarget(11, 7) {
			t.Fatal("excluded plan+channel pair must not be audited")
		}
		if !cfg.AuditsTarget(12, 7) || !cfg.AuditsTarget(11, 8) {
			t.Fatal("the pair exclusion must not spill to other plans or other channels")
		}
	})
	t.Run("exclusions win over includes", func(t *testing.T) {
		cfg := planScopeCfg(ScopeChannels, func(c *Config) {
			c.ChannelIDs = []int{7}
			c.PlanIDs = []int{11}
			c.ExcludeChannelIDs = []int{7}
		})
		if cfg.AuditsTarget(11, 7) {
			t.Fatal("exclusions must be applied before includes")
		}
		if !cfg.AuditsTarget(11, 8) {
			t.Fatal("the included plan must keep auditing its other channels")
		}
		pairs := planScopeCfg(ScopeChannels, func(c *Config) {
			c.PlanChannels = []PlanChannelTarget{{PlanID: 11, ChannelID: 7}}
			c.ExcludePlanChannels = []PlanChannelTarget{{PlanID: 11, ChannelID: 7}}
		})
		if pairs.AuditsTarget(11, 7) {
			t.Fatal("an excluded pair must beat the identical included pair")
		}
	})
}

// custom 是 channels 的同义写法：同一档、同样的三来源并集；显式范围但三来源全空 = off。
func TestAuditScopeCustomIsChannels(t *testing.T) {
	custom := planScopeCfg("custom", func(c *Config) { c.PlanIDs = []int{11} })
	if got := custom.AuditScope(); got != ScopeChannels {
		t.Fatalf("custom scope = %q, want %q", got, ScopeChannels)
	}
	if !custom.AuditsTarget(11, 7) || custom.AuditsTarget(12, 7) {
		t.Fatal("custom scope must gate exactly like channels")
	}
	for _, tc := range []struct {
		name string
		cfg  *Config
	}{
		{"channels with nothing selected", &Config{Enabled: true, Scope: ScopeChannels}},
		{"custom with nothing selected", &Config{Enabled: true, Scope: "custom"}},
		{"only dirty ids", &Config{Enabled: true, Scope: ScopeChannels, ChannelIDs: []int{0, -1}, PlanIDs: []int{-3}, PlanChannels: []PlanChannelTarget{{PlanID: 0, ChannelID: 7}}}},
	} {
		if got := tc.cfg.AuditScope(); got != ScopeOff {
			t.Fatalf("%s: scope = %q, want off", tc.name, got)
		}
		if tc.cfg.AuditsTarget(11, 7) {
			t.Fatalf("%s: must audit nothing", tc.name)
		}
	}
	// 只要三种包含来源里有任意一种，channels 就不是 off（plan 单维也算选了范围）。
	for _, cfg := range []*Config{
		{Enabled: true, Scope: ScopeChannels, ChannelIDs: []int{7}},
		{Enabled: true, Scope: ScopeChannels, PlanIDs: []int{11}},
		{Enabled: true, Scope: ScopeChannels, PlanChannels: []PlanChannelTarget{{PlanID: 11, ChannelID: 7}}},
	} {
		if got := cfg.AuditScope(); got != ScopeChannels {
			t.Fatalf("scope with one include source = %q, want %q", got, ScopeChannels)
		}
	}
}

// 旧配置（只有 channel_ids，没有任何 plan_*）一个字都不变；关闭/禁用仍然最先短路。
func TestLegacyConfigUnchangedAndMasterSwitchesFirst(t *testing.T) {
	legacy, err := ParseConfig(`{"enabled":true,"channel_id":68,"model":"m","scope":"channels","channel_ids":[7],"rules":[{"id":"r1","instructions":"x"}]}`)
	if err != nil {
		t.Fatalf("parse legacy: %v", err)
	}
	if legacy.PlanIDs != nil || legacy.PlanChannels != nil || legacy.ExcludeChannelIDs != nil {
		t.Fatalf("legacy config grew new scope fields: %+v", legacy)
	}
	if !legacy.AuditsTarget(0, 7) || !legacy.AuditsTarget(11, 7) {
		t.Fatal("legacy channel_ids must keep auditing channel 7 under any plan")
	}
	if legacy.AuditsTarget(0, 8) || legacy.AuditsTarget(11, 8) {
		t.Fatal("legacy channel_ids must not audit other channels")
	}
	// 负规则挂在 global 上也不会让「总开关关 / 范围 off」变成审：先短路、再看负规则。
	if (&Config{Enabled: false, Scope: ScopeGlobal, PlanIDs: []int{11}}).AuditsTarget(11, 7) {
		t.Fatal("disabled config must never audit")
	}
	if (&Config{Enabled: true, Scope: ScopeOff, PlanIDs: []int{11}}).AuditsTarget(11, 7) {
		t.Fatal("off scope must never audit")
	}
}

// 解析层归一化：方案 ID 去重/去非正，pair 必须双正，custom 落成规范值 channels。
func TestParseConfigNormalizesPlanScope(t *testing.T) {
	raw := `{"enabled":true,"channel_id":68,"model":"m","scope":"Custom",` +
		`"plan_ids":[11,0,-2,11,12],"plan_channels":[{"plan_id":11,"channel_id":7},{"plan_id":0,"channel_id":7},{"plan_id":11,"channel_id":0},{"plan_id":11,"channel_id":7}],` +
		`"exclude_plan_ids":[-1,12],"exclude_channel_ids":[9,9,-9],"exclude_plan_channels":[{"plan_id":12,"channel_id":7},{"plan_id":-1,"channel_id":7}],` +
		`"rules":[{"id":"r1","instructions":"x"}]}`
	cfg, err := ParseConfig(raw)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if cfg.Scope != ScopeChannels {
		t.Fatalf("custom must canonicalize to %q, got %q", ScopeChannels, cfg.Scope)
	}
	if len(cfg.PlanIDs) != 2 || cfg.PlanIDs[0] != 11 || cfg.PlanIDs[1] != 12 {
		t.Fatalf("plan_ids not normalized: %v", cfg.PlanIDs)
	}
	if len(cfg.PlanChannels) != 1 || cfg.PlanChannels[0] != (PlanChannelTarget{PlanID: 11, ChannelID: 7}) {
		t.Fatalf("plan_channels not normalized: %v", cfg.PlanChannels)
	}
	if len(cfg.ExcludePlanIDs) != 1 || cfg.ExcludePlanIDs[0] != 12 {
		t.Fatalf("exclude_plan_ids not normalized: %v", cfg.ExcludePlanIDs)
	}
	if len(cfg.ExcludeChannelIDs) != 1 || cfg.ExcludeChannelIDs[0] != 9 {
		t.Fatalf("exclude_channel_ids not normalized: %v", cfg.ExcludeChannelIDs)
	}
	if len(cfg.ExcludePlanChannels) != 1 || cfg.ExcludePlanChannels[0] != (PlanChannelTarget{PlanID: 12, ChannelID: 7}) {
		t.Fatalf("exclude_plan_channels not normalized: %v", cfg.ExcludePlanChannels)
	}
	// 读时对非法输入安全兼容（丢掉而不是报错），也没放宽成「审更多」。
	if cfg.AuditsTarget(11, 7) != true || cfg.AuditsTarget(12, 7) != false {
		t.Fatal("normalized excludes must still gate: plan 12 channel 7 is excluded")
	}
	// 空串/缺省仍然按 off 读，缺省 scope 的旧值没被新字段带偏。
	empty, err := ParseConfig(`{"plan_ids":[11]}`)
	if err != nil {
		t.Fatalf("parse without scope: %v", err)
	}
	if empty.AuditScope() != ScopeOff {
		t.Fatalf("missing scope must stay off, got %q", empty.AuditScope())
	}
}

// 未知 scope 仍然在解析时拒收（读时只对「已知同义词」安全兼容，不对未知值猜）。
func TestParseConfigRejectsUnknownScopeWithPlanFields(t *testing.T) {
	raw := `{"enabled":true,"scope":"bogus","plan_ids":[11],"channel_id":68,"model":"m","rules":[{"id":"r1","instructions":"x"}]}`
	if _, err := ParseConfig(raw); err == nil {
		t.Fatal("unknown scope must be rejected even when plan fields are present")
	}
}

// PlanChannelTarget 是 policyscope 的类型别名（不是同名副本）：审查范围、脱敏范围、
// 提示词规则共用同一份 pair，传参不需要任何转换。一旦有人把它改回本包自己的 struct，
// 下面这行赋值就编译不过——这正是要钉住的契约。
func TestPlanChannelTargetIsPolicyscopeAlias(t *testing.T) {
	var pair policyscope.PlanChannelTarget = PlanChannelTarget{PlanID: 11, ChannelID: 7}
	if pair.PlanID != 11 || pair.ChannelID != 7 {
		t.Fatalf("alias lost fields: %+v", pair)
	}
	scope := policyscope.Scope{Scope: policyscope.ScopeChannels, PlanChannels: []PlanChannelTarget{{PlanID: 11, ChannelID: 7}}}
	if !scope.Allows(11, 7) || scope.Allows(12, 7) {
		t.Fatal("a requestaudit pair must gate exactly like a policyscope pair")
	}
}
