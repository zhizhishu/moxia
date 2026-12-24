package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/intervention"
)

func TestManualPoolSnapshotAndDecisionUseFrozenPairs(t *testing.T) {
	ctx := setupInterventionTestDB(t)
	f := seedB2PlanFixture(t, ctx)
	// Simulate a legacy unbound key inheriting its owner's VIP master. Deliberately
	// do not refresh caches: changes made by a different process must take effect.
	if err := db.GetDB().Where("api_key_id = ?", f.key.ID).Delete(&model.APIKeyAccessPlan{}).Error; err != nil {
		t.Fatal(err)
	}
	origin := op.InterventionOrigin{
		APIKeyID: f.key.ID, UserID: f.key.UserID, PlanID: f.vip.ID, OwnerMaster: true,
		RequestModel: f.upstreamModel, RouteModel: f.upstreamModel,
		Pairs: []op.InterventionPair{
			{ChannelID: f.member.ID, ModelName: f.upstreamModel},
			{ChannelID: f.foreign.ID, ModelName: f.upstreamModel},
		},
	}
	id, err := intervention.Register(&intervention.Pending{RequestModel: f.upstreamModel, Origin: origin})
	if err != nil {
		t.Fatal(err)
	}
	defer intervention.Cancel(id)
	router := setupTestRouter()
	readList := func() []intervention.AllowedChannel {
		t.Helper()
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/intervention/list", nil))
		var response struct {
			Data []intervention.Snapshot `json:"data"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &response) != nil || len(response.Data) != 1 ||
			strings.Contains(w.Body.String(), f.member.Keys[0].ChannelKey) {
			t.Fatal("invalid intervention projection or secret material in projection")
		}
		return response.Data[0].AllowedChannels
	}
	if got := readList(); len(got) != 2 {
		t.Fatalf("initial pairs = %+v", got)
	}
	late := b2PlanChannel(t, ctx, "late-pool-member")
	origin.Pairs[0] = op.InterventionPair{ChannelID: late.ID, ModelName: f.upstreamModel}
	if err := db.GetDB().Model(&model.Channel{}).Where("id = ?", f.foreign.ID).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	if got := readList(); len(got) != 1 || got[0].ChannelID != f.member.ID || got[0].ModelName != f.upstreamModel ||
		len(got[0].Keys) != 1 || got[0].Keys[0].ID != f.member.Keys[0].ID {
		t.Fatalf("expected only original still-enabled pair, got %+v", got)
	}
	for _, body := range []map[string]any{
		{"channel_id": late.ID, "key_id": late.Keys[0].ID, "allowed_channels": []int{late.ID}},
		{"channel_id": f.foreign.ID, "key_id": f.foreign.Keys[0].ID},
		{"channel_id": f.member.ID, "key_id": late.Keys[0].ID},
		{"channel_id": f.member.ID, "key_id": f.member.Keys[0].ID, "model_name": "other-wire"},
	} {
		if w := postB2Retry(t, ctx, router, id, body); w.Code != http.StatusBadRequest {
			t.Fatalf("out-of-scope decision = %d", w.Code)
		}
	}
	if w := postB2Retry(t, ctx, router, id, map[string]any{"channel_id": f.member.ID, "key_id": f.member.Keys[0].ID}); w.Code != http.StatusOK {
		t.Fatalf("remaining member = %d: %s", w.Code, w.Body.String())
	}
	r, err := intervention.WaitOperator(ctx, id)
	if err != nil || r.ModelName != f.upstreamModel || !r.ModelFromPlan || r.KeyID != f.member.Keys[0].ID {
		t.Fatalf("server did not pin the valid upstream model/key: %+v %v", r, err)
	}
	origin.UserID++
	if got, err := op.InterventionCandidates(ctx, origin); err == nil || len(got) != 0 {
		t.Fatal("mismatched key owner received a candidate")
	}
}

// Both mutations preserve an enabled channel, an enabled channel key and even
// a matching target. Neither a new rule nor an emptied membership set can
// confer the authority of the original route.
func TestManualSnapshotRejectsScopeIdentityDrift(t *testing.T) {
	for _, change := range []string{"remove-final-member", "replace-rule", "replace-pool-fallback-rule", "bind-inferred-key"} {
		t.Run(change, func(t *testing.T) {
			ctx := setupInterventionTestDB(t)
			f := seedB2PlanFixture(t, ctx)
			explicit := change != "bind-inferred-key" && change != "replace-pool-fallback-rule"
			if !explicit {
				if err := db.GetDB().Where("api_key_id = ?", f.key.ID).Delete(&model.APIKeyAccessPlan{}).Error; err != nil {
					t.Fatal(err)
				}
			}
			routeModel := b2PlanModel
			if change == "replace-pool-fallback-rule" {
				// The same wire target is also valid through the channel's pool alias.
				if err := db.GetDB().Model(&model.Channel{}).Where("id = ?", f.member.ID).
					Update("model_mapping", `{"b2-plan-chat-model":"b2-plan-upstream-model"}`).Error; err != nil {
					t.Fatal(err)
				}
				if err := db.GetDB().Model(&model.AccessRouteTarget{}).Where("route_rule_id = ?", f.ruleID).Update("enabled", false).Error; err != nil {
					t.Fatal(err)
				}
			}
			o := op.InterventionOrigin{
				UserID: f.key.UserID, APIKeyID: f.key.ID, PlanID: f.vip.ID,
				Explicit: explicit, OwnerMaster: !explicit, HadMembers: true, UsedRule: change != "replace-pool-fallback-rule",
				RuleID: f.ruleID, RequestModel: b2PlanModel, RouteModel: routeModel,
				Pairs: []op.InterventionPair{{ChannelID: f.member.ID, ModelName: f.upstreamModel}},
			}
			id, err := intervention.Register(&intervention.Pending{RequestModel: b2PlanModel, Origin: o})
			if err != nil {
				t.Fatal(err)
			}
			defer intervention.Cancel(id)
			if s, ok := intervention.GetContext(ctx, id); !ok || len(s.AllowedChannels) != 1 {
				t.Fatalf("missing initial candidate: %+v", s)
			}
			switch change {
			case "remove-final-member":
				if err := op.AccessPlanMemberChannelsSet(f.vip.ID, nil, ctx); err != nil {
					t.Fatal(err)
				}
				var n int64
				if err := db.GetDB().Model(&model.AccessRouteTarget{}).Where("route_rule_id = ? AND enabled = ?", f.ruleID, true).Count(&n).Error; err != nil || n == 0 {
					t.Fatal("fixture must retain the target")
				}
			case "replace-rule", "replace-pool-fallback-rule":
				if err := op.AccessRouteRuleDelete(f.ruleID, ctx); err != nil {
					t.Fatal(err)
				}
				rule := model.AccessRouteRule{RouteProfileID: f.vip.RouteProfileID, RequestModel: b2PlanModel, FallbackMode: model.AccessRouteFallbackReturnGroup}
				if err := op.AccessRouteRuleCreate(&rule, ctx); err != nil || rule.ID == f.ruleID {
					t.Fatalf("fixture must replace the rule identity: %v", err)
				}
				if err := op.AccessRouteTargetCreate(&model.AccessRouteTarget{
					RouteRuleID: rule.ID, ChannelID: f.member.ID, UpstreamModel: f.upstreamModel, Enabled: true, Weight: 1,
				}, ctx); err != nil {
					t.Fatal(err)
				}
			case "bind-inferred-key":
				if err := db.GetDB().Create(&model.APIKeyAccessPlan{APIKeyID: f.key.ID, AccessPlanID: f.vip.ID, IsDefault: true}).Error; err != nil {
					t.Fatal(err)
				}
			}
			if s, ok := intervention.GetContext(ctx, id); !ok || len(s.AllowedChannels) != 0 {
				t.Fatalf("changed grant still presented: %+v", s)
			}
			want := http.StatusConflict
			if change == "remove-final-member" {
				want = http.StatusBadRequest
			}
			body := map[string]any{"channel_id": f.member.ID, "key_id": f.member.Keys[0].ID, "model_name": f.upstreamModel}
			if w := postB2Retry(t, ctx, setupTestRouter(), id, body); w.Code != want {
				t.Fatalf("decision status=%d want=%d", w.Code, want)
			}
		})
	}
}

func TestExplicitManualGrantSurvivesNewDefaultAndLegacyOwnerStatus(t *testing.T) {
	ctx := setupInterventionTestDB(t)
	f := seedB2PlanFixture(t, ctx)
	id := registerB2PlanPending(t, f)
	if err := op.UserAccessPlanSet(f.key.UserID, []int{f.vip.ID, f.svip.ID}, f.svip.ID, ctx); err != nil {
		t.Fatal(err)
	}
	if err := op.APIKeyAccessPlanSet(f.key.ID, []int{f.vip.ID, f.svip.ID}, f.svip.ID, ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.GetDB().Model(&model.User{}).Where("id = ?", f.key.UserID).UpdateColumn("status", "").Error; err != nil {
		t.Fatal(err)
	}
	w := postB2Retry(t, ctx, setupTestRouter(), id, map[string]any{"channel_id": f.member.ID, "key_id": f.member.Keys[0].ID})
	if w.Code != http.StatusOK {
		t.Fatalf("still-held original grant refused: %d %s", w.Code, w.Body.String())
	}
}
