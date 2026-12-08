package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/batchimage"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/requestctx"
	"github.com/zhizhishu/moxia/internal/server/middleware"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// D-IMG-P1-1 的 handler 侧：方案上下文必须**读得出来、并 fail closed**。
//
// 两件事一起守：
//  1. /v1/images/batches/models 与提交用同一份方案上下文，档外渠道承接的模型不许出现；
//  2. 受限 Key（自己有方案绑定 / 点名了方案 / 鉴权出口有解析结果）拿不到档时一律 403，
//     绝不因为 heldRequestAccessPlan 回 nil 就把请求放回全站选渠——那是"带一个瞎编的
//     X-Moxia-Plan 就能借别的方案渠道出图"的真实绕过。

const (
	track4HandlerModelA = "track4-handler-model-a"
	track4HandlerModelB = "track4-handler-model-b"
)

type track4ModelsResponse struct {
	Object string `json:"object"`
	Data   []struct {
		ID        string   `json:"id"`
		Object    string   `json:"object"`
		Providers []string `json:"providers"`
	} `json:"data"`
}

// setupBatchImageTrack4DB 起内存库并把 op 层缓存刷一遍（方案 / 渠道 / Key 都靠它）。
func setupBatchImageTrack4DB(t *testing.T) context.Context {
	t.Helper()
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "batch_image_track4.db"), false); err != nil {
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
	if err := op.SettingSetString(model.SettingKeyBatchImageEnabled, "true"); err != nil {
		t.Fatalf("enable batch image: %v", err)
	}
	return context.Background()
}

// seedTrack4HandlerUser 建一个普通用户（余额够过鉴权闸门）。
func seedTrack4HandlerUser(t *testing.T, ctx context.Context, name string) *model.User {
	t.Helper()
	user, err := op.UserCreate(model.UserCreateRequest{
		Username: name,
		Password: "test-password-123",
		Role:     model.UserRoleUser,
		Status:   model.UserStatusActive,
		Balance:  100,
	}, ctx)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	return &user
}

// seedTrack4HandlerPlan 建一个启用中的方案并授权给用户，返回缓存快照。
func seedTrack4HandlerPlan(t *testing.T, ctx context.Context, slug string, userID int) *model.AccessPlan {
	t.Helper()
	plan := model.AccessPlan{Slug: slug, DisplayName: slug, Enabled: true}
	if err := op.AccessPlanCreate(&plan, ctx); err != nil {
		t.Fatalf("create plan %s: %v", slug, err)
	}
	if err := op.UserAccessPlanSet(userID, []int{plan.ID}, plan.ID, ctx); err != nil {
		t.Fatalf("grant plan to user: %v", err)
	}
	plans, err := op.AccessPlanList(ctx)
	if err != nil {
		t.Fatalf("list plans: %v", err)
	}
	for index := range plans {
		if plans[index].ID == plan.ID {
			found := plans[index]
			return &found
		}
	}
	t.Fatalf("plan %d is not in the cache", plan.ID)
	return nil
}

// seedTrack4HandlerChannel 建一个渠道；batchModels 为空表示这条渠道**不**承接批处理。
func seedTrack4HandlerChannel(t *testing.T, ctx context.Context, name string, channelType outbound.OutboundType, selectedModels, batchModels []string) *model.Channel {
	t.Helper()
	channel := &model.Channel{
		Name:           name,
		Type:           channelType,
		Enabled:        true,
		SelectedModels: append([]string(nil), selectedModels...),
		BaseUrls:       []model.BaseUrl{{URL: "https://" + name + ".track4.invalid"}},
		Keys:           []model.ChannelKey{{Enabled: true, ChannelKey: "sk-" + name}},
	}
	if len(batchModels) > 0 {
		channel.BatchImage = &model.ChannelBatchImage{
			Provider: model.BatchImageProviderGeminiAPI,
			Models:   append([]string(nil), batchModels...),
		}
	}
	if err := op.ChannelCreate(channel, ctx); err != nil {
		t.Fatalf("create channel %s: %v", name, err)
	}
	// 渠道缓存是进程级的：不收拾就会漏到本包后续用例里（它们各自起库，但不会重刷缓存）。
	t.Cleanup(func() { _ = op.ChannelDel(channel.ID, context.Background()) })
	return channel
}

