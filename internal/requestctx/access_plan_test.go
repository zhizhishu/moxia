package requestctx_test

import (
	"errors"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/requestctx"
	"github.com/zhizhishu/octopus/internal/server/middleware"
)

func TestAccessPlanResolutionCompatibility(t *testing.T) {
	if _, ok := requestctx.AccessPlanResolutionOf(nil); ok {
		t.Fatal("nil context has resolution")
	}
	c := &gin.Context{}
	if _, ok := requestctx.AccessPlanResolutionOf(c); ok {
		t.Fatal("empty context has resolution")
	}
	c.Set(requestctx.AccessPlanResolutionContextKey, "wrong type")
	if _, ok := requestctx.AccessPlanResolutionOf(c); ok {
		t.Fatal("wrong type accepted")
	}
	plan := &model.AccessPlan{ID: 42}
	resolution := middleware.AccessPlanResolution{APIKeyID: 1, OwnerID: 2, PlanID: 42, Plan: plan}
	c.Set(requestctx.AccessPlanResolutionContextKey, resolution)
	got, ok := requestctx.AccessPlanResolutionOf(c)
	legacy, legacyOK := middleware.AccessPlanResolutionOf(c)
	if !ok || !legacyOK || got != resolution || legacy != resolution || got.Plan != plan {
		t.Fatal("alias lost the shared result")
	}
	err := errors.New("denied")
	c.Set(requestctx.AccessPlanResolutionContextKey, requestctx.AccessPlanResolution{APIKeyID: 1, Err: err})
	legacy, ok = middleware.AccessPlanResolutionOf(c)
	if !ok || legacy.Err != err || legacy.Plan != nil {
		t.Fatal("resolution error not preserved")
	}
}
