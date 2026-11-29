package relay

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/relay/balancer"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

// newVideoRPMTestChannel 建一条指向假上游的视频渠道。
//
// 渠道 ID 就是渠道闸门的键，所以每个用例独立建一条：滑动 60 秒窗口不跨用例串味。
// maxConcurrent>0 时把这条渠道的并发上限压到该值——用来证明「票在流收尾之后才归还」：
// 一条上限 1 的渠道还能连着取第二次成品，就说明第一次下载的并发位确实还回来了。
func newVideoRPMTestChannel(t *testing.T, ctx context.Context, name, upstreamURL string, maxConcurrent int) dbmodel.Channel {
	t.Helper()
	ch := dbmodel.Channel{
		Name:          name,
		Type:          outbound.OutboundTypeOpenAIChat,
		Enabled:       true,
		Model:         "rpm-video-model",
		BaseUrls:      []dbmodel.BaseUrl{{URL: upstreamURL}},
		Keys:          []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "rpm-secret-key"}},
		MaxConcurrent: maxConcurrent,
	}
	if err := op.ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	return ch
}

// createVideoRPMTestTask 走真实的创建入口建一条视频任务，返回创建请求体（TPM 估算 = len/4）。
//
// 用真入口而不是手写归属表：U4 §3 要求远端读取按任务**现有归属**绑定渠道/Key，
// 而这个归属正是创建成功那一分支写下的（recordVideoTaskOwner）。
func createVideoRPMTestTask(t *testing.T) string {
	t.Helper()
	body := `{"model":"rpm-video-model","prompt":"generate a sunset video"}`
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/videos", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set("api_key_id", 0)
	c.Set("user_id", videoTestOwnerUserID)
	c.Set("request_ip", "127.0.0.1")

	VideosHandler(c)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected video create to succeed, got %d body %s", rec.Code, rec.Body.String())
	}
	return body
}

// pollVideoRPMTestTask 是客户端触发的远端状态查询（GET /v1/videos/:id）。
func pollVideoRPMTestTask(t *testing.T, taskID string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/videos/"+taskID, nil)
	c.Params = []gin.Param{{Key: "id", Value: taskID}}
	c.Set("api_key_id", 0)
	c.Set("user_id", videoTestOwnerUserID)
	c.Set("request_ip", "127.0.0.1")

	VideoPollHandler(c)
	return rec
}

// fetchVideoRPMContent 是客户端取成品（GET /v1/videos/:id/content）。
func fetchVideoRPMContent(t *testing.T, taskID string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/videos/"+taskID+"/content", nil)
	c.Params = []gin.Param{{Key: "id", Value: taskID}}
	c.Set("api_key_id", 0)
	c.Set("user_id", videoTestOwnerUserID)
	c.Set("request_ip", "127.0.0.1")

	VideoContentHandler(c)
	return rec
}

