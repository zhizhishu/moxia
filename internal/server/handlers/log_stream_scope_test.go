package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay"
	"github.com/zhizhishu/moxia/internal/server/middleware"
)

// 已建立的实时流必须跟着权限变化走（C01）。
//
// 【旧缺陷】连接建立时把签票时的 IsAdmin 冻结在闭包里，之后不再复核：管理员被降级
// 或停用后，那条连接继续按全站范围交付别人的请求与调度诊断——撤权撤不掉。
// 现在的契约是：每帧 + 每次心跳重读权威角色/启用状态；停用关连接，降级立即收敛为
// 「仅本人 + 脱敏投影」。这一组钉住这两条。

// withLiveHeartbeat 把心跳压到毫秒级（生产 15s），让测试在几百毫秒内覆盖两次心跳。
func withLiveHeartbeat(t *testing.T, interval time.Duration) {
	t.Helper()
	previous := relayLogLiveHeartbeatInterval
	relayLogLiveHeartbeatInterval = interval
	previousLog := relayLogStreamHeartbeatInterval
	relayLogStreamHeartbeatInterval = interval
	t.Cleanup(func() {
		relayLogLiveHeartbeatInterval = previous
		relayLogStreamHeartbeatInterval = previousLog
	})
}

func setupLiveStreamDB(t *testing.T) context.Context {
	t.Helper()
	gin.SetMode(gin.TestMode)
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "octopus.db"), false); err != nil {
		t.Fatalf("init db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := op.UserInit(); err != nil {
		t.Fatalf("init users: %v", err)
	}
	if err := op.InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	return context.Background()
}

func newLiveStreamTestUser(t *testing.T, ctx context.Context, role model.UserRole) model.User {
	t.Helper()
	user, err := op.UserCreate(model.UserCreateRequest{
		Username: "live-stream-" + string(role) + "-" + t.Name(),
		Password: "test-password-123",
		Role:     role,
		Status:   model.UserStatusActive,
	}, ctx)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	return user
}

func patchLiveStreamUser(t *testing.T, ctx context.Context, req model.UserPatchRequest) {
	t.Helper()
	if _, err := op.UserPatch(req, 0, ctx); err != nil {
		t.Fatalf("patch user: %v", err)
	}
}

// 降级后（连接仍在）的归属判定只认当前角色：别人的行一律不下发，自己的行仍可见。
func TestLiveStreamViewerDowngradesAfterDemotion(t *testing.T) {
	ctx := setupLiveStreamDB(t)
	admin := newLiveStreamTestUser(t, ctx, model.UserRoleAdmin)
	other := newLiveStreamTestUser(t, ctx, model.UserRoleUser)

	viewer := newLiveStreamViewer(admin.ID, true)
	otherRow := &relay.RequestState{UserID: other.ID}
	if !viewer.allow(otherRow) {
		t.Fatal("an admin connection must see other users' live rows")
	}

	role := model.UserRoleUser
	patchLiveStreamUser(t, ctx, model.UserPatchRequest{ID: admin.ID, Role: &role})

	alive, changed := viewer.observe(ctx)
	if !alive {
		t.Fatal("a demoted (but still active) user must keep the connection")
	}
	if !changed || viewer.isAdmin {
		t.Fatalf("viewer.isAdmin = %v after demotion, want false (role change reported)", viewer.isAdmin)
	}
	if viewer.allow(otherRow) {
		t.Fatal("a demoted connection must stop receiving other users' rows")
	}
	if !viewer.allow(&relay.RequestState{UserID: admin.ID}) {
		t.Fatal("a demoted connection must still receive its own rows")
	}
}

