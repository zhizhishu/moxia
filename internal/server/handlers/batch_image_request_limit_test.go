package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/octopus/internal/batchimage"
	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/server/middleware"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

// 报告 H3 合并条件 3/6：批量图片提交的桶与方案头口径。
//
// batchimage 包按**全局**渠道选渠（op.ChannelList → SelectChannel），既不读方案头也不按
// 方案过滤渠道，所以这一族（含提交）明确定义为「无方案」口径：固定落无方案桶，
// 方案级上限不覆盖它。这条用例钉三件事：
//   - 无方案桶满 → 429，且 handler 一次都没跑（没有建任务、没有预扣）；
//   - 方案头不能把它挪进方案桶（那正是报告 H3 说的「限速算的方案不是端点用的方案」）；
//   - 放行的请求照常建任务（证明拒绝确实发生在建单之前，不是别的原因导致的空跑）。

type countingBatchImageService struct {
	submitCalls int
}

func (s *countingBatchImageService) Submit(ctx context.Context, input batchimage.SubmitInput) (*model.BatchImageJob, error) {
	s.submitCalls++
	return &model.BatchImageJob{
		BatchID:      "imgbatch_request_limit_test",
		Status:       model.BatchImageJobStatusQueued,
		RequestModel: input.Model,
		ItemCount:    len(input.Items),
		CreatedAt:    time.Now().Unix(),
		ExpiresAt:    time.Now().Add(time.Hour).Unix(),
	}, nil
}

func (s *countingBatchImageService) Settle(ctx context.Context, job *model.BatchImageJob) (bool, error) {
	return false, nil
}

func setupBatchImageLimitDB(t *testing.T) context.Context {
	t.Helper()
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "batch_image_limit.db"), false); err != nil {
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

// TestBatchImageSubmitUsesTheNoPlanBucket 见文件头。
func TestBatchImageSubmitUsesTheNoPlanBucket(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupBatchImageLimitDB(t)
	middleware.ResetRequestLimits()
	t.Cleanup(middleware.ResetRequestLimits)

	user, err := op.UserCreate(model.UserCreateRequest{
		Username: "batch-image-limit-admin",
		Password: "password",
		Role:     model.UserRoleAdmin,
		Status:   model.UserStatusActive,
	}, ctx)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	key := model.APIKey{UserID: user.ID, Name: "batch-image-limit", APIKey: "sk-octopus-batch-image-limit", Enabled: true}
	if err := op.APIKeyCreate(&key, ctx); err != nil {
		t.Fatalf("create api key: %v", err)
	}

	// 无方案桶（全站默认）1 个名额；方案桶 5 个。
	raw, err := json.Marshal(model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 1})
	if err != nil {
		t.Fatalf("marshal request limit: %v", err)
	}
	if err := op.SettingSetString(model.SettingKeyUserRequestLimit, string(raw)); err != nil {
		t.Fatalf("set request limit: %v", err)
	}
	plan := model.AccessPlan{Slug: "batch-limit-plan", DisplayName: "Batch", Enabled: true, IsDefault: true, RequestLimitRequests: 5}
	if err := op.AccessPlanCreate(&plan, ctx); err != nil {
		t.Fatalf("create plan: %v", err)
	}
	if err := op.UserAccessPlanSet(user.ID, []int{plan.ID}, plan.ID, ctx); err != nil {
		t.Fatalf("bind plan to user: %v", err)
	}
	if err := op.APIKeyAccessPlanSet(key.ID, []int{plan.ID}, plan.ID, ctx); err != nil {
		t.Fatalf("bind plan to key: %v", err)
	}
	// 档内模型边界：这把 Key 显式持有这一档，空方案头提交走的就是这一档，所以夹具必须把 batch 模型
	// 显式勾进档内（一条渠道 + 一条该档的路由），否则请求在选档那一步就按「档内没有这个模型」404，
	// 根本走不到限速桶。与 internal/relay/request_limit_endpoint_buckets_test.go 的
	// bindPlanRouteChannel 同一口径：只补夹具，断言一个都不改。
	//
	// 渠道指向本机假地址，且下面的 batch 服务已经换成桩：这条夹具只用于「这个模型在这一档里」，
	// 一次出站都不会发生。
	scopeChannel := model.Channel{
		Name:     "batch-image-limit-model",
		Enabled:  true,
		Type:     outbound.OutboundTypeOpenAIChat,
		Model:    "batch-model",
		BaseUrls: []model.BaseUrl{{URL: "http://127.0.0.1:1/v1"}},
		Keys:     []model.ChannelKey{{Enabled: true, ChannelKey: "sk-batch-image-limit-fixture"}},
	}
	if err := op.ChannelCreate(&scopeChannel, ctx); err != nil {
		t.Fatalf("create plan scope channel: %v", err)
	}
	if _, err := op.AccessPlanUpdateRouteTargets(plan.ID, []model.AccessRouteTarget{{
		AccessPlanID:  plan.ID,
		RequestModel:  "batch-model",
		ChannelID:     scopeChannel.ID,
		UpstreamModel: "batch-model",
		Priority:      1,
		Weight:        1,
		Enabled:       true,
	}}, ctx); err != nil {
		t.Fatalf("bind batch model into plan: %v", err)
	}

	service := &countingBatchImageService{}
	previous := batchImageService
	batchImageService = service
	t.Cleanup(func() { batchImageService = previous })

	router := gin.New()
	group := router.Group("/v1")
	group.Use(middleware.APIKeyAuth())
	group.POST("/images/batches", HandleBatchImageSubmit)

	submit := func(planHeader string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/images/batches",
			strings.NewReader(`{"model":"batch-model","items":[{"custom_id":"a","prompt":"a cat"}]}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key.APIKey)
		if planHeader != "" {
			req.Header.Set("X-Octopus-Plan", planHeader)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// 第一发：放行并真的走到 Submit（建单）。
	if rec := submit(""); rec.Code != http.StatusAccepted {
		t.Fatalf("the first batch submit must be accepted, got %d: %s", rec.Code, rec.Body.String())
	}
	if service.submitCalls != 1 {
		t.Fatalf("submit calls = %d, want 1", service.submitCalls)
	}

	// 第二发：无方案桶已满 → 429，handler 不再跑（没有第二个任务、没有第二次预扣）。
	rec := submit("")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("the second batch submit must be limited by the no-plan bucket, got %d: %s", rec.Code, rec.Body.String())
	}
	if service.submitCalls != 1 {
		t.Fatalf("a limited batch submit must never reach Submit (it would create a job), calls = %d", service.submitCalls)
	}
	if !strings.Contains(rec.Body.String(), "no plan") {
		t.Fatalf("the 429 must name the no-plan bucket, got %s", rec.Body.String())
	}

	// 第三发：带合法方案头也一样 —— 批量提交没有方案语义，方案头不能给它换一条满额窗口。
	rec = submit(plan.Slug)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("a plan header must not move a batch submit out of the no-plan bucket, got %d: %s", rec.Code, rec.Body.String())
	}
	if service.submitCalls != 1 {
		t.Fatalf("submit calls = %d, want 1 (the plan header bought no quota here)", service.submitCalls)
	}
}
