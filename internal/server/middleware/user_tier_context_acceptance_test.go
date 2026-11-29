package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
)

func TestTierOneResolutionForRoutesAndLimits(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	user := createMiddlewareAuthUser(t, ctx)
	plan := model.AccessPlan{Slug: "tier-authorized-fixture", DisplayName: "Fixture Tier", Enabled: true}
	if err := op.AccessPlanCreate(&plan, ctx); err != nil {
		t.Fatal(err)
	}
	if err := op.UserAccessPlanSet(user.ID, []int{plan.ID}, plan.ID, ctx); err != nil {
		t.Fatal(err)
	}
	key := createMiddlewareAuthAPIKey(t, ctx, user, "tier-context-fixture", "sk-octopus-tier-context-fixture", nil)
	bindRequestLimitPlan(t, ctx, user, []model.APIKey{key}, []int{plan.ID}, plan.ID)
	const path = "/v1/chat/completions"
	for _, mode := range []struct {
		name    string
		enabled bool
	}{{"CountingDisabled", false}, {"CountingEnabled", true}} {
		t.Run(mode.name, func(t *testing.T) {
			ResetRequestLimits()
			t.Cleanup(ResetRequestLimits)
			setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: mode.enabled, WindowMinutes: 1, MaxRequests: 1})
			router := gin.New()
			router.POST(path, APIKeyAuth(), func(c *gin.Context) {
				resolution, present := AccessPlanResolutionOf(c)
				if !present || resolution.Err != nil || resolution.APIKeyID != key.ID || resolution.Plan == nil || resolution.Plan.ID != plan.ID {
					t.Errorf("authorized plan snapshot missing or inconsistent: found=%v key=%d plan=%v err=%v",
						present, resolution.APIKeyID, resolution.Plan, resolution.Err)
				}
				admission, counted := RequestLimitAdmissionOf(c)
				if counted != mode.enabled {
					t.Errorf("request counted=%v, want %v", counted, mode.enabled)
				}
				if counted && (admission.UserID != user.ID || admission.PlanID != plan.ID) {
					t.Errorf("request counted against (%d, %d), want (%d, %d)", admission.UserID, admission.PlanID, user.ID, plan.ID)
				}
				c.Status(http.StatusNoContent)
			})
			req := httptest.NewRequest(http.MethodPost, path, nil)
			req.Header.Set("Authorization", "Bearer "+key.APIKey)
			req.Header.Set("X-Octopus-Plan", plan.Slug)
			req.Header.Set("X-Octopus-Group", "unknown-legacy-group")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != http.StatusNoContent {
				t.Fatalf("authorized fixture returned %d want 204: %s", rec.Code, rec.Body)
			}
		})
	}
}
