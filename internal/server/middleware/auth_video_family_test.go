package middleware

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

// /v1/videos 曾经不在 apiKeyEndpointFamilyForPath 的分类表里：返回 "" 后中间件
// 的 `if endpointFamily != ""` 直接把校验跳过去，于是"只许 chat"的 key 也能
// 生成视频（异步按次计费，等于用别人的钱）。
// 下面这些用例都走真实中间件链路（gin 路由 + APIKeyAuth），不测纯函数。
func newVideoEndpointFamilyAuthRouter(t *testing.T) *gin.Engine {
	t.Helper()
	router := gin.New()
	handler := func(c *gin.Context) {
		// 下游 handler 拿到的 family 必须是 video，否则按 family 计费/筛选的逻辑会跑偏。
		if got := c.GetString("endpoint_family"); got != string(model.APIKeyEndpointFamilyVideo) {
			t.Errorf("endpoint_family: got %q want %q", got, model.APIKeyEndpointFamilyVideo)
		}
		c.Status(http.StatusNoContent)
	}
	router.POST("/v1/videos", APIKeyAuth(), handler)
	router.GET("/v1/videos/:id", APIKeyAuth(), handler)
	return router
}

func TestAPIKeyAuthVideosBlocksChatOnlyKey(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	user := createMiddlewareAuthUser(t, ctx)
	chatKey := createMiddlewareAuthAPIKey(t, ctx, user, "chat only", "sk-moxia-video-chat-only-test", []model.APIKeyEndpointFamily{
		model.APIKeyEndpointFamilyOpenAICompatible,
	})
	router := newVideoEndpointFamilyAuthRouter(t)

	for _, tc := range []struct {
		method string
		target string
	}{
		{method: http.MethodPost, target: "/v1/videos"},
		{method: http.MethodGet, target: "/v1/videos/task-abc"},
	} {
		rec := performAuthRequest(router, tc.method, tc.target, "Authorization", "Bearer "+chatKey.APIKey)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s %s: chat-only key must be forbidden, got %d body %s", tc.method, tc.target, rec.Code, rec.Body.String())
		}
		assertResponseErrorCode(t, rec, "endpoint_not_allowed")
	}
}

func TestAPIKeyAuthVideosAllowsVideoFamilyAndLegacyKey(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	user := createMiddlewareAuthUser(t, ctx)
	videoKey := createMiddlewareAuthAPIKey(t, ctx, user, "video only", "sk-moxia-video-only-test", []model.APIKeyEndpointFamily{
		model.APIKeyEndpointFamilyVideo,
	})
	legacyKey := createMiddlewareAuthAPIKey(t, ctx, user, "legacy", "sk-moxia-video-legacy-test", nil)
	router := newVideoEndpointFamilyAuthRouter(t)

	for _, key := range []model.APIKey{videoKey, legacyKey} {
		for _, tc := range []struct {
			method string
			target string
		}{
			{method: http.MethodPost, target: "/v1/videos"},
			{method: http.MethodGet, target: "/v1/videos/task-abc"},
		} {
			rec := performAuthRequest(router, tc.method, tc.target, "Authorization", "Bearer "+key.APIKey)
			if rec.Code != http.StatusNoContent {
				t.Fatalf("%s %s with key %q: expected pass, got %d body %s", tc.method, tc.target, key.Name, rec.Code, rec.Body.String())
			}
		}
	}
}

func TestAPIKeyEndpointFamilyForVideosIsVideo(t *testing.T) {
	for _, path := range []string{"/v1/videos", "/v1/videos/task-abc"} {
		if got := apiKeyEndpointFamilyForPath(path); got != model.APIKeyEndpointFamilyVideo {
			t.Fatalf("path %s endpoint family: got %q want %q", path, got, model.APIKeyEndpointFamilyVideo)
		}
	}
	// chat 仍是 openai-compatible，不能被视频改动带跑。
	if got := apiKeyEndpointFamilyForPath("/v1/chat/completions"); got != model.APIKeyEndpointFamilyOpenAICompatible {
		t.Fatalf("chat endpoint family: got %q want %q", got, model.APIKeyEndpointFamilyOpenAICompatible)
	}
}