// seedTrack4HandlerKey 建一把 Key；planID > 0 时把它显式绑到那个方案上。
func seedTrack4HandlerKey(t *testing.T, ctx context.Context, userID, planID int, name string) model.APIKey {
	t.Helper()
	key := model.APIKey{UserID: userID, Name: name, APIKey: "sk-moxia-" + name, Enabled: true}
	if err := op.APIKeyCreate(&key, ctx); err != nil {
		t.Fatalf("create api key %s: %v", name, err)
	}
	if planID > 0 {
		if err := op.APIKeyAccessPlanSet(key.ID, []int{planID}, planID, ctx); err != nil {
			t.Fatalf("bind plan %d to key %s: %v", planID, name, err)
		}
	}
	return key
}

// bindTrack4HandlerRoutes 整表保存这个方案的路由目标，返回刷新后的方案快照。
//
// 必须一次传全：AccessPlanUpdateRouteTargets 是**整表替换**，分两次调会把前一次的规则删掉。
func bindTrack4HandlerRoutes(t *testing.T, ctx context.Context, planID int, targets []model.AccessRouteTarget) *model.AccessPlan {
	t.Helper()
	for index := range targets {
		targets[index].AccessPlanID = planID
		targets[index].Priority = 1
		targets[index].Weight = 1
		targets[index].Enabled = true
	}
	plan, err := op.AccessPlanUpdateRouteTargets(planID, targets, ctx)
	if err != nil {
		t.Fatalf("bind route targets into plan %d: %v", planID, err)
	}
	return &plan
}

// track4ModelsRouter 只挂 /images/batches/models 的真实路由（含 APIKeyAuth）。
func track4ModelsRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	group := router.Group("/v1")
	group.Use(middleware.APIKeyAuth())
	group.GET("/images/batches/models", HandleBatchImageModels)
	group.POST("/images/batches", HandleBatchImageSubmit)
	return router
}

// track4Call 打一次请求，返回状态码与响应体。
func track4Call(t *testing.T, router *gin.Engine, method, path, apiKey string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, path, nil)
	request.Header.Set("Authorization", "Bearer "+apiKey)
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

// listedTrack4Models 请求 /v1/images/batches/models 并返回列表里的模型 id。
func listedTrack4Models(t *testing.T, recorder *httptest.ResponseRecorder) []string {
	t.Helper()
	if recorder.Code != http.StatusOK {
		t.Fatalf("models endpoint returned %d: %s", recorder.Code, recorder.Body.String())
	}
	var body track4ModelsResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode models response: %v (%s)", err, recorder.Body.String())
	}
	ids := make([]string, 0, len(body.Data))
	for _, entry := range body.Data {
		ids = append(ids, entry.ID)
	}
	return ids
}

// track4GinContext 造一个只带请求与头的 gin 上下文（直接调 handler 内的小函数用）。
func track4GinContext(t *testing.T, method, target string, headers map[string]string) *gin.Context {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	request := httptest.NewRequest(method, target, nil)
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	c.Request = request
	return c
}

