package relay

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/relay/balancer"
	"github.com/zhizhishu/octopus/internal/server/middleware"
	"github.com/zhizhishu/octopus/internal/transformer/inbound"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

// 下游限速两层（per-key / per-user RPM，next-1129b 第 1 件）的行为截图：
//
//	a. Key 超限 → 429 + Retry-After（头与 body 同秒数）+ code key_rpm_limit_exceeded；
//	   同用户的**另一把** Key 不受影响（每把 Key 自己一条滑动窗口）。
//	b. 用户超限 → 429 + code user_rpm_limit_exceeded；用户级是「全 Key 合计」，
//	   换一把 Key 也照样拒；**另一个**用户不受影响。
//	c. 0 = 不限：两层都不配时连续请求全部放行。
//	d. 窗口滑动后恢复：60 秒滑过去，同一把 Key 又能进。
//	e. 超限不熔断、不换渠道：上游只被打到超限前那次，第二候选零命中，
//	   渠道熔断/软冷却/失败计数一个都不动。
//
// 顺带守住「上下文键同值」：middleware 写、relay 读的是同一个字符串。

const downstreamRPMModel = "downstream-rpm-model"

// setupDownstreamRPMDB 起一套干净库 + 清空两层窗口（用例之间不串味）。
func setupDownstreamRPMDB(t *testing.T) context.Context {
	t.Helper()
	ctx := setupRelayChannelGateDB(t)
	ResetDownstreamRPMLimits()
	t.Cleanup(ResetDownstreamRPMLimits)
	return ctx
}

// freezeDownstreamRPMClock 把窗口时钟钉在起点，返回拨表函数：用例把表拨过 60 秒，
// 不必真等一分钟（窗口清理与 Retry-After 都读同一个时钟）。
func freezeDownstreamRPMClock(t *testing.T) func(time.Duration) {
	t.Helper()
	base := time.Now()
	var mu sync.Mutex
	current := base
	downstreamRPMNow = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return current
	}
	t.Cleanup(func() { downstreamRPMNow = time.Now })
	return func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		current = base.Add(d)
	}
}

// seedDownstreamRPMUser 建一个能跑通转发链的用户。
func seedDownstreamRPMUser(t *testing.T, ctx context.Context, name string) dbmodel.User {
	t.Helper()
	user, err := op.UserCreate(dbmodel.UserCreateRequest{
		Username: fmt.Sprintf("%s-%d", name, time.Now().UnixNano()),
		Password: "test-password-123",
		Role:     dbmodel.UserRoleUser,
		Status:   dbmodel.UserStatusActive,
		Balance:  100,
	}, ctx)
	if err != nil {
		t.Fatalf("create user %s: %v", name, err)
	}
	return user
}

// seedDownstreamRPMKey 建一把属于 user 的 Key；maxRPM 落到 api_keys.max_rpm（与页面
// 「RPM 上限（0=不限）」同一个列）。返回落库后的 Key。
func seedDownstreamRPMKey(t *testing.T, ctx context.Context, userID int, name string, maxRPM int) dbmodel.APIKey {
	t.Helper()
	key := &dbmodel.APIKey{
		UserID:  userID,
		Name:    name,
		APIKey:  fmt.Sprintf("sk-octopus-drpm-%d", time.Now().UnixNano()),
		Enabled: true,
		MaxRPM:  maxRPM,
	}
	if err := op.APIKeyCreate(key, ctx); err != nil {
		t.Fatalf("create key %s: %v", name, err)
	}
	return *key
}

// downstreamRPMChannel 建一条能命中上游的 chat 渠道。
func downstreamRPMChannel(t *testing.T, ctx context.Context, name, upstreamURL string, priority int) dbmodel.Channel {
	t.Helper()
	channel := dbmodel.Channel{
		Name:     name,
		Type:     outbound.OutboundTypeOpenAIChat,
		Enabled:  true,
		Model:    downstreamRPMModel,
		BaseUrls: []dbmodel.BaseUrl{{URL: upstreamURL}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: name + "-key"}},
		Priority: priority,
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel %s: %v", name, err)
	}
	return channel
}

