package op

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/policyscope"
)

// 脱敏范围的契约：旧口径（按渠道 redact_enabled）必须一模一样地保留，管理员保存过矩阵
// 之后才按矩阵判；坏值 fail-closed 回旧口径，绝不让一份坏 JSON 关掉已开通渠道的保护。
const (
	redactScopeVIP      = 1
	redactScopeSVIP     = 2
	redactScopeCustom   = 99
	redactScopeChannelA = 12
	redactScopeChannelB = 13
)

func setupRedactScopeTest(t *testing.T) context.Context {
	t.Helper()
	if err := initTestDB(filepath.Join(t.TempDir(), "redact_scope.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Fatalf("close db: %v", err)
		}
	})
	ctx := context.Background()
	if err := settingRefreshCache(ctx); err != nil {
		t.Fatalf("refresh setting cache: %v", err)
	}
	// 出厂口径：没有矩阵（空串）。每条测试都从这一档开始。
	if err := SettingSetString(model.SettingKeyRedactScope, ""); err != nil {
		t.Fatalf("reset redact scope setting: %v", err)
	}
	before := channelCache.GetAll()
	t.Cleanup(func() { channelCache.ReplaceAll(before) })
	return ctx
}

// seedRedactScopeChannels 直接写渠道缓存：范围只读渠道的 ID 与 RedactEnabled，
// 不需要走 ChannelCreate 的完整校验（key/模型那些与范围无关）。
func seedRedactScopeChannels(entries ...model.Channel) {
	index := make(map[int]model.Channel, len(entries))
	for _, channel := range entries {
		index[channel.ID] = channel
	}
	channelCache.ReplaceAll(index)
}

func redactScopeExpectEmptySlices(t *testing.T, view RedactScopeView) {
	t.Helper()
	if view.PlanIDs == nil || view.ChannelIDs == nil || view.PlanChannels == nil ||
		view.ExcludePlanIDs == nil || view.ExcludeChannelIDs == nil || view.ExcludePlanChannels == nil {
		t.Fatalf("view must expose [] instead of null: %+v", view)
	}
}

// 没有矩阵时读回来的就是旧口径：已开通脱敏的渠道清单（升序）；一条都没有 = off。
func TestRedactScopeGetDerivesLegacyScope(t *testing.T) {
	ctx := setupRedactScopeTest(t)

	seedRedactScopeChannels(
		model.Channel{ID: 3, RedactEnabled: true},
		model.Channel{ID: 1, RedactEnabled: true},
		model.Channel{ID: 2},
	)
	view, err := RedactScopeGet(ctx)
	if err != nil {
		t.Fatalf("get legacy scope: %v", err)
	}
	if !view.LegacyDerived {
		t.Fatal("an empty setting must be reported as legacy derived")
	}
	if view.Scope.Scope != policyscope.ScopeChannels {
		t.Fatalf("legacy scope = %q, want %q", view.Scope.Scope, policyscope.ScopeChannels)
	}
	if len(view.ChannelIDs) != 2 || view.ChannelIDs[0] != 1 || view.ChannelIDs[1] != 3 {
		t.Fatalf("legacy channel ids = %v, want [1 3]", view.ChannelIDs)
	}
	redactScopeExpectEmptySlices(t, view)

	// 一条都没开 -> off（不是「全站」）。
	seedRedactScopeChannels(model.Channel{ID: 2})
	view, err = RedactScopeGet(ctx)
	if err != nil {
		t.Fatalf("get legacy scope: %v", err)
	}
	if !view.LegacyDerived || view.Scope.Scope != policyscope.ScopeOff {
		t.Fatalf("legacy scope without redact channels = %+v, want off", view)
	}
	redactScopeExpectEmptySlices(t, view)
}