// 停用后 ≤2 个心跳内关闭连接，并给客户端一帧可读的撤销注释。
func TestLogStreamSSEClosesAfterUserDisabled(t *testing.T) {
	ctx := setupLiveStreamDB(t)
	withLiveHeartbeat(t, 20*time.Millisecond)
	admin := newLiveStreamTestUser(t, ctx, model.UserRoleAdmin)

	token, err := op.RelayLogStreamTokenCreate(admin.ID, model.RelayLogScope{}, true)
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	requestCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec := newCountingRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/log/stream-state?token="+token, nil).WithContext(requestCtx)

	done := make(chan struct{})
	go func() {
		LogStreamSSE(c)
		close(done)
	}()
	waitForFlush(t, rec)

	// 停用（而不是降级）：连接必须关掉，不能只是缩范围——停用账号不该继续持有长连接。
	status := model.UserStatusDisabled
	patchLiveStreamUser(t, ctx, model.UserPatchRequest{ID: admin.ID, Status: &status})

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("SSE handler did not close the connection after the user was disabled")
	}
	if body := rec.text(); !strings.Contains(body, "session_revoked") {
		t.Fatalf("stream body = %q, want a session_revoked comment before closing", body)
	}
}

// 降级不关连接（用户还能看自己的），但要让客户端重拉快照，避免手里留着全站旧行。
func TestLogStreamSSEKeepsConnectionButResyncsAfterDemotion(t *testing.T) {
	ctx := setupLiveStreamDB(t)
	withLiveHeartbeat(t, 20*time.Millisecond)
	admin := newLiveStreamTestUser(t, ctx, model.UserRoleAdmin)

	token, err := op.RelayLogStreamTokenCreate(admin.ID, model.RelayLogScope{}, true)
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	requestCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec := newCountingRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/log/stream-state?token="+token, nil).WithContext(requestCtx)

	done := make(chan struct{})
	go func() {
		LogStreamSSE(c)
		close(done)
	}()
	waitForFlush(t, rec)

	role := model.UserRoleUser
	patchLiveStreamUser(t, ctx, model.UserPatchRequest{ID: admin.ID, Role: &role})

	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(rec.text(), "event: resync") {
		if time.Now().After(deadline) {
			t.Fatalf("stream body = %q, want a resync event after the role change", rec.text())
		}
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case <-done:
		t.Fatal("a demoted (still active) user must not lose the connection")
	default:
	}
	if body := rec.text(); strings.Contains(body, "session_revoked") {
		t.Fatalf("stream body = %q, a demotion must not revoke the session", body)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("SSE handler did not stop after the client context was canceled")
	}
}

// 一次性票：第二条连接用同一张票必须 401（并发/重放的 handler 侧见证）。
func TestLogStreamSSETicketCannotBeReplayed(t *testing.T) {
	ctx := setupLiveStreamDB(t)
	withLiveHeartbeat(t, time.Hour)
	admin := newLiveStreamTestUser(t, ctx, model.UserRoleAdmin)

	token, err := op.RelayLogStreamTokenCreate(admin.ID, model.RelayLogScope{}, true)
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	requestCtx, cancel := context.WithCancel(context.Background())
	first := newCountingRecorder()
	c, _ := gin.CreateTestContext(first)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/log/stream-state?token="+token, nil).WithContext(requestCtx)
	done := make(chan struct{})
	go func() {
		LogStreamSSE(c)
		close(done)
	}()
	waitForFlush(t, first)

	second := httptest.NewRecorder()
	replay, _ := gin.CreateTestContext(second)
	replay.Request = httptest.NewRequest(http.MethodGet, "/api/v1/log/stream-state?token="+token, nil)
	LogStreamSSE(replay)
	if second.Code != http.StatusUnauthorized {
		t.Fatalf("replay status = %d, want 401 (a consumed ticket must never open a second stream)", second.Code)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("first stream did not stop after cancel")
	}
}

// 实时日志流（streamLog）降级后强行换成「本人 + 摘要投影」，管理员按别人选的过滤一并丢弃。
func TestLiveLogScopeRetainsSignedKeyOnDemotion(t *testing.T) {
	viewer := newLiveStreamViewer(11, false)
	scope := liveLogScope(model.RelayLogScope{
		UserID: 42, APIKeyID: 77, Redact: false, UserProjection: false, Model: "gpt-5.5",
	}, viewer)
	if scope.UserID != 11 || scope.APIKeyID != 77 {
		t.Fatalf("scope = %+v, want self user 11 intersected with the signed key", scope)
	}
	if !scope.Redact || !scope.UserProjection {
		t.Fatalf("scope redact=%v projection=%v, want both true after demotion", scope.Redact, scope.UserProjection)
	}
	if scope.Model != "gpt-5.5" {
		t.Fatal("non-authorization filters (model) must survive the downgrade")
	}

	admin := newLiveStreamViewer(11, true)
	kept := liveLogScope(model.RelayLogScope{UserID: 42, APIKeyID: 77}, admin)
	if kept.UserID != 42 || kept.APIKeyID != 77 {
		t.Fatal("an admin connection keeps its own filters")
	}
}

