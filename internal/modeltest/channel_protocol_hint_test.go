package modeltest

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func TestDedicatedProtocolHintsRefuseProbeAndRelaySenders(t *testing.T) {
	systemOne := dbmodel.Channel{
		ID:       51,
		Name:     "systemone-hint",
		Type:     outbound.OutboundTypeSystemOne,
		Enabled:  true,
		BaseUrls: []dbmodel.BaseUrl{{URL: "https://upstream.example/v1"}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "fixture"}},
	}
	if _, err := NewProbeSender(systemOne, "wire-a", ""); err == nil || err.Error() != "决策模型渠道不走模型校验探针，请用渠道里的「测试」" {
		t.Fatalf("systemone NewProbeSender hint = %v", err)
	}
	if _, err := NewRelaySender(systemOne, "wire-a", ""); err == nil || err.Error() != "决策模型渠道不走 relay 检测，请用渠道里的「测试」" {
		t.Fatalf("systemone NewRelaySender hint = %v", err)
	}

	embedding := dbmodel.Channel{
		ID:       52,
		Name:     "embedding-hint",
		Type:     outbound.OutboundTypeOpenAIEmbedding,
		Enabled:  true,
		BaseUrls: []dbmodel.BaseUrl{{URL: "https://upstream.example/v1"}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "fixture"}},
	}
	if _, err := NewProbeSender(embedding, "wire-a", ""); err == nil || err.Error() != "渠道类型 5 不支持探针校验" {
		t.Fatalf("embedding NewProbeSender hint = %v", err)
	}
	if _, err := NewRelaySender(embedding, "wire-a", ""); err == nil || err.Error() != "渠道类型 5 不支持 relay 检测" {
		t.Fatalf("embedding NewRelaySender hint = %v", err)
	}
}

func TestDedicatedProtocolChannelTestDoesNotSendChatBody(t *testing.T) {
	ctx := setupModelTestDB(t)
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}]}`))
	}))
	t.Cleanup(upstream.Close)

	channel := dbmodel.Channel{
		Name:           "embedding-dedicated-chat-test",
		Type:           outbound.OutboundTypeOpenAIEmbedding,
		Enabled:        true,
		BaseUrls:       []dbmodel.BaseUrl{{URL: upstream.URL}},
		Keys:           []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "fixture"}},
		SelectedModels: []string{"wire-a"},
	}
	result, err := RunChannel(ctx, channel, dbmodel.ModelTestRequest{
		Model:                "wire-a",
		Endpoint:             "openai_chat",
		TestUpstreamEndpoint: true,
	})
	if err != nil {
		t.Fatalf("RunChannel: %v", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("a dedicated embedding channel must not receive a chat test, got %d request(s)", calls.Load())
	}
	if len(result.Results) != 1 || result.Results[0].Success {
		t.Fatalf("result = %#v, want one failure", result.Results)
	}
	attempts := result.Results[0].Attempts
	if len(attempts) != 1 || attempts[0].Status != dbmodel.AttemptSkipped || !strings.Contains(attempts[0].Msg, "channel type 5 does not support model connectivity tests") {
		t.Fatalf("attempts = %#v, want one explicit protocol skip", attempts)
	}
}