// 两个方案、两把各绑一个方案的 Key：列表里只许看到自己那条渠道承接的模型。
func TestBatchImageModelsFollowTheCallerPlan(t *testing.T) {
	ctx := setupBatchImageTrack4DB(t)
	user := seedTrack4HandlerUser(t, ctx, "track4-models-user")
	planA := seedTrack4HandlerPlan(t, ctx, "track4-plan-a", user.ID)
	planB := seedTrack4HandlerPlan(t, ctx, "track4-plan-b", user.ID)
	if err := op.UserAccessPlanSet(user.ID, []int{planA.ID, planB.ID}, planA.ID, ctx); err != nil {
		t.Fatalf("grant both plans to user: %v", err)
	}
	keyA := seedTrack4HandlerKey(t, ctx, user.ID, planA.ID, "track4-plan-a-key")
	keyB := seedTrack4HandlerKey(t, ctx, user.ID, planB.ID, "track4-plan-b-key")

	channelA := seedTrack4HandlerChannel(t, ctx, "track4-handler-channel-a", outbound.OutboundTypeGemini,
		[]string{track4HandlerModelA}, []string{track4HandlerModelA})
	channelB := seedTrack4HandlerChannel(t, ctx, "track4-handler-channel-b", outbound.OutboundTypeGemini,
		[]string{track4HandlerModelB}, []string{track4HandlerModelB})
	// 普通渠道：不承接批处理，但可以作为方案对"另一个模型"的合法目标——它的存在让两个档对
	// 两个模型都有规则，从而都进入"目标渠道集合是授权真值"这一档。
	plain := seedTrack4HandlerChannel(t, ctx, "track4-handler-plain", outbound.OutboundTypeOpenAIChat,
		[]string{track4HandlerModelA, track4HandlerModelB}, nil)
	bindTrack4HandlerRoutes(t, ctx, planA.ID, []model.AccessRouteTarget{
		{RequestModel: track4HandlerModelA, ChannelID: channelA.ID, UpstreamModel: track4HandlerModelA},
		{RequestModel: track4HandlerModelB, ChannelID: plain.ID, UpstreamModel: track4HandlerModelB},
	})
	bindTrack4HandlerRoutes(t, ctx, planB.ID, []model.AccessRouteTarget{
		{RequestModel: track4HandlerModelA, ChannelID: plain.ID, UpstreamModel: track4HandlerModelA},
		{RequestModel: track4HandlerModelB, ChannelID: channelB.ID, UpstreamModel: track4HandlerModelB},
	})

	router := track4ModelsRouter()
	gotA := listedTrack4Models(t, track4Call(t, router, http.MethodGet, "/v1/images/batches/models", keyA.APIKey, nil))
	if len(gotA) != 1 || gotA[0] != track4HandlerModelA {
		t.Fatalf("models for plan A = %v, want only [%s]", gotA, track4HandlerModelA)
	}
	gotB := listedTrack4Models(t, track4Call(t, router, http.MethodGet, "/v1/images/batches/models", keyB.APIKey, nil))
	if len(gotB) != 1 || gotB[0] != track4HandlerModelB {
		t.Fatalf("models for plan B = %v, want only [%s]", gotB, track4HandlerModelB)
	}
}

// 受限 Key 带一个不存在的 X-Moxia-Plan：必须 403 fail closed，不许回落到全站选渠。
func TestBatchImageRejectsBogusPlanHeaderOnBoundKey(t *testing.T) {
	ctx := setupBatchImageTrack4DB(t)
	user := seedTrack4HandlerUser(t, ctx, "track4-bogus-user")
	plan := seedTrack4HandlerPlan(t, ctx, "track4-bogus-plan", user.ID)
	key := seedTrack4HandlerKey(t, ctx, user.ID, plan.ID, "track4-bogus-key")
	channel := seedTrack4HandlerChannel(t, ctx, "track4-bogus-channel", outbound.OutboundTypeGemini,
		[]string{track4HandlerModelA}, []string{track4HandlerModelA})
	bindTrack4HandlerRoutes(t, ctx, plan.ID, []model.AccessRouteTarget{
		{RequestModel: track4HandlerModelA, ChannelID: channel.ID, UpstreamModel: track4HandlerModelA},
	})

	headers := map[string]string{"X-Moxia-Plan": "no-such-plan"}
	// 小函数层：上下文直接判定为「方案语义里但拿不到档」。
	c := track4GinContext(t, http.MethodGet, "/v1/images/batches/models", headers)
	if _, err := batchImagePlanContext(c, key.ID); !errors.Is(err, batchimage.ErrPlanUnavailable) {
		t.Fatalf("plan context error = %v, want ErrPlanUnavailable", err)
	}

	router := track4ModelsRouter()
	recorder := track4Call(t, router, http.MethodGet, "/v1/images/batches/models", key.APIKey, headers)
	if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), "access_plan_unavailable") {
		t.Fatalf("models with a bogus plan header: %d %s, want 403 access_plan_unavailable",
			recorder.Code, recorder.Body.String())
	}

	// 提交路径同样在建任务之前拒绝（方案头解析失败 != 无方案）。
	submit := httptest.NewRequest(http.MethodPost, "/v1/images/batches",
		strings.NewReader(`{"model":"`+track4HandlerModelA+`","items":[{"prompt":"fixture image"}]}`))
	submit.Header.Set("Authorization", "Bearer "+key.APIKey)
	submit.Header.Set("Content-Type", "application/json")
	submit.Header.Set("X-Moxia-Plan", "no-such-plan")
	submitRecorder := httptest.NewRecorder()
	router.ServeHTTP(submitRecorder, submit)
	if submitRecorder.Code != http.StatusForbidden || !strings.Contains(submitRecorder.Body.String(), "access_plan_unavailable") {
		t.Fatalf("submit with a bogus plan header: %d %s, want 403 access_plan_unavailable",
			submitRecorder.Code, submitRecorder.Body.String())
	}
	var jobs int64
	if err := db.GetDB().WithContext(ctx).Model(&model.BatchImageJob{}).Count(&jobs).Error; err != nil {
		t.Fatalf("count jobs: %v", err)
	}
	if jobs != 0 {
		t.Fatalf("a fail-closed submit created %d jobs, want 0", jobs)
	}
}