// 历史日志流：停用后 ≤2 个心跳内关闭连接。
func TestStreamLogClosesAfterUserDisabled(t *testing.T) {
	ctx := setupLiveStreamDB(t)
	withLiveHeartbeat(t, 20*time.Millisecond)
	admin := newLiveStreamTestUser(t, ctx, model.UserRoleAdmin)

	token, err := op.RelayLogStreamTokenCreate(admin.ID, model.RelayLogScope{}, true)
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	requestCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec := newCountingRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/log/stream?token="+token, nil).WithContext(requestCtx)

	done := make(chan struct{})
	go func() {
		streamLog(c)
		close(done)
	}()
	waitForFlush(t, rec)

	status := model.UserStatusDisabled
	patchLiveStreamUser(t, ctx, model.UserPatchRequest{ID: admin.ID, Status: &status})

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("streamLog did not close after the user was disabled")
	}
	if body := rec.text(); !strings.Contains(body, "session_revoked") {
		t.Fatalf("stream body = %q, want a session_revoked comment before closing", body)
	}
}

// text 是带锁的 body 快照：SSE handler 还在写的时候读 body 在 -race 下就是数据竞争。
func (r *countingRecorder) text() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.body.String()
}

// waitForFlush 等到 SSE handler 至少 flush 过一次（握手信号），不猜 sleep 时长。
func waitForFlush(t *testing.T, rec *countingRecorder) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, flushes := rec.counts(); flushes > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("SSE handler never flushed its response")
		}
		time.Sleep(time.Millisecond)
	}
}

func mintStreamTicket(t *testing.T, actor model.User, query string) string {
	t.Helper()
	c, rec := newRoutingTestContext("/api/v1/log/stream-token?" + query)
	middleware.SetCurrentUser(c, actor)
	getStreamToken(c)
	var result struct{ Data struct{ Token string } }
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &result) != nil || result.Data.Token == "" {
		t.Fatal("could not mint stream ticket")
	}
	return result.Data.Token
}

func TestLogTicketBindsActorRegardlessOfAdminFilter(t *testing.T) {
	ctx := setupLiveStreamDB(t)
	admin := newLiveStreamTestUser(t, ctx, model.UserRoleAdmin)
	other := newLiveStreamTestUser(t, ctx, model.UserRoleUser)
	for _, target := range []int{0, other.ID} {
		query := ""
		if target != 0 {
			query = "user_id=" + strconv.Itoa(target)
		}
		token := mintStreamTicket(t, admin, query)
		scope, ok := op.RelayLogStreamTokenConsume(token, op.RelayLogStreamTokenMaxAge)
		if !ok || scope.ActorUserID != admin.ID || scope.UserID != target || !scope.IsAdmin {
			t.Fatal("admin query filter changed actor or initial authority")
		}
	}
	v := newLiveStreamViewer(admin.ID, false)
	if alive, changed := v.observe(ctx); !alive || changed || v.isAdmin || v.allow(&relay.RequestState{UserID: other.ID}) {
		t.Fatal("ordinary ticket gained diagnostic access when actor is now an administrator")
	}
	token := mintStreamTicket(t, admin, "user_id="+strconv.Itoa(other.ID))
	status := model.UserStatusDisabled
	patchLiveStreamUser(t, ctx, model.UserPatchRequest{ID: admin.ID, Status: &status})
	c, rec := newRoutingTestContext("/api/v1/routing/stream?token=" + token + "&user_id=" + strconv.Itoa(other.ID))
	streamRoutingSSE(c)
	if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "event:") {
		t.Fatal("routing first frame used stale authority")
	}
	c, rec = newRoutingTestContext("/api/v1/log/stream?token=" + token + "&since_id=1")
	streamLog(c)
	if rec.Code != http.StatusUnauthorized {
		t.Fatal("a ticket rejected by the routing role check was reusable")
	}
}