// 保存 -> 读回来是同一份归一后的矩阵，LegacyDerived=false，空字段序列化成 []。
func TestRedactScopeSaveRoundTrip(t *testing.T) {
	ctx := setupRedactScopeTest(t)

	saved, err := RedactScopeSave(ctx, policyscope.Scope{
		Scope:        " Custom ",
		PlanIDs:      []int{redactScopeVIP, 0, -1, redactScopeVIP},
		PlanChannels: []policyscope.PlanChannelTarget{{PlanID: redactScopeVIP, ChannelID: redactScopeChannelA}},
	})
	if err != nil {
		t.Fatalf("save scope: %v", err)
	}
	if saved.LegacyDerived {
		t.Fatal("a saved matrix is not legacy derived")
	}
	if saved.Scope.Scope != policyscope.ScopeChannels {
		t.Fatalf("saved scope = %q, want %q", saved.Scope.Scope, policyscope.ScopeChannels)
	}
	if len(saved.PlanIDs) != 1 || saved.PlanIDs[0] != redactScopeVIP {
		t.Fatalf("saved plan ids = %v, want [1]", saved.PlanIDs)
	}
	redactScopeExpectEmptySlices(t, saved)

	encoded, err := json.Marshal(saved)
	if err != nil {
		t.Fatalf("marshal view: %v", err)
	}
	text := string(encoded)
	for _, field := range []string{"plan_ids", "channel_ids", "plan_channels", "exclude_plan_ids", "exclude_channel_ids", "exclude_plan_channels"} {
		if !strings.Contains(text, `"`+field+`":[`) {
			t.Fatalf("view JSON %s lacks an array for %s", text, field)
		}
	}
	if strings.Contains(text, "null") {
		t.Fatalf("view JSON must not contain null: %s", text)
	}
	if strings.Contains(text, `"legacy_derived":true`) {
		t.Fatalf("saved view must render legacy_derived=false: %s", text)
	}

	stored, err := SettingGetString(model.SettingKeyRedactScope)
	if err != nil {
		t.Fatalf("read stored scope: %v", err)
	}
	var roundTrip policyscope.Scope
	if err := json.Unmarshal([]byte(stored), &roundTrip); err != nil {
		t.Fatalf("stored scope is not a scope JSON: %v (%s)", err, stored)
	}
	if err := roundTrip.Normalize(); err != nil {
		t.Fatalf("stored scope does not normalize: %v", err)
	}
	if roundTrip.Scope != policyscope.ScopeChannels || len(roundTrip.PlanIDs) != 1 || len(roundTrip.PlanChannels) != 1 {
		t.Fatalf("stored scope lost fields: %s", stored)
	}

	view, err := RedactScopeGet(ctx)
	if err != nil {
		t.Fatalf("get saved scope: %v", err)
	}
	if view.LegacyDerived {
		t.Fatal("a stored matrix must not read back as legacy derived")
	}
	if view.Scope.Scope != policyscope.ScopeChannels || len(view.PlanChannels) != 1 {
		t.Fatalf("read back scope = %+v", view.Scope)
	}
}

// 非法模式保存直接拒（handler 靠 errors.Is 映射 400），存量值一个字节都不动。
func TestRedactScopeSaveRejectsInvalidMode(t *testing.T) {
	ctx := setupRedactScopeTest(t)

	if _, err := RedactScopeSave(ctx, policyscope.Scope{Scope: policyscope.ScopeGlobal}); err != nil {
		t.Fatalf("save valid scope: %v", err)
	}
	before, err := SettingGetString(model.SettingKeyRedactScope)
	if err != nil {
		t.Fatalf("read stored scope: %v", err)
	}

	for _, raw := range []string{"bogus", "", "  "} {
		if _, err := RedactScopeSave(ctx, policyscope.Scope{Scope: raw}); err == nil {
			t.Fatalf("scope %q must be rejected", raw)
		} else if !errors.Is(err, policyscope.ErrInvalidScope) {
			t.Fatalf("scope %q error %v must wrap policyscope.ErrInvalidScope", raw, err)
		}
	}
	after, err := SettingGetString(model.SettingKeyRedactScope)
	if err != nil {
		t.Fatalf("read stored scope: %v", err)
	}
	if after != before {
		t.Fatalf("a rejected save changed the stored value: %q -> %q", before, after)
	}
}

// channels 档一条包含目标都没有必须拒（与审查范围的保存校验同口径）：显式保存一份
// 「什么都不选」的矩阵 = 关掉全部脱敏，这种值不能以合法身份落库。
func TestRedactScopeSaveRejectsChannelsScopeWithoutTargets(t *testing.T) {
	ctx := setupRedactScopeTest(t)

	if _, err := RedactScopeSave(ctx, policyscope.Scope{Scope: policyscope.ScopeGlobal}); err != nil {
		t.Fatalf("save valid scope: %v", err)
	}
	before, err := SettingGetString(model.SettingKeyRedactScope)
	if err != nil {
		t.Fatalf("read stored scope: %v", err)
	}

	for _, scope := range []policyscope.Scope{
		{Scope: policyscope.ScopeChannels},
		{Scope: "custom"},
		{Scope: policyscope.ScopeChannels, ChannelIDs: []int{0, -1}, PlanIDs: []int{-2}},
	} {
		if _, err := RedactScopeSave(ctx, scope); !errors.Is(err, policyscope.ErrInvalidScope) {
			t.Fatalf("scope %+v error %v must wrap policyscope.ErrInvalidScope", scope, err)
		}
	}
	after, err := SettingGetString(model.SettingKeyRedactScope)
	if err != nil {
		t.Fatalf("read stored scope: %v", err)
	}
	if after != before {
		t.Fatalf("a rejected save changed the stored value: %q -> %q", before, after)
	}
}