// 未归类路径必须 fail-closed：新增 relay 端点忘了归类时不能自动放行。
// /api/ 下的密钥自助接口不属于任何 relay family，保持放行。
func TestAPIKeyAuthUnclassifiedPathFailsClosed(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	user := createMiddlewareAuthUser(t, ctx)
	chatKey := createMiddlewareAuthAPIKey(t, ctx, user, "chat only", "sk-moxia-unclassified-test", []model.APIKeyEndpointFamily{
		model.APIKeyEndpointFamilyOpenAICompatible,
	})
	legacyKey := createMiddlewareAuthAPIKey(t, ctx, user, "legacy", "sk-moxia-unclassified-legacy-test", nil)

	router := gin.New()
	handler := func(c *gin.Context) { c.Status(http.StatusNoContent) }
	router.POST("/v1/not-yet-classified", APIKeyAuth(), handler)
	router.GET("/api/v1/apikey/stats", APIKeyAuth(), handler)

	for _, key := range []model.APIKey{chatKey, legacyKey} {
		rec := performAuthRequest(router, http.MethodPost, "/v1/not-yet-classified", "Authorization", "Bearer "+key.APIKey)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("unclassified relay path with key %q: expected forbidden, got %d body %s", key.Name, rec.Code, rec.Body.String())
		}
		// 管理/自助接口不受 family 约束。
		rec = performAuthRequest(router, http.MethodGet, "/api/v1/apikey/stats", "Authorization", "Bearer "+key.APIKey)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("/api/ management path with key %q: expected pass, got %d body %s", key.Name, rec.Code, rec.Body.String())
		}
	}
}

// 族矩阵路由：chat / messages / gemini / videos 各一条，handler 只回 204，族校验交给 APIKeyAuth。
func newFamilyMatrixAuthRouter() *gin.Engine {
	router := gin.New()
	handler := func(c *gin.Context) { c.Status(http.StatusNoContent) }
	router.POST("/v1/chat/completions", APIKeyAuth(), handler)
	router.POST("/v1/messages", APIKeyAuth(), handler)
	router.POST("/v1beta/models/*modelAction", APIKeyAuth(), handler)
	router.POST("/v1/videos", APIKeyAuth(), handler)
	router.GET("/v1/videos/:id", APIKeyAuth(), handler)
	return router
}

// seedGuestKeyFamilyModel 让 name 出现在「当前可用模型」里（访客 Key 只能限定这份列表）：
// 一条启用渠道 + 每个方案一条路由。只写库、不转发，不碰任何上游。
func seedGuestKeyFamilyModel(t *testing.T, ctx context.Context, name string) {
	t.Helper()
	channel := model.Channel{Name: "guest-family-seed", Enabled: true, Model: name,
		BaseUrls: []model.BaseUrl{{URL: "http://127.0.0.1:9"}}}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	plans, err := op.AccessPlanList(ctx)
	if err != nil {
		t.Fatalf("list access plans: %v", err)
	}
	for _, plan := range plans {
		target := model.AccessRouteTarget{
			AccessPlanID: plan.ID, RequestModel: name, ChannelID: channel.ID, UpstreamModel: name,
			Priority: 1, Weight: 1, Enabled: true, BillingModelSource: "request_model", Mode: 3, FallbackMode: "none",
		}
		if _, err := op.AccessPlanUpdateRouteTargets(plan.ID, []model.AccessRouteTarget{target}, ctx); err != nil {
			t.Fatalf("seed route target for plan %d: %v", plan.ID, err)
		}
	}
}