// 鉴权出口的方案解析结果（方案过滤上下文）优先，且解析失败一样 fail closed。
func TestBatchImagePlanContextUsesFilterResolution(t *testing.T) {
	ctx := setupBatchImageTrack4DB(t)
	user := seedTrack4HandlerUser(t, ctx, "track4-filter-user")
	plan := seedTrack4HandlerPlan(t, ctx, "track4-filter-plan", user.ID)
	key := seedTrack4HandlerKey(t, ctx, user.ID, plan.ID, "track4-filter-key")

	c := track4GinContext(t, http.MethodPost, "/v1/images/batches", nil)
	c.Set(requestctx.AccessPlanResolutionContextKey, middleware.AccessPlanResolution{
		APIKeyID: key.ID,
		OwnerID:  user.ID,
		PlanID:   plan.ID,
		Plan:     plan,
	})
	planCtx, err := batchImagePlanContext(c, key.ID)
	if err != nil {
		t.Fatalf("plan context: %v", err)
	}
	if !planCtx.Required || planCtx.Plan == nil || planCtx.Plan.ID != plan.ID {
		t.Fatalf("plan context = %+v, want the resolution plan and Required", planCtx)
	}

	failed := track4GinContext(t, http.MethodPost, "/v1/images/batches", nil)
	failed.Set(requestctx.AccessPlanResolutionContextKey, middleware.AccessPlanResolution{
		APIKeyID: key.ID,
		Err:      errors.New("fixture: plan resolution failed"),
	})
	if _, err := batchImagePlanContext(failed, key.ID); !errors.Is(err, batchimage.ErrPlanUnavailable) {
		t.Fatalf("resolution-failure context err = %v, want ErrPlanUnavailable", err)
	}
}

// 受限 Key 的档被停用（主人仍授权、绑定仍在）：解析不出档 = fail closed，不许变回全站。
func TestBatchImagePlanContextFailsClosedWhenBoundPlanIsDisabled(t *testing.T) {
	ctx := setupBatchImageTrack4DB(t)
	user := seedTrack4HandlerUser(t, ctx, "track4-disabled-user")
	plan := seedTrack4HandlerPlan(t, ctx, "track4-disabled-plan", user.ID)
	key := seedTrack4HandlerKey(t, ctx, user.ID, plan.ID, "track4-disabled-key")

	// 停用前：没有任何方案头也能解析出主档，Required 为真。
	c := track4GinContext(t, http.MethodGet, "/v1/images/batches/models", nil)
	before, err := batchImagePlanContext(c, key.ID)
	if err != nil || !before.Required || before.Plan == nil {
		t.Fatalf("plan context before disabling = %+v (err %v), want the bound plan", before, err)
	}

	disabled := *plan
	disabled.Enabled = false
	if err := op.AccessPlanUpdate(&disabled, ctx); err != nil {
		t.Fatalf("disable plan: %v", err)
	}
	if _, err := batchImagePlanContext(c, key.ID); !errors.Is(err, batchimage.ErrPlanUnavailable) {
		t.Fatalf("plan context after disabling = %v, want ErrPlanUnavailable", err)
	}
}

// 真正无方案的 Key（没有任何绑定、也没点名方案）保持存量口径：不收窄。
func TestBatchImagePlanContextLeavesUnboundKeyUnscoped(t *testing.T) {
	ctx := setupBatchImageTrack4DB(t)
	user := seedTrack4HandlerUser(t, ctx, "track4-unbound-user")
	key := seedTrack4HandlerKey(t, ctx, user.ID, 0, "track4-unbound-key")

	planCtx, err := batchImagePlanContext(track4GinContext(t, http.MethodGet, "/v1/images/batches/models", nil), key.ID)
	if err != nil {
		t.Fatalf("plan context: %v", err)
	}
	if planCtx.Required {
		t.Fatalf("an unbound key without a plan header must stay unscoped, got %+v", planCtx)
	}
}

