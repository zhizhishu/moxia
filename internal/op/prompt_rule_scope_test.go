package op

import (
	"errors"
	"reflect"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/policyscope"
)

// TestPromptRulePolicyScopeColumnsRoundTrip 钉住「方案 × 渠道」四列：Create 落库读回
// 一致；Update 的显式列目必须带上它们，否则改动静默丢弃。
func TestPromptRulePolicyScopeColumnsRoundTrip(t *testing.T) {
	setupPromptRuleTest(t)

	rule := promptRuleFixture(t, "policy-scope", func(r *model.PromptRule) {
		r.PlanChannels = []policyscope.PlanChannelTarget{{PlanID: 1, ChannelID: 12}}
		r.ExcludePlanIDs = []int{3}
		r.ExcludeChannelIDs = []int{4}
		r.ExcludePlanChannels = []policyscope.PlanChannelTarget{{PlanID: 2, ChannelID: 5}}
	})
	created := loadPromptRule(t, rule.ID)
	if !reflect.DeepEqual(created.PlanChannels, rule.PlanChannels) ||
		!reflect.DeepEqual(created.ExcludePlanIDs, rule.ExcludePlanIDs) ||
		!reflect.DeepEqual(created.ExcludeChannelIDs, rule.ExcludeChannelIDs) ||
		!reflect.DeepEqual(created.ExcludePlanChannels, rule.ExcludePlanChannels) {
		t.Fatalf("create dropped policy scope: %+v", created)
	}

	patch := created
	patch.PlanChannels = []policyscope.PlanChannelTarget{{PlanID: 7, ChannelID: 12}}
	patch.ExcludePlanIDs = []int{8}
	patch.ExcludeChannelIDs = []int{9}
	patch.ExcludePlanChannels = []policyscope.PlanChannelTarget{{PlanID: 10, ChannelID: 11}}
	if err := PromptRuleUpdate(&patch, testContext(t)); err != nil {
		t.Fatalf("update policy scope: %v", err)
	}
	updated := loadPromptRule(t, rule.ID)
	if !reflect.DeepEqual(updated.PlanChannels, patch.PlanChannels) ||
		!reflect.DeepEqual(updated.ExcludePlanIDs, patch.ExcludePlanIDs) ||
		!reflect.DeepEqual(updated.ExcludeChannelIDs, patch.ExcludeChannelIDs) ||
		!reflect.DeepEqual(updated.ExcludePlanChannels, patch.ExcludePlanChannels) {
		t.Fatalf("update dropped policy scope (promptRuleUpdateColumns): %+v", updated)
	}
}

// TestPromptRulePolicyScopeValidation：半对 pair（只写方案或只写渠道）、重复 pair、
// 重复/非正的 exclude ID 一律显式报 ErrPromptRuleInvalid，不静默收敛。
func TestPromptRulePolicyScopeValidation(t *testing.T) {
	setupPromptRuleTest(t)

	base := model.PromptRule{
		Enabled:     true,
		Text:        "T",
		Position:    model.PromptRulePositionBefore,
		PlanMode:    model.PromptRulePlanModeAll,
		ChannelMode: model.PromptRuleChannelModeAll,
		ModelMode:   model.PromptRuleModelModeAll,
		Audience:    model.PromptAudienceAll,
	}
	cases := []struct {
		label  string
		mutate func(*model.PromptRule)
	}{
		{"half pair", func(r *model.PromptRule) {
			r.PlanChannels = []policyscope.PlanChannelTarget{{PlanID: 0, ChannelID: 12}}
		}},
		{"half exclude pair", func(r *model.PromptRule) {
			r.ExcludePlanChannels = []policyscope.PlanChannelTarget{{PlanID: 2, ChannelID: 0}}
		}},
		{"duplicate pair", func(r *model.PromptRule) {
			r.PlanChannels = []policyscope.PlanChannelTarget{{PlanID: 1, ChannelID: 12}, {PlanID: 1, ChannelID: 12}}
		}},
		{"duplicate exclude plan ids", func(r *model.PromptRule) {
			r.ExcludePlanIDs = []int{5, 5}
		}},
		{"non-positive exclude channel id", func(r *model.PromptRule) {
			r.ExcludeChannelIDs = []int{0}
		}},
	}
	for _, c := range cases {
		rule := base
		rule.Name = "invalid-policy-scope"
		c.mutate(&rule)
		if err := PromptRuleCreate(&rule, testContext(t)); !errors.Is(err, ErrPromptRuleInvalid) {
			t.Fatalf("%s: want ErrPromptRuleInvalid, got %v", c.label, err)
		}
	}
}

// TestPromptRuleSelectedPlanModeWithPlanChannelsOnly 钉住前端共享范围选择器的
// 「仅指定 (方案, 渠道) 格子」落库形状：plan_mode=selected + 空 plan_ids +
// include_no_plan=false + 非空 plan_channels 必须允许保存。
func TestPromptRuleSelectedPlanModeWithPlanChannelsOnly(t *testing.T) {
	setupPromptRuleTest(t)

	rule := promptRuleFixture(t, "pair-only-selected", func(r *model.PromptRule) {
		r.PlanMode = model.PromptRulePlanModeSelected
		r.PlanIDs = []int{}
		r.IncludeNoPlan = false
		r.ChannelMode = model.PromptRuleChannelModeAll
		r.ChannelIDs = []int{}
		r.PlanChannels = []policyscope.PlanChannelTarget{{PlanID: 1, ChannelID: 12}}
	})
	loaded := loadPromptRule(t, rule.ID)
	if loaded.PlanMode != model.PromptRulePlanModeSelected || len(loaded.PlanChannels) != 1 {
		t.Fatalf("pair-only rule not persisted: %+v", loaded)
	}
}
