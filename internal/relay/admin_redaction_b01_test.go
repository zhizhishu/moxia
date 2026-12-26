package relay

// 上游侧文本的凭据边界（B01，取代 pack-1128 的「审计一律原样」口径）。
//
// 用户本轮拍板：管理员诊断里只遮蔽**渠道自己的**上游凭据（key 原文、base URL 里的凭据、
// Bearer/sk-/AKIA 等明显形状）；用户请求内容（请求体、提示词）里的密钥一律原样保留，
// 方便管理员审查。本文件钉三件事：
//  1. 上游响应体/传输错误派生的 attempts.msg 不含渠道 key；
//  2. 上游回显的别人家凭据形状（含 AWS AKIA）同样被遮蔽；
//  3. 用户请求体里的 sk- 原文一个字都不改，且 `adminSafeUpstreamText` 不被套到入站请求路径上。

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	"github.com/zhizhishu/moxia/internal/utils/xredact"
)

const b01ChannelKey = "sk-chankey-live-A1B2C3D4"

// newB01UpstreamChannel 建一个 enabled 的 chat 渠道：key 是本文件已知的固定值，
// 让上游可以把这条 key 原文回显进错误体（模拟真实上游 401 的回显）。
func newB01UpstreamChannel(t *testing.T, ctx context.Context, upstreamURL string) dbmodel.Channel {
	t.Helper()
	channel := dbmodel.Channel{
		Name:                  "b01-redaction-channel",
		Type:                  outbound.OutboundTypeOpenAIChat,
		Enabled:               true,
		DisableCircuitBreaker: true,
		Model:                 "upstream-model",
		ModelMapping:          map[string]string{"request-model": "upstream-model"},
		Priority:              1,
		BaseUrls:              []dbmodel.BaseUrl{{URL: upstreamURL}},
		Keys:                  []dbmodel.ChannelKey{{Enabled: true, ChannelKey: b01ChannelKey}},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	return channel
}

// TestUpstreamCredentialMaskedButUserBodyKept 是 B01 的双向钉：同一条失败请求里，
// 上游回显的渠道 key 与 AKIA 形状被遮蔽，用户请求体里的 sk- 原样保留。
func TestUpstreamCredentialMaskedButUserBodyKept(t *testing.T) {
	ctx := setupRelayErrorDB(t)
	if err := op.RelayLogClear(ctx, nil); err != nil {
		t.Fatalf("clear fixture relay logs: %v", err)
	}
	const userSecret = "sk-user-own-prompt-secret-1234567"
	const awsKey = "AKIAABCDEFGHIJKLMNOP"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"Incorrect API key provided: ` + b01ChannelKey + ` (aws ` + awsKey + `)"}}`))
	}))
	t.Cleanup(upstream.Close)
	newB01UpstreamChannel(t, ctx, upstream.URL)

	rec, c := newChatGin()
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{
		"model":"request-model",
		"messages":[{"role":"user","content":"my own key is `+userSecret+`"}]
	}`))
	c.Request.Header.Set("Content-Type", "application/json")
	Handler(inbound.InboundTypeOpenAIChat, c)
	if rec.Code < 400 {
		t.Fatalf("fixture must fail (401 upstream), got HTTP %d", rec.Code)
	}

	logs, err := op.RelayLogList(ctx, nil, nil, 1, 10, nil)
	if err != nil {
		t.Fatalf("list relay logs: %v", err)
	}
	if len(logs) != 1 {
		t.Fatalf("expected exactly one relay log row, got %d", len(logs))
	}
	detail, err := op.RelayLogGetByID(ctx, logs[0].ID, nil)
	if err != nil {
		t.Fatalf("get relay log detail: %v", err)
	}
	if len(detail.Attempts) == 0 {
		t.Fatalf("fixture should record one upstream attempt")
	}
	msg := detail.Attempts[len(detail.Attempts)-1].Msg
	if msg == "" {
		t.Fatalf("attempt message must carry the (masked) upstream reason")
	}
	for _, leak := range []string{b01ChannelKey, awsKey} {
		if strings.Contains(msg, leak) {
			t.Fatalf("attempts.msg leaked upstream credential %q: %s", leak, msg)
		}
		if strings.Contains(detail.Error, leak) {
			t.Fatalf("relay log error leaked upstream credential %q: %s", leak, detail.Error)
		}
	}
	// 用户内容：请求体原样保留（含用户自己的 sk-），这是管理员审查要看的原文。
	if !strings.Contains(detail.RequestContent, userSecret) {
		t.Fatalf("user request content must keep its own secret verbatim, got %q", detail.RequestContent)
	}
}