// 没有矩阵时 Match 就是渠道自己的 redact_enabled（两个方向都要一样）。
func TestRedactScopeMatchFallsBackToChannelFlag(t *testing.T) {
	setupRedactScopeTest(t)

	for _, target := range []struct{ planID, channelID int }{
		{redactScopeVIP, redactScopeChannelA}, {0, redactScopeChannelA}, {0, 0},
	} {
		if !RedactScopeMatch(target.planID, target.channelID, true) {
			t.Fatalf("%+v: legacy enabled must match", target)
		}
		if RedactScopeMatch(target.planID, target.channelID, false) {
			t.Fatalf("%+v: legacy disabled must not match", target)
		}
	}
}

// 渠道 A（12）同属 VIP（1）与 SVIP（2）：矩阵只勾了 VIP 的 12，SVIP 的 12 与无方案流量都不脱敏。
func TestRedactScopeMatchMatrix(t *testing.T) {
	ctx := setupRedactScopeTest(t)

	if _, err := RedactScopeSave(ctx, policyscope.Scope{
		Scope:        policyscope.ScopeChannels,
		PlanChannels: []policyscope.PlanChannelTarget{{PlanID: redactScopeVIP, ChannelID: redactScopeChannelA}},
	}); err != nil {
		t.Fatalf("save pair scope: %v", err)
	}
	if !RedactScopeMatch(redactScopeVIP, redactScopeChannelA, false) {
		t.Fatal("VIP's channel A must be redacted by the matrix")
	}
	if RedactScopeMatch(redactScopeSVIP, redactScopeChannelA, true) {
		t.Fatal("SVIP's channel A must not be redacted by a VIP pair")
	}
	if RedactScopeMatch(redactScopeCustom, redactScopeChannelA, true) {
		t.Fatal("an unlisted plan on channel A must not be redacted")
	}
	if RedactScopeMatch(0, redactScopeChannelA, true) {
		t.Fatal("plan-less traffic must not be redacted by a plan pair")
	}

	// 整方案包含：方案 99 的所有渠道都脱敏（与渠道自己的开关无关）。
	if _, err := RedactScopeSave(ctx, policyscope.Scope{
		Scope:   policyscope.ScopeChannels,
		PlanIDs: []int{redactScopeCustom},
	}); err != nil {
		t.Fatalf("save plan scope: %v", err)
	}
	for _, channelID := range []int{redactScopeChannelA, redactScopeChannelB, 500} {
		if !RedactScopeMatch(redactScopeCustom, channelID, false) {
			t.Fatalf("selected plan 99 must redact channel %d", channelID)
		}
		if RedactScopeMatch(redactScopeVIP, channelID, true) {
			t.Fatalf("VIP must not be redacted by a plan 99 include (channel %d)", channelID)
		}
	}

	// 整渠道包含：与方案无关。
	if _, err := RedactScopeSave(ctx, policyscope.Scope{
		Scope:      policyscope.ScopeChannels,
		ChannelIDs: []int{redactScopeChannelA},
	}); err != nil {
		t.Fatalf("save channel scope: %v", err)
	}
	for _, planID := range []int{0, redactScopeVIP, redactScopeSVIP} {
		if !RedactScopeMatch(planID, redactScopeChannelA, false) {
			t.Fatalf("plan %d: a channel include must redact channel A", planID)
		}
	}
	if RedactScopeMatch(redactScopeVIP, redactScopeChannelB, true) {
		t.Fatal("an unlisted channel must not be redacted")
	}
}

