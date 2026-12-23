package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

func TestStreamLogWritesInitialHeartbeat(t *testing.T) {
	gin.SetMode(gin.TestMode)

	token, err := op.RelayLogStreamTokenCreate(model.RelayLogScope{}, true)
	if err != nil {
		t.Fatalf("create stream token: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/log/stream?token="+token, nil).WithContext(ctx)

	done := make(chan struct{})
	go func() {
		streamLog(c)
		close(done)
	}()

	time.Sleep(25 * time.Millisecond)
	cancel()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("streamLog did not stop after request context cancellation")
	}

	if got := rec.Header().Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("Content-Type = %q, want text/event-stream", got)
	}
	if body := rec.Body.String(); !strings.Contains(body, ": connected\n\n") {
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

	if err := streamRelayLogExport(c, nil, nil, 100, nil, true); err != nil {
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

func (r *countingRecorder) Header() http.Header { return r.header }
func (r *countingRecorder) WriteHeader(int)     {}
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
	gin.SetMode(gin.TestMode)

	token, err := op.RelayLogStreamTokenCreate(model.RelayLogScope{}, true)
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
