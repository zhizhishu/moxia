package policyscope

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// 真值表基准：渠道 A（id 12）同时属于 VIP（方案 1）与 SVIP（方案 2）。只看渠道分不出
// 「VIP 的 12」和「SVIP 的 12」，plan_channels 存在的意义就是这一条。
const (
	testVIP    = 1
	testSVIP   = 2
	testCustom = 99
	testChanA  = 12
	testChanB  = 13
)

func TestAllowsPlanChannelSeparatesTheSameChannelAcrossPlans(t *testing.T) {
	scope := Scope{Scope: ScopeChannels, PlanChannels: []PlanChannelTarget{{PlanID: testVIP, ChannelID: testChanA}}}
	cases := []struct {
		planID, channelID int
		want              bool
	}{
		{testVIP, testChanA, true},
		{testSVIP, testChanA, false},  // 同一条渠道的另一个方案不命中
		{testCustom, testChanA, false},
		{0, testChanA, false}, // 无方案（planID 0）不参与方案维度
	}
	for _, tc := range cases {
		if got := scope.Allows(tc.planID, tc.channelID); got != tc.want {
			t.Fatalf("Allows(%d,%d) = %v, want %v", tc.planID, tc.channelID, got, tc.want)
		}
	}
}

func TestAllowsIncludeSources(t *testing.T) {
	t.Run("plan ids audit every channel of that plan", func(t *testing.T) {
		scope := Scope{Scope: ScopeChannels, PlanIDs: []int{testCustom}}
		for _, channelID := range []int{testChanA, testChanB, 999} {
			if !scope.Allows(testCustom, channelID) {
				t.Fatalf("selected plan %d must allow channel %d", testCustom, channelID)
			}
			if scope.Allows(testVIP, channelID) {
				t.Fatalf("selected plan %d must not allow VIP's channel %d", testCustom, channelID)
			}
			if scope.Allows(0, channelID) {
				t.Fatalf("channel %d without a plan must not match a plan include", channelID)
			}
		}
	})
	t.Run("channel ids stay plan agnostic", func(t *testing.T) {
		scope := Scope{Scope: ScopeChannels, ChannelIDs: []int{testChanA}}
		for _, planID := range []int{0, testVIP, testSVIP, testCustom} {
			if !scope.Allows(planID, testChanA) {
				t.Fatalf("plan %d: channel include must allow channel %d", planID, testChanA)
			}
		}
		if scope.Allows(testVIP, testChanB) {
			t.Fatal("unlisted channel must not be allowed")
		}
	})
	t.Run("include union of all three sources", func(t *testing.T) {
		scope := Scope{
			Scope:        ScopeChannels,
			ChannelIDs:   []int{testChanB},
			PlanIDs:      []int{testCustom},
			PlanChannels: []PlanChannelTarget{{PlanID: testSVIP, ChannelID: testChanA}},
		}
		for _, target := range []struct{ planID, channelID int }{
			{testCustom, 500}, {0, testChanB}, {testSVIP, testChanA},
		} {
			if !scope.Allows(target.planID, target.channelID) {
				t.Fatalf("Allows(%d,%d) must hit the include union", target.planID, target.channelID)
			}
		}
		// testSVIP 配 500：必须是任何包含清单里都没有的渠道。渠道包含无视方案，
		// 已列进 ChannelIDs 的 testChanB 不能拿来当「未命中」。
		for _, target := range []struct{ planID, channelID int }{
			{testVIP, testChanA}, {testSVIP, 500}, {0, testChanA},
		} {
			if scope.Allows(target.planID, target.channelID) {
				t.Fatalf("Allows(%d,%d) must miss the include union", target.planID, target.channelID)
			}
		}
	})
}

