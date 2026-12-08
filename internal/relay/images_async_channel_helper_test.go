package relay

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/price"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// 异步生图的渠道准入（D-IMG-P1-4）。
//
// 同步 /v1/images/* 对原生 Gemini 渠道有专门适配（geminiImagesAttempt），异步执行器只有
// OpenAI 兼容的重放出口。这条判据必须在**受理时**就分开两者，否则一条注定失败的任务
// 会先扣钱、占在途预留，再在后台白打一次上游。
func TestImageTaskChannelSupportsAsyncReplay(t *testing.T) {
	supported := []outbound.OutboundType{
		outbound.OutboundTypeOpenAIChat,
		outbound.OutboundTypeOpenAIResponse,
		outbound.OutboundTypeCustomOpenAIChat,
	}
	for _, channelType := range supported {
		if !ImageTaskChannelSupportsAsyncReplay(channelType) {
			t.Fatalf("channel type %d must be replayable by async image tasks", channelType)
		}
	}

	// 原生 Gemini：同步能走，异步不能（没有 Gemini 请求/响应适配）。
	if ImageTaskChannelSupportsAsyncReplay(outbound.OutboundTypeGemini) {
		t.Fatal("native Gemini channels are not replayable by the async image executor and must be rejected")
	}
	// 与同步图片端点压根不兼容的类型，异步同样不支持。
	for _, channelType := range []outbound.OutboundType{outbound.OutboundTypeAnthropic, outbound.OutboundTypeOpenAIEmbedding} {
		if ImageTaskChannelSupportsAsyncReplay(channelType) {
			t.Fatalf("channel type %d is not an images channel; async must not claim it is replayable", channelType)
		}
	}
}

// 拒绝文案必须说清"是哪个模型、该怎么办"（中英各一句），并按模型名填好。
func TestImageTaskNativeChannelUnsupportedMessageIsActionable(t *testing.T) {
	message := imageTaskNativeChannelUnsupportedMessage("  gemini-3-pro-image  ")
	if !strings.Contains(message, "gemini-3-pro-image") {
		t.Fatalf("message must name the model: %q", message)
	}
	for _, want := range []string{"Gemini", "/v1/images/generations", "OpenAI"} {
		if !strings.Contains(message, want) {
			t.Fatalf("message must mention %q: %s", want, message)
		}
	}
	if strings.TrimSpace(imageTaskNativeChannelSkipReason) == "" {
		t.Fatal("the routing audit needs a non-empty skip reason")
	}
}

// 受理时的分流：只有原生 Gemini 渠道可用 → 400 + 可照做的说明，**不**建任务、不预占；
// 同样的模型挂在 OpenAI 兼容渠道上 → 照常 202（对照组，证明这条用例真的走到了受理）。
func TestImagesAsyncSubmitRejectsNativeGeminiChannelAtAdmission(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const modelName = "async-track4-admission-model"

	submit := func(t *testing.T, channelType outbound.OutboundType) (*httptest.ResponseRecorder, []model.ImageTask, model.User) {
		t.Helper()
		ctx := setupRelayErrorDB(t)
		if err := op.SettingSetString(model.SettingKeyAsyncImageEnabled, "true"); err != nil {
			t.Fatalf("enable async images: %v", err)
		}
		// 有价才走得到受理（没价会被价格门挡在更前面，测不到渠道准入）。
		price.SetLLMPrice(modelName, model.LLMPrice{Input: 1, Output: 1})
		t.Cleanup(func() { price.SetLLMPrice(modelName, model.LLMPrice{}) })
		createPathTestChannel(t, ctx, "async-track4-channel", channelType, "http://127.0.0.1:1", modelName, nil)
		user, err := op.UserCreate(model.UserCreateRequest{
			Username: "async-track4-" + channelTypeName(channelType),
			Password: "test-password-123",
			Role:     model.UserRoleUser,
			Status:   model.UserStatusActive,
			Balance:  10,
		}, ctx)
		if err != nil {
			t.Fatalf("create user: %v", err)
		}

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations/async",
			strings.NewReader(`{"model":"`+modelName+`","prompt":"a quiet lake"}`))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set("user_id", user.ID)
		c.Set("request_ip", "127.0.0.1")

		ImagesAsyncSubmit(model.ImageTaskEndpointGenerations, c)

		var tasks []model.ImageTask
		if err := db.GetDB().WithContext(ctx).Model(&model.ImageTask{}).Find(&tasks).Error; err != nil {
			t.Fatalf("list image tasks: %v", err)
		}
		// 无论哪种结果，都别把在途预留留在进程账本里影响后续用例。
		for _, task := range tasks {
			op.ImageTaskReservationRelease(task.TaskID)
		}
		return rec, tasks, user
	}

	t.Run("native gemini is rejected before any task exists", func(t *testing.T) {
		rec, tasks, _ := submit(t, outbound.OutboundTypeGemini)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400 (body=%s)", rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		if !strings.Contains(body, "Gemini") || !strings.Contains(body, "/v1/images/generations") {
			t.Fatalf("the client needs an actionable reason, got %s", body)
		}
		if len(tasks) != 0 {
			t.Fatalf("%d task(s) were created for a channel the executor cannot replay", len(tasks))
		}
	})

	t.Run("openai compatible channel is still accepted", func(t *testing.T) {
		rec, tasks, _ := submit(t, outbound.OutboundTypeOpenAIChat)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("status = %d, want 202 (body=%s)", rec.Code, rec.Body.String())
		}
		if len(tasks) != 1 || tasks[0].Status != model.ImageTaskStatusProcessing {
			t.Fatalf("tasks = %+v, want exactly one processing task", tasks)
		}
	})
}

// channelTypeName 只给用户名去重用（同名用户会被唯一索引撞掉）。
func channelTypeName(channelType outbound.OutboundType) string {
	switch channelType {
	case outbound.OutboundTypeGemini:
		return "gemini"
	default:
		return "openai"
	}
}
