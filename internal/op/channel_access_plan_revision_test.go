package op

import (
	"context"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func accessPlanRevisionChannel(t *testing.T, ctx context.Context, name string) model.Channel {
	t.Helper()
	ch := model.Channel{Name: name, Enabled: true, Model: name + "-model"}
	if err := ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	loaded, err := ChannelGet(ch.ID, ctx)
	if err != nil {
		t.Fatalf("load channel: %v", err)
	}
	return *loaded
}

func assertChannelRevisionAtLeast(t *testing.T, ctx context.Context, channelID int, before int, what string) model.Channel {
	t.Helper()
	stored, err := ChannelGet(channelID, ctx)
	if err != nil {
		t.Fatalf("%s: ChannelGet: %v", what, err)
	}
	var row model.Channel
	if err := db.GetDB().WithContext(ctx).First(&row, channelID).Error; err != nil {
		t.Fatalf("%s: read DB row: %v", what, err)
	}
	if stored.ConfigRevision <= before || row.ConfigRevision != stored.ConfigRevision {
		t.Fatalf("%s: revision did not advance consistently: before=%d cache=%d db=%d", what, before, stored.ConfigRevision, row.ConfigRevision)
	}
	return *stored
}

func TestAccessPlanWritesBumpChannelRevisionAndRefreshCache(t *testing.T) {
	ctx := setupAccessPlanTest(t)
	vip := planBySlug(t, ctx, "vip")
	ch := accessPlanRevisionChannel(t, ctx, "revision-target-channel")

	rule := model.AccessRouteRule{RouteProfileID: vip.RouteProfileID, RequestModel: "revision-route"}
	if err := AccessRouteRuleCreate(&rule, ctx); err != nil {
		t.Fatalf("create rule: %v", err)
	}

	before := ch.ConfigRevision
	target := model.AccessRouteTarget{RouteRuleID: rule.ID, ChannelID: ch.ID, UpstreamModel: "revision-upstream", Priority: 1, Weight: 1, Enabled: true}
	if err := AccessRouteTargetCreate(&target, ctx); err != nil {
		t.Fatalf("target create: %v", err)
	}
	afterCreate := assertChannelRevisionAtLeast(t, ctx, ch.ID, before, "target create")

	// Single target update also advances the channel revision.
	target.Priority = 5
	if err := AccessRouteTargetUpdate(&target, ctx); err != nil {
		t.Fatalf("target update: %v", err)
	}
	afterUpdate := assertChannelRevisionAtLeast(t, ctx, ch.ID, afterCreate.ConfigRevision, "target update")

	// Single target delete advances it again.
	if err := AccessRouteTargetDelete(target.ID, ctx); err != nil {
		t.Fatalf("target delete: %v", err)
	}
	afterDelete := assertChannelRevisionAtLeast(t, ctx, ch.ID, afterUpdate.ConfigRevision, "target delete")

	// Full member write advances the channel revision.
	if err := AccessPlanMemberChannelsSet(vip.ID, []int{ch.ID}, ctx); err != nil {
		t.Fatalf("member set: %v", err)
	}
	afterMemberSet := assertChannelRevisionAtLeast(t, ctx, ch.ID, afterDelete.ConfigRevision, "member set")

	// Route target full replacement advances the channel revision.
	if _, err := AccessPlanUpdateRouteTargets(vip.ID, []model.AccessRouteTarget{{
		RequestModel: "revision-full", ChannelID: ch.ID, UpstreamModel: "revision-full-up", Priority: 1, Weight: 1, Enabled: true,
	}}, ctx); err != nil {
		t.Fatalf("route replace: %v", err)
	}
	afterReplace := assertChannelRevisionAtLeast(t, ctx, ch.ID, afterMemberSet.ConfigRevision, "route replace")

	// Deleting a plan that still owns a membership advances that channel revision.
	doomed := model.AccessPlan{
		Slug: "revision-doomed", DisplayName: "Revision Doomed", Enabled: true,
		RouteProfileID: vip.RouteProfileID, BillingProfileID: vip.BillingProfileID,
	}
	if err := AccessPlanCreate(&doomed, ctx); err != nil {
		t.Fatalf("create plan: %v", err)
	}
	if err := AccessPlanMemberChannelsSet(doomed.ID, []int{ch.ID}, ctx); err != nil {
		t.Fatalf("bind doomed plan member: %v", err)
	}
	beforeDeletePlan, err := ChannelGet(ch.ID, ctx)
	if err != nil {
		t.Fatalf("load before plan delete: %v", err)
	}
	if err := AccessPlanDelete(doomed.ID, ctx); err != nil {
		t.Fatalf("delete plan: %v", err)
	}
	assertChannelRevisionAtLeast(t, ctx, ch.ID, beforeDeletePlan.ConfigRevision, "plan delete")
	if got := channelPlanStoredIDs(t, ctx, ch.ID); len(got) != 1 || got[0] != vip.ID {
		t.Fatalf("plan delete left unexpected memberships: %v", got)
	}
	if afterReplace.ConfigRevision <= afterCreate.ConfigRevision {
		t.Fatalf("unexpected revision progression: %d", afterReplace.ConfigRevision)
	}
}
