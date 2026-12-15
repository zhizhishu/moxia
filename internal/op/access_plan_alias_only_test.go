package op

import (
	"context"
	"slices"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func aliasOnlyPatch(t *testing.T, ctx context.Context, req model.ChannelUpdateRequest, want ...string) *model.Channel {
	t.Helper()
	ch, err := ChannelUpdate(&req, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ch.ModelMappingAliasOnly == nil || !slices.Equal(ch.ModelMappingAliasOnly, want) {
		t.Fatalf("switches=%#v want %v", ch.ModelMappingAliasOnly, want)
	}
	return ch
}

func TestChannelAliasOnlyPatch(t *testing.T) {
	ctx, vip, _ := setupChannelAccessPlanUpdateTest(t)
	ch := model.Channel{
		Name: "alias-patch", Enabled: true, Model: "first,second", AccessPlanIDs: []int{vip.ID},
		Keys:                  []model.ChannelKey{{Enabled: true, ChannelKey: "fixture", TotalCost: 12}},
		ModelMapping:          map[string]string{" A ": " first ", "a": "second"},
		ModelMappingAliasOnly: []string{" A", "", "A", "gone"},
	}
	if err := ChannelCreate(&ch, ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ch.ModelMappingAliasOnly, []string{"A"}) || ch.ModelMapping["A"] != "first" {
		t.Fatal("create did not normalize mapping before switches")
	}
	ch.ModelMappingAliasOnly[0] = "mutated-after-create"
	if cached, err := ChannelGet(ch.ID, ctx); err != nil || !slices.Equal(cached.ModelMappingAliasOnly, []string{"A"}) {
		t.Fatal("create left caller-owned switches in cache", err)
	}
	updated := aliasOnlyPatch(t, ctx, model.ChannelUpdateRequest{ID: ch.ID}, "A")
	if !slices.Equal(updated.AccessPlanIDs, []int{vip.ID}) {
		t.Fatal("membership changed", updated.AccessPlanIDs)
	}
	aliasOnlyPatch(t, ctx, model.ChannelUpdateRequest{ID: ch.ID, ModelMapping: &map[string]string{"a": "second"}})
	aliasOnlyPatch(t, ctx, model.ChannelUpdateRequest{ID: ch.ID, ModelMappingAliasOnly: &[]string{"a", "a", "A"}}, "a")
	aliasOnlyPatch(t, ctx, model.ChannelUpdateRequest{
		ID: ch.ID, ModelMapping: &map[string]string{"B": "second"}, ModelMappingAliasOnly: &[]string{"a", " B "},
	}, "B")
	if err := channelRefreshCache(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := ChannelGet(ch.ID, ctx)
	if err != nil || !slices.Equal(got.ModelMappingAliasOnly, []string{"B"}) {
		t.Fatal("cold read lost switches", err)
	}
	if len(got.Keys) != 1 || got.Keys[0].TotalCost != 12 {
		t.Fatal("mapping-only patch reset key accounting")
	}
	got.ModelMappingAliasOnly[0] = "mutated"
	list, err := ChannelList(ctx)
	if err != nil || len(list) != 1 || !slices.Equal(list[0].ModelMappingAliasOnly, []string{"B"}) {
		t.Fatal("list aliased caller memory", err)
	}
	got = aliasOnlyPatch(t, ctx, model.ChannelUpdateRequest{ID: ch.ID, ModelMappingAliasOnly: &[]string{}})
	if got.ModelMapping["B"] != "second" {
		t.Fatal("clearing switches lost the mapping")
	}
	aliasOnlyPatch(t, ctx, model.ChannelUpdateRequest{ID: ch.ID, ModelMapping: &map[string]string{}})
}

func aliasOnlyRow(t *testing.T, ctx context.Context, slug, name string, channelID int) model.AccessRouteTarget {
	t.Helper()
	var found []model.AccessRouteTarget
	for _, target := range planBySlug(t, ctx, slug).RouteTargets {
		if target.ChannelID == channelID && target.RequestModel == name {
			found = append(found, target)
		}
	}
	if len(found) != 1 {
		t.Fatalf("want one %s/%s row for %d, got %d", slug, name, channelID, len(found))
	}
	return found[0]
}

func TestAccessPlanAliasOnlyLifecycle(t *testing.T) {
	ctx, vip, svip := setupChannelAccessPlanUpdateTest(t)
	sibling := model.AccessPlan{
		Slug: "alias-shared", DisplayName: "Alias Shared", Enabled: true,
		RouteProfileID: svip.RouteProfileID, BillingProfileID: svip.BillingProfileID,
	}
	if err := AccessPlanCreate(&sibling, ctx); err != nil {
		t.Fatal(err)
	}
	ch := createChannelAccessPlanTestChannel(t, ctx, "alias-main", "base,other", []int{svip.ID, sibling.ID})
	other := createChannelAccessPlanTestChannel(t, ctx, "alias-peer", "base", []int{vip.ID})
	before := aliasOnlyRow(t, ctx, "svip", "base", ch.ID)
	unrelated := aliasOnlyRow(t, ctx, "svip", "other", ch.ID)
	peer := aliasOnlyRow(t, ctx, "vip", "base", other.ID)
	q := db.GetDB().WithContext(ctx)
	if err := q.Model(&model.AccessRouteRule{}).Where("id = ?", before.RouteRuleID).Updates(map[string]any{
		"mode": model.GroupModeFillFirst, "priority_overridden": true,
		"system_prompt_override": "keep prompt", "billing_model_override": "keep-price",
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := q.Model(&model.AccessRouteTarget{}).Where("id = ?", before.ID).
		Updates(map[string]any{"priority": 7, "weight": 13}).Error; err != nil {
		t.Fatal(err)
	}
	if err := q.Model(&model.AccessRouteTarget{}).Where("id IN ?", []int{unrelated.ID, peer.ID}).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	aliasOnlyPatch(t, ctx, model.ChannelUpdateRequest{
		ID: ch.ID, ModelMapping: &map[string]string{"A": "base", "B": "base"}, ModelMappingAliasOnly: &[]string{"A", "B"},
	}, "A", "B")
	// The old cached target is still enabled until sync. Both listing and
	// selection must stop admitting the bare name immediately.
	stale := planBySlug(t, ctx, "svip")
	if _, _, ok, err := AccessPlanGroupForModel(&stale, "BASE", ctx); err != nil || ok {
		t.Fatal("stale direct route selectable", err)
	}
	if slices.Contains(AccessPlanRouteModelsForPlan(&stale), "base") {
		t.Fatal("stale direct route listed")
	}
	for range 2 {
		if err := AccessPlanSyncEnabledChannels(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for _, slug := range []string{"svip", sibling.Slug} {
		row := aliasOnlyRow(t, ctx, slug, "base", ch.ID)
		if row.ID != before.ID || row.Enabled || row.Priority != 7 || row.Weight != 13 || !row.PriorityOverridden {
			t.Fatalf("lost paused row: %+v", row)
		}
		for _, alias := range []string{"A", "B"} {
			active := aliasOnlyRow(t, ctx, slug, alias, ch.ID)
			if !active.Enabled || active.UpstreamModel != "base" {
				t.Fatal(active)
			}
		}
	}
	if got := channelPlanTargetChannelIDs(t, ctx, vip.ID, "A"); len(got) != 0 {
		t.Fatalf("alias leaked outside membership: %v", got)
	}
	if err := channelRefreshCache(ctx); err != nil {
		t.Fatal(err)
	}
	if err := accessPlanRefreshCache(ctx); err != nil {
		t.Fatal(err)
	}
	aliasOnlyPatch(t, ctx, model.ChannelUpdateRequest{ID: ch.ID, ModelMappingAliasOnly: &[]string{"B"}}, "B")
	if aliasOnlyRow(t, ctx, "svip", "base", ch.ID).Enabled {
		t.Fatal("first switch restored a still-hidden name")
	}
	// The last effective alias disappears through a mapping-only edit.
	aliasOnlyPatch(t, ctx, model.ChannelUpdateRequest{ID: ch.ID, ModelMapping: &map[string]string{"A": "base"}})
	row := aliasOnlyRow(t, ctx, "svip", "base", ch.ID)
	if !row.Enabled || row.ID != before.ID || row.Priority != 7 || row.Weight != 13 {
		t.Fatal("old direct row not restored immediately", row)
	}
	if aliasOnlyRow(t, ctx, "svip", "other", ch.ID).Enabled || aliasOnlyRow(t, ctx, "vip", "base", other.ID).Enabled {
		t.Fatal("unrelated manual stop revived")
	}
	var saved model.AccessRouteRule
	if err := q.First(&saved, before.RouteRuleID).Error; err != nil || saved.BillingModelOverride != "keep-price" || saved.SystemPromptOverride != "keep prompt" {
		t.Fatal("rule customization changed", err)
	}
}

func TestAccessPlanAliasOnlyManualOff(t *testing.T) {
	ctx, vip, _ := setupChannelAccessPlanUpdateTest(t)
	ch := createChannelAccessPlanTestChannel(t, ctx, "alias-manual", "base", []int{vip.ID})
	row := aliasOnlyRow(t, ctx, "vip", "base", ch.ID)
	q := db.GetDB().WithContext(ctx)
	if err := q.Model(&model.AccessRouteTarget{}).Where("id = ?", row.ID).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	aliasOnlyPatch(t, ctx, model.ChannelUpdateRequest{
		ID: ch.ID, ModelMapping: &map[string]string{"alias": "base"}, ModelMappingAliasOnly: &[]string{"alias"},
	}, "alias")
	if err := AccessPlanSyncEnabledChannels(ctx); err != nil {
		t.Fatal(err)
	}
	// Canvas replacement recreates IDs. The newly saved disabled row is now
	// the one that must be restored, even after reloading from the database.
	if _, err := AccessPlanUpdateRouteTargets(vip.ID, planBySlug(t, ctx, "vip").RouteTargets, ctx); err != nil {
		t.Fatal(err)
	}
	if err := accessPlanRefreshCache(ctx); err != nil {
		t.Fatal(err)
	}
	row = aliasOnlyRow(t, ctx, "vip", "base", ch.ID)
	if row.Enabled {
		t.Fatal("canvas save revived a hidden target")
	}
	// Inject a failure in the restore itself. The channel change must roll back too.
	if err := q.Exec("CREATE TRIGGER stop_restore BEFORE UPDATE OF enabled ON access_route_targets BEGIN SELECT RAISE(ABORT, 'fixture'); END").Error; err != nil {
		t.Fatal(err)
	}
	clear := model.ChannelUpdateRequest{ID: ch.ID, ModelMappingAliasOnly: &[]string{}}
	if _, err := ChannelUpdate(&clear, ctx); err == nil {
		t.Fatal("expected restore failure")
	}
	var saved model.Channel
	if err := q.First(&saved, ch.ID).Error; err != nil || !slices.Equal(saved.ModelMappingAliasOnly, []string{"alias"}) {
		t.Fatal("channel write escaped rollback", err)
	}
	if err := q.Exec("DROP TRIGGER stop_restore").Error; err != nil {
		t.Fatal(err)
	}
	aliasOnlyPatch(t, ctx, clear)
	got := aliasOnlyRow(t, ctx, "vip", "base", ch.ID)
	if !got.Enabled || got.ID != row.ID {
		t.Fatal("approved one-bit restore must include same-name manual stops", got)
	}
}

func TestAccessPlanAliasOnlyNoOldRow(t *testing.T) {
	ctx, _, svip := setupChannelAccessPlanUpdateTest(t)
	ch := model.Channel{
		Name: "alias-new", Enabled: true, SelectedModels: []string{"base"}, AccessPlanIDs: []int{svip.ID},
		ModelMapping: map[string]string{"alias": "base"}, ModelMappingAliasOnly: []string{"alias"},
	}
	if err := ChannelCreate(&ch, ctx); err != nil {
		t.Fatal(err)
	}
	if ids := channelPlanTargetChannelIDs(t, ctx, svip.ID, "base"); len(ids) != 0 {
		t.Fatal("created hidden direct target", ids)
	}
	if !aliasOnlyRow(t, ctx, "svip", "alias", ch.ID).Enabled {
		t.Fatal("missing alias")
	}
	aliasOnlyPatch(t, ctx, model.ChannelUpdateRequest{ID: ch.ID, ModelMappingAliasOnly: &[]string{}})
	if err := AccessPlanSyncEnabledChannels(ctx); err != nil {
		t.Fatal(err)
	}
	if !aliasOnlyRow(t, ctx, "svip", "base", ch.ID).Enabled {
		t.Fatal("missing direct row after unhide")
	}
}

func TestAccessPlanAliasOnlyPriorityModes(t *testing.T) {
	for name, mode := range map[string]model.GroupMode{
		"spread": model.GroupModeSpread, "tiered": model.GroupModeSpreadTiered, "fill": model.GroupModeFillFirst,
	} {
		t.Run(name, func(t *testing.T) {
			ctx, vip, _ := setupChannelAccessPlanUpdateTest(t)
			ch := createChannelAccessPlanTestChannel(t, ctx, "priority", "base", []int{vip.ID})
			row := aliasOnlyRow(t, ctx, "vip", "base", ch.ID)
			q := db.GetDB().WithContext(ctx)
			if err := q.Model(&model.AccessRouteRule{}).Where("id = ?", row.RouteRuleID).Update("mode", mode).Error; err != nil {
				t.Fatal(err)
			}
			if err := q.Model(&model.AccessRouteTarget{}).Where("id = ?", row.ID).Update("priority", 11).Error; err != nil {
				t.Fatal(err)
			}
			aliasOnlyPatch(t, ctx, model.ChannelUpdateRequest{
				ID: ch.ID, ModelMapping: &map[string]string{"alias": "base"}, ModelMappingAliasOnly: &[]string{"alias"},
			}, "alias")
			if err := AccessPlanSyncEnabledChannels(ctx); err != nil {
				t.Fatal(err)
			}
			var paused model.AccessRouteTarget
			if err := q.First(&paused, row.ID).Error; err != nil || paused.Enabled || paused.Priority != 11 {
				t.Fatalf("paused priority changed: %+v %v", paused, err)
			}
			aliasOnlyPatch(t, ctx, model.ChannelUpdateRequest{ID: ch.ID, SelectedModels: &[]string{}}, "alias")
			if err := AccessPlanSyncEnabledChannels(ctx); err != nil {
				t.Fatal(err)
			}
			if count := syncPruneTestTargetCount(t, ctx, row.RouteRuleID); count != 0 {
				t.Fatal("a deselected model retained its old direct target")
			}
		})
	}
}
