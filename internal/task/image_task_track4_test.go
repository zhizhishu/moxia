package task

import (
	"context"
	"encoding/base64"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// Track4 回归：异步图片的交付契约、渠道闸门、两条预算与终态事务。
//
// 这一批用例都跑真链路（提交时写下的任务行 → 执行器 → 假上游 → 终态落库/退款），
// 只把上游换成 httptest 服务；断言看的是库里的终态、用户余额与上游命中次数。

// imageTaskTrack4PNG 是 1x1 PNG 的 base64（只回 b64_json 的上游最常见的形状）。
const imageTaskTrack4PNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="

// newImageTaskTrack4Channel 建一条指定类型的渠道（同步/异步的能力差异就体现在类型上）。
func newImageTaskTrack4Channel(t *testing.T, ctx context.Context, name, baseURL string, channelType outbound.OutboundType) model.Channel {
	t.Helper()
	channel := model.Channel{
		Name:     name,
		Type:     channelType,
		Enabled:  true,
		Model:    "image-poll-test-model",
		BaseUrls: []model.BaseUrl{{URL: baseURL}},
		Keys:     []model.ChannelKey{{Enabled: true, ChannelKey: "image-track4-secret"}},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel %s: %v", name, err)
	}
	if len(channel.Keys) == 0 || channel.Keys[0].ID == 0 {
		t.Fatalf("channel key id not assigned: %+v", channel.Keys)
	}
	return channel
}

// 【D-IMG-P1-2】只回 b64 的上游必须**真的交付图字节**：结果原样落库、任务 completed、
// 预扣不退。（日志侧“不复制图字节”的断言在 image_task_log_test.go：那条用例的响应同时
// 带 url 与 b64，修好之后仍然要求日志里看不到 base64。）
func TestImageTaskTrack4B64OnlyResultIsDelivered(t *testing.T) {
	ctx := setupImageTaskPollTestDB(t)

	stub := newImageTaskUpstreamStub()
	stub.setResponse(http.StatusOK, `{"created":1700000000,"data":[{"b64_json":"`+imageTaskTrack4PNG+`","revised_prompt":"a lake"}]}`)
	channel := newImageTaskTrack4Channel(t, ctx, "image-task-track4-b64", stub.server(t).URL, outbound.OutboundTypeOpenAIChat)
	user := createImageTaskPollTestUser(t, ctx, 1.0)
	if err := op.UserRecordUsage(user.ID, 0.5, ctx); err != nil {
		t.Fatalf("pre-charge: %v", err)
	}
	task := newImageTaskPollTestTask(t, ctx, channel, user, "imgtask_track4_b64_delivery", 0.5, time.Hour)

	runImageTaskPollOnce()

	stored := reloadImageTask(t, ctx, task.TaskID)
	if stored.Status != model.ImageTaskStatusCompleted {
		t.Fatalf("status = %q, want completed (error_message=%q)", stored.Status, stored.ErrorMessage)
	}
	if !strings.Contains(stored.ResultJSON, imageTaskTrack4PNG) {
		t.Fatalf("result_json dropped the image bytes the client is supposed to receive: %d bytes", len(stored.ResultJSON))
	}
	if strings.Contains(stored.ResultJSON, "omitted") {
		t.Fatalf("result_json still carries an omission placeholder instead of the image: %s", stored.ResultJSON)
	}
	if stored.Cost != 0.5 {
		t.Fatalf("cost = %v, want the pre-charge kept", stored.Cost)
	}
	if got := reloadImageTaskUser(t, user.ID).Balance; got != 0.5 {
		t.Fatalf("balance = %v, want 0.5 (delivery must not charge again)", got)
	}
}

// 【D-IMG-P1-2】不可交付的 2xx 一律 failed + 退款：错误对象、空 data、占位符、多图有一项
// 缺图、以及超出 result 列容量的结果。核心判据是"绝不出现没有图的 completed"。
func TestImageTaskTrack4UndeliverableResultsFailAndRefund(t *testing.T) {
	oversized := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("z", 60<<10)))
	cases := []struct {
		name        string
		body        string
		wantMessage string
	}{
		{"error object", `{"error":{"message":"content policy violation"}}`, "error object"},
		{"empty data", `{"data":[]}`, "no image data"},
		{"no data field", `{"created":1700000000}`, "no image data"},
		{"placeholder b64", `{"data":[{"b64_json":"(omitted: 4096 bytes of base64 image data)"}]}`, "base64"},
		{"invalid b64", `{"data":[{"b64_json":"!!!"}]}`, "base64"},
		{"multi image with one gap", `{"data":[{"url":"https://images.upstream.example/1.png"},{"revised_prompt":"only text"}]}`, "image item 2"},
		{"oversized b64", `{"data":[{"b64_json":"` + oversized + `"}]}`, "more than the"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := setupImageTaskPollTestDB(t)
			stub := newImageTaskUpstreamStub()
			stub.setResponse(http.StatusOK, tc.body)
			channel := newImageTaskTrack4Channel(t, ctx, "image-task-track4-reject-"+strings.ReplaceAll(tc.name, " ", "-"), stub.server(t).URL, outbound.OutboundTypeOpenAIChat)
			user := createImageTaskPollTestUser(t, ctx, 1.0)
			if err := op.UserRecordUsage(user.ID, 0.5, ctx); err != nil {
				t.Fatalf("pre-charge: %v", err)
			}
			task := newImageTaskPollTestTask(t, ctx, channel, user, "imgtask_track4_reject", 0.5, time.Hour)
			if _, err := op.ImageTaskReservationTake(ctx, task.TaskID, user.ID); err != nil {
				t.Fatalf("take reservation: %v", err)
			}

			runImageTaskPollOnce()

			stored := reloadImageTask(t, ctx, task.TaskID)
			if stored.Status != model.ImageTaskStatusFailed {
				t.Fatalf("status = %q, want failed (result_json=%q)", stored.Status, stored.ResultJSON)
			}
			if strings.TrimSpace(stored.ResultJSON) != "" {
				t.Fatalf("a rejected result must not be stored as a deliverable: %q", stored.ResultJSON)
			}
			if !strings.Contains(stored.ErrorMessage, tc.wantMessage) {
				t.Fatalf("error_message = %q, want it to mention %q", stored.ErrorMessage, tc.wantMessage)
			}
			if stored.Cost != 0 {
				t.Fatalf("cost = %v, want 0 (refunded)", stored.Cost)
			}
			if got := reloadImageTaskUser(t, user.ID).Balance; got != 1.0 {
				t.Fatalf("balance = %v, want 1.0 (refunded)", got)
			}
			if op.ImageTaskReservationRelease(task.TaskID) {
				t.Fatal("the executor did not release the in-flight reservation")
			}
		})
	}
}