// 绑到一个空档（没有规则、也没勾成员）：列表空、提交 404，都不许拿全站渠道顶。
func TestBatchImageBoundEmptyPlanDenies(t *testing.T) {
	ctx := setupBatchImageTrack4DB(t)
	user := seedTrack4HandlerUser(t, ctx, "track4-empty-user")
	plan := seedTrack4HandlerPlan(t, ctx, "track4-empty-plan", user.ID)
	key := seedTrack4HandlerKey(t, ctx, user.ID, plan.ID, "track4-empty-key")
	seedTrack4HandlerChannel(t, ctx, "track4-empty-channel", outbound.OutboundTypeGemini,
		[]string{track4HandlerModelA}, []string{track4HandlerModelA})

	router := track4ModelsRouter()
	if got := listedTrack4Models(t, track4Call(t, router, http.MethodGet, "/v1/images/batches/models", key.APIKey, nil)); len(got) != 0 {
		t.Fatalf("models for a bound-empty plan = %v, want none (no global fallback)", got)
	}

	submit := httptest.NewRequest(http.MethodPost, "/v1/images/batches",
		strings.NewReader(`{"model":"`+track4HandlerModelA+`","items":[{"prompt":"fixture image"}]}`))
	submit.Header.Set("Authorization", "Bearer "+key.APIKey)
	submit.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, submit)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("submit against a bound-empty plan: %d %s, want 404 (model is not in the plan)",
			recorder.Code, recorder.Body.String())
	}
	var jobs int64
	if err := db.GetDB().WithContext(ctx).Model(&model.BatchImageJob{}).Count(&jobs).Error; err != nil {
		t.Fatalf("count jobs: %v", err)
	}
	if jobs != 0 {
		t.Fatalf("a bound-empty plan created %d jobs, want 0", jobs)
	}
}

// 主人被降档/撤权、档却仍有绑定行：必须 403（VETO），不许拿旧档继续选路与计价。
//
// 现场复现：授予已经改走另一档，而 Key 上的绑定行还在（真实来源：授予写入与其他实例的
// 绑定重建竞态、迁移期数据、手工改库）。只改"用户→档"的那一刻绕开 Key 绑定重建，
// 正是这条用例要模拟的底层状态。
func TestBatchImageRejectsKeyWhoseOwnerLostThePlan(t *testing.T) {
	ctx := setupBatchImageTrack4DB(t)
	user := seedTrack4HandlerUser(t, ctx, "track4-revoked-user")
	plan := seedTrack4HandlerPlan(t, ctx, "track4-revoked-plan", user.ID)
	// 另一档：只建档、不授予（授予会在下面直接用库改成它）。
	other := model.AccessPlan{Slug: "track4-revoked-other", DisplayName: "track4-revoked-other", Enabled: true}
	if err := op.AccessPlanCreate(&other, ctx); err != nil {
		t.Fatalf("create the other plan: %v", err)
	}
	key := seedTrack4HandlerKey(t, ctx, user.ID, plan.ID, "track4-revoked-key")
	channel := seedTrack4HandlerChannel(t, ctx, "track4-revoked-channel", outbound.OutboundTypeGemini,
		[]string{track4HandlerModelA}, []string{track4HandlerModelA})
	bindTrack4HandlerRoutes(t, ctx, plan.ID, []model.AccessRouteTarget{
		{RequestModel: track4HandlerModelA, ChannelID: channel.ID, UpstreamModel: track4HandlerModelA},
	})

	// 授予只剩 other（绕开 Key 绑定重建）：Key 的 plan 绑定行留在库里，档本身仍然启用。
	if err := db.GetDB().WithContext(ctx).Where("user_id = ?", user.ID).Delete(&model.UserAccessPlan{}).Error; err != nil {
		t.Fatalf("revoke user plans: %v", err)
	}
	if err := db.GetDB().WithContext(ctx).Create(&model.UserAccessPlan{
		UserID: user.ID, AccessPlanID: other.ID, IsDefault: true,
	}).Error; err != nil {
		t.Fatalf("grant the other plan: %v", err)
	}
	if err := op.InitCache(); err != nil {
		t.Fatalf("refresh cache: %v", err)
	}
	bound, err := batchimage.KeyHasPlanBindings(ctx, key.ID)
	if err != nil || !bound {
		t.Fatalf("fixture sanity: the stale binding must still exist (bound=%v err=%v)", bound, err)
	}
	if held, err := op.AccessPlanExplicitlyHeldByKey(key.ID, plan.ID, ctx); err != nil || held {
		t.Fatalf("fixture sanity: the owner no longer holds the bound plan (held=%v err=%v)", held, err)
	}

	router := track4ModelsRouter()
	if recorder := track4Call(t, router, http.MethodGet, "/v1/images/batches/models", key.APIKey, nil); recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), "access_plan_unavailable") {
		t.Fatalf("models for a revoked owner: %d %s, want 403 access_plan_unavailable",
			recorder.Code, recorder.Body.String())
	}
	submit := httptest.NewRequest(http.MethodPost, "/v1/images/batches",
		strings.NewReader(`{"model":"`+track4HandlerModelA+`","items":[{"prompt":"fixture image"}]}`))
	submit.Header.Set("Authorization", "Bearer "+key.APIKey)
	submit.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, submit)

	if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), "access_plan_unavailable") {
		t.Fatalf("submit for a revoked owner: %d %s, want 403 access_plan_unavailable",
			recorder.Code, recorder.Body.String())
	}
	if jobs := track4JobCount(t, ctx); jobs != 0 {
		t.Fatalf("a revoked-owner submit created %d jobs, want 0 (no charge, no route)", jobs)
	}
	owner, err := op.UserGet(user.ID)
	if err != nil {
		t.Fatalf("reload owner: %v", err)
	}
	if owner.Balance != 100 {
		t.Fatalf("owner balance = %v, want the untouched 100 (nothing was charged)", owner.Balance)
	}
}

