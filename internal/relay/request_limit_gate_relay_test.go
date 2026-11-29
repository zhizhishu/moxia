package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/server/middleware"
	"github.com/zhizhishu/octopus/internal/transformer/inbound"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

// 「用户 × 方案 请求次数限制」的统一入口覆盖（next-1129b 第 3 件 / SWE-2 高危 H1）。
//
// 闸门挂在 middleware.APIKeyAuth 里，所以**所有**挂 APIKeyAuth 的出口自动受管：
// 除 chat/responses/messages/gemini 主链之外，图片、视频、MJ、统一任务、实时语音、
// raw 透传都过同一道闸。改前只有 relay.go 主链一条路受管，等于大半流量无限打。
//
// 两个用例各钉一条非主链：超限 429 + Retry-After，**上游一次都没被调用**
// （各自的上游 hitCount 必须原封不动）。
//
// 计数口径：准入即记账（第一个放行的请求就把名额用掉），所以这里先用一次正常的 chat
// 吃掉唯一名额，再打被测端点——不用伪造第二个候选。

const (
	requestLimitChatModel = "rl-chat-model"
	requestLimitImgModel  = "rl-image-model"
	requestLimitRawModel  = "rl-raw-model"
)

// seedRequestLimitUser 建一个管理员用户：管理员不过余额闸，测试只关心次数限制。
func seedRequestLimitUser(t *testing.T, ctx context.Context) dbmodel.User {
	t.Helper()
	user, err := op.UserCreate(dbmodel.UserCreateRequest{
		Username: fmt.Sprintf("rl-user-%d", time.Now().UnixNano()),
		Password: "test-password-123",
		Role:     dbmodel.UserRoleAdmin,
		Status:   dbmodel.UserStatusActive,
	}, ctx)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	return user
}

// seedRequestLimitKey 建一把属于 user 的 Key（不限协议族 = 全部端点都能调）。
func seedRequestLimitKey(t *testing.T, ctx context.Context, userID int, secret string) dbmodel.APIKey {
	t.Helper()
	key := &dbmodel.APIKey{
		UserID:  userID,
		Name:    "request-limit-gate",
		APIKey:  secret,
		Enabled: true,
	}
	if err := op.APIKeyCreate(key, ctx); err != nil {
		t.Fatalf("create api key: %v", err)
	}
	return *key
}

// setRequestLimitGate 写全站默认那一层（窗口 1 分钟，只给 maxRequests 个名额）。
func setRequestLimitGate(t *testing.T, maxRequests int) {
	t.Helper()
	raw, err := json.Marshal(dbmodel.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: maxRequests})
	if err != nil {
		t.Fatalf("marshal request limit: %v", err)
	}
	if err := op.SettingSetString(dbmodel.SettingKeyUserRequestLimit, string(raw)); err != nil {
		t.Fatalf("set %s: %v", dbmodel.SettingKeyUserRequestLimit, err)
	}
}

// requestLimitGateRouter 是一个真实挂 APIKeyAuth 的 v1 路由：主链 + 被测端点。
func requestLimitGateRouter(extraPath string, extra gin.HandlerFunc) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	v1 := router.Group("/v1")
	v1.Use(middleware.APIKeyAuth())
	v1.POST("/chat/completions", func(c *gin.Context) { Handler(inbound.InboundTypeOpenAIChat, c) })
	v1.POST(extraPath, extra)
	return router
}

