package modeltest

// Hark 11-28 11:48：检测页/失败明细对管理员显示上游原始 message（本地原样）。
// 生产案例：mistral-vibe 上游 402，原话 "Mistral Vibe Code: API budget exhausted.
// (HTTP 402, 2303)"，检测页只看到通用文案 "Upstream request failed (status 402,
// code octopus_upstream_non_2xx)"，管理员看不出原因。本测试钉住：RunChannel 走
// 正式整装（relay 主链）失败时，result.Error 与失败 attempt 明细里必须带上游
// message 原文；客户端出口 clientSafeUpstreamMessage 的打码口径不受影响（那是
// relay 包自己的测试范围）。

import (
	"io"
	"net/http"
	"strings"
	"testing"

	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

func TestRelaySenderAdminErrorCarriesUpstreamMessage(t *testing.T) {
	ctx := setupModelTestDB(t)
	const upstreamMessage = "Mistral Vibe Code: API budget exhausted. (HTTP 402, 2303)"
	upstream := newPackingParityUpstream(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = io.WriteString(w, `{"error":{"message":"`+upstreamMessage+`","type":"upstream_error"}}`)
	})

	channel := dbmodel.Channel{
		Name:     "admin-error-402",
		Type:     outbound.OutboundTypeOpenAIChat,
		Enabled:  true,
		Model:    "mistral-vibe-pro",
		BaseUrls: []dbmodel.BaseUrl{{URL: upstream.url()}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "sk-admin-err-not-a-real-key-0001"}},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("创建渠道失败: %v", err)
	}
	stored, err := op.ChannelGet(channel.ID, ctx)
	if err != nil {
		t.Fatalf("回读渠道失败: %v", err)
	}

	noStream := false
	request := dbmodel.ModelTestRequest{
		Model:          "mistral-vibe-pro",
		ChannelID:      channel.ID,
		Endpoint:       "openai_chat",
		Prompt:         packingParityPrompt,
		Stream:         &noStream,
		TimeoutSeconds: 60,
	}
	result, err := RunChannel(ctx, *stored, request)
	if err != nil {
		t.Fatalf("RunChannel 本身报错（不应发生，失败应落在 result 里）: %v", err)
	}
	if len(result.Results) == 0 {
		t.Fatal("没有检测结果行")
	}
	row := result.Results[0]
	if row.Success {
		t.Fatal("上游 402 时检测不应成功")
	}
	if !strings.Contains(row.Error, upstreamMessage) {
		t.Errorf("result.Error 不含上游原话。\n got: %s\nwant substring: %s", row.Error, upstreamMessage)
	}
	found := false
	for _, a := range row.Attempts {
		if a.Status == dbmodel.AttemptFailed && strings.Contains(a.Msg, upstreamMessage) {
			found = true
		}
	}
	if !found {
		t.Errorf("没有任何失败 attempt 的明细带上游原话: %+v", row.Attempts)
	}
}