// 视频创建计渠道 RPM；U4 §3 之后**远端读取**（客户端状态查询 / 取成品 / 后台轮询）各计一次。
//
// 这条用例原来写的是「轮询不计渠道 RPM」（fix-1128 件2 的当时口径）。U4 §3 把远端读取纳入
// 闸门后，按任务书拆成两条：真实上游读取的 U4 增量（本用例）与纯本地入口的零增量
// （TestVideosPollUnknownTaskStaysTicketFree）。
func TestVideosPollCountsOneChannelRPMRead(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)

	balancer.ResetChannelGates()
	t.Cleanup(balancer.ResetChannelGates)

	// 🔴 必须清掉本用例的日志，否则会污染同包其它测试（同 videos_billing_e2e_test.go）：
	// relayLogAddPending 把日志放进**进程级**待落库队列 relayLogCache，这个队列
	// 不随 db.InitDB 的临时库切换而重置；而 op.RelayLogList 会先读这个队列。
	// 本用例写一条 model="rpm-video-model" 的创建日志后，videos_test.go:228 那条
	// 「取全局前 10 条日志再找 create 记录」的用例就会抓到本用例的记录，在
	// videos_test.go:249 报 `expected request model alias-sora, got "rpm-video-model"`。
	// 单独跑各自都绿、一起跑必红。用生产已有的 RelayLogClear 收尾。
	t.Cleanup(func() { _ = op.RelayLogClear(context.Background(), nil) })

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/videos":
			_, _ = w.Write([]byte(`{"id":"vid_rpm_task","status":"queued"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/videos/vid_rpm_task":
			_, _ = w.Write([]byte(`{"id":"vid_rpm_task","status":"completed","video_url":"https://example.com/v.mp4"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(upstream.Close)

	ch := newVideoRPMTestChannel(t, ctx, "video-rpm-channel", upstream.URL, 0)

	body := createVideoRPMTestTask(t)
	if got := balancer.ChannelGateCurrentRPM(ch.ID); got != 1 {
		t.Fatalf("channel RPM after create = %d, want 1", got)
	}
	wantCreateTPM := int64(len(body)) / 4
	if got := balancer.ChannelGateCurrentTPM(ch.ID); got != wantCreateTPM {
		t.Fatalf("channel TPM after create = %d, want estimated input %d", got, wantCreateTPM)
	}

	// U4 §3 增量：客户端触发的状态查询是一次真实上游读取 → 渠道 RPM +1。
	recPoll := pollVideoRPMTestTask(t, "vid_rpm_task")
	if recPoll.Code != http.StatusOK {
		t.Fatalf("expected video poll to succeed, got %d body %s", recPoll.Code, recPoll.Body.String())
	}
	if got := balancer.ChannelGateCurrentRPM(ch.ID); got != 2 {
		t.Fatalf("channel RPM after poll = %d, want 2 (create + one remote read)", got)
	}
	// 读没有模型输入：TPM 只保留创建那一笔估算，远端读取不追加。
	if got := balancer.ChannelGateCurrentTPM(ch.ID); got != wantCreateTPM {
		t.Fatalf("channel TPM after poll = %d, want %d (a read has no model input)", got, wantCreateTPM)
	}
}

// 纯本地零增量：任务 id 在内存和库里都不存在时，查询在本地就 404 —— 一个字节都没发上游，
// 也就不该占票（渠道 RPM 保持 0，真上游一次都不该被碰）。
//
// 这与上一条用例是同一次拆分：远端读取计一次，本地命中失败计零次。
func TestVideosPollUnknownTaskStaysTicketFree(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)

	balancer.ResetChannelGates()
	t.Cleanup(balancer.ResetChannelGates)
	t.Cleanup(func() { _ = op.RelayLogClear(context.Background(), nil) })

	var upstreamHits int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&upstreamHits, 1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(upstream.Close)

	// 渠道是真实存在的：零增量必须来自「本地就拒了」，而不是「根本没有渠道可问」。
	ch := newVideoRPMTestChannel(t, ctx, "video-poll-local-channel", upstream.URL, 0)

	rec := pollVideoRPMTestTask(t, "vid_never_created")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected unknown video task to be rejected locally with 404, got %d body %s", rec.Code, rec.Body.String())
	}
	if hits := atomic.LoadInt32(&upstreamHits); hits != 0 {
		t.Fatalf("local 404 must not reach the upstream, got %d upstream requests", hits)
	}
	if got := balancer.ChannelGateCurrentRPM(ch.ID); got != 0 {
		t.Fatalf("channel RPM after a local-only 404 = %d, want 0 (no ticket without an upstream read)", got)
	}
}

