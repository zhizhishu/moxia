package requestaudit

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
)

func TestRuleTargetsSaveReadRoundTrip(t *testing.T) {
	const raw = `{"enabled":true,"scope":"custom","rules":[
		{"id":"common","literals":["c"]},
		{"id":"specific","literals":["s"],"targets":{"user_ids":[2],"plan_ids":[3],"channel_ids":[4]},"on_error":"block"},
		{"id":"other","literals":["o"],"targets":{"channel_ids":[5]},"on_error":"allow"}]}`
	if err := model.ValidateRequestAuditConfig(raw); err != nil {
		t.Fatalf("target-only scope must save: %v", err)
	}
	cfg, err := ParseRuntimeConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(cfg.Rules)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Rules[0].Targets != nil || cfg.Rules[0].OnError != "" || !cfg.Rules[0].Enabled ||
		cfg.Rules[0].Action != ActionBlock || cfg.Rules[0].Threshold != 0.8 {
		t.Fatalf("legacy rule changed: %+v", cfg.Rules[0])
	}
	if strings.Count(string(wire), `"targets":`) != 2 || strings.Count(string(wire), `"on_error":`) != 2 ||
		cfg.Rules[1].OnError != "block" || cfg.Rules[2].OnError != "allow" {
		t.Fatalf("lost rule fields or materialized a legacy default: %s", wire)
	}
	ids := cfg.Rules[1].Targets
	if ids == nil || !slices.Equal(ids.UserIDs, []int{2}) || !slices.Equal(ids.PlanIDs, []int{3}) ||
		!slices.Equal(ids.ChannelIDs, []int{4}) {
		t.Fatalf("decoded targets = %+v", ids)
	}
	if cfg.AuditScope() != ScopeOff || cfg.ScopeAllows(3, 4) || cfg.AuditsTarget(3, 4) {
		t.Fatal("a targeted input rule widened the legacy/output scope")
	}
	for _, p := range [][3]int{{2, 0, 0}, {0, 3, 0}, {0, 0, 4}, {2, 3, 4}} {
		view := cfg.ForTarget(p[0], p[1], p[2])
		if !cfg.AppliesTo(p[0], p[1], p[2]) || view == nil || len(view.Rules) != 1 ||
			view.Rules[0].ID != "specific" || !view.Rules[0].AlwaysReview {
			t.Fatalf("target %v: view = %+v", p, view)
		}
	}
	for _, p := range [][3]int{{0, 0, 0}, {-2, -3, -4}, {3, 4, 2}, {8, 8, 8}} {
		if cfg.AppliesTo(p[0], p[1], p[2]) || cfg.ForTarget(p[0], p[1], p[2]) != nil {
			t.Fatalf("unmatched target %v acquired scope", p)
		}
	}
}