// 绑定行指向的档已经不存在（悬空）：绑定存在性必须看行，不能看会跳过缺失档的投影。
// 否则严格解析报错 → nil，被当成「无方案」退回全站选渠。
func TestBatchImageRejectsDanglingBindingPlan(t *testing.T) {
	ctx := setupBatchImageTrack4DB(t)
	user := seedTrack4HandlerUser(t, ctx, "track4-dangling-user")
	key := seedTrack4HandlerKey(t, ctx, user.ID, 0, "track4-dangling-key")
	seedTrack4HandlerChannel(t, ctx, "track4-dangling-channel", outbound.OutboundTypeGemini,
		[]string{track4HandlerModelA}, []string{track4HandlerModelA})

	// 绑定行指向一个不存在的档（本库 FK 未开，历史数据里确实可能有这种悬空行）。
	if err := db.GetDB().WithContext(ctx).Create(&model.APIKeyAccessPlan{
		APIKeyID: key.ID, AccessPlanID: 999999, IsDefault: true,
	}).Error; err != nil {
		t.Fatalf("insert dangling binding: %v", err)
	}
	if err := op.InitCache(); err != nil {
		t.Fatalf("refresh cache: %v", err)
	}
	projected, err := op.APIKeyGet(key.ID, ctx)
	if err != nil {
		t.Fatalf("load api key: %v", err)
	}
	if len(projected.AccessPlanIDs) != 0 {
		t.Fatalf("fixture sanity: the projection hides the dangling plan, got %v", projected.AccessPlanIDs)
	}
	if bound, err := batchimage.KeyHasPlanBindings(ctx, key.ID); err != nil || !bound {
		t.Fatalf("the dangling binding must count as bound (bound=%v err=%v)", bound, err)
	}

	router := track4ModelsRouter()
	if recorder := track4Call(t, router, http.MethodGet, "/v1/images/batches/models", key.APIKey, nil); recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), "access_plan_unavailable") {
		t.Fatalf("models with a dangling binding: %d %s, want 403 access_plan_unavailable",
			recorder.Code, recorder.Body.String())
	}
	submit := httptest.NewRequest(http.MethodPost, "/v1/images/batches",
		strings.NewReader(`{"model":"`+track4HandlerModelA+`","items":[{"prompt":"fixture image"}]}`))
	submit.Header.Set("Authorization", "Bearer "+key.APIKey)
	submit.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, submit)
	if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), "access_plan_unavailable") {
		t.Fatalf("submit with a dangling binding: %d %s, want 403 access_plan_unavailable",
			recorder.Code, recorder.Body.String())
	}
	if jobs := track4JobCount(t, ctx); jobs != 0 {
		t.Fatalf("a dangling-binding submit created %d jobs, want 0 (no charge, no route)", jobs)
	}
}

// track4JobCount 数库里的批处理任务条数（fail closed 的最后一道证据）。
func track4JobCount(t *testing.T, ctx context.Context) int64 {
	t.Helper()
	var jobs int64
	if err := db.GetDB().WithContext(ctx).Model(&model.BatchImageJob{}).Count(&jobs).Error; err != nil {
		t.Fatalf("count jobs: %v", err)
	}
	return jobs
}
