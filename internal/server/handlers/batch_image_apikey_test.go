package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/batchimage"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/middleware"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// A real queued job, never started: neither submit nor cancel calls upstream.
func TestBatchImageKeyAtCapAllowsReplayReadAndCancel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupBatchImageLimitDB(t)
	middleware.ResetRequestLimits()
	t.Cleanup(middleware.ResetRequestLimits)
	owner := seedTrack4HandlerUser(t, ctx, "batch-key-cap")
	key := model.APIKey{UserID: owner.ID, Name: "batch-cap", APIKey: "sk-moxia-batch-cap-fixture", Enabled: true, MaxCost: 2}
	if err := op.APIKeyCreate(&key, ctx); err != nil {
		t.Fatal(err)
	}
	models := []string{"batch-cap-model"}
	seedTrack4HandlerChannel(t, ctx, "batch-cap", outbound.OutboundTypeGemini, models, models)
	previous := batchImageService
	batchImageService = &batchimage.Service{Settings: func(context.Context) batchimage.Settings {
		return batchimage.Settings{Enabled: true, UnitPrice: 2, MaxConcurrentJobsPerOwner: 4}
	}}
	t.Cleanup(func() { batchImageService = previous })
	router := gin.New()
	group := router.Group("/v1", middleware.APIKeyAuth())
	group.POST("/images/batches", HandleBatchImageSubmit)
	group.GET("/images/batches/:id", HandleBatchImageGet)
	group.POST("/images/batches/:id/cancel", HandleBatchImageCancel)
	group.POST("/images/generations", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	submit := func(idem string, want int) string {
		t.Helper()
		body := `{"model":"batch-cap-model","items":[{"custom_id":"a","prompt":"a test image"}]}`
		req := httptest.NewRequest(http.MethodPost, "/v1/images/batches", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+key.APIKey)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", idem)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("submit %q: %d %s", idem, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	submit("first", http.StatusAccepted)
	job, err := op.BatchImageGetByIdempotencyKey(ctx, owner.ID, key.ID, "first")
	if err != nil || job == nil || op.APIKeyInflight(key.ID) != 2 {
		t.Fatalf("queued hold: %v, %v", op.APIKeyInflight(key.ID), err)
	}
	if !strings.Contains(submit("first", http.StatusAccepted), job.BatchID) {
		t.Fatal("idempotent replay changed identity")
	}
	if !strings.Contains(submit("second", http.StatusPaymentRequired), "api_key_max_cost") {
		t.Fatal("missing MaxCost error code")
	}
	if rec := track4Call(t, router, http.MethodPost, "/v1/images/generations", key.APIKey, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("ordinary image relay escaped the cap: %d", rec.Code)
	}
	path := "/v1/images/batches/" + job.BatchID
	if rec := track4Call(t, router, http.MethodGet, path, key.APIKey, nil); rec.Code != http.StatusOK {
		t.Fatalf("read at cap: %d", rec.Code)
	}
	if rec := track4Call(t, router, http.MethodPost, path+"/cancel", key.APIKey, nil); rec.Code != http.StatusOK {
		t.Fatalf("cancel at cap: %d", rec.Code)
	}
	if op.APIKeyInflight(key.ID) != 0 || op.APIKeySpent(key.ID) != 0 {
		t.Fatal("cancelled queue still consumes Key budget")
	}
	if rec := track4Call(t, router, http.MethodPost, "/v1/images/generations", key.APIKey, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("ordinary relay did not regain released budget: %d", rec.Code)
	}
}