func TestRuleTargetsRejectInvalidSaveAndRead(t *testing.T) {
	for _, field := range []string{
		`"targets":null`, `"targets":{}`, `"targets":[]`, `"targets":"all"`, `"targets":1`,
		`"targets":{"user_ids":null}`, `"targets":{"user_ids":[]}`, `"targets":{"user_ids":[null]}`,
		`"targets":{"user_ids":[0]}`, `"targets":{"plan_ids":[-1]}`, `"targets":{"channel_ids":[2,1.5]}`,
		`"targets":{"user_ids":[1e2]}`, `"targets":{"user_ids":["2"]}`, `"targets":{"user_ids":2}`,
		`"targets":{"user_ids":[true]}`, `"targets":{"User_IDs":[1]}`, `"targets":{"group_ids":[2]}`,
		`"targets":{"user_ids":[1],"channel_ids":[]}`, `"targets":{"user_ids":[1],"plan_ids":null}`,
		`"targets":{"user_ids":[1],"user_ids":[2]}`, `"targets":{"user_ids":[1]},"targets":null`,
		`"on_error":null`, `"on_error":""`, `"on_error":false`, `"on_error":"ALLOW"`, `"on_error":"warn"`,
	} {
		t.Run(field, func(t *testing.T) {
			// Disabled config/rule must not grandfather a malformed target.
			raw := `{"rules":[{"enabled":false,"id":"bad","literals":["x"],` + field + `}]}`
			save := model.ValidateRequestAuditConfig(raw)
			_, parse := ParseConfig(raw)
			_, runtime := ParseRuntimeConfig(raw)
			if !errors.Is(save, model.ErrInvalidRequestAuditConfig) || !errors.Is(parse, ErrInvalidConfig) ||
				!errors.Is(runtime, ErrInvalidConfig) {
				t.Fatalf("want invalid configuration; got save=%v parse=%v runtime=%v", save, parse, runtime)
			}
			if save.Error() != parse.Error() || save.Error() != runtime.Error() {
				t.Fatalf("inconsistent diagnosis: %v / %v / %v", save, parse, runtime)
			}
		})
	}
	const noActiveTarget = `{"enabled":true,"scope":"channels","channel_id":1,"model":"m","rules":[
		{"id":"disabled","enabled":false,"targets":{"user_ids":[2]},"instructions":"check"}]}`
	if err := model.ValidateRequestAuditConfig(noActiveTarget); !errors.Is(err, model.ErrInvalidRequestAuditConfig) {
		t.Fatalf("disabled target cannot stand in for a missing scope: %v", err)
	}
	// A map rewrite of "custom" used to discard an earlier duplicate rules
	// field before save validation, even though runtime sees the original.
	const duplicate = `{"scope":"custom","rules":[{"id":"x","literals":["x"],"targets":null}],"rules":[]}`
	if err := model.ValidateRequestAuditConfig(duplicate); !errors.Is(err, model.ErrInvalidRequestAuditConfig) {
		t.Fatalf("invalid earlier targets were lost in save validation: %v", err)
	}
}

func TestRuleTargetsBoundariesAndLegacyFastPath(t *testing.T) {
	var none *Config
	if none.HasTargetRules() || none.AppliesTo(1, 1, 1) || none.ForTarget(1, 1, 1) != nil {
		t.Fatal("nil config granted input scope")
	}
	targeted := Rule{Enabled: true, ID: "only", Targets: &RuleTargets{UserIDs: []int{42}}}
	for _, tc := range []struct {
		name    string
		cfg     Config
		allowed bool
	}{
		{"master disabled", Config{Scope: ScopeGlobal}, false},
		{"scope off", Config{Enabled: true, Scope: ScopeOff}, false},
		{"unknown mode", Config{Enabled: true, Scope: "unknown"}, false},
		{"missing public scope", Config{Enabled: true}, true},
		{"empty public includes", Config{Enabled: true, Scope: ScopeChannels}, true},
		{"custom scope", Config{Enabled: true, Scope: "custom"}, true},
		{"excluded plan", Config{Enabled: true, Scope: ScopeGlobal, ExcludePlanIDs: []int{7}}, false},
		{"excluded channel", Config{Enabled: true, Scope: ScopeChannels, ExcludeChannelIDs: []int{8}}, false},
		{"excluded pair", Config{Enabled: true, Scope: ScopeChannels, ExcludePlanChannels: []PlanChannelTarget{{PlanID: 7, ChannelID: 8}}}, false},
		{"different pair", Config{Enabled: true, Scope: ScopeChannels, ExcludePlanChannels: []PlanChannelTarget{{PlanID: 9, ChannelID: 8}}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.cfg
			c.Rules = []Rule{targeted}
			if c.AppliesTo(42, 7, 8) != tc.allowed || (c.ForTarget(42, 7, 8) != nil) != tc.allowed {
				t.Fatalf("gate and view must agree on allowed=%v", tc.allowed)
			}
		})
	}
	legacy := &Config{Enabled: true, Scope: ScopeChannels, ChannelIDs: []int{8},
		Rules: []Rule{{Enabled: true, ID: "legacy", Literals: []string{"old"}}}}
	legacy.PrepareLocalRules()
	if legacy.HasTargetRules() || legacy.ForTarget(42, 7, 8) != legacy || !legacy.AppliesTo(42, 7, 8) ||
		legacy.ForTarget(42, 7, 9) != nil || legacy.AppliesTo(42, 7, 9) {
		t.Fatal("legacy gate or original snapshot reuse changed")
	}
	targeted.Enabled = false
	legacy.Rules = append(legacy.Rules, targeted)
	if legacy.HasTargetRules() || legacy.ForTarget(42, 7, 8) != legacy || legacy.ForTarget(42, 7, 9) != nil {
		t.Fatal("a disabled targeted rule gave a request additional access")
	}
}

