package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/intervention"
)

func setupInterventionTestDB(t *testing.T) context.Context {
	t.Helper()
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "intervention_test.db"), false); err != nil {
		t.Fatalf("init db: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Fatalf("close db: %v", err)
		}
	})
	if err := op.InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	return context.Background()
}

func setupTestRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	grp := r.Group("/api/v1/intervention")
	{
		grp.GET("/list", listInterventions)
		grp.GET("/:id", getIntervention)
		grp.POST("/:id/retry", retryIntervention)
		grp.POST("/:id/abort", abortIntervention)
	}
	return r
}

func TestRetryInterventionValidation(t *testing.T) {
	ctx := setupInterventionTestDB(t)
	router := setupTestRouter()
	f := seedB2PlanFixture(t, ctx)

	ch := model.Channel{
		Model:   "gpt-4o-custom",
		Name:    "test-chan",
		Enabled: true,
		Keys: []model.ChannelKey{
			{Enabled: true, ChannelKey: "sk-valid-key"},
			{Enabled: false, ChannelKey: "sk-disabled-key"},
		},
	}
	if err := op.ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	rule := model.AccessRouteRule{RouteProfileID: f.vip.RouteProfileID, RequestModel: "gpt-4o", FallbackMode: model.AccessRouteFallbackNone}
	if err := op.AccessRouteRuleCreate(&rule, ctx); err != nil {
		t.Fatal(err)
	}
	if err := op.AccessRouteTargetCreate(&model.AccessRouteTarget{RouteRuleID: rule.ID, ChannelID: ch.ID, UpstreamModel: "gpt-4o-custom", Enabled: true, Weight: 1}, ctx); err != nil {
		t.Fatal(err)
	}
	validKeyID := ch.Keys[0].ID
	disabledKeyID := ch.Keys[1].ID
	disabledKey := ch.Keys[1]
	disabledKey.Enabled = false
	if err := op.ChannelKeyUpdate(disabledKey); err != nil {
		t.Fatalf("disable channel key: %v", err)
	}

	disabledCh := model.Channel{
		Name:    "disabled-chan",
		Enabled: false,
		Keys: []model.ChannelKey{
			{Enabled: true, ChannelKey: "sk-chan-disabled"},
		},
	}
	if err := op.ChannelCreate(&disabledCh, ctx); err != nil {
		t.Fatalf("create disabled channel: %v", err)
	}
	disabledChanKeyID := disabledCh.Keys[0].ID
	disabled := false
	if _, err := op.ChannelUpdate(&model.ChannelUpdateRequest{ID: disabledCh.ID, Enabled: &disabled}, ctx); err != nil {
		t.Fatalf("disable channel: %v", err)
	}

	tests := []struct {
		name       string
		body       map[string]any
		wantStatus int
		wantSubstr string
	}{
		{
			name:       "missing channel_id",
			body:       map[string]any{"key_id": validKeyID},
			wantStatus: http.StatusBadRequest,
			wantSubstr: "channel_id is required",
		},
		{
			name:       "missing key_id (0 forbidden)",
			body:       map[string]any{"channel_id": ch.ID, "key_id": 0},
			wantStatus: http.StatusBadRequest,
			wantSubstr: "key_id is required",
		},
		{
			name:       "channel not found",
			body:       map[string]any{"channel_id": 99999, "key_id": validKeyID},
			wantStatus: http.StatusBadRequest,
			wantSubstr: "outside the origin scope",
		},
		{
			name:       "channel disabled",
			body:       map[string]any{"channel_id": disabledCh.ID, "key_id": disabledChanKeyID},
			wantStatus: http.StatusBadRequest,
			wantSubstr: "outside the origin scope",
		},
		{
			name:       "key not in channel",
			body:       map[string]any{"channel_id": ch.ID, "key_id": 99999},
			wantStatus: http.StatusBadRequest,
			wantSubstr: "outside the origin scope",
		},
		{
			name:       "key disabled in channel",
			body:       map[string]any{"channel_id": ch.ID, "key_id": disabledKeyID},
			wantStatus: http.StatusBadRequest,
			wantSubstr: "outside the origin scope",
		},
		{
			name:       "valid channel and key",
			body:       map[string]any{"channel_id": ch.ID, "key_id": validKeyID, "model_name": "gpt-4o-custom"},
			wantStatus: http.StatusOK,
			wantSubstr: "success",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, err := intervention.Register(&intervention.Pending{RequestModel: "gpt-4o", Origin: op.InterventionOrigin{
				UserID: f.key.UserID, APIKeyID: f.key.ID, PlanID: f.vip.ID, Explicit: true, UsedRule: true, HadMembers: true, RuleID: rule.ID,
				RequestModel: "gpt-4o", RouteModel: "gpt-4o", Pairs: []op.InterventionPair{{ChannelID: ch.ID, ModelName: "gpt-4o-custom"}},
			}})
			if err != nil {
				t.Fatalf("failed to register intervention: %v", err)
			}
			defer intervention.Cancel(id)

			jsonBytes, _ := json.Marshal(tt.body)
			req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/intervention/"+id+"/retry", bytes.NewReader(jsonBytes))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			if w.Code != tt.wantStatus {
				t.Fatalf("expected status %d, got %d. body=%s", tt.wantStatus, w.Code, w.Body.String())
			}
			if !bytes.Contains(w.Body.Bytes(), []byte(tt.wantSubstr)) {
				t.Fatalf("expected body to contain %q, got %s", tt.wantSubstr, w.Body.String())
			}
		})
	}
}

