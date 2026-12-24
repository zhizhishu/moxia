package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/middleware"
)

func TestStreamLogWritesInitialHeartbeat(t *testing.T) {
	admin := newLiveStreamTestUser(t, setupLiveStreamDB(t), model.UserRoleAdmin)
	token, err := op.RelayLogStreamTokenCreate(admin.ID, model.RelayLogScope{}, true)
	if err != nil {
		t.Fatalf("create stream token: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	rec := newCountingRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/log/stream?token="+token, nil).WithContext(ctx)

	done := make(chan struct{})
	go func() {
		streamLog(c)
		close(done)
	}()

	waitForFlush(t, rec)
	cancel()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("streamLog did not stop after request context cancellation")
	}

	if got := rec.Header().Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("Content-Type = %q, want text/event-stream", got)
	}
	if body := rec.text(); !strings.Contains(body, ": connected\n\n") {
		t.Fatalf("expected initial SSE comment heartbeat, got %q", body)
	}
}

func TestRelayLogExportSummaryDoesNotLeakContent(t *testing.T) {
	gin.SetMode(gin.TestMode)

	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "octopus.db"), false); err != nil {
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
	admin := model.User{Username: "summary-export-admin", Role: model.UserRoleAdmin, Status: model.UserStatusActive}
	if err := db.GetDB().Create(&admin).Error; err != nil {
		t.Fatal(err)
	}

	if err := db.GetDB().Create(&model.RelayLog{
		ID:               6001,
		Time:             6001,
		RequestEndpoint:  "responses",
		RequestPath:      "/v1/responses",
		RequestModelName: "gpt-5.5",
		ChannelName:      "any",
		ActualModelName:  "gpt-5.5",
		RequestContent:   `{"input":"secret prompt"}`,
		ResponseContent:  `{"output":"secret answer"}`,
		Error:            "secret upstream detail",
	}).Error; err != nil {
		t.Fatalf("create relay log: %v", err)
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/log/export", nil)

	viewer := op.RelayLogExportViewer{ActorUserID: admin.ID, IsAdmin: true}
	if err := streamRelayLogExport(c, nil, nil, 100, nil, true, viewer); err != nil {
		t.Fatalf("export relay logs: %v", err)
	}

	body := rec.Body.String()
	for _, leak := range []string{"request_content", "response_content", "secret prompt", "secret answer", "secret upstream detail"} {
		if strings.Contains(body, leak) {
			t.Fatalf("export leaked %q in body %s", leak, body)
		}
	}
	if !strings.Contains(body, `"request_model_name":"gpt-5.5"`) {
		t.Fatalf("export summary lost safe model metadata: %s", body)
	}
}

// 让写入或分页 flush 同步触发一次主库撤权；保留 Gin 中已过期的管理员快照，
// 不靠 sleep 猜竞态。之后任何写入都算失败，包括正常结束标记。
type revokeExportRecorder struct {
	*httptest.ResponseRecorder
	revoke      func()
	afterFlush  bool
	revoked     bool
	afterRevoke int
}

func (r *revokeExportRecorder) revokeOnce() {
	if !r.revoked {
		r.revoke()
		r.revoked = true
	}
}

func (r *revokeExportRecorder) Write(p []byte) (int, error) {
	if r.revoked {
		r.afterRevoke += len(p)
	}
	n, err := r.ResponseRecorder.Write(p)
	if !r.afterFlush && strings.Contains(string(p), "EXPORT_FIRST") {
		r.revokeOnce()
	}
	return n, err
}

func (r *revokeExportRecorder) Flush() {
	r.ResponseRecorder.Flush()
	if r.afterFlush && strings.Contains(r.Body.String(), "EXPORT_FIRST") {
		r.revokeOnce()
	}
}

func TestLogExportRechecksActorBeforePageAndDelivery(t *testing.T) {
	ctx := setupLiveStreamDB(t)
	admin := newLiveStreamTestUser(t, ctx, model.UserRoleAdmin)
	owner := newLiveStreamTestUser(t, ctx, model.UserRoleUser)
	if err := op.RelayLogClear(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := op.SettingSetString(model.SettingKeyRelayLogKeepEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	rows := []model.RelayLog{
		{ID: 8813, Time: 8813, UserID: owner.ID, RequestModelName: "EXPORT_FIRST", ActualModelName: "UPSTREAM_FIRST", RequestContent: "FIRST_BODY"},
		{ID: 8812, Time: 8812, UserID: owner.ID, RequestModelName: "EXPORT_LATER", ActualModelName: "UPSTREAM_LATER", ResponseContent: "LATER_BODY"},
		{ID: 8811, Time: 8811, UserID: admin.ID, RequestModelName: "EXPORT_SELF", ActualModelName: "UPSTREAM_SELF", RequestContent: "SELF_BODY"},
	}
	if err := db.GetDB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	// 直接修改主库模拟另一实例写入，不更新认证快照或本进程缓存。
	setViewer := func(t *testing.T, role model.UserRole, status model.UserStatus) {
		t.Helper()
		if err := db.GetDB().Model(&model.User{}).Where("id = ?", admin.ID).Updates(map[string]any{"role": role, "status": status}).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, format := range []string{"json", "ndjson", "jsonl"} {
		t.Run(format, func(t *testing.T) {
			for _, tc := range []struct {
				name       string
				pageSize   string
				afterFlush bool
				role       model.UserRole
				status     model.UserStatus
			}{
				{"demoted_between_pages", "1", true, model.UserRoleUser, model.UserStatusActive},
				{"disabled_between_rows", "2", false, model.UserRoleAdmin, model.UserStatusDisabled},
			} {
				t.Run(tc.name, func(t *testing.T) {
					setViewer(t, model.UserRoleAdmin, model.UserStatusActive)
					rec := &revokeExportRecorder{
						ResponseRecorder: httptest.NewRecorder(),
						afterFlush:       tc.afterFlush,
						revoke:           func() { setViewer(t, tc.role, tc.status) },
					}
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/log/export?format="+format+"&page_size="+tc.pageSize+"&include_content=1&start_time=8812&end_time=8813&user_id="+strconv.Itoa(owner.ID), nil)
					middleware.SetCurrentUser(c, admin)
					exportLog(c)
					body := rec.Body.String()
					if rec.Code != http.StatusOK || !rec.revoked || !strings.Contains(body, "EXPORT_FIRST") || strings.Contains(body, "EXPORT_LATER") || strings.Contains(body, "LATER_BODY") || rec.afterRevoke != 0 {
						t.Fatalf("export continued after revocation: status=%d revoked=%v extra=%d body=%s", rec.Code, rec.revoked, rec.afterRevoke, body)
					}
					if format != "json" && !strings.Contains(body, "FIRST_BODY") {
						t.Fatalf("authorized full export lost first body: %s", body)
					}
				})
			}
			setViewer(t, model.UserRoleUser, model.UserStatusActive)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/log/export?format="+format+"&include_content=1", nil)
			middleware.SetCurrentUser(c, admin) // stale admin role
			exportLog(c)
			if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "EXPORT_FIRST") || strings.Contains(rec.Body.String(), "EXPORT_SELF") {
				t.Fatalf("stale admin exported data: %d %s", rec.Code, rec.Body.String())
			}

			rec = httptest.NewRecorder()
			c, _ = gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/log/export?format="+format+"&include_content=1&start_time=8811&end_time=8813&user_id="+strconv.Itoa(owner.ID), nil)
			middleware.SetCurrentUser(c, model.User{ID: admin.ID, Role: model.UserRoleUser})
			exportLog(c)
			body := rec.Body.String()
			if rec.Code != http.StatusOK || !strings.Contains(body, "EXPORT_SELF") || strings.Contains(body, "EXPORT_FIRST") || strings.Contains(body, "EXPORT_LATER") || strings.Contains(body, "UPSTREAM_SELF") || strings.Contains(body, "SELF_BODY") {
				t.Fatalf("ordinary own projection incorrect: %d %s", rec.Code, body)
			}
		})
	}
}

// countingRecorder 记录写入/刷新次数：用来证明 handler 返回后没有任何后台协程还在写这条连接。
// 计数走互斥锁，测试在 -race 下读计数也不会和 handler 抢同一个变量。
type countingRecorder struct {
	mu      sync.Mutex
	header  http.Header
	body    strings.Builder
	writes  int
	flushes int
}

func newCountingRecorder() *countingRecorder { return &countingRecorder{header: make(http.Header)} }

func (r *countingRecorder) Header() http.Header              { return r.header }
func (r *countingRecorder) WriteHeader(int)                  {}
func (r *countingRecorder) SetWriteDeadline(time.Time) error { return nil }
func (r *countingRecorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.writes++
	return r.body.Write(p)
}
func (r *countingRecorder) Flush() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.flushes++
}
func (r *countingRecorder) counts() (writes, flushes int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.writes, r.flushes
}

// B02 + C09：SSE handler 自己就是唯一写者。客户端取消后 handler 必须已经退出写循环，
// 返回之后不许再有任何一次写入（否则后台协程还在碰已归还的 Gin Context/Writer）。
func TestLogStreamSSEStopsWritingBeforeHandlerReturns(t *testing.T) {
	admin := newLiveStreamTestUser(t, setupLiveStreamDB(t), model.UserRoleAdmin)
	token, err := op.RelayLogStreamTokenCreate(admin.ID, model.RelayLogScope{}, true)
	if err != nil {
		t.Fatalf("create stream token: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec := newCountingRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/log/stream-state?token="+token, nil).WithContext(ctx)

	done := make(chan struct{})
	go func() {
		LogStreamSSE(c)
		close(done)
	}()

	// handler 一进循环就 flush 一次（响应头 + 空体），用它当握手信号，不猜 sleep 时长。
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, flushes := rec.counts(); flushes > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("SSE handler never flushed its response")
		}
		time.Sleep(time.Millisecond)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("SSE handler did not return after the client context was canceled")
	}

	// 返回后再观察一小段：任何写入都说明写循环没被 join 住（这就是 P0 的生命周期缺口）。
	before, _ := rec.counts()
	time.Sleep(50 * time.Millisecond)
	after, _ := rec.counts()
	if after != before {
		t.Fatalf("recorder received %d write(s) after the handler returned (before=%d)", after-before, before)
	}
}

// 无效 token 直接 401：不建订阅、不写 SSE 头。
func TestLogStreamSSERejectsInvalidToken(t *testing.T) {
	gin.SetMode(gin.TestMode)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/log/stream-state?token=not-a-token", nil)

	LogStreamSSE(c)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
	}
	if got := rec.Header().Get("Content-Type"); strings.Contains(got, "text/event-stream") {
		t.Fatalf("invalid token must not start an SSE response, Content-Type = %q", got)
	}
}