// decodeFamilies 按前端真实请求体的三态解码协议列表：字段缺省 → nil（保留旧值）、
// 显式 [] → 非 nil 空切片（清空）、数组 → 白名单。只 decode 不 marshal，omitempty 吃不掉 []。
func decodeFamilies(t *testing.T, raw string) []model.APIKeyEndpointFamily {
	t.Helper()
	var body struct {
		EndpointFamilies []model.APIKeyEndpointFamily `json:"endpoint_families,omitempty"`
	}
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatalf("decode endpoint families from %s: %v", raw, err)
	}
	return body.EndpointFamilies
}

// 不限的 Key（nil 与显式空切片）必须能生成视频：空列表是老语义「全部放行」。
func TestAPIKeyAuthVideosAllowsUnrestrictedKey(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	user := createMiddlewareAuthUser(t, ctx)
	router := newVideoEndpointFamilyAuthRouter(t)
	for name, families := range map[string][]model.APIKeyEndpointFamily{
		"nil":   nil,
		"empty": {},
	} {
		key := createMiddlewareAuthAPIKey(t, ctx, user, "unrestricted "+name, "sk-moxia-videos-all-"+name, families)
		if len(key.EndpointFamilies) != 0 {
			t.Fatalf("%s: stored families must stay empty, got %#v", name, key.EndpointFamilies)
		}
		for _, tc := range []struct{ method, target string }{
			{http.MethodPost, "/v1/videos"},
			{http.MethodGet, "/v1/videos/task-abc"},
		} {
			rec := performAuthRequest(router, tc.method, tc.target, "Authorization", "Bearer "+key.APIKey)
			if rec.Code != http.StatusNoContent {
				t.Fatalf("%s: %s %s must pass, got %d body %s", name, tc.method, tc.target, rec.Code, rec.Body.String())
			}
		}
	}
}

// 历史三项白名单必须拒视频，但另外三族照常放行：拦的是 video 这一族，不是 Key 整体失效。
func TestAPIKeyAuthVideosBlocksLegacyThreeFamilyKey(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	user := createMiddlewareAuthUser(t, ctx)
	key := createMiddlewareAuthAPIKey(t, ctx, user, "legacy three", "sk-moxia-videos-three-legacy", []model.APIKeyEndpointFamily{
		model.APIKeyEndpointFamilyOpenAICompatible,
		model.APIKeyEndpointFamilyAnthropic,
		model.APIKeyEndpointFamilyGemini,
	})
	router := newFamilyMatrixAuthRouter()

	for _, tc := range []struct{ method, target string }{
		{http.MethodPost, "/v1/videos"},
		{http.MethodGet, "/v1/videos/task-abc"},
	} {
		rec := performAuthRequest(router, tc.method, tc.target, "Authorization", "Bearer "+key.APIKey)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s %s: the legacy three must not reach video, got %d body %s", tc.method, tc.target, rec.Code, rec.Body.String())
		}
		assertResponseErrorCode(t, rec, "endpoint_not_allowed")
	}

	for _, tc := range []struct{ target, header, value string }{
		{"/v1/chat/completions", "Authorization", "Bearer " + key.APIKey},
		{"/v1/messages", "x-api-key", key.APIKey},
		{"/v1beta/models/gemini-pro:generateContent?key=" + key.APIKey, "", ""},
	} {
		rec := performAuthRequest(router, http.MethodPost, tc.target, tc.header, tc.value)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("%s must still pass, got %d body %s", tc.target, rec.Code, rec.Body.String())
		}
	}
}

