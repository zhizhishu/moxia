package handlers

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

type assistantUpstreamCapture struct {
	Path          string
	Authorization string
	Payload       []byte
}

// TestAdminAssistantChatThroughFixedDeepSeekChannel 走真实路由、鉴权、handler、
// assistant.Complete 和 relay 固定渠道链路，只把上游换成本地 httptest 假服务。
// 本地假上游沿用 redteam_lab_test.go 等固定渠道夹具的 httptest.NewServer +
// op.ChannelCreate 做法，不改生产限制或生产代码。
func TestAdminAssistantChatThroughFixedDeepSeekChannel(t *testing.T) {
	env := setupUserAdminEnv(t)

	var (
		mu       sync.Mutex
		captures []assistantUpstreamCapture
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		payload, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read upstream request body: %v", err)
		}
		mu.Lock()
		captures = append(captures, assistantUpstreamCapture{
			Path:          r.URL.Path,
			Authorization: r.Header.Get("Authorization"),
			Payload:       payload,
		})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-assistant-fixture","object":"chat.completion","model":"deepseek-chat","choices":[{"index":0,"message":{"role":"assistant","content":"  管理建议：请先核对渠道配置  "},"finish_reason":"stop"}],"usage":{"prompt_tokens":17,"completion_tokens":9,"total_tokens":26}}`))
	}))
	t.Cleanup(upstream.Close)

	upstreamRequests := func() []assistantUpstreamCapture {
		mu.Lock()
		defer mu.Unlock()
		return append([]assistantUpstreamCapture(nil), captures...)
	}

	selected := model.Channel{
		Name:           "assistant-deepseek-chat",
		Type:           outbound.OutboundTypeOpenAIChat,
		Enabled:        true,
		SelectedModels: []string{"deepseek-chat"},
		BaseUrls:       []model.BaseUrl{{URL: upstream.URL}},
		Keys:           []model.ChannelKey{{Enabled: true, ChannelKey: "sk-assistant-fixture-key"}},
	}
	if err := op.ChannelCreate(&selected, env.ctx); err != nil {
		t.Fatalf("create selected channel: %v", err)
	}
	disabled := model.Channel{
		Name:           "assistant-disabled-chat",
		Type:           outbound.OutboundTypeOpenAIChat,
		Enabled:        false,
		SelectedModels: []string{"deepseek-chat"},
		BaseUrls:       []model.BaseUrl{{URL: upstream.URL}},
		Keys:           []model.ChannelKey{{Enabled: true, ChannelKey: "sk-assistant-disabled-key"}},
	}
	if err := op.ChannelCreate(&disabled, env.ctx); err != nil {
		t.Fatalf("create disabled channel: %v", err)
	}

	// 只有选定的已启用 DeepSeek 兼容 Chat 渠道出现在目标列表里。
	targetsRec := assistantRequest(env.engine, http.MethodGet, "/api/v1/assistant/targets", env.token, "")
	if targetsRec.Code != http.StatusOK {
		t.Fatalf("targets: status=%d body=%s", targetsRec.Code, targetsRec.Body.String())
	}
	var targets []struct {
		ChannelID int    `json:"channel_id"`
		Model     string `json:"model"`
		Protocol  string `json:"protocol"`
	}
	if err := json.Unmarshal(decodeAssistantEnvelope(t, targetsRec).Data, &targets); err != nil {
		t.Fatalf("decode targets: %v", err)
	}
	if len(targets) != 1 || targets[0].ChannelID != selected.ID || targets[0].Model != "deepseek-chat" || targets[0].Protocol != "openai-chat" {
		t.Fatalf("targets = %+v, want only enabled DeepSeek chat channel %d", targets, selected.ID)
	}

	chatBody := func(channelID int, modelName string) string {
		raw, err := json.Marshal(map[string]any{
			"scope":      "none",
			"channel_id": channelID,
			"model":      modelName,
			"messages":   []map[string]string{{"role": "user", "content": "请分析这个渠道的配置"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}

	rec := assistantRequest(env.engine, http.MethodPost, "/api/v1/assistant/chat", env.token, chatBody(selected.ID, "deepseek-chat"))
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("chat: status=%d cache=%q body=%s", rec.Code, rec.Header().Get("Cache-Control"), rec.Body.String())
	}
	var completion struct {
		Reply        string `json:"reply"`
		InputTokens  int64  `json:"input_tokens"`
		OutputTokens int64  `json:"output_tokens"`
	}
	if err := json.Unmarshal(decodeAssistantEnvelope(t, rec).Data, &completion); err != nil {
		t.Fatalf("decode completion: %v", err)
	}
	if completion.Reply != "管理建议：请先核对渠道配置" || completion.InputTokens != 17 || completion.OutputTokens != 9 {
		t.Fatalf("completion = %+v, want trimmed reply with usage 17/9", completion)
	}

	requests := upstreamRequests()
	if len(requests) != 1 {
		t.Fatalf("upstream requests = %d, want 1", len(requests))
	}
	upstreamReq := requests[0]
	if upstreamReq.Path != "/v1/chat/completions" || upstreamReq.Authorization != "Bearer sk-assistant-fixture-key" {
		t.Fatalf("upstream request path=%q auth=%q, want fixed channel request", upstreamReq.Path, upstreamReq.Authorization)
	}
	var payload struct {
		Model    string `json:"model"`
		Stream   bool   `json:"stream"`
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(upstreamReq.Payload, &payload); err != nil {
		t.Fatalf("decode upstream payload %q: %v", upstreamReq.Payload, err)
	}
	if payload.Model != "deepseek-chat" || payload.Stream || len(payload.Messages) != 2 {
		t.Fatalf("upstream payload model=%q stream=%v messages=%d", payload.Model, payload.Stream, len(payload.Messages))
	}
	if payload.Messages[0].Role != "system" || payload.Messages[1].Role != "user" || payload.Messages[1].Content != "请分析这个渠道的配置" {
		t.Fatalf("upstream messages = %+v, want system then user content", payload.Messages)
	}
	for _, want := range []string{"墨匣", "不可信", "<untrusted_site_data>", "无附加记录", "本次仅问答，未读取站点记录。"} {
		if !strings.Contains(payload.Messages[0].Content, want) {
			t.Errorf("system message missing %q: %s", want, payload.Messages[0].Content)
		}
	}

	for _, tc := range []struct {
		name      string
		channelID int
		model     string
	}{
		{name: "unselected model", channelID: selected.ID, model: "deepseek-reasoner"},
		{name: "disabled channel", channelID: disabled.ID, model: "deepseek-chat"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := assistantRequest(env.engine, http.MethodPost, "/api/v1/assistant/chat", env.token, chatBody(tc.channelID, tc.model))
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status=%d want 503 body=%s", rec.Code, rec.Body.String())
			}
			if msg := decodeAssistantEnvelope(t, rec).Message; msg != "assistant target unavailable" {
				t.Fatalf("message=%q want assistant target unavailable", msg)
			}
			if got := len(upstreamRequests()); got != 1 {
				t.Fatalf("upstream requests = %d, want 1 (no packet for unavailable target)", got)
			}
		})
	}
}