// ---- A01/A02：人工救援不许越出原方案 ----

const b2PlanModel = "b2-plan-chat-model"

type b2PlanFixture struct {
	key           model.APIKey
	vip           model.AccessPlan
	svip          model.AccessPlan
	member        model.Channel
	foreign       model.Channel
	ruleID        int
	upstreamModel string
}

// seedB2PlanFixture 建一套「Key 显式持有 VIP」的现场：VIP 的这条模型规则只指向 member，
// foreign 只是全站另一个 enabled 渠道（档外）。member 与 foreign 都真的 enabled，
// 所以「档外被拒」不是因为它不可用，而是因为不在方案里。
func seedB2PlanFixture(t *testing.T, ctx context.Context) b2PlanFixture {
	t.Helper()
	user, err := op.UserCreate(model.UserCreateRequest{
		Username: "b2-plan-admin",
		Password: "b2-test-password-123",
		Role:     model.UserRoleAdmin,
		Status:   model.UserStatusActive,
	}, ctx)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	key := &model.APIKey{UserID: user.ID, Name: "b2-plan-key", APIKey: "sk-moxia-b2-plan-key", Enabled: true}
	if err := op.APIKeyCreate(key, ctx); err != nil {
		t.Fatalf("create api key: %v", err)
	}
	vip, svip := b2PlanPair(t, ctx)
	if err := op.UserAccessPlanSet(user.ID, []int{vip.ID}, vip.ID, ctx); err != nil {
		t.Fatalf("grant user vip: %v", err)
	}
	if err := op.APIKeyAccessPlanSet(key.ID, []int{vip.ID}, vip.ID, ctx); err != nil {
		t.Fatalf("bind key vip: %v", err)
	}

	member := b2PlanChannel(t, ctx, "b2-plan-member")
	foreign := b2PlanChannel(t, ctx, "b2-plan-foreign")
	rule := model.AccessRouteRule{
		RouteProfileID: vip.RouteProfileID,
		RequestModel:   b2PlanModel,
		FallbackMode:   model.AccessRouteFallbackReturnGroup,
	}
	if err := op.AccessRouteRuleCreate(&rule, ctx); err != nil {
		t.Fatalf("create route rule: %v", err)
	}
	const upstreamModel = "b2-plan-upstream-model"
	if err := op.AccessRouteTargetCreate(&model.AccessRouteTarget{
		RouteRuleID:   rule.ID,
		ChannelID:     member.ID,
		UpstreamModel: upstreamModel,
		Priority:      1,
		Weight:        1,
		Enabled:       true,
	}, ctx); err != nil {
		t.Fatalf("create route target: %v", err)
	}
	return b2PlanFixture{ruleID: rule.ID, key: *key, vip: vip, svip: svip, member: member, foreign: foreign, upstreamModel: upstreamModel}
}

func b2PlanPair(t *testing.T, ctx context.Context) (model.AccessPlan, model.AccessPlan) {
	t.Helper()
	plans, err := op.AccessPlanList(ctx)
	if err != nil {
		t.Fatalf("list access plans: %v", err)
	}
	var vip, svip model.AccessPlan
	for _, plan := range plans {
		switch plan.Slug {
		case "vip":
			vip = plan
		case "svip":
			svip = plan
		}
	}
	if vip.ID == 0 || svip.ID == 0 {
		t.Fatal("fixture requires seeded vip/svip plans")
	}
	return vip, svip
}

func b2PlanChannel(t *testing.T, ctx context.Context, name string) model.Channel {
	t.Helper()
	channel := model.Channel{
		Name:     name,
		Enabled:  true,
		Model:    "b2-plan-upstream-model",
		Priority: 1,
		BaseUrls: []model.BaseUrl{{URL: "https://upstream.example/v1"}},
		Keys:     []model.ChannelKey{{Enabled: true, ChannelKey: "sk-" + name}},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel %s: %v", name, err)
	}
	return channel
}