// 取成品是一条长流：U4 §3 要求它和状态查询一样各占一票，而且票在响应头到达时仍持有，
// 只有这条流收尾（读完 / 复制出错 / 客户端取消关流）之后才归还并发位。
//
// 用一条并发上限 = 1 的渠道来验收：连取两次成品都成功，就说明第一次下载的并发位确实
// 在流结束后还回来了（票若漏掉，第二次会被闸门拒成 429）。
func TestVideoContentCountsOneChannelRPMRead(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)

	balancer.ResetChannelGates()
	t.Cleanup(balancer.ResetChannelGates)
	t.Cleanup(func() { _ = op.RelayLogClear(context.Background(), nil) })

	const content = "mp4-bytes"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/videos":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"vid_content_task","status":"queued"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/videos/vid_content_task/content":
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = w.Write([]byte(content))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(upstream.Close)

	ch := newVideoRPMTestChannel(t, ctx, "video-content-channel", upstream.URL, 1)

	createBody := createVideoRPMTestTask(t)
	if got := balancer.ChannelGateCurrentRPM(ch.ID); got != 1 {
		t.Fatalf("channel RPM after create = %d, want 1", got)
	}
	wantCreateTPM := int64(len(createBody)) / 4
	if got := balancer.ChannelGateCurrentTPM(ch.ID); got != wantCreateTPM {
		t.Fatalf("channel TPM after create = %d, want estimated input %d", got, wantCreateTPM)
	}

	for round := 2; round <= 3; round++ {
		rec := fetchVideoRPMContent(t, "vid_content_task")
		if rec.Code != http.StatusOK {
			t.Fatalf("content round %d: expected 200, got %d body %s", round, rec.Code, rec.Body.String())
		}
		if rec.Body.String() != content {
			t.Fatalf("content round %d: body = %q, want %q", round, rec.Body.String(), content)
		}
		if got := balancer.ChannelGateCurrentRPM(ch.ID); got != round {
			t.Fatalf("channel RPM after content round %d = %d, want %d (one ticket per remote read)", round, got, round)
		}
	}
	if got := balancer.ChannelGateCurrentTPM(ch.ID); got != wantCreateTPM {
		t.Fatalf("channel TPM after content reads = %d, want %d (a read has no model input)", got, wantCreateTPM)
	}
}

// 后台轮询（relay.VideoTaskPollStatus）同样是一次远端读取：每查一次计一次，
// 读没有模型输入所以 TPM 保持 0；并发上限 1 的渠道连查两次也都成功，
// 说明每次读取收尾后并发位都还回来了。
func TestVideoTaskPollStatusCountsOneChannelRPMRead(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)

	balancer.ResetChannelGates()
	t.Cleanup(balancer.ResetChannelGates)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/videos/vid_bg_task" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"vid_bg_task","status":"completed","video_url":"https://example.com/v.mp4"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(upstream.Close)

	ch := newVideoRPMTestChannel(t, ctx, "video-bg-poll-channel", upstream.URL, 1)

	for round := 1; round <= 2; round++ {
		statusCode, body, err := VideoTaskPollStatus(context.Background(), &ch, "rpm-secret-key", "vid_bg_task", "")
		if err != nil {
			t.Fatalf("background poll round %d: %v", round, err)
		}
		if statusCode != http.StatusOK {
			t.Fatalf("background poll round %d: status = %d body %s", round, statusCode, string(body))
		}
		if !strings.Contains(string(body), "vid_bg_task") {
			t.Fatalf("background poll round %d: unexpected body %s", round, string(body))
		}
		if got := balancer.ChannelGateCurrentRPM(ch.ID); got != round {
			t.Fatalf("channel RPM after background poll round %d = %d, want %d", round, got, round)
		}
	}
	if got := balancer.ChannelGateCurrentTPM(ch.ID); got != 0 {
		t.Fatalf("channel TPM after background polls = %d, want 0 (a read has no model input)", got)
	}
}

