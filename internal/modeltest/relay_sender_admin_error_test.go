package modeltest

// Hark 11-28 11:48：检测页/失败明细对管理员显示上游原始 message（本地原样）。
// 背景案例是生产一次 402：检测页只看到通用文案 "Upstream request failed (status
// 402, code octopus_upstream_non_2xx)"，管理员看不出原因。fixture 全部使用虚构
// 上游名与虚构文案（公开仓边界，不写真实上游标识）。本测试钉住：RunChannel 走
// 正式整装（relay 主链）失败时，result.Error 与失败 attempt 明细里必须带上游
// message 原文；客户端出口 clientSafeUpstreamMessage 的打码口径不受影响（那是
// relay 包自己的测试范围）。

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func TestRelaySenderAdminErrorCarriesUpstreamMessage(t *testing.T) {
	ctx := setupModelTestDB(t)
	const upstreamMessage = "example-provider: synthetic budget exhausted message. (HTTP 402, 9001)"
	upstream := newPackingParityUpstream(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = io.WriteString(w, `{"error":{"message":"`+upstreamMessage+`","type":"upstream_error"}}`)
	})

	channel := dbmodel.Channel{
		Name:     "admin-error-402",
		Type:     outbound.OutboundTypeOpenAIChat,
		Enabled:  true,
		Model:    "demo-vibe-pro",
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
		Model:          "demo-vibe-pro",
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

func setUnifiedAdminErrorMode(t *testing.T) {
	t.Helper()
	if err := op.SettingSetString(dbmodel.SettingKeyUpstreamErrorBodyMode, dbmodel.UpstreamErrorBodyModeUnified); err != nil {
		t.Fatalf("设置 unified 报错档位失败: %v", err)
	}
}

func createAdminErrorChannel(t *testing.T, ctx context.Context, name, key, upstreamURL string) dbmodel.Channel {
	t.Helper()
	channel := dbmodel.Channel{
		Name:          name,
		Type:          outbound.OutboundTypeOpenAIChat,
		Enabled:       true,
		Model:         "demo-vibe-pro",
		MaxConcurrent: 1,
		BaseUrls:      []dbmodel.BaseUrl{{URL: upstreamURL}},
		Keys:          []dbmodel.ChannelKey{{Enabled: true, ChannelKey: key}},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("创建渠道失败: %v", err)
	}
	stored, err := op.ChannelGet(channel.ID, ctx)
	if err != nil {
		t.Fatalf("回读渠道失败: %v", err)
	}
	balancer.ResetChannel(channel.ID)
	balancer.ResetChannelGates()
	t.Cleanup(balancer.ResetChannelGates)
	return *stored
}

func runAdminErrorChannel(t *testing.T, ctx context.Context, channel dbmodel.Channel) dbmodel.ModelTestResult {
	t.Helper()
	noStream := false
	result, err := RunChannel(ctx, channel, dbmodel.ModelTestRequest{
		Model:          "demo-vibe-pro",
		ChannelID:      channel.ID,
		Endpoint:       "openai_chat",
		Prompt:         packingParityPrompt,
		Stream:         &noStream,
		TimeoutSeconds: 60,
	})
	if err != nil {
		t.Fatalf("RunChannel 本身报错（不应发生，失败应落在 result 里）: %v", err)
	}
	if len(result.Results) == 0 {
		t.Fatal("没有检测结果行")
	}
	return result.Results[0]
}

func requireFailedAttemptMessage(t *testing.T, row dbmodel.ModelTestResult, want string) {
	t.Helper()
	for _, a := range row.Attempts {
		if a.Status == dbmodel.AttemptFailed && strings.Contains(a.Msg, want) {
			return
		}
	}
	t.Fatalf("没有失败 attempt 明细包含 %q: %+v", want, row.Attempts)
}

func TestRelaySenderAdminErrorUnifiedPreservesStructured403(t *testing.T) {
	ctx := setupModelTestDB(t)
	setUnifiedAdminErrorMode(t)
	const reason = "synthetic structured permission reason for admin 403"
	upstream := newPackingParityUpstream(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error":{"type":"permission_error","code":"forbidden_region","message":"`+reason+`"}}`)
	})
	channel := createAdminErrorChannel(t, ctx, "admin-error-403-unified", "sk-admin-err-not-a-real-key-0403", upstream.url())

	row := runAdminErrorChannel(t, ctx, channel)
	if row.Success {
		t.Fatal("上游 403 时检测不应成功")
	}
	if row.StatusCode != http.StatusForbidden {
		t.Fatalf("unified 下真实上游 403 被覆盖: got %d, want 403 (error=%s)", row.StatusCode, row.Error)
	}
	if !strings.Contains(row.Error, reason) {
		t.Errorf("result.Error 丢失结构化原因。\n got: %s\nwant substring: %s", row.Error, reason)
	}
	if !strings.Contains(row.Error, "上游返回 403:") {
		t.Errorf("result.Error 应保留真实上游状态前缀，got: %s", row.Error)
	}
	requireFailedAttemptMessage(t, row, reason)
}

