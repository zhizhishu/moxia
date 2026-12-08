package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

// 本文件：渠道 ↔ 方案绑定的 **HTTP 层**验收。
//   - 非法 access_plan_ids（0 / 负数 / 不存在的方案）在 createChannel 与 updateChannel 上都是
//     400（op.ErrInvalidChannelAccessPlans → writeConflictOrInternal，见 handlers/channel.go:413），
//     而不是 500，并且零副作用（不留渠道行、不改名、不动绑定）；
//   - 成功响应里的 access_plan_ids 是 JSON 数组：有绑定是升序 ID 数组，没有绑定是 []（不是 null）。
//
// 夹具口径与 channel_conflict_test.go / channel_queue_test.go 一致：只把真 handler 挂在干净的
// gin 引擎上，鉴权/中间件不参与。但这里**只跑失败路径**：createChannel(handlers/channel.go:115)
// 与 updateChannel(:134) 成功后会 scheduleChannelPostProcess 起一个用包级 db 的异步 goroutine，
// 它会活过本用例的 db.Close()，既不确定，也可能写进下一个用例的库。所以合法数据一律用
// op.ChannelCreate 播种；成功响应的 JSON 形状直接对「handler 会交给 resp.Success 的那个
// model.Channel」序列化断言（同一个 tag、同一个读路径），不触发后台后处理。

type channelPlanHandlerEnv struct {
	ctx     context.Context
	vip     model.AccessPlan
	svip    model.AccessPlan
	bound   model.Channel // 播种：同时绑 vip + svip
	unbound model.Channel // 播种：一个方案都没绑
}

func setupChannelAccessPlanHandlerEnv(t *testing.T) channelPlanHandlerEnv {
	t.Helper()
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "channel_access_plan_handler.db"), false); err != nil {
		t.Fatalf("init db: %v", err)
	}
	// sqlite 文件在包级连接池里，TempDir 清理前先关掉（Windows 删不掉会报错）。
	t.Cleanup(func() { _ = db.Close() })
	if err := op.InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	ctx := context.Background()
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
		t.Fatalf("seeded vip/svip plans missing: %#v", plans)
	}
	bound := model.Channel{
		Name:          "channel-plan-http-bound",
		Enabled:       true,
		Model:         "channel-plan-http-bound-model",
		AccessPlanIDs: []int{svip.ID, vip.ID, svip.ID},
	}
	unbound := model.Channel{Name: "channel-plan-http-unbound", Enabled: true, Model: "channel-plan-http-unbound-model"}
	for _, channel := range []*model.Channel{&bound, &unbound} {
		if err := op.ChannelCreate(channel, ctx); err != nil {
			t.Fatalf("seed channel %s: %v", channel.Name, err)
		}
	}
	return channelPlanHandlerEnv{ctx: ctx, vip: vip, svip: svip, bound: bound, unbound: unbound}
}

func channelPlanHandlerIDsPtr(ids ...int) *[]int {
	out := make([]int, 0, len(ids))
	out = append(out, ids...)
	return &out
}

func channelPlanHandlerPost(t *testing.T, path string, handler gin.HandlerFunc, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal %s body: %v", path, err)
	}
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.POST(path, handler)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	return rec
}

func postChannelAccessPlanCreate(t *testing.T, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return channelPlanHandlerPost(t, "/api/v1/channel/create", createChannel, body)
}

func postChannelAccessPlanUpdate(t *testing.T, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return channelPlanHandlerPost(t, "/api/v1/channel/update", updateChannel, body)
}

// channelPlanRequireBadRequest 断言这是一次「参数错」：HTTP 400 + 信封 code=400（不是 500 / 409）。
func channelPlanRequireBadRequest(t *testing.T, rec *httptest.ResponseRecorder, what string) {
	t.Helper()
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("%s: an invalid access-plan binding is a client parameter error (400), got %d body=%s", what, rec.Code, rec.Body.String())
	}
	var envelope struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("%s: decode error envelope: %v (body %s)", what, err, rec.Body.String())
	}
	if envelope.Code != http.StatusBadRequest || envelope.Message == "" {
		t.Fatalf("%s: want envelope code=400 with a message, got %#v", what, envelope)
	}
}

func channelPlanHandlerMembershipRows(t *testing.T, ctx context.Context) int64 {
	t.Helper()
	var count int64
	if err := db.GetDB().WithContext(ctx).Model(&model.AccessPlanChannel{}).Count(&count).Error; err != nil {
		t.Fatalf("count access_plan_channels: %v", err)
	}
	return count
}

func channelPlanHandlerHasChannelNamed(t *testing.T, ctx context.Context, name string) bool {
	t.Helper()
	channels, err := op.ChannelList(ctx)
	if err != nil {
		t.Fatalf("list channels: %v", err)
	}
	for _, channel := range channels {
		if channel.Name == name {
			return true
		}
	}
	return false
}