// 【P2-9】渠道在提交之后被停用：执行器不许再往上打，直接 failed + 退款。
func TestImageTaskTrack4DisabledChannelIsNotCalled(t *testing.T) {
	ctx := setupImageTaskPollTestDB(t)
	stub := newImageTaskUpstreamStub()
	channel := newImageTaskTrack4Channel(t, ctx, "image-task-track4-disabled", stub.server(t).URL, outbound.OutboundTypeOpenAIChat)
	user := createImageTaskPollTestUser(t, ctx, 1.0)
	if err := op.UserRecordUsage(user.ID, 0.5, ctx); err != nil {
		t.Fatalf("pre-charge: %v", err)
	}
	task := newImageTaskPollTestTask(t, ctx, channel, user, "imgtask_track4_disabled", 0.5, time.Hour)

	disabled := false
	if err := op.ChannelEnabled(channel.ID, disabled, ctx); err != nil {
		t.Fatalf("disable channel: %v", err)
	}

	runImageTaskPollOnce()

	stored := reloadImageTask(t, ctx, task.TaskID)
	if stored.Status != model.ImageTaskStatusFailed {
		t.Fatalf("status = %q, want failed", stored.Status)
	}
	if !strings.Contains(stored.ErrorMessage, "disabled") {
		t.Fatalf("error_message = %q, want it to say the channel is disabled", stored.ErrorMessage)
	}
	if stub.hitCount() != 0 {
		t.Fatalf("upstream hits = %d, want 0 (a disabled channel must never be called)", stub.hitCount())
	}
	if got := reloadImageTaskUser(t, user.ID).Balance; got != 1.0 {
		t.Fatalf("balance = %v, want 1.0 (refunded)", got)
	}
}