func TestRuleTargetsMatcherIsolationAndBlockWins(t *testing.T) {
	cfg := &Config{Enabled: true, Scope: ScopeChannels, ChannelIDs: []int{8}, OpenAI: openAIBlock(),
		Decision: DecisionConfig{Trigger: TriggerEscalate}, Rules: []Rule{
			{Enabled: true, ID: "common", Instructions: "shared", Literals: []string{"public"}, Action: ActionBlock},
			{Enabled: true, ID: "warn", Instructions: "review", Literals: []string{"hit"}, Action: ActionWarn, Targets: &RuleTargets{UserIDs: []int{42}}},
			{Enabled: true, ID: "block", Instructions: "review", Literals: []string{"hit"}, Action: ActionBlock, Targets: &RuleTargets{PlanIDs: []int{7}}},
			{Enabled: true, ID: "other", Instructions: "review", Literals: []string{"other"}, Action: ActionBlock, Targets: &RuleTargets{UserIDs: []int{99}}},
		}}
	cfg.PrepareLocalRules()
	originalMatcher := cfg.localMatcher
	private := cfg.ForTarget(42, 7, 3)
	if private == nil || private == cfg || private.OpenAI != cfg.OpenAI || private.localMatcher == nil ||
		private.localMatcher == originalMatcher || len(private.Rules) != 2 {
		t.Fatalf("wrong filtered snapshot: %+v", private)
	}
	pub := cfg.ForTarget(42, 7, 8)
	if pub == nil || pub.OpenAI != cfg.OpenAI || len(pub.Rules) != 3 || pub.Rules[0].AlwaysReview ||
		!pub.Rules[1].AlwaysReview || !pub.Rules[2].AlwaysReview || len(pub.decisionRules(pub.activeRules(), false)) != 2 {
		t.Fatalf("target review must not force escalation of the shared rule: %+v", pub)
	}
	out := NewAuditor(nil, nil).Audit(context.Background(), private, 0, "", []byte("public other HIT"))
	if !out.Blocked || len(out.Findings) != 2 || out.Findings[0].RuleID != "warn" || out.Findings[1].RuleID != "block" {
		t.Fatalf("filtered matcher must apply both matches and block, got %+v", out)
	}
	private.Rules[0].Targets.UserIDs[0] = 100
	private.Rules[0].Literals[0] = "changed"
	if cfg.localMatcher != originalMatcher || cfg.Rules[1].AlwaysReview || cfg.Rules[1].Targets.UserIDs[0] != 42 ||
		cfg.Rules[1].Literals[0] != "hit" || pub.Rules[1].Literals[0] != "hit" {
		t.Fatal("request projection mutated the original or a sibling projection")
	}
}

func TestRuleTargetsPublicModerationWithoutAMatchingRule(t *testing.T) {
	cfg := &Config{Enabled: true, Scope: ScopeGlobal, OpenAI: openAIBlock(), Rules: []Rule{
		{Enabled: true, ID: "not-matched", Targets: &RuleTargets{PlanIDs: []int{2}}},
	}}
	if view := cfg.ForTarget(1, 1, 1); view == nil || len(view.Rules) != 0 || view.OpenAI == nil || !cfg.AppliesTo(1, 1, 1) {
		t.Fatalf("independent public moderation disappeared: %+v", view)
	}
	cfg.OpenAI.Mode = ModeOff
	if cfg.ForTarget(1, 1, 1) != nil || cfg.AppliesTo(1, 1, 1) {
		t.Fatal("no active public method and no matching rule must not trigger audit")
	}
}