func registerB2PlanPending(t *testing.T, f b2PlanFixture) string {
	t.Helper()
	id, err := intervention.Register(&intervention.Pending{
		RequestModel: b2PlanModel,
		Endpoint:     "chat",
		Origin: op.InterventionOrigin{UserID: f.key.UserID, APIKeyID: f.key.ID, PlanID: f.vip.ID, Explicit: true, UsedRule: true, HadMembers: true, RuleID: f.ruleID,
			RequestModel: b2PlanModel, RouteModel: b2PlanModel, Pairs: []op.InterventionPair{{ChannelID: f.member.ID, ModelName: f.upstreamModel}},
		},
	})
	if err != nil {
		t.Fatalf("register pending: %v", err)
	}
	t.Cleanup(func() { intervention.Cancel(id) })
	return id
}

func postB2Retry(t *testing.T, ctx context.Context, router *gin.Engine, id string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	jsonBytes, _ := json.Marshal(body)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/intervention/"+id+"/retry", bytes.NewReader(jsonBytes))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

// TestRetryInterventionRejectsChannelOutsidePlan 钉 A01 的决议时闸门：档外 enabled 渠道、
// 以及把模型名自填成档外模型，都必须 400，且这一次拒绝不消费掉排队中的救援。
func TestRetryInterventionRejectsChannelOutsidePlan(t *testing.T) {
	ctx := setupInterventionTestDB(t)
	f := seedB2PlanFixture(t, ctx)
	router := setupTestRouter()
	id := registerB2PlanPending(t, f)

	foreign := postB2Retry(t, ctx, router, id, map[string]any{
		"channel_id": f.foreign.ID, "key_id": f.foreign.Keys[0].ID,
	})
	if foreign.Code != http.StatusBadRequest || !strings.Contains(foreign.Body.String(), "outside the origin scope") {
		t.Fatalf("out-of-plan channel must be rejected, got %d %s", foreign.Code, foreign.Body.String())
	}
	freeModel := postB2Retry(t, ctx, router, id, map[string]any{
		"channel_id": f.member.ID, "key_id": f.member.Keys[0].ID, "model_name": "b2-foreign-model",
	})
	if freeModel.Code != http.StatusBadRequest || !strings.Contains(freeModel.Body.String(), "outside the origin scope") {
		t.Fatalf("free-form model must be rejected, got %d %s", freeModel.Code, freeModel.Body.String())
	}

	// 两次拒绝都没有消费掉救援：档内渠道 + Key 仍然可以决议成功。
	ok := postB2Retry(t, ctx, router, id, map[string]any{
		"channel_id": f.member.ID, "key_id": f.member.Keys[0].ID,
	})
	if ok.Code != http.StatusOK {
		t.Fatalf("in-plan channel must be accepted, got %d %s", ok.Code, ok.Body.String())
	}
	resolution, err := intervention.WaitOperator(ctx, id)
	if err != nil {
		t.Fatalf("read queued resolution: %v", err)
	}
	if resolution.Action != intervention.ActionRetryChannel || resolution.ChannelID != f.member.ID {
		t.Fatalf("queued resolution = %+v, want the in-plan channel", resolution)
	}
	// 模型名被固定成档内目标（不接受前端自由填写）。
	if resolution.ModelName != f.upstreamModel || !resolution.ModelFromPlan {
		t.Fatalf("plan-scoped resolution must pin the plan target model, got %+v", resolution)
	}
}

// TestRetryInterventionStopsWhenOriginPlanRevoked 钉 A02：撤权后人工救援不是放宽，
// 而是 409 + 把排队决议写成 abort（relay 侧随后用统一错误收尾）。
func TestRetryInterventionStopsWhenOriginPlanRevoked(t *testing.T) {
	ctx := setupInterventionTestDB(t)
	f := seedB2PlanFixture(t, ctx)
	router := setupTestRouter()
	id := registerB2PlanPending(t, f)

	// 撤权：把主人从 VIP 降到 SVIP（Key 的显式绑定还在 VIP，但主人已不再被授予它）。
	if err := op.UserAccessPlanSet(f.key.UserID, []int{f.svip.ID}, f.svip.ID, ctx); err != nil {
		t.Fatalf("revoke origin plan: %v", err)
	}
	revoked := postB2Retry(t, ctx, router, id, map[string]any{
		"channel_id": f.member.ID, "key_id": f.member.Keys[0].ID,
	})
	if revoked.Code != http.StatusConflict || !strings.Contains(revoked.Body.String(), "revoked") {
		t.Fatalf("revoked plan must be a 409 conflict, got %d %s", revoked.Code, revoked.Body.String())
	}
	resolution, err := intervention.WaitOperator(ctx, id)
	if err != nil {
		t.Fatalf("read queued resolution: %v", err)
	}
	if resolution.Action != intervention.ActionAbort {
		t.Fatalf("revocation must terminate the rescue, got action %q", resolution.Action)
	}
}