// 【D-IMG-P1-4】渠道在执行前被改成原生 Gemini：异步重放器不支持，禁止出站。
func TestImageTaskTrack4NativeGeminiChannelIsNotReplayed(t *testing.T) {
	ctx := setupImageTaskPollTestDB(t)
	stub := newImageTaskUpstreamStub()
	channel := newImageTaskTrack4Channel(t, ctx, "image-task-track4-gemini", stub.server(t).URL, outbound.OutboundTypeGemini)
	user := createImageTaskPollTestUser(t, ctx, 1.0)
	if err := op.UserRecordUsage(user.ID, 0.5, ctx); err != nil {
		t.Fatalf("pre-charge: %v", err)
	}
	task := newImageTaskPollTestTask(t, ctx, channel, user, "imgtask_track4_gemini", 0.5, time.Hour)

	runImageTaskPollOnce()

	stored := reloadImageTask(t, ctx, task.TaskID)
	if stored.Status != model.ImageTaskStatusFailed {
		t.Fatalf("status = %q, want failed", stored.Status)
	}
	if !strings.Contains(stored.ErrorMessage, "not replayable") {
		t.Fatalf("error_message = %q, want the native-channel reason", stored.ErrorMessage)
	}
	if stub.hitCount() != 0 {
		t.Fatalf("upstream hits = %d, want 0 (native Gemini needs its own adapter, not the OpenAI replayer)", stub.hitCount())
	}
	if got := reloadImageTaskUser(t, user.ID).Balance; got != 1.0 {
		t.Fatalf("balance = %v, want 1.0 (refunded)", got)
	}
}

// 【P2-9】两条预算必须分开：整轮预算到点只停止**新的派发**，已经在飞的那一条按自己的
// 180 秒收口。以前单条 ctx 挂在整轮 ctx 下面，一条慢但能出图的任务会被整轮预算提前砍掉。
func TestImageTaskTrack4RoundBudgetDoesNotCutDispatchedCall(t *testing.T) {
	ctx := setupImageTaskPollTestDB(t)

	prevBudget, prevTimeout, prevConcurrency := imageTaskRunRoundBudget, imageTaskRunTaskTimeout, imageTaskRunConcurrency
	imageTaskRunRoundBudget = 80 * time.Millisecond
	imageTaskRunTaskTimeout = 3 * time.Second
	imageTaskRunConcurrency = 1
	t.Cleanup(func() {
		imageTaskRunRoundBudget, imageTaskRunTaskTimeout, imageTaskRunConcurrency = prevBudget, prevTimeout, prevConcurrency
	})

	stub := newImageTaskUpstreamStub()
	stub.hold = 250 * time.Millisecond
	channel := newImageTaskTrack4Channel(t, ctx, "image-task-track4-budget", stub.server(t).URL, outbound.OutboundTypeOpenAIChat)
	user := createImageTaskPollTestUser(t, ctx, 10)
	first := newImageTaskPollTestTask(t, ctx, channel, user, "imgtask_track4_budget_first", 0, time.Hour)
	second := newImageTaskPollTestTask(t, ctx, channel, user, "imgtask_track4_budget_second", 0, time.Hour)

	runImageTaskPollOnce()

	if stored := reloadImageTask(t, ctx, first.TaskID); stored.Status != model.ImageTaskStatusCompleted {
		t.Fatalf("dispatched task = %q, want completed（整轮预算不许砍掉已经发出去的调用，error_message=%q）",
			stored.Status, stored.ErrorMessage)
	}
	if stored := reloadImageTask(t, ctx, second.TaskID); stored.Status != model.ImageTaskStatusProcessing {
		t.Fatalf("second task = %q, want processing（整轮预算到点后不许再派发新的）", stored.Status)
	}
	if hits := stub.hitCount(); hits != 1 {
		t.Fatalf("upstream hits = %d, want exactly 1", hits)
	}
}