// 库里带着未知协议值（老备份 / 外部写入带进来的）时已分类协议一律拒绝：
// EffectiveEndpointFamilies 对归一不了的列表返回 nil，连点过名的族也不放行（只能改库造这种行）。
func TestAPIKeyAuthUnknownStoredFamilyFailsClosed(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	user := createMiddlewareAuthUser(t, ctx)
	chatKey := createMiddlewareAuthAPIKey(t, ctx, user, "chat plus junk", "sk-moxia-junk-chat", []model.APIKeyEndpointFamily{
		model.APIKeyEndpointFamilyOpenAICompatible,
	})
	videoKey := createMiddlewareAuthAPIKey(t, ctx, user, "video plus junk", "sk-moxia-junk-video", []model.APIKeyEndpointFamily{
		model.APIKeyEndpointFamilyVideo,
	})
	for id, stored := range map[int]string{
		chatKey.ID:  `["openai-compatible","telegram"]`,
		videoKey.ID: `["video","telegram"]`,
	} {
		if err := db.GetDB().Exec("UPDATE api_keys SET endpoint_families = ? WHERE id = ?", stored, id).Error; err != nil {
			t.Fatalf("poison stored families of key %d: %v", id, err)
		}
	}
	if err := op.InitCache(); err != nil {
		t.Fatalf("reload caches: %v", err)
	}

	router := newFamilyMatrixAuthRouter()
	for _, tc := range []struct{ target, header, value string }{
		{"/v1/chat/completions", "Authorization", "Bearer " + chatKey.APIKey},
		{"/v1/messages", "x-api-key", chatKey.APIKey},
		{"/v1beta/models/gemini-pro:generateContent?key=" + chatKey.APIKey, "", ""},
		{"/v1/videos", "Authorization", "Bearer " + chatKey.APIKey},
		// 未知值毒化整份列表：就算它自己点过 video，也拒。
		{"/v1/videos", "Authorization", "Bearer " + videoKey.APIKey},
	} {
		rec := performAuthRequest(router, http.MethodPost, tc.target, tc.header, tc.value)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s: want 403 fail-closed, got %d body %s", tc.target, rec.Code, rec.Body.String())
		}
		assertResponseErrorCode(t, rec, "endpoint_not_allowed")
	}

	// 脏值原样留着：这条用例不是靠「顺手把库改干净」变绿的。
	var raw string
	if err := db.GetDB().Raw("SELECT endpoint_families FROM api_keys WHERE id = ?", videoKey.ID).Scan(&raw).Error; err != nil {
		t.Fatalf("read stored families: %v", err)
	}
	if !strings.Contains(raw, "telegram") {
		t.Fatalf("stored families were rewritten during auth: %q", raw)
	}
}