func postRequestLimitGate(t *testing.T, router *gin.Engine, path, secret, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+secret)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// consumeOnlyRequestLimitSlot 用一次正常 chat 把唯一名额用掉，并断言它真的变成了一次上游调用。
func consumeOnlyRequestLimitSlot(t *testing.T, router *gin.Engine, secret string, chatUpstream *gateUpstream) {
	t.Helper()
	rec := postRequestLimitGate(t, router, "/v1/chat/completions", secret, `{
		"model":"`+requestLimitChatModel+`",
		"messages":[{"role":"user","content":"ping"}]
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("the admitted chat request must be forwarded, got %d: %s", rec.Code, rec.Body.String())
	}
	if hits := chatUpstream.hitCount(); hits != 1 {
		t.Fatalf("chat upstream hits = %d, want 1", hits)
	}
}

// assertRequestLimitRejected 断言「429 + Retry-After + request_limited」，且上游零调用。
func assertRequestLimitRejected(t *testing.T, what string, rec *httptest.ResponseRecorder, upstream *gateUpstream, wantUpstreamHits int) {
	t.Helper()
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("%s must be 429, got %d: %s", what, rec.Code, rec.Body.String())
	}
	retryAfter := strings.TrimSpace(rec.Header().Get("Retry-After"))
	if seconds, err := strconv.Atoi(retryAfter); err != nil || seconds < 1 {
		t.Fatalf("%s: Retry-After must be a positive integer number of seconds, got %q", what, retryAfter)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "request_limited") {
		t.Fatalf("%s: body must carry code request_limited, got %s", what, body)
	}
	if !strings.Contains(body, "retry after "+retryAfter+"s") {
		t.Fatalf("%s: body must carry the same retry-after seconds as the header (%q), got %s", what, retryAfter, body)
	}
	if hits := upstream.hitCount(); hits != wantUpstreamHits {
		t.Fatalf("%s: %d upstream hit(s), want %d — a limited request must never reach an upstream", what, hits, wantUpstreamHits)
	}
}

// 图片路径：/v1/images/generations 挂 APIKeyAuth，统过同一道闸 → 超限 429、上游零调用。
func TestRequestLimitGateCoversImageEndpoint(t *testing.T) {
	ctx := setupRelayErrorDB(t)
	middleware.ResetRequestLimits()
	t.Cleanup(middleware.ResetRequestLimits)

	user := seedRequestLimitUser(t, ctx)
	key := seedRequestLimitKey(t, ctx, user.ID, "sk-octopus-rl-image")
	setRequestLimitGate(t, 1)

	chatUpstream := newGateUpstream(t, http.StatusOK, 0)
	createPathTestChannel(t, ctx, "rl-image-chat", outbound.OutboundTypeOpenAIChat, chatUpstream.URL, requestLimitChatModel, nil)
	// 图片渠道：模型名与 chat 不同，保证「图片上游一次没打」这条断言不会被换家污染。
	imageUpstream := newGateUpstream(t, http.StatusOK, 0)
	createPathTestChannel(t, ctx, "rl-image-images", outbound.OutboundTypeOpenAIChat, imageUpstream.URL, requestLimitImgModel, nil)

	router := requestLimitGateRouter("/images/generations", func(c *gin.Context) {
		ImagesHandler("/images/generations", c)
	})

	consumeOnlyRequestLimitSlot(t, router, key.APIKey, chatUpstream)

	rec := postRequestLimitGate(t, router, "/v1/images/generations", key.APIKey, `{
		"model":"`+requestLimitImgModel+`",
		"prompt":"a cat"
	}`)
	assertRequestLimitRejected(t, "image request over the limit", rec, imageUpstream, 0)
}

// raw 透传路径（/v1/completions）：同样挂 APIKeyAuth → 超限 429、上游零调用。
// 这条路径改前完全绕过限速（H1 点名的 raw 协议族）。
func TestRequestLimitGateCoversRawProtocolEndpoint(t *testing.T) {
	ctx := setupRelayErrorDB(t)
	middleware.ResetRequestLimits()
	t.Cleanup(middleware.ResetRequestLimits)

	user := seedRequestLimitUser(t, ctx)
	key := seedRequestLimitKey(t, ctx, user.ID, "sk-octopus-rl-raw")
	setRequestLimitGate(t, 1)

	chatUpstream := newGateUpstream(t, http.StatusOK, 0)
	createPathTestChannel(t, ctx, "rl-raw-chat", outbound.OutboundTypeOpenAIChat, chatUpstream.URL, requestLimitChatModel, nil)
	rawUpstream := newGateUpstream(t, http.StatusOK, 0)
	createPathTestChannel(t, ctx, "rl-raw-completions", outbound.OutboundTypeOpenAIChat, rawUpstream.URL, requestLimitRawModel, nil)

	router := requestLimitGateRouter("/completions", func(c *gin.Context) {
		RawProtocolHandler(RawProtocolOptions{Endpoint: "/completions", Name: "completions"}, c)
	})

	consumeOnlyRequestLimitSlot(t, router, key.APIKey, chatUpstream)

	rec := postRequestLimitGate(t, router, "/v1/completions", key.APIKey, `{
		"model":"`+requestLimitRawModel+`",
		"prompt":"ping",
		"max_tokens":8
	}`)
	assertRequestLimitRejected(t, "raw completions request over the limit", rec, rawUpstream, 0)
}