// 非法绑定在 create 与 update 上都必须回 400，而且整次请求零副作用：不建渠道、不改名、
// 不动成员行。合法值在拒绝之后照常可用（证明 400 只针对参数错、没有被泛化到成功路径）。
func TestChannelHandlersMapInvalidAccessPlansToBadRequest(t *testing.T) {
	env := setupChannelAccessPlanHandlerEnv(t)
	want := []int{env.vip.ID, env.svip.ID}
	slices.Sort(want)
	beforeRows := channelPlanHandlerMembershipRows(t, env.ctx)

	invalid := []struct {
		name string
		ids  []int
	}{
		{"zero", []int{0}},
		{"negative", []int{-1}},
		{"missing plan", []int{999999}},
	}

	// 1) createChannel：非法绑定 → 400，且一行渠道都不许留下。
	for _, tc := range invalid {
		name := "channel-plan-http-invalid-" + tc.name
		rec := postChannelAccessPlanCreate(t, map[string]any{
			"name":            name,
			"model":           "channel-plan-http-invalid-model",
			"enabled":         true,
			"access_plan_ids": tc.ids,
		})
		channelPlanRequireBadRequest(t, rec, "create with "+tc.name)
		if channelPlanHandlerHasChannelNamed(t, env.ctx, name) {
			t.Fatalf("%s: a rejected create must not leave a channel in the cache", tc.name)
		}
		var stored int64
		if err := db.GetDB().WithContext(env.ctx).Model(&model.Channel{}).
			Where("name = ?", name).Count(&stored).Error; err != nil {
			t.Fatalf("%s: count channels: %v", tc.name, err)
		}
		if stored != 0 {
			t.Fatalf("%s: a rejected create must not leave a channel row", tc.name)
		}
	}

	// 2) updateChannel：同一批非法值 → 400；同一请求里的改名与绑定都不落库。
	renamed := "channel-plan-http-renamed"
	for _, tc := range invalid {
		rec := postChannelAccessPlanUpdate(t, map[string]any{
			"id":              env.bound.ID,
			"name":            renamed,
			"access_plan_ids": tc.ids,
		})
		channelPlanRequireBadRequest(t, rec, "update with "+tc.name)
		stored, err := op.ChannelGet(env.bound.ID, env.ctx)
		if err != nil {
			t.Fatalf("%s: get channel: %v", tc.name, err)
		}
		if stored.Name != env.bound.Name {
			t.Fatalf("%s: a rejected update renamed the channel to %q", tc.name, stored.Name)
		}
		var row model.Channel
		if err := db.GetDB().WithContext(env.ctx).First(&row, env.bound.ID).Error; err != nil {
			t.Fatalf("%s: reload channel: %v", tc.name, err)
		}
		if row.Name != env.bound.Name {
			t.Fatalf("%s: a rejected update persisted the new name %q", tc.name, row.Name)
		}
		if ids, err := op.ChannelAccessPlanIDs(env.bound.ID, env.ctx); err != nil || !slices.Equal(ids, want) {
			t.Fatalf("%s: a rejected update must not touch the bindings, got %v, %v", tc.name, ids, err)
		}
	}
	if afterRows := channelPlanHandlerMembershipRows(t, env.ctx); afterRows != beforeRows {
		t.Fatalf("rejected writes changed the membership row count: before %d after %d", beforeRows, afterRows)
	}

	// 拒绝之后合法写入照常工作（400 只针对非法绑定）。
	if _, err := op.ChannelUpdate(&model.ChannelUpdateRequest{
		ID: env.unbound.ID, AccessPlanIDs: channelPlanHandlerIDsPtr(env.vip.ID),
	}, env.ctx); err != nil {
		t.Fatalf("a valid binding must still work after the rejected ones: %v", err)
	}
	if ids, err := op.ChannelAccessPlanIDs(env.unbound.ID, env.ctx); err != nil || !slices.Equal(ids, []int{env.vip.ID}) {
		t.Fatalf("bindings after a valid update = %v, %v; want [%d]", ids, err, env.vip.ID)
	}
}

// 响应里的 access_plan_ids 必须是 JSON 数组：有绑定是升序 ID 数组，没有绑定是 []，绝不是 null。
//
// 这里断的是 **handler 交给 resp.Success 的那个 model.Channel**（createChannel:116 /
// updateChannel:141）的序列化形状，取值走 op.ChannelGet（ChannelUpdate 的 nil 分支就是用它回填）；
// 它**不是**执行成功的 handler 路径：createChannel / updateChannel 成功后都会
// scheduleChannelPostProcess 起异步 goroutine（:115 / :134），会活过本用例的 db.Close()，
// 所以 HTTP 成功响应本身故意不在包内跑（只跑 400 路径，见上一个用例）。
func TestChannelAccessPlanResponseModelIsJSONArray(t *testing.T) {
	env := setupChannelAccessPlanHandlerEnv(t)
	want := []int{env.vip.ID, env.svip.ID}
	slices.Sort(want)

	for _, tc := range []struct {
		name      string
		channelID int
		wantIDs   []int
	}{
		{"bound channel", env.bound.ID, want},
		{"unbound channel", env.unbound.ID, []int{}},
	} {
		channel, err := op.ChannelGet(tc.channelID, env.ctx)
		if err != nil {
			t.Fatalf("%s: get channel: %v", tc.name, err)
		}
		raw, err := json.Marshal(channel)
		if err != nil {
			t.Fatalf("%s: marshal channel: %v", tc.name, err)
		}
		var decoded map[string]any
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("%s: decode channel JSON: %v (body %s)", tc.name, err, raw)
		}
		list, ok := decoded["access_plan_ids"].([]any)
		if !ok {
			t.Fatalf("%s: access_plan_ids must be a JSON array (null/missing is the bug), got %#v", tc.name, decoded["access_plan_ids"])
		}
		ids := make([]int, 0, len(list))
		for _, item := range list {
			number, ok := item.(float64)
			if !ok {
				t.Fatalf("%s: access_plan_ids item is not a number: %#v", tc.name, item)
			}
			ids = append(ids, int(number))
		}
		if !slices.Equal(ids, tc.wantIDs) {
			t.Fatalf("%s: access_plan_ids = %v, want %v", tc.name, ids, tc.wantIDs)
		}
	}
}