// 【P2-9】脱钩之后单条超时仍然生效：慢上游到点判失败并退款（钱不能挂在一条挂死的调用上）。
func TestImageTaskTrack4PerTaskTimeoutStillFailsAndRefunds(t *testing.T) {
	ctx := setupImageTaskPollTestDB(t)

	prevBudget, prevTimeout := imageTaskRunRoundBudget, imageTaskRunTaskTimeout
	imageTaskRunRoundBudget = 5 * time.Second
	imageTaskRunTaskTimeout = 80 * time.Millisecond
	t.Cleanup(func() { imageTaskRunRoundBudget, imageTaskRunTaskTimeout = prevBudget, prevTimeout })

	stub := newImageTaskUpstreamStub()
	stub.hold = 400 * time.Millisecond
	channel := newImageTaskTrack4Channel(t, ctx, "image-task-track4-timeout", stub.server(t).URL, outbound.OutboundTypeOpenAIChat)
	user := createImageTaskPollTestUser(t, ctx, 1.0)
	if err := op.UserRecordUsage(user.ID, 0.5, ctx); err != nil {
		t.Fatalf("pre-charge: %v", err)
	}
	task := newImageTaskPollTestTask(t, ctx, channel, user, "imgtask_track4_timeout", 0.5, time.Hour)

	runImageTaskPollOnce()

	stored := reloadImageTask(t, ctx, task.TaskID)
	if stored.Status != model.ImageTaskStatusFailed {
		t.Fatalf("status = %q, want failed after the per-task timeout", stored.Status)
	}
	if stored.ErrorMessage == "" {
		t.Fatal("a timeout must leave a readable reason")
	}
	if got := reloadImageTaskUser(t, user.ID).Balance; got != 1.0 {
		t.Fatalf("balance = %v, want 1.0 (refunded)", got)
	}
	if hits := stub.hitCount(); hits != 1 {
		t.Fatalf("upstream hits = %d, want 1", hits)
	}
}

// 事务化终态的边界证据：同一条任务只结算一次（第二轮没有新的上游调用、没有二次退款）。
func TestImageTaskTrack4TerminalSettlementIsIdempotent(t *testing.T) {
	ctx := setupImageTaskPollTestDB(t)
	stub := newImageTaskUpstreamStub()
	channel := newImageTaskTrack4Channel(t, ctx, "image-task-track4-idem", stub.server(t).URL, outbound.OutboundTypeOpenAIChat)
	user := createImageTaskPollTestUser(t, ctx, 1.0)
	if err := op.UserRecordUsage(user.ID, 0.5, ctx); err != nil {
		t.Fatalf("pre-charge: %v", err)
	}
	task := newImageTaskPollTestTask(t, ctx, channel, user, "imgtask_track4_idem", 0.5, time.Hour)

	runImageTaskPollOnce()
	runImageTaskPollOnce()

	stored := reloadImageTask(t, ctx, task.TaskID)
	if stored.Status != model.ImageTaskStatusCompleted || stored.Cost != 0.5 {
		t.Fatalf("task = %s cost %v, want completed 0.5", stored.Status, stored.Cost)
	}
	if got := reloadImageTaskUser(t, user.ID).Balance; got != 0.5 {
		t.Fatalf("balance = %v, want 0.5 (no double settlement)", got)
	}
	if hits := stub.hitCount(); hits != 1 {
		t.Fatalf("upstream hits = %d, want exactly 1 (a terminal task is never re-run)", hits)
	}
	var count int64
	if err := db.GetDB().WithContext(ctx).Model(&model.ImageTask{}).Where("task_id = ?", task.TaskID).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("task rows = %d (err %v), want 1", count, err)
	}
}