// APIKeyUpdate 的三态：nil 保留、显式空切片清空、未知值报错；协议值一律经请求 JSON 解码。
// 报错的断言都以「这次改动之前」为基线，清空成「不限」之后再报错，基线就是「video 仍放行」。
func TestAPIKeyUpdateEndpointFamiliesTriState(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	user := createMiddlewareAuthUser(t, ctx)
	three := []model.APIKeyEndpointFamily{
		model.APIKeyEndpointFamilyOpenAICompatible,
		model.APIKeyEndpointFamilyAnthropic,
		model.APIKeyEndpointFamilyGemini,
	}
	key := createMiddlewareAuthAPIKey(t, ctx, user, "three families", "sk-moxia-update-three", three)
	router := newVideoEndpointFamilyAuthRouter(t)

	// 三态在请求 JSON 上就已分好：字段缺省 → nil（保留）、显式 [] → 非 nil 空切片（清空）、
	// 数组 → 白名单。这里只 decode，不会被 omitempty 吃掉。
	if got := decodeFamilies(t, `{"name":"three families"}`); got != nil {
		t.Fatalf("omitted endpoint_families must decode to nil, got %#v", got)
	}
	if got := decodeFamilies(t, `{"name":"three families","endpoint_families":[]}`); got == nil || len(got) != 0 {
		t.Fatalf("explicit [] must decode to a non-nil empty slice, got %#v", got)
	}
	if got := decodeFamilies(t, `{"name":"three families","endpoint_families":["videos","Claude"]}`); len(got) != 2 {
		t.Fatalf("family array must decode as requested, got %#v", got)
	}
	update := func(rawFamilies string) error {
		current, err := op.APIKeyGet(key.ID, ctx)
		if err != nil {
			t.Fatalf("get api key: %v", err)
		}
		current.EndpointFamilies = decodeFamilies(t, rawFamilies)
		return op.APIKeyUpdate(&current, user, ctx)
	}
	assertStored := func(want []model.APIKeyEndpointFamily) {
		t.Helper()
		var row model.APIKey
		if err := db.GetDB().WithContext(ctx).First(&row, key.ID).Error; err != nil {
			t.Fatalf("read stored api key: %v", err)
		}
		assertEndpointFamilies(t, row.EndpointFamilies, want)
		cached, err := op.APIKeyGet(key.ID, ctx)
		if err != nil {
			t.Fatalf("get cached api key: %v", err)
		}
		assertEndpointFamilies(t, cached.EndpointFamilies, want)
	}
	videoCode := func() int {
		return performAuthRequest(router, http.MethodPost, "/v1/videos", "Authorization", "Bearer "+key.APIKey).Code
	}
	if got := videoCode(); got != http.StatusForbidden {
		t.Fatalf("precondition: the three-family key must not reach video, got %d", got)
	}

	// nil：保留旧三项。
	if err := update(`{"name":"three families"}`); err != nil {
		t.Fatalf("update with nil: %v", err)
	}
	assertStored(three)
	if got := videoCode(); got != http.StatusForbidden {
		t.Fatalf("nil update widened the key to video: got %d", got)
	}

	// 未知值：报错，且库 / 缓存 / 鉴权行为停在这次改动之前（仍是三项）。
	for _, raw := range []string{
		`{"name":"three families","endpoint_families":["telegram"]}`,
		`{"name":"three families","endpoint_families":["unclassified"]}`,
	} {
		if err := update(raw); err == nil {
			t.Fatalf("update with %s must fail", raw)
		}
		assertStored(three)
		if got := videoCode(); got != http.StatusForbidden {
			t.Fatalf("failed update (%s) changed auth behaviour: got %d", raw, got)
		}
	}

	// 显式空切片：清空为「不限」，video 变成允许。
	if err := update(`{"name":"three families","endpoint_families":[]}`); err != nil {
		t.Fatalf("update with an empty slice: %v", err)
	}
	assertStored(nil)
	if got := videoCode(); got != http.StatusNoContent {
		t.Fatalf("cleared key must reach video, got %d", got)
	}

	// 基线现在是「不限」：这次报错既不许把它改回受限，也不许写入别的值。
	if err := update(`{"name":"three families","endpoint_families":["telegram"]}`); err == nil {
		t.Fatalf("update with an unknown family on an unrestricted key must fail")
	}
	assertStored(nil)
	if got := videoCode(); got != http.StatusNoContent {
		t.Fatalf("failed update changed the unrestricted baseline: got %d", got)
	}

	// 建 Key 走同一份校验：未知值拒，且一把 Key 都注册不进去。
	bad := model.APIKey{UserID: user.ID, Name: "junk family", APIKey: "sk-moxia-create-junk-family", Enabled: true,
		EndpointFamilies: []model.APIKeyEndpointFamily{model.APIKeyEndpointFamilyOpenAICompatible, "telegram"}}
	if err := op.APIKeyCreate(&bad, ctx); err == nil {
		t.Fatalf("create with an unknown family must fail")
	}
	if _, err := op.APIKeyGetByAPIKey("sk-moxia-create-junk-family", ctx); err == nil {
		t.Fatalf("rejected create registered a key")
	}
}