func TestAdminAuditMasksExactChannelKeyInBody(t *testing.T) {
	upErr := newUpstreamError(http.StatusUnauthorized,
		[]byte(`{"error":{"message":"bad key `+b01ChannelKey+` rejected"}}`))

	audit := auditErrorMessage(upErr, b01ChannelKey)
	if strings.Contains(audit, b01ChannelKey) {
		t.Fatalf("admin audit leaked the exact channel key: %q", audit)
	}
	if !strings.Contains(audit, "[已省略]") {
		t.Fatalf("exact channel key replacement marker missing: %q", audit)
	}
	// 未传精确名单时形状兜底仍然兜住 sk- 形态（上游回显别人的 key 也一样）。
	if fallback := auditErrorMessage(upErr); strings.Contains(fallback, b01ChannelKey) {
		t.Fatalf("credential-shape fallback must mask sk- shapes: %q", fallback)
	}
}

func TestAdminAuditMasksTransportErrorURLSecrets(t *testing.T) {
	secrets := attemptSecretValues(&dbmodel.Channel{
		BaseUrls: []dbmodel.BaseUrl{{URL: "https://upstream-fake.example.internal/v1"}},
	}, b01ChannelKey)
	raw := `Post "https://upstream-fake.example.internal/v1/chat?key=` + b01ChannelKey + `": dial tcp: connection refused`
	audit := attemptAuditMessage(false, 0, errors.New(raw), secrets...)
	for _, leak := range []string{b01ChannelKey, "upstream-fake.example.internal"} {
		if strings.Contains(audit, leak) {
			t.Fatalf("attempts.msg leaked %q: %s", leak, audit)
		}
	}
}

// TestDebugCaptureMasksUpstreamErrorBody keeps the administrator debug error body
// verbatim, and checks the downstream client projection does not expose the channel key.
func TestDebugCaptureMasksUpstreamErrorBody(t *testing.T) {
	secrets := attemptSecretValues(&dbmodel.Channel{
		BaseUrls: []dbmodel.BaseUrl{{URL: "https://upstream-fake.example.internal/v1"}},
	}, b01ChannelKey)
	raw := `{"error":{"message":"bad key ` + b01ChannelKey + `"}}`
	call := &debugCall{d: &debugRecorder{start: time.Now()}, secrets: secrets}
	call.errorBody([]byte(raw))
	if call.rec.ErrorBody != raw {
		t.Fatalf("admin debug ErrorBody = %q, want raw upstream body %q", call.rec.ErrorBody, raw)
	}
	_, _, _, msg := relayErrorResponseFor(newUpstreamError(http.StatusUnauthorized, []byte(raw)), clientErrorScope{})
	if strings.Contains(msg, b01ChannelKey) {
		t.Fatalf("downstream error leaked channel key: %q", msg)
	}
}

func TestXredactCoversAWSKeyShape(t *testing.T) {
	const awsKey = "AKIAABCDEFGHIJKLMNOP"
	if out := xredact.Secrets("aws key " + awsKey + " echoed"); strings.Contains(out, awsKey) {
		t.Fatalf("AKIA shape must be redacted: %q", out)
	}
	// 长度不足的普通大写词不能被误伤。
	if got := xredact.Secrets("AKIA not-a-key"); got != "AKIA not-a-key" {
		t.Fatalf("short token must not be redacted: %q", got)
	}
}

// TestAdminSafeUpstreamTextNeverUsedOnInboundPaths 是反向护栏：这条路只许处理上游来的
// 文本，绝不能被套到用户请求体/入站请求处理路径上（否则会改写用户自己的密钥）。
func TestAdminSafeUpstreamTextNeverUsedOnInboundPaths(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read relay package dir: %v", err)
	}
	forbidden := []string{"redact.go", "redact_custom.go", "relay_request.go", "client_validation.go"}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		data, err := os.ReadFile(filepath.Clean(name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if !strings.Contains(string(data), "adminSafeUpstreamText(") {
			continue
		}
		for _, banned := range forbidden {
			if name == banned {
				t.Fatalf("%s must not call adminSafeUpstreamText: inbound user content is never redacted", name)
			}
		}
	}
}