func TestRuleTargetsOnlyAuthorizedInputRunsCommonModeration(t *testing.T) {
	cfg := &Config{Enabled: true, Scope: ScopeChannels, ChannelIDs: []int{8}, OpenAI: openAIBlock(),
		ExcludeChannelIDs: []int{9}, Rules: []Rule{
			{Enabled: true, ID: "common", Literals: []string{"shared"}, Action: ActionBlock},
			{Enabled: true, ID: "target", Literals: []string{"target"}, Action: ActionBlock, Targets: &RuleTargets{UserIDs: []int{42}}},
		}}
	for _, p := range [][3]int{{41, 0, 7}, {42, 0, 9}} {
		if cfg.ForTarget(p[0], p[1], p[2]) != nil || cfg.AppliesTo(p[0], p[1], p[2]) {
			t.Fatalf("moderation must not independently extend public scope: %v", p)
		}
	}
	view := cfg.ForTarget(42, 0, 7)
	if view == nil || view.OpenAI != cfg.OpenAI || len(view.Rules) != 1 || view.Rules[0].ID != "target" {
		t.Fatalf("target must keep moderation, not shared rules: %+v", view)
	}
	f := &orderFixture{openaiResult: &ModerationResult{Categories: map[string]bool{"hate": false}}}
	out := f.auditor().Audit(context.Background(), view, 0, "", []byte(`{"input":"shared text"}`))
	if out.Blocked || !out.Audited || f.openaiCalls != 1 || f.decisionsCalls != 0 {
		t.Fatalf("target-only input must run common moderation, not the unrelated local rule: %+v; calls=%d/%d", out, f.openaiCalls, f.decisionsCalls)
	}
	cfg.Scope = ScopeOff
	if cfg.ForTarget(42, 0, 7) != nil || cfg.AppliesTo(42, 0, 7) {
		t.Fatal("scope off must override targets and common moderation")
	}
	cfg.Scope = ScopeChannels
	cfg.Enabled = false
	if cfg.ForTarget(42, 0, 7) != nil || cfg.AppliesTo(42, 0, 7) {
		t.Fatal("master off must override targets and common moderation")
	}
}

func TestRuleTargetsPublicOnErrorIsPreservedNotTargeting(t *testing.T) {
	const raw = `{"enabled":true,"scope":"channels","channel_ids":[8],"rules":[
		{"id":"old","literals":["x"],"on_error":"block","always_review":true}]}`
	if err := model.ValidateRequestAuditConfig(raw); err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseRuntimeConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HasTargetRules() || cfg.ForTarget(1, 2, 7) != nil || cfg.ForTarget(1, 2, 8) != cfg ||
		cfg.Rules[0].OnError != "block" || !cfg.Rules[0].AlwaysReview || cfg.Rules[0].Targets != nil {
		t.Fatalf("on_error must not grant or change scope: %+v", cfg)
	}
}

func TestRuleTargetsEscalationAsksAllAndOnlyMatchedQuestions(t *testing.T) {
	cfg := &Config{Enabled: true, Scope: ScopeChannels, Decision: DecisionConfig{Trigger: TriggerEscalate},
		Rules: []Rule{
			{ID: "old", Enabled: true, Instructions: "old check", AlwaysReview: true},
			{ID: "warn", Enabled: true, Instructions: "one", Threshold: 0.8, Action: ActionWarn, Targets: &RuleTargets{UserIDs: []int{5}}},
			{ID: "block", Enabled: true, Instructions: "two", Threshold: 0.8, Action: ActionBlock, Targets: &RuleTargets{ChannelIDs: []int{6}}},
			{ID: "other", Enabled: true, Instructions: "unrelated", Targets: &RuleTargets{UserIDs: []int{7}}},
		}}
	calls := 0
	fake := func(_ context.Context, _ SampleContext, qs []Question) (map[string]float64, bool, error) {
		calls++
		if len(qs) != 2 || qs[0].RuleID != "warn" || qs[1].RuleID != "block" {
			t.Fatalf("unscoped questions: %+v", qs)
		}
		return map[string]float64{"warn": 0.9, "block": 0.9}, true, nil
	}
	out := NewAuditor(fake, nil).Audit(context.Background(), cfg.ForTarget(5, 0, 6), 1, "fixture", []byte(`{"input":"example"}`))
	if calls != 1 || !out.Blocked || len(out.Findings) != 2 || out.Findings[1].RuleID != "block" {
		t.Fatalf("calls=%d outcome=%+v", calls, out)
	}
}