func TestRelaySenderAdminErrorUnifiedKeepsReal503(t *testing.T) {
	ctx := setupModelTestDB(t)
	setUnifiedAdminErrorMode(t)
	const reason = "synthetic upstream overloaded reason 503"
	upstream := newPackingParityUpstream(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"type":"server_error","message":"`+reason+`"}}`)
	})
	channel := createAdminErrorChannel(t, ctx, "admin-error-503-unified", "sk-admin-err-not-a-real-key-0503", upstream.url())

	row := runAdminErrorChannel(t, ctx, channel)
	if row.Success {
		t.Fatal("上游 503 时检测不应成功")
	}
	if row.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("真实上游 503 必须保持 503: got %d (error=%s)", row.StatusCode, row.Error)
	}
	if !strings.Contains(row.Error, reason) {
		t.Errorf("result.Error 丢失 503 结构化原因。\n got: %s\nwant substring: %s", row.Error, reason)
	}
	if strings.Contains(row.Error, "上游返回 403:") {
		t.Errorf("真实 503 不得被改写成 403: %s", row.Error)
	}
	requireFailedAttemptMessage(t, row, reason)
}

func TestRelaySenderAdminErrorUnifiedLocalGateBusyStaysLocal429(t *testing.T) {
	ctx := setupModelTestDB(t)
	setUnifiedAdminErrorMode(t)
	upstream := newPackingParityUpstream(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"OK"}}]}`)
	})
	channel := createAdminErrorChannel(t, ctx, "admin-error-gate-unified", "sk-admin-gate-not-a-real-key-0429", upstream.url())
	release, reason := balancer.AdmitChannelGate(context.Background(), channel.ID, 1, 0, 0, 0, 0, nil)
	if reason != "" {
		t.Fatalf("占住渠道并发位失败: %q", reason)
	}
	defer release.Release()

	row := runAdminErrorChannel(t, ctx, channel)
	if row.Success {
		t.Fatal("本地闸门忙时检测不应成功")
	}
	if row.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("无上游本地限流必须保持 429: got %d (error=%s)", row.StatusCode, row.Error)
	}
	if !strings.Contains(row.Error, "渠道限流（本地）") {
		t.Errorf("本地限流原因丢失: %s", row.Error)
	}
	if upstream.count() != 0 {
		t.Fatalf("本地闸门拒绝时不应触达上游，hits=%d", upstream.count())
	}
	requireFailedAttemptMessage(t, row, "渠道限流（本地）")
}

func TestRelaySenderAdminErrorUnifiedRedactsChannelCredential(t *testing.T) {
	ctx := setupModelTestDB(t)
	setUnifiedAdminErrorMode(t)
	const key = "sk-admin-redact-not-a-real-key-0403"
	const reason = "synthetic rejection echoed"
	upstream := newPackingParityUpstream(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error":{"type":"permission_error","message":"`+reason+` `+key+` for admin redaction check"}}`)
	})
	channel := createAdminErrorChannel(t, ctx, "admin-error-redact-unified", key, upstream.url())

	row := runAdminErrorChannel(t, ctx, channel)
	if row.Success {
		t.Fatal("上游 403 时检测不应成功")
	}
	if row.StatusCode != http.StatusForbidden {
		t.Fatalf("脱敏对照下真实 403 仍须保留: got %d (error=%s)", row.StatusCode, row.Error)
	}
	if strings.Contains(row.Error, key) {
		t.Errorf("result.Error 泄露渠道凭据: %s", row.Error)
	}
	if !strings.Contains(row.Error, reason) || !strings.Contains(row.Error, "[已省略]") {
		t.Errorf("result.Error 应保留脱敏后的原因: %s", row.Error)
	}
	for _, a := range row.Attempts {
		if strings.Contains(a.Msg, key) {
			t.Errorf("attempt 明细泄露渠道凭据: %s", a.Msg)
		}
	}
	requireFailedAttemptMessage(t, row, reason)
}