// downstreamRPMCaller 是一次请求的「下游身份 + 两侧上限」：上限由 APIKeyAuth 从
// api_keys.max_rpm / users.max_rpm 写进上下文，这里直接写同一批键。
type downstreamRPMCaller struct {
	keyID     int
	userID    int
	keyLimit  int
	userLimit int
}

// doDownstreamRPMChatRequest 打一次非流式 chat。返回状态码 / body / 响应头。
func doDownstreamRPMChatRequest(t *testing.T, caller downstreamRPMCaller) (int, string, http.Header) {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{
		"model":"`+downstreamRPMModel+`",
		"messages":[{"role":"user","content":"ping"}]
	}`))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set("api_key_id", caller.keyID)
	c.Set("user_id", caller.userID)
	c.Set("request_ip", "127.0.0.1")
	c.Set(apiKeyRPMLimitContextKey, caller.keyLimit)
	c.Set(userRPMLimitContextKey, caller.userLimit)
	Handler(inbound.InboundTypeOpenAIChat, c)
	return rec.Code, rec.Body.String(), rec.Header()
}

// mustDownstreamRPMOK 断言请求被正常转发。
func mustDownstreamRPMOK(t *testing.T, what string, caller downstreamRPMCaller) {
	t.Helper()
	code, body, _ := doDownstreamRPMChatRequest(t, caller)
	if code != http.StatusOK {
		t.Fatalf("%s must be forwarded, got %d: %s", what, code, body)
	}
}

// assertDownstreamRPMRejected 断言「当场 429 + Retry-After 头 + body 带同一个秒数 + 对应 code」。
func assertDownstreamRPMRejected(t *testing.T, what string, caller downstreamRPMCaller, wantCode string) {
	t.Helper()
	code, body, header := doDownstreamRPMChatRequest(t, caller)
	if code != http.StatusTooManyRequests {
		t.Fatalf("%s must be 429, got %d: %s", what, code, body)
	}
	retryAfter := strings.TrimSpace(header.Get("Retry-After"))
	if retryAfter == "" {
		t.Fatalf("%s: 429 without a Retry-After header, body = %s", what, body)
	}
	seconds, err := strconv.Atoi(retryAfter)
	if err != nil || seconds < 1 {
		t.Fatalf("%s: Retry-After = %q, want a positive integer number of seconds", what, retryAfter)
	}
	if !strings.Contains(body, wantCode) {
		t.Fatalf("%s: body must carry code %q, got %s", what, wantCode, body)
	}
	if want := "retry after " + retryAfter + "s"; !strings.Contains(body, want) {
		t.Fatalf("%s: body must carry the same retry-after seconds as the header (%q), got %s", what, want, body)
	}
	// 这道闸绝不能落到「渠道忙」那个终态上：那是渠道 RPM/并发位的口径。
	if strings.Contains(body, channelRateLimitedCode) {
		t.Fatalf("%s: downstream rpm rejection must not be labeled %q, got %s", what, channelRateLimitedCode, body)
	}
}

// —— 上下文键同值：middleware 写、relay 读的是同一个字符串 ——
func TestDownstreamRPMContextKeysMatchMiddleware(t *testing.T) {
	if apiKeyRPMLimitContextKey != middleware.APIKeyRPMLimitContextKey {
		t.Fatalf("relay reads %q but APIKeyAuth writes %q", apiKeyRPMLimitContextKey, middleware.APIKeyRPMLimitContextKey)
	}
	if userRPMLimitContextKey != middleware.UserRPMLimitContextKey {
		t.Fatalf("relay reads %q but APIKeyAuth writes %q", userRPMLimitContextKey, middleware.UserRPMLimitContextKey)
	}
}

// —— a：Key 超限只拦这把 Key，同用户另一把 Key 不受影响；上游只被打到超限前那次 ——
func TestDownstreamKeyRPMRejectsOnlyThatKey(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupDownstreamRPMDB(t)
	freezeDownstreamRPMClock(t)

	user := seedDownstreamRPMUser(t, ctx, "drpm-key-user")
	keyA := seedDownstreamRPMKey(t, ctx, user.ID, "drpm-key-a", 2)
	keyB := seedDownstreamRPMKey(t, ctx, user.ID, "drpm-key-b", 0)

	// 列本身得存得住：「RPM 上限」是跟着 Key 走的一项配置（0 = 不限）。
	if reloaded, err := op.APIKeyGet(keyA.ID, ctx); err != nil || reloaded.MaxRPM != 2 {
		t.Fatalf("api_keys.max_rpm must round-trip through create/list, got %+v err=%v", reloaded, err)
	}

	up := newGateUpstream(t, http.StatusOK, 0)
	downstreamRPMChannel(t, ctx, "drpm-key-channel", up.URL, 1)

	callerA := downstreamRPMCaller{keyID: keyA.ID, userID: user.ID, keyLimit: 2}
	mustDownstreamRPMOK(t, "key A request 1", callerA)
	mustDownstreamRPMOK(t, "key A request 2", callerA)
	assertDownstreamRPMRejected(t, "key A request 3 (rpm full)", callerA, downstreamRPMKeyCode)
	// 被拒的那次不占名额：再打一次还是 429（不会把窗口越撑越满，也不会漏过）。
	assertDownstreamRPMRejected(t, "key A request 4 (still full)", callerA, downstreamRPMKeyCode)

	// 同一用户的另一把 Key：自己的窗口，第一个请求照样过。
	callerB := downstreamRPMCaller{keyID: keyB.ID, userID: user.ID, keyLimit: 2}
	mustDownstreamRPMOK(t, "key B request 1 (independent window)", callerB)

	// 上游只被打了 A 的两次 + B 的一次；被拒的两次一次都没打到上游。
	if hits := up.hitCount(); hits != 3 {
		t.Fatalf("upstream hits = %d, want 3 (2 from key A before its limit + 1 from key B): rejections must never reach upstream", hits)
	}
}

// —— b：用户超限拒（跨 Key 合计），另一个用户不受影响 ——
func TestDownstreamUserRPMRejectsOnlyThatUser(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupDownstreamRPMDB(t)
	freezeDownstreamRPMClock(t)

	userA := seedDownstreamRPMUser(t, ctx, "drpm-user-a")
	keyA1 := seedDownstreamRPMKey(t, ctx, userA.ID, "drpm-user-a-key1", 0)
	keyA2 := seedDownstreamRPMKey(t, ctx, userA.ID, "drpm-user-a-key2", 0)
	userB := seedDownstreamRPMUser(t, ctx, "drpm-user-b")
	keyB := seedDownstreamRPMKey(t, ctx, userB.ID, "drpm-user-b-key1", 0)

	up := newGateUpstream(t, http.StatusOK, 0)
	downstreamRPMChannel(t, ctx, "drpm-user-channel", up.URL, 1)

	// 用户 A 的上限是「全 Key 合计 2」：key1 打一次、key2 打一次，第三下换回 key1 也拒。
	mustDownstreamRPMOK(t, "user A key1 request 1", downstreamRPMCaller{keyID: keyA1.ID, userID: userA.ID, userLimit: 2})
	mustDownstreamRPMOK(t, "user A key2 request 1", downstreamRPMCaller{keyID: keyA2.ID, userID: userA.ID, userLimit: 2})
	assertDownstreamRPMRejected(t, "user A key1 request 2 (user rpm full, spans keys)",
		downstreamRPMCaller{keyID: keyA1.ID, userID: userA.ID, userLimit: 2}, downstreamRPMUserCode)

	// 另一个用户：自己的窗口，不受 A 的影响。
	mustDownstreamRPMOK(t, "user B request 1 (independent window)",
		downstreamRPMCaller{keyID: keyB.ID, userID: userB.ID, userLimit: 2})

	if hits := up.hitCount(); hits != 3 {
		t.Fatalf("upstream hits = %d, want 3 (A's 2 admitted requests + B's 1): the rejected request must never reach upstream", hits)
	}
}

// —— c：0 = 不限，两层都不配就一路放行 ——
func TestDownstreamRPMZeroMeansUnlimited(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupDownstreamRPMDB(t)
	freezeDownstreamRPMClock(t)

	user := seedDownstreamRPMUser(t, ctx, "drpm-unlimited-user")
	key := seedDownstreamRPMKey(t, ctx, user.ID, "drpm-unlimited-key", 0)
	up := newGateUpstream(t, http.StatusOK, 0)
	downstreamRPMChannel(t, ctx, "drpm-unlimited-channel", up.URL, 1)

	caller := downstreamRPMCaller{keyID: key.ID, userID: user.ID, keyLimit: 0, userLimit: 0}
	for i := 1; i <= 5; i++ {
		mustDownstreamRPMOK(t, fmt.Sprintf("unlimited request %d", i), caller)
	}
	if hits := up.hitCount(); hits != 5 {
		t.Fatalf("upstream hits = %d, want 5 (0 = unlimited must not block anything)", hits)
	}
}

// —— d：窗口滑动后恢复：60 秒滑过去，同一把 Key 又能进 ——
func TestDownstreamRPMWindowSlidesAfterAMinute(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupDownstreamRPMDB(t)
	travel := freezeDownstreamRPMClock(t)

	user := seedDownstreamRPMUser(t, ctx, "drpm-slide-user")
	key := seedDownstreamRPMKey(t, ctx, user.ID, "drpm-slide-key", 1)
	up := newGateUpstream(t, http.StatusOK, 0)
	downstreamRPMChannel(t, ctx, "drpm-slide-channel", up.URL, 1)

	caller := downstreamRPMCaller{keyID: key.ID, userID: user.ID, keyLimit: 1}
	mustDownstreamRPMOK(t, "first request inside the window", caller)
	assertDownstreamRPMRejected(t, "second request inside the window", caller, downstreamRPMKeyCode)

	// 只滑过一半：还在窗口里，继续拒。
	travel(30 * time.Second)
	assertDownstreamRPMRejected(t, "request 30s later (still inside the 60s window)", caller, downstreamRPMKeyCode)

	// 滑过 60 秒：最早那笔记账出窗，名额回来了。
	travel(61 * time.Second)
	mustDownstreamRPMOK(t, "request 61s later (window slid past the first mark)", caller)

	if hits := up.hitCount(); hits != 2 {
		t.Fatalf("upstream hits = %d, want 2 (one before the limit, one after the window slid)", hits)
	}
}

// —— e：超限不熔断、不计渠道失败、不换渠道 ——
func TestDownstreamRPMRejectionNeverTouchesChannelOrFailover(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupDownstreamRPMDB(t)
	freezeDownstreamRPMClock(t)

	user := seedDownstreamRPMUser(t, ctx, "drpm-nobreaker-user")
	key := seedDownstreamRPMKey(t, ctx, user.ID, "drpm-nobreaker-key", 1)

	upFirst := newGateUpstream(t, http.StatusOK, 0)
	upSecond := newGateUpstream(t, http.StatusOK, 0)
	channelFirst := downstreamRPMChannel(t, ctx, "drpm-nobreaker-first", upFirst.URL, 1)
	downstreamRPMChannel(t, ctx, "drpm-nobreaker-second", upSecond.URL, 2)

	caller := downstreamRPMCaller{keyID: key.ID, userID: user.ID, keyLimit: 1}
	mustDownstreamRPMOK(t, "first request (admitted)", caller)
	assertDownstreamRPMRejected(t, "second request (key rpm full)", caller, downstreamRPMKeyCode)

	// 第一候选只被打了准入的那一次；第二个候选一次都没被摸到（没有换渠道）。
	if hits := upFirst.hitCount(); hits != 1 {
		t.Fatalf("first upstream hits = %d, want 1", hits)
	}
	if hits := upSecond.hitCount(); hits != 0 {
		t.Fatalf("second upstream hits = %d, want 0: a downstream rpm rejection must not fail over to another channel", hits)
	}

	// 渠道状态一个都没动：没熔断、没软冷却、失败计数还是 0（超限不计渠道失败）。
	if status := balancer.SnapshotChannel(channelFirst.ID); status.Tripped || status.OpenKeys != 0 {
		t.Fatalf("downstream rpm rejection tripped the channel breaker: %+v", status)
	}
	snap := balancer.SnapshotRoutingRuntime(channelFirst.ID, downstreamRPMModel, channelFirst.Keys, false)
	if snap.RequestFailed != 0 || snap.CooldownRemainingMs != 0 || snap.CircuitTripped {
		t.Fatalf("downstream rpm rejection must not record a channel failure / cooldown / circuit: %+v", snap)
	}
	if snap.Attempts != 1 {
		t.Fatalf("channel attempts = %d, want 1 (the rejection never became an attempt)", snap.Attempts)
	}
}