// 访客 Key 的协议三态：create 上 nil 与空切片都落成「不限」，update 上 nil 保留、空切片清空。
// 每一步都双读库与缓存（不能只验缓存），清空之后还要重载一次缓存再验真鉴权。
func TestGuestKeyEndpointFamiliesTriState(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	admin := createMiddlewareAuthUser(t, ctx)
	seedGuestKeyFamilyModel(t, ctx, "m-family")
	expire := time.Now().Add(time.Hour).Unix()
	create := func(name, secret string, families []model.APIKeyEndpointFamily) model.APIKey {
		key, err := op.GuestKeyCreate(model.GuestKeyRequest{Name: name, Models: []string{"m-family"}, ExpireAt: expire,
			MaxCost: 1, EndpointFamilies: families}, secret, admin, ctx)
		if err != nil {
			t.Fatalf("create guest key %q: %v", name, err)
		}
		return key
	}
	// families 一律经真实请求 JSON 解码：缺省 = nil（保留）、[] = 清空、数组 = 白名单。
	update := func(req model.GuestKeyRequest, rawFamilies string) (model.APIKey, error) {
		req.EndpointFamilies = decodeFamilies(t, rawFamilies)
		return op.GuestKeyUpdate(req, admin, ctx)
	}
	// 库行与缓存双读：只验缓存会漏掉「缓存改了没落库」。
	assertStored := func(keyID int, want []model.APIKeyEndpointFamily) {
		t.Helper()
		var row model.APIKey
		if err := db.GetDB().WithContext(ctx).First(&row, keyID).Error; err != nil {
			t.Fatalf("read stored guest key %d: %v", keyID, err)
		}
		assertEndpointFamilies(t, row.EndpointFamilies, want)
		cached, err := op.GuestKeyGet(keyID, admin, ctx)
		if err != nil {
			t.Fatalf("get cached guest key %d: %v", keyID, err)
		}
		assertEndpointFamilies(t, cached.EndpointFamilies, want)
	}
	router := newFamilyMatrixAuthRouter()
	code := func(secret, target string) int {
		return performAuthRequest(router, http.MethodPost, target, "Authorization", "Bearer "+secret).Code
	}
	chat, video := "/v1/chat/completions", "/v1/videos"

	// create 的 nil / 空切片：都落成「不限」，库与缓存都必须是空列表。
	for name, families := range map[string][]model.APIKeyEndpointFamily{
		"nil":   nil,
		"empty": {},
	} {
		key := create("guest "+name, "sk-moxia-guest-family-"+name, families)
		assertStored(key.ID, nil)
		if code(key.APIKey, chat) != http.StatusNoContent || code(key.APIKey, video) != http.StatusNoContent {
			t.Fatalf("%s: unrestricted guest key must reach chat and video", name)
		}
	}

	// create 的白名单：video 专属只过 video；chat 专属建好后先过 chat（正控制），再拒 video。
	videoOnly := create("guest video only", "sk-moxia-guest-family-video", []model.APIKeyEndpointFamily{model.APIKeyEndpointFamilyVideo})
	assertStored(videoOnly.ID, []model.APIKeyEndpointFamily{model.APIKeyEndpointFamilyVideo})
	if got := code(videoOnly.APIKey, video); got != http.StatusNoContent {
		t.Fatalf("video-only guest key must reach video, got %d", got)
	}
	rec := performAuthRequest(router, http.MethodPost, chat, "Authorization", "Bearer "+videoOnly.APIKey)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("video-only guest key must not reach chat, got %d body %s", rec.Code, rec.Body.String())
	}
	assertResponseErrorCode(t, rec, "endpoint_not_allowed")

	chatFamilies := []model.APIKeyEndpointFamily{model.APIKeyEndpointFamilyOpenAICompatible}
	chatOnly := create("guest chat only", "sk-moxia-guest-family-chat", chatFamilies)
	assertStored(chatOnly.ID, chatFamilies)
	if got := code(chatOnly.APIKey, chat); got != http.StatusNoContent {
		t.Fatalf("chat-only guest key must reach chat, got %d", got)
	}
	rec = performAuthRequest(router, http.MethodPost, video, "Authorization", "Bearer "+chatOnly.APIKey)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("chat-only guest key must not reach video, got %d body %s", rec.Code, rec.Body.String())
	}
	assertResponseErrorCode(t, rec, "endpoint_not_allowed")

	// create 的未知值：报错，而且一把新的访客 Key 都没建出来。
	before, err := op.GuestKeyList(admin, ctx)
	if err != nil {
		t.Fatalf("list guest keys: %v", err)
	}
	junk := model.GuestKeyRequest{Name: "guest junk", Models: []string{"m-family"}, ExpireAt: expire, MaxCost: 1,
		EndpointFamilies: []model.APIKeyEndpointFamily{model.APIKeyEndpointFamilyVideo, "telegram"}}
	if _, err := op.GuestKeyCreate(junk, "sk-moxia-guest-family-junk", admin, ctx); err == nil {
		t.Fatalf("guest create with an unknown family must fail")
	}
	after, err := op.GuestKeyList(admin, ctx)
	if err != nil {
		t.Fatalf("list guest keys after rejected create: %v", err)
	}
	if len(after) != len(before) {
		t.Fatalf("rejected guest create added a key: %d -> %d", len(before), len(after))
	}

	// update 的 nil：库与缓存都保留原 chat 白名单，video 仍 403。
	base := model.GuestKeyRequest{ID: chatOnly.ID, Name: chatOnly.Name, Models: []string{"m-family"}, ExpireAt: expire, MaxCost: 1}
	if _, err := update(base, `{"name":"guest chat only"}`); err != nil {
		t.Fatalf("update guest key with nil families: %v", err)
	}
	assertStored(chatOnly.ID, chatFamilies)
	if got := code(chatOnly.APIKey, video); got != http.StatusForbidden {
		t.Fatalf("nil update widened a chat-only guest key, got %d", got)
	}

	// update 的显式空切片：库与缓存都空；重载缓存后 video 仍放行（证明真的落库了）。
	if _, err := update(base, `{"name":"guest chat only","endpoint_families":[]}`); err != nil {
		t.Fatalf("update guest key with an empty slice: %v", err)
	}
	assertStored(chatOnly.ID, nil)
	if got := code(chatOnly.APIKey, video); got != http.StatusNoContent {
		t.Fatalf("cleared guest key must reach video, got %d", got)
	}
	if err := op.InitCache(); err != nil {
		t.Fatalf("reload caches: %v", err)
	}
	if got := code(chatOnly.APIKey, video); got != http.StatusNoContent {
		t.Fatalf("cleared guest key must still reach video after a cache reload, got %d", got)
	}

	// update 的未知值：请求体同时改了 Name / Note / 上限 / 过期，报错后库与缓存的整组字段
	// 都必须还是基线（不能写一半再报错），真鉴权也不得扩权。
	changing := model.GuestKeyRequest{ID: videoOnly.ID, Name: "renamed", Note: "note changed",
		Models: []string{"m-family"}, ExpireAt: expire + 600, MaxCost: 9.5}
	if _, err := update(changing, `{"name":"renamed","endpoint_families":["telegram"]}`); err == nil {
		t.Fatalf("guest update with an unknown family must fail")
	}
	assertBaseline := func(source string, row model.APIKey) {
		t.Helper()
		if row.Name != videoOnly.Name || row.Note != videoOnly.Note || row.SupportedModels != videoOnly.SupportedModels ||
			row.MaxCost != videoOnly.MaxCost || row.ExpireAt != videoOnly.ExpireAt {
			t.Fatalf("%s: failed guest update changed fields: %#v", source, row)
		}
		assertEndpointFamilies(t, row.EndpointFamilies, []model.APIKeyEndpointFamily{model.APIKeyEndpointFamilyVideo})
	}
	var storedRow model.APIKey
	if err := db.GetDB().WithContext(ctx).First(&storedRow, videoOnly.ID).Error; err != nil {
		t.Fatalf("read stored guest key: %v", err)
	}
	assertBaseline("db", storedRow)
	cachedRow, err := op.GuestKeyGet(videoOnly.ID, admin, ctx)
	if err != nil {
		t.Fatalf("read cached guest key: %v", err)
	}
	assertBaseline("cache", cachedRow)
	if got := code(videoOnly.APIKey, video); got != http.StatusNoContent {
		t.Fatalf("failed guest update changed video auth, got %d", got)
	}
	rec = performAuthRequest(router, http.MethodPost, chat, "Authorization", "Bearer "+videoOnly.APIKey)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("failed guest update widened the key to chat, got %d body %s", rec.Code, rec.Body.String())
	}
	assertResponseErrorCode(t, rec, "endpoint_not_allowed")
}
