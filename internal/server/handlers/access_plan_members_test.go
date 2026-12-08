package handlers

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

// 成员入口走真实路由表 + 真实中间件；relay 用例验历史脏 model_mapping 在出站那步被
// trim。成员入口的语义是「整表替换 + 目标行按新集合收敛」：被移除渠道的目标行会删掉
// （只有旧的 op.AccessPlanMemberChannelsSet 才不删）。

const memberChannelsPath = "/api/v1/access-plan/member-channels/update"

func memberChannelsPost(t *testing.T, env userAdminEnv, body map[string]any) (int, map[string]any) {
	t.Helper()
	rec, data := env.do(t, http.MethodPost, memberChannelsPath, env.token, body)
	if rec.Code != http.StatusOK {
		return rec.Code, nil
	}
	var plan map[string]any
	if err := json.Unmarshal(data, &plan); err != nil {
		t.Fatalf("decode plan: %v", err)
	}
	return rec.Code, plan
}

// memberChannelIDs 要求响应里是 JSON 数组（缺键 / null 都算错），顺序照原样返回。
func memberChannelIDs(t *testing.T, plan map[string]any) []int {
	t.Helper()
	list, ok := plan["member_channel_ids"].([]any)
	if !ok {
		t.Fatalf("member_channel_ids must be a JSON array, got %#v", plan["member_channel_ids"])
	}
	ids := make([]int, 0, len(list))
	for _, item := range list {
		value, ok := item.(float64)
		if !ok {
			t.Fatalf("member_channel_ids item is not a number: %#v", item)
		}
		ids = append(ids, int(value))
	}
	return ids
}

func planTargetChannelIDs(plan map[string]any) []int {
	targets, _ := plan["route_targets"].([]any)
	ids := make([]int, 0, len(targets))
	for _, item := range targets {
		target, _ := item.(map[string]any)
		channelID, _ := target["channel_id"].(float64)
		ids = append(ids, int(channelID))
	}
	return ids
}

func TestAccessPlanMemberChannelsUpdate(t *testing.T) {
	env := setupUserAdminEnv(t)
	vip := billingTestPlanBySlug(t, env, "vip")
	first := model.Channel{Name: "member-ch-a", Enabled: true, Model: "gpt-x"}
	second := model.Channel{Name: "member-ch-b", Enabled: true, Model: "gpt-x"}
	for _, channel := range []*model.Channel{&first, &second} {
		if err := op.ChannelCreate(channel, env.ctx); err != nil {
			t.Fatalf("create channel: %v", err)
		}
	}
	// 整表保存落一条目标行（vip 成员 = {first}）：再加 second 时它必须留下。
	if _, err := op.AccessPlanUpdateRouteTargets(vip.ID, []model.AccessRouteTarget{{
		AccessPlanID: vip.ID, RequestModel: "gpt-x", ChannelID: first.ID, UpstreamModel: "gpt-x",
		Priority: 1, Weight: 1, Enabled: true,
	}}, env.ctx); err != nil {
		t.Fatalf("seed route targets: %v", err)
	}

	for name, body := range map[string]map[string]any{
		"plan id omitted":     {"channel_ids": []int{first.ID}},
		"plan id zero":        {"access_plan_id": 0, "channel_ids": []int{first.ID}},
		"plan id negative":    {"access_plan_id": -2, "channel_ids": []int{first.ID}},
		"channel ids omitted": {"access_plan_id": vip.ID},
		"channel ids null":    {"access_plan_id": vip.ID, "channel_ids": nil},
		"channel id zero":     {"access_plan_id": vip.ID, "channel_ids": []int{first.ID, 0}},
		"channel id negative": {"access_plan_id": vip.ID, "channel_ids": []int{-1}},
		"unknown channel":     {"access_plan_id": vip.ID, "channel_ids": []int{first.ID, 987654}},
	} {
		if code, _ := memberChannelsPost(t, env, body); code != http.StatusBadRequest {
			t.Fatalf("%s: got %d want 400", name, code)
		}
	}
	if code, _ := memberChannelsPost(t, env, map[string]any{"access_plan_id": 987654, "channel_ids": []int{first.ID}}); code != http.StatusNotFound {
		t.Fatalf("unknown plan: got %d want 404", code)
	}

	// 两个渠道都启用、都服务 gpt-x：second 进成员后同步得给它补一条目标行 → 2 条。
	code, plan := memberChannelsPost(t, env, map[string]any{"access_plan_id": vip.ID, "channel_ids": []int{second.ID, first.ID}})
	if code != http.StatusOK {
		t.Fatalf("set members: got %d", code)
	}
	if got := memberChannelIDs(t, plan); !slices.Equal(got, []int{first.ID, second.ID}) {
		t.Fatalf("member_channel_ids = %v want ascending [%d %d]", got, first.ID, second.ID)
	}
	if got := planTargetChannelIDs(plan); !slices.Equal(got, []int{first.ID, second.ID}) {
		t.Fatalf("route target channels = %v want [%d %d]", got, first.ID, second.ID)
	}

	// 显式 [] = 清空：两个渠道都被移出成员，它们的目标行要一起删掉 → 0 条。
	if code, plan = memberChannelsPost(t, env, map[string]any{"access_plan_id": vip.ID, "channel_ids": []int{}}); code != http.StatusOK {
		t.Fatalf("clear members: got %d", code)
	}
	if got := memberChannelIDs(t, plan); len(got) != 0 {
		t.Fatalf("member_channel_ids after clear = %v", got)
	}
	if got := planTargetChannelIDs(plan); len(got) != 0 {
		t.Fatalf("clearing members must drop the removed channels' targets, left %v", got)
	}
}