type replayRevocationRecorder struct {
	*countingRecorder
	afterFlush func(string)
}

func (r *replayRevocationRecorder) Flush() {
	r.countingRecorder.Flush()
	r.afterFlush(r.text())
}

func TestLogReplayRechecksBeforeQueryAndEveryRow(t *testing.T) {
	ctx := setupLiveStreamDB(t)
	admin := newLiveStreamTestUser(t, ctx, model.UserRoleAdmin)
	other := newLiveStreamTestUser(t, ctx, model.UserRoleUser)
	if err := op.SettingSetString(model.SettingKeyRelayLogKeepEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	const prompt = "fixture-authorized-inbound-prompt"
	rows := []model.RelayLog{
		{ID: 7801, UserID: admin.ID, RequestModelName: "fixture-first-row"},
		{ID: 7802, UserID: other.ID, RequestModelName: "fixture-other-row"},
		{ID: 7803, UserID: admin.ID, RequestModelName: "fixture-own-row", ChannelName: "fixture-private-channel", RequestContent: prompt},
	}
	if err := db.GetDB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	for _, when := range []string{": connected", "fixture-first-row"} {
		role := model.UserRoleAdmin
		patchLiveStreamUser(t, ctx, model.UserPatchRequest{ID: admin.ID, Role: &role})
		token := mintStreamTicket(t, admin, "")
		run, cancel := context.WithTimeout(ctx, 2*time.Second)
		changed := false
		rec := &replayRevocationRecorder{countingRecorder: newCountingRecorder()}
		rec.afterFlush = func(body string) {
			if !changed && strings.Contains(body, when) {
				changed = true
				role := model.UserRoleUser
				patchLiveStreamUser(t, ctx, model.UserPatchRequest{ID: admin.ID, Role: &role})
			}
			if strings.Contains(body, "fixture-own-row") {
				cancel()
			}
		}
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/log/stream?since_id=7800&token="+token, nil).WithContext(run)
		streamLog(c)
		cancel()
		body := rec.text()
		if !changed || !strings.Contains(body, "fixture-own-row") || !strings.Contains(body, "event: resync") ||
			strings.Contains(body, "fixture-other-row") || strings.Contains(body, "fixture-private-channel") || strings.Contains(body, prompt) {
			t.Errorf("replay must use current own-user projection after %q", when)
		}
	}
}

func TestLogDetailKeepsInboundContentOnlyForAuthorizedActor(t *testing.T) {
	ctx := setupLiveStreamDB(t)
	admin := newLiveStreamTestUser(t, ctx, model.UserRoleAdmin)
	owner := newLiveStreamTestUser(t, ctx, model.UserRoleUser)
	const prompt = "fixture-prompt-kept-verbatim"
	const diagnostic = "fixture-diagnostic-only"
	row := model.RelayLog{
		ID: 7901, UserID: owner.ID, RequestContent: prompt,
		DebugInfo: &model.RelayLogDebugInfo{Calls: []model.RelayLogDebugCall{{ChannelName: diagnostic}}},
	}
	if err := db.GetDB().Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	for _, actor := range []model.User{owner, admin} {
		c, rec := newRoutingTestContext("/api/v1/log/7901")
		c.Params = gin.Params{{Key: "id", Value: "7901"}}
		middleware.SetCurrentUser(c, actor)
		getLog(c)
		body := rec.Body.String()
		if rec.Code != http.StatusOK || strings.Contains(body, prompt) != actor.IsAdmin() ||
			strings.Contains(body, diagnostic) != actor.IsAdmin() || strings.Contains(body, "debug_info") != actor.IsAdmin() {
			t.Fatal("detail body/diagnostics did not follow the viewer projection")
		}
	}
}

func TestStreamFrameRejectsUnboundedWriter(t *testing.T) {
	c, rec := newRoutingTestContext("/api/v1/log/stream")
	if writeStreamFrame(c, "fixture-private-row") || rec.Body.Len() != 0 {
		t.Fatal("writer without a deadline must fail closed before receiving payload")
	}
}