func TestRedactScopeMatchExclusionsBeatIncludes(t *testing.T) {
	ctx := setupRedactScopeTest(t)

	// global 也能被负规则扣掉。
	if _, err := RedactScopeSave(ctx, policyscope.Scope{
		Scope:          policyscope.ScopeGlobal,
		ExcludePlanIDs: []int{redactScopeVIP},
	}); err != nil {
		t.Fatalf("save global scope: %v", err)
	}
	if RedactScopeMatch(redactScopeVIP, redactScopeChannelA, true) {
		t.Fatal("an excluded plan must not be redacted even under global")
	}
	if !RedactScopeMatch(redactScopeSVIP, redactScopeChannelA, false) || !RedactScopeMatch(0, redactScopeChannelA, false) {
		t.Fatal("global must keep redacting the other plans and plan-less traffic")
	}

	// 包含与排除同时命中：排除优先（三个维度都要）。
	for _, scope := range []policyscope.Scope{
		{
			Scope:          policyscope.ScopeChannels,
			PlanIDs:        []int{redactScopeVIP},
			ChannelIDs:     []int{redactScopeChannelA},
			PlanChannels:   []policyscope.PlanChannelTarget{{PlanID: redactScopeVIP, ChannelID: redactScopeChannelA}},
			ExcludePlanIDs: []int{redactScopeVIP},
		},
		{
			Scope:             policyscope.ScopeChannels,
			PlanIDs:           []int{redactScopeVIP},
			ChannelIDs:        []int{redactScopeChannelA},
			PlanChannels:      []policyscope.PlanChannelTarget{{PlanID: redactScopeVIP, ChannelID: redactScopeChannelA}},
			ExcludeChannelIDs: []int{redactScopeChannelA},
		},
		{
			Scope:               policyscope.ScopeChannels,
			PlanIDs:             []int{redactScopeVIP},
			ChannelIDs:          []int{redactScopeChannelA},
			PlanChannels:        []policyscope.PlanChannelTarget{{PlanID: redactScopeVIP, ChannelID: redactScopeChannelA}},
			ExcludePlanChannels: []policyscope.PlanChannelTarget{{PlanID: redactScopeVIP, ChannelID: redactScopeChannelA}},
		},
	} {
		if _, err := RedactScopeSave(ctx, scope); err != nil {
			t.Fatalf("save scope with exclusions: %v", err)
		}
		if RedactScopeMatch(redactScopeVIP, redactScopeChannelA, true) {
			t.Fatalf("exclusions must win over includes: %+v", scope)
		}
	}
}

// 设置值坏掉（不是 JSON / 模式不认识）：fail-closed 回旧口径，两个方向都一样。
func TestRedactScopeMatchCorruptValueFailsClosed(t *testing.T) {
	setupRedactScopeTest(t)

	for _, raw := range []string{`{`, `{"scope":"bogus"}`, `{"scope":"channels"`, `not json at all`} {
		if err := SettingSetString(model.SettingKeyRedactScope, raw); err != nil {
			t.Fatalf("store %q: %v", raw, err)
		}
		if !RedactScopeMatch(redactScopeVIP, redactScopeChannelA, true) {
			t.Fatalf("stored %q: an already redacting channel must keep its protection", raw)
		}
		if RedactScopeMatch(redactScopeVIP, redactScopeChannelA, false) {
			t.Fatalf("stored %q: a channel that never opted in must stay unprotected", raw)
		}
	}
}

// 热路缓存必须跟着设置值走：改了值下一次 Match 就用新口径。
func TestRedactScopeMatchPicksUpChangedValue(t *testing.T) {
	ctx := setupRedactScopeTest(t)

	if _, err := RedactScopeSave(ctx, policyscope.Scope{
		Scope:        policyscope.ScopeChannels,
		PlanChannels: []policyscope.PlanChannelTarget{{PlanID: redactScopeVIP, ChannelID: redactScopeChannelA}},
	}); err != nil {
		t.Fatalf("save pair scope: %v", err)
	}
	if !RedactScopeMatch(redactScopeVIP, redactScopeChannelA, false) {
		t.Fatal("the saved pair must match")
	}
	if err := SettingSetString(model.SettingKeyRedactScope, `{"scope":"off"}`); err != nil {
		t.Fatalf("store off scope: %v", err)
	}
	if RedactScopeMatch(redactScopeVIP, redactScopeChannelA, true) {
		t.Fatal("after the stored value changes to off nothing may match")
	}
	if err := SettingSetString(model.SettingKeyRedactScope, `{"scope":"global"}`); err != nil {
		t.Fatalf("store global scope: %v", err)
	}
	if !RedactScopeMatch(redactScopeSVIP, redactScopeChannelB, false) {
		t.Fatal("after the stored value changes to global everything must match")
	}
}