// 已派发失败计一次：上游真的收到了这次远端读取并且回了 5xx，它仍然是「一次上游尝试」
// （feat/rpm-tpm 口径：4xx/5xx/超时都计）。客户端拿到失败，渠道 RPM 只增这次的一笔。
// breaker 判定不动：读路径本来就不记 breaker/渠道健康失败，这里不会因为加票多记一笔。
func TestVideosPollDispatchedFailureCountsOneChannelRPM(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)

	balancer.ResetChannelGates()
	t.Cleanup(balancer.ResetChannelGates)
	t.Cleanup(func() { _ = op.RelayLogClear(context.Background(), nil) })

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && r.URL.Path == "/v1/videos" {
			_, _ = w.Write([]byte(`{"id":"vid_fail_task","status":"queued"}`))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"upstream exploded"}}`))
	}))
	t.Cleanup(upstream.Close)

	ch := newVideoRPMTestChannel(t, ctx, "video-poll-fail-channel", upstream.URL, 0)

	createVideoRPMTestTask(t)
	if got := balancer.ChannelGateCurrentRPM(ch.ID); got != 1 {
		t.Fatalf("channel RPM after create = %d, want 1", got)
	}

	recPoll := pollVideoRPMTestTask(t, "vid_fail_task")
	if recPoll.Code < http.StatusBadRequest {
		t.Fatalf("expected the upstream 500 to surface as a client error, got %d body %s", recPoll.Code, recPoll.Body.String())
	}
	if got := balancer.ChannelGateCurrentRPM(ch.ID); got != 2 {
		t.Fatalf("channel RPM after a dispatched 5xx read = %d, want 2 (create + one dispatched attempt)", got)
	}
}

// 构造失败零用量：本地根本拼不出上游地址（custom 渠道没有绝对 URL）时，一个字节也发不出去，
// 所以渠道上一次尝试也不该留。这与「已派发失败计一次」是同一条边界的两侧。
func TestVideoTaskPollStatusConstructionFailureStaysTicketFree(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)

	balancer.ResetChannelGates()
	t.Cleanup(balancer.ResetChannelGates)

	// custom 渠道没有配绝对地址：openAIUpstreamURL 在本地就报 errCustomChannelNoFullURL，
	// 这一步在占票之前（也不会碰网络）。
	ch := dbmodel.Channel{
		Name:     "video-bg-poll-broken-channel",
		Type:     outbound.OutboundTypeCustomOpenAIChat,
		Enabled:  true,
		Model:    "rpm-video-model",
		BaseUrls: []dbmodel.BaseUrl{{URL: ""}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "rpm-secret-key"}},
	}
	if err := op.ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}

	statusCode, body, err := VideoTaskPollStatus(context.Background(), &ch, "rpm-secret-key", "vid_bg_task", "")
	if err == nil {
		t.Fatalf("expected a local construction failure, got status %d body %s", statusCode, string(body))
	}
	if statusCode != 0 {
		t.Fatalf("a local construction failure must not produce an upstream status, got %d", statusCode)
	}
	if got := balancer.ChannelGateCurrentRPM(ch.ID); got != 0 {
		t.Fatalf("channel RPM after a local construction failure = %d, want 0 (no attempt was dispatched)", got)
	}
}

// 视频创建走「入站 body len/4」的 TPM 估算输入：非 chat 协议不能再按 0 进闸。
func TestVideosCreateCountsEstimatedInputTPM(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	balancer.ResetChannelGates()
	t.Cleanup(balancer.ResetChannelGates)
	t.Cleanup(func() { _ = op.RelayLogClear(context.Background(), nil) })

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"vid_tpm_task","status":"queued"}`))
	}))
	t.Cleanup(upstream.Close)

	ch := dbmodel.Channel{
		Name:     "video-tpm-channel",
		Type:     outbound.OutboundTypeOpenAIChat,
		Enabled:  true,
		Model:    "tpm-video-model",
		BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "tpm-secret-key"}},
	}
	if err := op.ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}

	body := `{"model":"tpm-video-model","prompt":"generate a sunset video"}`
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/videos", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set("api_key_id", 0)
	c.Set("user_id", videoTestOwnerUserID)
	c.Set("request_ip", "127.0.0.1")

	VideosHandler(c)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected video create to succeed, got %d body %s", rec.Code, rec.Body.String())
	}
	want := int64(len(body)) / 4
	if got := balancer.ChannelGateCurrentTPM(ch.ID); got != want {
		t.Fatalf("channel TPM after create = %d, want estimated input %d", got, want)
	}
}
