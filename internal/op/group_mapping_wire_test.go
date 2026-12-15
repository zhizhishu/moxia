package op

import (
	"slices"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
)

func TestGroupMappingWireAndList(t *testing.T) {
	ctx, vip, svip := setupChannelAccessPlanUpdateTest(t)
	ch := model.Channel{
		Name: "one-hop", Enabled: true, Model: "B,C", AccessPlanIDs: []int{svip.ID},
		ModelMapping:          map[string]string{"A": "B", "B": "C", "Missing": "unselected"},
		ModelMappingAliasOnly: []string{"A", "B"},
	}
	if err := ChannelCreate(&ch, ctx); err != nil {
		t.Fatal(err)
	}
	names, err := GroupListModelForAPIKey(0, ctx)
	if err != nil || !slices.Equal(names, []string{"A", "B"}) {
		t.Fatal(names, err)
	}
	plan := planBySlug(t, ctx, "svip")
	for request, want := range map[string]string{"a": "B", "b": "C"} {
		raw, err := groupFallbackFromChannels(request)
		if err != nil || len(raw.Items) != 1 || raw.Items[0].ModelName != request || raw.Items[0].UpstreamResolved {
			t.Fatal("private fallback should retain request identity", raw, err)
		}
		group, err := GroupGetEnabledMap(request, ctx)
		if err != nil || len(group.Items) != 1 || !group.Items[0].UpstreamResolved || group.Items[0].ModelName != want || group.Name != request {
			t.Fatal("public fallback should freeze one hop", group, err)
		}
		group, _, ok, err := AccessPlanGroupForModel(&plan, request, ctx)
		if err != nil || !ok || len(group.Items) != 1 || group.Items[0].ModelName != want || !group.Items[0].UpstreamResolved {
			t.Fatal("resolved plan target", group, err)
		}
	}
	for _, unavailable := range []string{"c", "missing", "unselected"} {
		if _, err := GroupGetEnabledMap(unavailable, ctx); err == nil {
			t.Fatal("unexpected direct fallback", unavailable)
		}
	}
	if routeTargetVisible("B", model.AccessRouteTarget{Enabled: true, ChannelID: ch.ID, UpstreamModel: "B"}) {
		t.Fatal("a stale B -> B target was mistaken for alias B -> C")
	}
	other := createChannelAccessPlanTestChannel(t, ctx, "direct-peer", "C", []int{vip.ID})
	group, err := GroupGetEnabledMap("C", ctx)
	if err != nil || len(group.Items) != 1 || group.Items[0].ChannelID != other.ID {
		t.Fatal("same-name channel was hidden globally", group, err)
	}
	if _, _, ok, err := AccessPlanGroupForModel(&plan, "C", ctx); err != nil || ok {
		t.Fatal("outside member leaked into plan", err)
	}
}

func TestGroupAliasExactSpelling(t *testing.T) {
	ch := model.Channel{
		SelectedModels: []string{"one", "two"},
		ModelMapping:   map[string]string{"Name": "one", "name": "two", "nAme": "not-selected"},
	}
	for range 16 {
		if sm := channelServedModels(ch)["name"]; sm.request != "Name" || sm.upstream != "one" {
			t.Fatal("unstable canonical spelling", sm)
		}
		if got, ok := channelWireModel(ch, "name"); !ok || got != "two" {
			t.Fatal("exact spelling lost", got)
		}
		if _, ok := channelWireModel(ch, "nAme"); ok {
			t.Fatal("unselected exact hit borrowed another alias's authority")
		}
	}
}
