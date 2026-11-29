package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/server/middleware"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

func TestTierBatchSubmitRejectsModelOutsidePlan(t *testing.T) {
	ctx := setupUserJWTExpireTestDB(t)
	gin.SetMode(gin.TestMode)
	user, err := op.UserVerify("admin", "password")
	if err != nil {
		t.Fatal(err)
	}
	plan := model.AccessPlan{Slug: "tier-batch-fixture-plan", DisplayName: "Fixture Plan", Enabled: true}
	if err := op.AccessPlanCreate(&plan, ctx); err != nil {
		t.Fatal(err)
	}
	if err := op.UserAccessPlanSet(user.ID, []int{plan.ID}, plan.ID, ctx); err != nil {
		t.Fatal(err)
	}
	key := model.APIKey{UserID: user.ID, Name: "tier batch fixture", APIKey: "sk-octopus-tier-batch-fixture", Enabled: true}
	if err := op.APIKeyCreate(&key, ctx); err != nil {
		t.Fatal(err)
	}
	if err := op.APIKeyAccessPlanSet(key.ID, []int{plan.ID}, plan.ID, ctx); err != nil {
		t.Fatal(err)
	}
	if err := op.SettingSetString(model.SettingKeyBatchImageEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(upstream.Close)
	const modelName = "gemini-tier-batch-fixture"
	channel := model.Channel{
		Name: "tier batch unassigned channel", Enabled: true, Type: outbound.OutboundTypeGemini,
		BaseUrls: []model.BaseUrl{{URL: upstream.URL}},
		Keys:     []model.ChannelKey{{Enabled: true, ChannelKey: "tier-batch-upstream-fixture"}},
		BatchImage: &model.ChannelBatchImage{
			Provider: model.BatchImageProviderGeminiAPI,
			Models:   []string{modelName},
		},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatal(err)
	}
	engine := gin.New()
	const path = "/v1/images/batches"
	engine.POST(path, middleware.APIKeyAuth(), HandleBatchImageSubmit)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"model":"gemini-tier-batch-fixture","items":[{"prompt":"fixture image"}]}`))
	req.Header.Set("Authorization", "Bearer "+key.APIKey)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	var jobs int64
	if err := db.GetDB().WithContext(ctx).Model(&model.BatchImageJob{}).Where("owner_token_id = ?", key.ID).Count(&jobs).Error; err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusNotFound || jobs != 0 || calls.Load() != 0 {
		t.Errorf("batch model absent from plan: HTTP %d, jobs=%d, calls=%d, want 404 and no job or upstream call",
			rec.Code, jobs, calls.Load())
	}
}
