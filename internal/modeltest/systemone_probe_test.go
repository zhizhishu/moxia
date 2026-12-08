package modeltest

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func TestSystemOneChannelProbeSendsDecisionBody(t *testing.T) {
	ctx := setupModelTestDB(t)
	var gotPath, gotUA, gotOriginator string
	var gotBody map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotUA = r.Header.Get("User-Agent")
		gotOriginator = r.Header.Get("Originator")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"answers":{"q":{"type":"noul","noul":1}}}`))
	}))
	t.Cleanup(upstream.Close)

	channel := dbmodel.Channel{
		Name:    "decision",
		Type:    outbound.OutboundTypeSystemOne,
		Enabled: true,
		Cloak:   dbmodel.ChannelCloak{Mode: "always", Shape: "codex"},
		BaseUrls: []dbmodel.BaseUrl{{
			URL: upstream.URL + "/v1",
		}},
		Keys:  []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "decision-key"}},
		Model: "jev-1",
	}
	result, err := RunChannel(ctx, channel, dbmodel.ModelTestRequest{
		Model:    "jev-1",
		Endpoint: "openai_chat",
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(result.Results) != 1 {
		t.Fatalf("results = %#v", result.Results)
	}
	got := result.Results[0]
	if !got.Success {
		t.Fatalf("probe failed: %s", got.Error)
	}
	if gotPath != "/v1/systemone" {
		t.Fatalf("path = %q, want /v1/systemone (base ended in /v1)", gotPath)
	}
	if gotBody["state"] != "ping" {
		t.Fatalf("state = %#v, want ping", gotBody["state"])
	}
	questions, _ := gotBody["questions"].(map[string]any)
	q, _ := questions["q"].(map[string]any)
	if q["type"] != "noul" {
		t.Fatalf("question = %#v, want one noul question", gotBody["questions"])
	}
	if gotOriginator != "" || strings.Contains(strings.ToLower(gotUA), "codex") || strings.Contains(strings.ToLower(gotUA), "claude") {
		t.Fatalf("probe wore a CLI identity: ua=%q originator=%q", gotUA, gotOriginator)
	}
	if got.UpstreamPath != "/v1/systemone" {
		t.Fatalf("reported path = %q", got.UpstreamPath)
	}
}

// 预览超过 240 字节时必须按 UTF-8 rune 边界截断：按字节硬切会把多字节汉字腰斩成非法
// UTF-8，写进转发日志的 response_content 里就是乱码。
func TestSystemOneProbePreviewTruncatesOnRuneBoundary(t *testing.T) {
	ctx := setupModelTestDB(t)
	// 回包按现有 SystemOne answers 形状（{answers:{<题名>:{type,noul}}}），长多字节题名
	// 只当填充：前缀 {"answers":{" 是 13 字节，240-13 = 227 不是 3 的倍数，所以第 240
	// 字节必然落在 rune 内部——按字节硬切就会得到非法 UTF-8。（不用自造的 {"note":...}：
	// 那会把「systemone 没有形状校验」这个既有坏行为钉死在新用例里。）
	reply := `{"answers":{"` + strings.Repeat("汉", 200) + `":{"type":"noul","noul":1}}}`
	if len(reply) <= auditProbePreviewLimit {
		t.Fatalf("test fixture must exceed the preview cap, got %d bytes", len(reply))
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(reply))
	}))
	t.Cleanup(upstream.Close)

	channel := dbmodel.Channel{
		Name:     "systemone-utf8-preview",
		Type:     outbound.OutboundTypeSystemOne,
		Enabled:  true,
		BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL + "/v1"}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "decision-key"}},
	}
	result, err := RunChannel(ctx, channel, dbmodel.ModelTestRequest{
		Model:    "jev-1",
		Endpoint: "systemone",
	})
	if err != nil {
		t.Fatalf("RunChannel: %v", err)
	}
	if len(result.Results) != 1 || !result.Results[0].Success {
		t.Fatalf("result = %#v, want one success", result.Results)
	}
	preview := result.Results[0].ResponsePreview
	if len(preview) == 0 || len(preview) > auditProbePreviewLimit {
		t.Fatalf("preview length = %d, want (0, %d]", len(preview), auditProbePreviewLimit)
	}
	if !utf8.ValidString(preview) {
		t.Fatalf("preview contains invalid UTF-8 rune split: %q", preview)
	}
}

// 传输失败（超时 / 拒绝 / TLS）的文案不能把请求 URL 抄出来：systemone 渠道的 base url
// 可能把版本与凭据钉在 query 里，那句话会直接进转发日志与检测页。
func TestSystemOneProbeTransportFailureDoesNotEchoRequestURL(t *testing.T) {
	ctx := setupModelTestDB(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a closed upstream must never answer")
	}))
	closedURL := upstream.URL
	upstream.Close()

	const secret = "systemone-transport-secret"
	channel := dbmodel.Channel{
		Name:     "systemone-transport-failure",
		Type:     outbound.OutboundTypeSystemOne,
		Enabled:  true,
		BaseUrls: []dbmodel.BaseUrl{{URL: closedURL + "/v1?api-key=" + secret}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "decision-key"}},
	}
	result, err := RunChannel(ctx, channel, dbmodel.ModelTestRequest{
		Model:    "jev-1",
		Endpoint: "systemone",
	})
	if err != nil {
		t.Fatalf("RunChannel: %v", err)
	}
	if len(result.Results) != 1 || result.Results[0].Success {
		t.Fatalf("a refused connection must fail, got %#v", result.Results)
	}
	got := result.Results[0]
	if !strings.Contains(got.Error, "request failed") {
		t.Fatalf("error = %q, want the transport failure to be named", got.Error)
	}
	if strings.Contains(got.Error, secret) || strings.Contains(got.Error, "api-key") {
		t.Fatalf("error leaks the base url query: %q", got.Error)
	}
	if strings.Contains(got.Error, "http://") || strings.Contains(got.Error, closedURL) {
		t.Fatalf("error echoes the request url: %q", got.Error)
	}
}

// 「200 头到了、body 没读完」不是成功：必须回真实状态码 + 读错误，且不能拿不完整的
// body 当预览。测试上游声明比实际写入更长的 Content-Length 后正常 return（无 sleep、
// 无阻塞、不改全局 Transport / client 缓存），客户端 body 必然读不满：io.ReadAll
// 返回 io.ErrUnexpectedEOF。旧实现在这里会报成功并把半截 body 当预览。
func TestSystemOneProbeBodyReadErrorIsNotSuccess(t *testing.T) {
	ctx := setupModelTestDB(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", "256")
		w.WriteHeader(http.StatusOK)
		// 只写半截开头：末端不足 Content-Length 时连接一定会断在 body 中间。
		_, _ = w.Write([]byte(`{"answers":`))
	}))
	t.Cleanup(upstream.Close)

	channel := dbmodel.Channel{
		Name:     "systemone-read-error",
		Type:     outbound.OutboundTypeSystemOne,
		Enabled:  true,
		BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL + "/v1"}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "decision-key"}},
	}
	// base 尾巴 /v1 会被 JoinOpenAIPath 重名段去重，探针真实路径就是 /v1/systemone。
	status, preview, probeErr := postSystemOneProbe(ctx, &channel, "decision-key", "jev-1", upstream.URL+"/v1/systemone")
	if probeErr == nil {
		t.Fatalf("a truncated body must not be a success (status=%d preview=%q)", status, preview)
	}
	if status != http.StatusOK {
		t.Fatalf("status = %d, want the real upstream status 200", status)
	}
	if preview != "" {
		t.Fatalf("preview = %q, want nothing from an incomplete body", preview)
	}
	if !errors.Is(probeErr, io.ErrUnexpectedEOF) {
		t.Fatalf("read error must keep its cause io.ErrUnexpectedEOF, got %v", probeErr)
	}
	for _, banned := range []string{upstream.URL, "http://"} {
		if strings.Contains(probeErr.Error(), banned) {
			t.Fatalf("error echoes the request url: %q", probeErr.Error())
		}
	}

	// 端到端：这条渠道不能因为「头是 200」被判成可用（旧实现的核心回归）。
	result, err := RunChannel(ctx, channel, dbmodel.ModelTestRequest{
		Model:    "jev-1",
		Endpoint: "systemone",
	})
	if err != nil {
		t.Fatalf("RunChannel: %v", err)
	}
	if len(result.Results) != 1 || result.Results[0].Success {
		t.Fatalf("a truncated body must not count as a usable channel: %#v", result.Results)
	}
	got := result.Results[0]
	if got.StatusCode != http.StatusOK || !strings.Contains(got.Error, "read response body") {
		t.Fatalf("result = %#v, want status 200 with the body read error", got)
	}
}