func TestAllowsExclusionsBeatEveryInclude(t *testing.T) {
	includes := func(scope Scope) Scope {
		scope.Scope = ScopeChannels
		scope.PlanIDs = []int{testVIP}
		scope.ChannelIDs = []int{testChanA}
		scope.PlanChannels = []PlanChannelTarget{{PlanID: testVIP, ChannelID: testChanA}}
		return scope
	}
	cases := []struct {
		name  string
		scope Scope
		plan  int
		want  bool
	}{
		{"whole plan excluded", includes(Scope{ExcludePlanIDs: []int{testVIP}}), testVIP, false},
		{"whole channel excluded", includes(Scope{ExcludeChannelIDs: []int{testChanA}}), testVIP, false},
		{"plan channel pair excluded", includes(Scope{ExcludePlanChannels: []PlanChannelTarget{{PlanID: testVIP, ChannelID: testChanA}}}), testVIP, false},
		{"global minus whole plan", Scope{Scope: ScopeGlobal, ExcludePlanIDs: []int{testVIP}}, testVIP, false},
		{"global minus channel", Scope{Scope: ScopeGlobal, ExcludeChannelIDs: []int{testChanA}}, testVIP, false},
		{"global minus pair", Scope{Scope: ScopeGlobal, ExcludePlanChannels: []PlanChannelTarget{{PlanID: testVIP, ChannelID: testChanA}}}, testVIP, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.scope.Allows(tc.plan, testChanA); got != tc.want {
				t.Fatalf("%s: Allows = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
	// 排除只扣它指的那一格，不溢出到别的方案 / 别的渠道。
	pair := includes(Scope{ExcludePlanChannels: []PlanChannelTarget{{PlanID: testVIP, ChannelID: testChanA}}})
	if !pair.Allows(testSVIP, testChanA) {
		t.Fatal("a pair exclusion must not spill to another plan on the same channel")
	}
	if !pair.Allows(testVIP, testChanB) {
		t.Fatal("a pair exclusion must not spill to another channel of the same plan")
	}
	plan := Scope{Scope: ScopeGlobal, ExcludePlanIDs: []int{testVIP}}
	if !plan.Allows(testSVIP, testChanA) || !plan.Allows(0, testChanA) {
		t.Fatal("excluding one plan must keep the rest of global allowed")
	}
	// 同一格既包含又排除：排除优先。
	both := Scope{Scope: ScopeChannels, PlanChannels: []PlanChannelTarget{{PlanID: testVIP, ChannelID: testChanA}},
		ExcludePlanChannels: []PlanChannelTarget{{PlanID: testVIP, ChannelID: testChanA}}}
	if both.Allows(testVIP, testChanA) {
		t.Fatal("an excluded pair must beat the identical included pair")
	}
}

func TestEffectiveModeAndOffScopes(t *testing.T) {
	for _, raw := range []string{"", "off", "OFF", " bogus ", "custom"} {
		scope := Scope{Scope: raw, ChannelIDs: []int{testChanA}}
		if raw == "custom" {
			continue // custom 是 channels 的同义写法，下面单独断言
		}
		if got := scope.EffectiveMode(); got != ScopeOff {
			t.Fatalf("EffectiveMode(%q) = %q, want off", raw, got)
		}
		if scope.Allows(testVIP, testChanA) {
			t.Fatalf("scope %q must allow nothing", raw)
		}
	}
	// 显式 channels 但一条包含目标都没有 = off（不能因为「选了范围」就放行全站）。
	for _, scope := range []Scope{
		{Scope: ScopeChannels},
		{Scope: ScopeChannels, ChannelIDs: []int{0, -1}, PlanIDs: []int{-3}, PlanChannels: []PlanChannelTarget{{PlanID: 0, ChannelID: testChanA}}},
	} {
		if got := scope.EffectiveMode(); got != ScopeOff {
			t.Fatalf("channels scope without includes = %q, want off", got)
		}
		if scope.Allows(testVIP, testChanA) {
			t.Fatal("channels scope without includes must allow nothing")
		}
	}
	// custom 落成 channels；任一种包含来源都算「选了范围」。
	custom := Scope{Scope: "Custom ", PlanIDs: []int{testVIP}}
	if got := custom.EffectiveMode(); got != ScopeChannels {
		t.Fatalf("custom scope = %q, want channels", got)
	}
	if !custom.Allows(testVIP, testChanA) || custom.Allows(testSVIP, testChanA) {
		t.Fatal("custom scope must gate exactly like channels")
	}
	for _, scope := range []Scope{
		{Scope: ScopeGlobal},
		{Scope: ScopeChannels, ChannelIDs: []int{testChanA}},
		{Scope: ScopeChannels, PlanIDs: []int{testVIP}},
		{Scope: ScopeChannels, PlanChannels: []PlanChannelTarget{{PlanID: testVIP, ChannelID: testChanA}}},
	} {
		if got := scope.EffectiveMode(); got == ScopeOff {
			t.Fatalf("scope %+v must not read as off", scope.Scope)
		}
	}
	// global 不看包含清单；开关本体的 false 由调用方判（这里只有范围）。
	global := Scope{Scope: ScopeGlobal}
	if !global.Allows(0, testChanA) {
		t.Fatal("global must allow plan-less traffic")
	}
}

func TestNormalizeScopeMode(t *testing.T) {
	cases := []struct {
		raw    string
		want   string
		wantOK bool
	}{
		{"", "", true},
		{"  ", "", true},
		{"off", ScopeOff, true},
		{" GLOBAL ", ScopeGlobal, true},
		{"Channels", ScopeChannels, true},
		{"Custom ", ScopeChannels, true},
		{"bogus", "", false},
		{"customize", "", false},
	}
	for _, tc := range cases {
		got, ok := NormalizeScopeMode(tc.raw)
		if got != tc.want || ok != tc.wantOK {
			t.Fatalf("NormalizeScopeMode(%q) = (%q,%v), want (%q,%v)", tc.raw, got, ok, tc.want, tc.wantOK)
		}
	}
}

func TestScopeNormalizeRejectsBadModesAndCanonicalizes(t *testing.T) {
	// 空串与未知值都拒：落库/返回前端时必须已有一个明确档位。
	for _, raw := range []string{"", "  ", "bogus", "customize"} {
		scope := Scope{Scope: raw}
		if err := scope.Normalize(); err != ErrInvalidScope {
			t.Fatalf("Normalize(%q) error = %v, want ErrInvalidScope", raw, err)
		}
	}
	var nilScope *Scope
	if err := nilScope.Normalize(); err != ErrInvalidScope {
		t.Fatalf("nil Normalize error = %v, want ErrInvalidScope", err)
	}

	scope := Scope{
		Scope:      " Custom ",
		PlanIDs:    []int{testVIP, 0, -2, testVIP, testSVIP},
		ChannelIDs: []int{testChanA, testChanA, 0},
		PlanChannels: []PlanChannelTarget{
			{PlanID: testVIP, ChannelID: testChanA},
			{PlanID: 0, ChannelID: testChanA},
			{PlanID: testVIP, ChannelID: 0},
			{PlanID: testVIP, ChannelID: testChanA},
		},
		ExcludePlanIDs:      []int{-1, testSVIP, testSVIP},
		ExcludeChannelIDs:   []int{testChanB, 0},
		ExcludePlanChannels: []PlanChannelTarget{{PlanID: testSVIP, ChannelID: testChanA}},
	}
	if err := scope.Normalize(); err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if scope.Scope != ScopeChannels {
		t.Fatalf("custom must canonicalize to %q, got %q", ScopeChannels, scope.Scope)
	}
	if len(scope.PlanIDs) != 2 || scope.PlanIDs[0] != testVIP || scope.PlanIDs[1] != testSVIP {
		t.Fatalf("plan ids not normalized in submission order: %v", scope.PlanIDs)
	}
	if len(scope.ChannelIDs) != 1 || scope.ChannelIDs[0] != testChanA {
		t.Fatalf("channel ids not normalized: %v", scope.ChannelIDs)
	}
	if len(scope.PlanChannels) != 1 || scope.PlanChannels[0] != (PlanChannelTarget{PlanID: testVIP, ChannelID: testChanA}) {
		t.Fatalf("plan channels not normalized: %v", scope.PlanChannels)
	}
	if len(scope.ExcludePlanIDs) != 1 || scope.ExcludePlanIDs[0] != testSVIP {
		t.Fatalf("exclude plan ids not normalized: %v", scope.ExcludePlanIDs)
	}
	if len(scope.ExcludeChannelIDs) != 1 || scope.ExcludeChannelIDs[0] != testChanB {
		t.Fatalf("exclude channel ids not normalized: %v", scope.ExcludeChannelIDs)
	}
	if len(scope.ExcludePlanChannels) != 1 {
		t.Fatalf("exclude plan channels not normalized: %v", scope.ExcludePlanChannels)
	}
}

// channels 档一条包含目标都没有必须拒：与审查范围的保存校验
// （model.ValidateRequestAuditConfig）同口径 —— 显式选了范围却一个目标都没选，运行时
// 按 off 读，这种值不该以合法身份落库。
func TestScopeNormalizeRejectsChannelsWithoutTargets(t *testing.T) {
	for _, raw := range []string{ScopeChannels, " Custom ", "custom"} {
		if err := (&Scope{Scope: raw}).Normalize(); !errors.Is(err, ErrInvalidScope) {
			t.Fatalf("Normalize(%q) error = %v, want an error wrapping ErrInvalidScope", raw, err)
		}
	}
	// 归一后一条合法包含值都不剩（只剩脏值）= 同样没有目标。
	dirty := Scope{
		Scope:        ScopeChannels,
		ChannelIDs:   []int{0, -1},
		PlanIDs:      []int{-3},
		PlanChannels: []PlanChannelTarget{{PlanID: 0, ChannelID: testChanA}},
	}
	if err := dirty.Normalize(); !errors.Is(err, ErrInvalidScope) {
		t.Fatalf("Normalize(only dirty includes) error = %v, want an error wrapping ErrInvalidScope", err)
	}
	// 任一种包含来源命中就合法；off / global 不看包含清单。
	for _, scope := range []Scope{
		{Scope: ScopeChannels, ChannelIDs: []int{testChanA}},
		{Scope: ScopeChannels, PlanIDs: []int{testVIP}},
		{Scope: ScopeChannels, PlanChannels: []PlanChannelTarget{{PlanID: testVIP, ChannelID: testChanA}}},
		{Scope: ScopeOff},
		{Scope: ScopeGlobal},
	} {
		if err := scope.Normalize(); err != nil {
			t.Fatalf("scope %+v must normalize: %v", scope, err)
		}
	}
}

// 归一后的空范围序列化必须是 []，不能是 null：前端和设置页按数组遍历。
func TestNormalizedScopeMarshalsEmptyArrays(t *testing.T) {
	scope := Scope{Scope: ScopeOff}
	if err := scope.Normalize(); err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	raw, err := json.Marshal(scope)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	text := string(raw)
	for _, field := range []string{"plan_ids", "channel_ids", "plan_channels", "exclude_plan_ids", "exclude_channel_ids", "exclude_plan_channels"} {
		if !strings.Contains(text, `"`+field+`":[]`) {
			t.Fatalf("normalized scope JSON %s lacks %q", text, `"`+field+`":[]`)
		}
	}
	if strings.Contains(text, "null") {
		t.Fatalf("normalized scope JSON must not contain null: %s", text)
	}
}

func TestNormalizeIDsAndPairs(t *testing.T) {
	if got := NormalizeIDs(nil); got != nil {
		t.Fatalf("NormalizeIDs(nil) = %v, want nil", got)
	}
	if got := NormalizeIDs([]int{0, -1}); got != nil {
		t.Fatalf("NormalizeIDs(all invalid) = %v, want nil", got)
	}
	got := NormalizeIDs([]int{testChanB, 0, testChanA, testChanB, -4})
	if len(got) != 2 || got[0] != testChanB || got[1] != testChanA {
		t.Fatalf("NormalizeIDs order/dedup = %v", got)
	}
	if NormalizePlanChannels(nil) != nil {
		t.Fatal("NormalizePlanChannels(nil) must stay nil")
	}
	if pairs := NormalizePlanChannels([]PlanChannelTarget{{PlanID: 0, ChannelID: testChanA}}); pairs != nil {
		t.Fatalf("NormalizePlanChannels(dirty) = %v, want nil", pairs)
	}
	pairs := NormalizePlanChannels([]PlanChannelTarget{
		{PlanID: testSVIP, ChannelID: testChanA},
		{PlanID: testVIP, ChannelID: testChanA},
		{PlanID: testSVIP, ChannelID: testChanA},
	})
	if len(pairs) != 2 || pairs[0].PlanID != testSVIP || pairs[1].PlanID != testVIP {
		t.Fatalf("NormalizePlanChannels order/dedup = %v", pairs)
	}
}

func TestContainsHelpers(t *testing.T) {
	if !ContainsID([]int{testVIP, testSVIP}, testSVIP) {
		t.Fatal("ContainsID must find an existing id")
	}
	if ContainsID([]int{testVIP}, testSVIP) || ContainsID(nil, testVIP) {
		t.Fatal("ContainsID must not find a missing id")
	}
	if !ContainsPlanChannel([]PlanChannelTarget{{PlanID: testVIP, ChannelID: testChanA}}, testVIP, testChanA) {
		t.Fatal("ContainsPlanChannel must find an existing pair")
	}
	if ContainsPlanChannel([]PlanChannelTarget{{PlanID: testVIP, ChannelID: testChanA}}, testSVIP, testChanA) {
		t.Fatal("ContainsPlanChannel must not match another plan on the same channel")
	}
}