// 历史脏 mapping 不许被 op 的 normalize 掩盖：直接写库（绕开 NormalizeModelMapping），
// 只让 relay 出站那一步兜底 trim，再看上游真正收到的 wire model。api_key_id=0 是既有
// 内部口径（无显式持有的档 → 全站渠道回落，见 internal/relay/no_canvas_fallback_test.go），
// 所以这里直接调 handlers 的 chat 包装，不再搭一套 Key + 方案夹具。
func TestRelayTrimsLegacyModelMappingWhitespaceOnWire(t *testing.T) {
	gin.SetMode(gin.TestMode)
	env := setupUserAdminEnv(t)
	var wireModel atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		wireModel.Store(body.Model)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-wire","object":"chat.completion","model":"upstream-answer","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	}))
	t.Cleanup(upstream.Close)
	// Type 留空 = outbound.OutboundTypeOpenAIChat（iota 0，见 outbound/register.go:19）。
	channel := model.Channel{Name: "dirty-mapping", Enabled: true, Model: "dirty-wire-up",
		BaseUrls: []model.BaseUrl{{URL: upstream.URL}}, Keys: []model.ChannelKey{{ChannelKey: "sk-fake-dirty", Enabled: true}}}
	if err := op.ChannelCreate(&channel, env.ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	// 直接改库 = 模拟本次规范化之前就写进 channels.model_mapping 的历史行。
	dirty := model.Channel{ModelMapping: model.ModelMapping{"dirty-wire-client": "  dirty-wire-up  "}}
	if err := db.GetDB().WithContext(env.ctx).Model(&model.Channel{}).Where("id = ?", channel.ID).
		Select("model_mapping").Updates(&dirty).Error; err != nil {
		t.Fatalf("write legacy dirty mapping: %v", err)
	}
	if err := op.InitCache(); err != nil {
		t.Fatalf("reload caches: %v", err)
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"dirty-wire-client","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set("api_key_id", 0)
	c.Set("user_id", 0)
	c.Set("request_ip", "127.0.0.1")
	chat(c)
	if rec.Code != http.StatusOK {
		t.Fatalf("chat: %d %s", rec.Code, rec.Body.String())
	}
	if got, _ := wireModel.Load().(string); got != "dirty-wire-up" {
		t.Fatalf("upstream wire model = %q, want %q (legacy whitespace must be trimmed)", got, "dirty-wire-up")
	}
}
