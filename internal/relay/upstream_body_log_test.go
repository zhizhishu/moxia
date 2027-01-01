package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	openaiOutbound "github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
)

// 真实出站请求体日志（2026-10-27）：RequestContent 记的是内部结构还原后的假象，
// 不是真正发给上游的字节。这里钉死两者**必然不同**，防止有人把这份快照改回
// 「序列化 InternalRequest」——那样排查又变成猜谜。

func kimiInternalRequest() *transformerModel.InternalLLMRequest {
	stream := true
	content := "你好"
	return &transformerModel.InternalLLMRequest{
		Model:           "moonshotai/Kimi-K3",
		ReasoningEffort: "xhigh",
		Stream:          &stream,
		Messages: []transformerModel.Message{{
			Role:    "user",
			Content: transformerModel.MessageContent{Content: &content},
		}},
	}
}

func TestSnapshotOutboundRequestBodyKeepsBodySendable(t *testing.T) {
	out := &openaiOutbound.CustomChatOutbound{}
	req, err := out.TransformRequest(context.Background(), kimiInternalRequest(), "http://upstream.example", "k")
	if err != nil {
		t.Fatalf("transform: %v", err)
	}
	wantLen := req.ContentLength
	if wantLen <= 0 {
		t.Fatalf("outbound body should have a length, got %d", wantLen)
	}

	snapshot, err := snapshotOutboundRequestBody(req)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if int64(len(snapshot)) != wantLen {
		t.Fatalf("snapshot len %d != ContentLength %d", len(snapshot), wantLen)
	}

	// 🔴 快照之后请求必须还能正常发出：Body 与 GetBody 都要被重挂。
	body, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatalf("body unreadable after snapshot: %v", err)
	}
	if string(body) != string(snapshot) {
		t.Fatalf("re-mounted body differs from snapshot")
	}
	if req.GetBody == nil {
		t.Fatal("GetBody must be re-mounted for redirects/retries")
	}
	again, err := req.GetBody()
	if err != nil {
		t.Fatalf("GetBody: %v", err)
	}
	second, err := io.ReadAll(again)
	if err != nil || string(second) != string(snapshot) {
		t.Fatalf("GetBody content differs from snapshot: %v", err)
	}
	if req.ContentLength != int64(len(snapshot)) {
		t.Fatalf("ContentLength not restored: %d", req.ContentLength)
	}
}

func enableOutboundBodyLogForTest(t *testing.T) {
	t.Helper()
	previous, err := op.SettingGetInt(dbmodel.SettingKeyUpstreamRequestBodyLog)
	if err != nil {
		t.Fatalf("read body log setting: %v", err)
	}
	if err := op.SettingSetInt(dbmodel.SettingKeyUpstreamRequestBodyLog, 1); err != nil {
		t.Fatalf("enable body logging: %v", err)
	}
	t.Cleanup(func() {
		if err := op.SettingSetInt(dbmodel.SettingKeyUpstreamRequestBodyLog, previous); err != nil {
			t.Errorf("restore body log setting: %v", err)
		}
	})
}

type outboundPrepTestAdapter struct {
	transformerModel.Outbound
	transform func(context.Context, *transformerModel.InternalLLMRequest, string, string) (*http.Request, error)
}

func (a outboundPrepTestAdapter) TransformRequest(ctx context.Context, req *transformerModel.InternalLLMRequest, baseURL, key string) (*http.Request, error) {
	return a.transform(ctx, req, baseURL, key)
}

type outboundPrepBrokenBody struct{ err error }

func (b outboundPrepBrokenBody) Read(p []byte) (int, error) { return copy(p, "{"), b.err }
func (outboundPrepBrokenBody) Close() error                 { return nil }

func TestOutboundPreparationFailuresNeverSend(t *testing.T) {
	setupRelayErrorDB(t)
	enableOutboundBodyLogForTest(t)
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(upstream.Close)

	failure := errors.New("fixture preparation failure")
	for _, tc := range []struct {
		name, wantPrefix string
		failTransform    bool
	}{
		{name: "transform", wantPrefix: "failed to create request:", failTransform: true},
		{name: "snapshot", wantPrefix: "failed to read outbound request body:"},
	} {
		for _, racer := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/racer=%t", tc.name, racer), func(t *testing.T) {
				_, c := newPathTestGin(http.MethodPost, "/v1/chat/completions", "")
				original := newChatInternalRequest("fixture-model")
				empty := ""
				stream := false
				stop := &transformerModel.Stop{Stop: &empty}
				original.Stream = &stream
				original.ResponsesInstructions = &empty
				original.Stop = stop
				req := &relayRequest{c: c, inboundType: inbound.InboundTypeOpenAIChat, internalRequest: original}
				channel := &dbmodel.Channel{
					Type:     outbound.OutboundTypeCustomOpenAIChat,
					BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL + "/custom"}},
				}
				calls := 0
				adapter := outboundPrepTestAdapter{transform: func(ctx context.Context, req *transformerModel.InternalLLMRequest, baseURL, _ string) (*http.Request, error) {
					calls++
					if !req.TransformOptions.VerbatimUpstreamURL || req.ResponsesInstructions != &empty {
						t.Error("transform did not see the temporary URL flag and explicit empty instructions")
					}
					req.Stream = nil
					req.PreviousResponseID = &empty
					req.Messages[0] = transformerModel.Message{}
					req.ResponsesInputRaw = json.RawMessage(`[]`)
					req.ResponsesInstructions = nil
					req.Stop = nil
					if tc.failTransform {
						return nil, failure
					}
					return http.NewRequestWithContext(ctx, http.MethodPost, baseURL, outboundPrepBrokenBody{failure})
				}}
				key := dbmodel.ChannelKey{ChannelKey: "fixture-key"}
				var err error
				if racer {
					var attempt *relayAttempt
					var wire *http.Request
					var paths []string
					attempt, wire, paths, err = prepareRacerAttempt(t.Context(), req, channel, key, adapter)
					if attempt != nil || wire != nil || paths != nil {
						t.Fatal("failed racer exposed a prepared attempt, wire request or path")
					}
				} else {
					attempt := &relayAttempt{relayRequest: req, channel: channel, usedKey: key, outAdapter: adapter}
					var status int
					status, err = attempt.forward(nil)
					if status != 0 || attempt.upstreamResponded {
						t.Fatalf("failed preparation reached response handling: status=%d", status)
					}
				}
				if !errors.Is(err, failure) || !strings.HasPrefix(err.Error(), tc.wantPrefix) || calls != 1 || hits.Load() != 0 {
					t.Fatalf("want one failed preparation and no HTTP calls: err=%v transform=%d HTTP=%d", err, calls, hits.Load())
				}
				if original.Stream != &stream || original.PreviousResponseID != nil || len(original.Messages) != 1 || original.Messages[0].Role != "user" ||
					original.ResponsesInputRaw != nil || original.ResponsesInstructions != &empty || original.Stop != stop || original.TransformOptions.VerbatimUpstreamURL {
					t.Fatal("preparation failure left wire-only fields on the original request")
				}
			})
		}
	}
}

// TestUpstreamRequestBodyDiffersFromInternalSerialization 是本轮 bug 的回归锁：
// 同一次尝试里，「真实出站 body」与「json.Marshal(InternalRequest)」（旧日志口径）
// 必须不同——出站发了 thinking 并清掉 reasoning_effort，而内部结构还原后恰好相反。
func TestUpstreamRequestBodyDiffersFromInternalSerialization(t *testing.T) {
	internalReq := kimiInternalRequest()
	out := &openaiOutbound.CustomChatOutbound{}
	req, err := out.TransformRequest(context.Background(), internalReq, "http://upstream.example", "k")
	if err != nil {
		t.Fatalf("transform: %v", err)
	}
	snapshot, err := snapshotOutboundRequestBody(req)
	if err != nil || len(snapshot) == 0 {
		t.Fatalf("snapshot: %v", err)
	}

	// 旧口径：直接把共享的 InternalRequest 序列化（transform 的 defer 已还原）。
	legacy, err := json.Marshal(internalReq)
	if err != nil {
		t.Fatalf("marshal internal: %v", err)
	}

	wire := string(snapshot)
	old := string(legacy)
	if wire == old {
		t.Fatal("真实出站 body 不能等于内部结构序列化——那样这份快照就没有意义")
	}
	// 出站：thinking 在、reasoning_effort 已清。
	if !strings.Contains(wire, `"thinking"`) {
		t.Fatalf("出站 body 应携带 thinking 字段，实际: %s", wire)
	}
	if strings.Contains(wire, `"reasoning_effort"`) {
		t.Fatalf("kimi 出站 body 不应残留 reasoning_effort，实际: %s", wire)
	}
	// 旧口径恰好相反——这正是它误导排查的原因。
	if !strings.Contains(old, `"reasoning_effort"`) {
		t.Fatalf("内部结构序列化应保留客户端原始 reasoning_effort，实际: %s", old)
	}
	if strings.Contains(old, `"thinking"`) {
		t.Fatalf("内部结构序列化不该含 transform 期间注入的 thinking，实际: %s", old)
	}
}

func TestUpstreamRequestBodySnapshotIsStoredVerbatim(t *testing.T) {
	metrics := NewRelayMetrics(0, 0, "", "", kimiInternalRequest())
	body := []byte(`{"model":"m","api_key":"sk-should-not-be-logged-as-is"}`)
	metrics.SetUpstreamRequestBody(body)
	if metrics.upstreamRequestBody != string(body) {
		t.Fatalf("upstream snapshot must be stored as sent, got %s", metrics.upstreamRequestBody)
	}
	if strings.Contains(metrics.upstreamRequestBody, "[redacted]") {
		t.Fatalf("upstream snapshot must not mask credentials, got %s", metrics.upstreamRequestBody)
	}
}

// 开关关闭时不采集：默认行为逐字节不变。
func TestUpstreamRequestBodyLogDisabledByDefault(t *testing.T) {
	setupRelayErrorDB(t)
	if upstreamRequestBodyLogEnabled() {
		t.Fatal("默认必须是关闭，否则每条请求都会多存一份 body")
	}
}

// 编译期确认 http 包在本文件被使用（快照辅助函数签名依赖它）。
var _ = http.MethodPost

// 存储上限：超长请求体只截断**存储的那份**，发给上游的字节永远完整。
func TestUpstreamRequestBodySnapshotIsTruncated(t *testing.T) {
	big := strings.Repeat("x", upstreamRequestBodyLogLimit+1024)
	metrics := NewRelayMetrics(0, 0, "", "", kimiInternalRequest())
	metrics.SetUpstreamRequestBody([]byte(big))

	if len(metrics.upstreamRequestBody) > upstreamRequestBodyLogLimit+128 {
		t.Fatalf("快照未被截断，长度 %d", len(metrics.upstreamRequestBody))
	}
	if !strings.Contains(metrics.upstreamRequestBody, "truncated") {
		t.Fatalf("截断必须显式标记，实际尾部: %q",
			metrics.upstreamRequestBody[len(metrics.upstreamRequestBody)-60:])
	}
	if !strings.Contains(metrics.upstreamRequestBody, fmt.Sprintf("%d bytes total", len(big))) {
		t.Fatal("截断标记必须写明原始总长，否则排查会误以为请求体就这么大")
	}
}

// 截断只作用于存储；出站 body 本身必须仍完整（否则会把请求发残）。
func TestSnapshotKeepsFullBodyWhileStorageTruncates(t *testing.T) {
	payload := strings.Repeat("y", upstreamRequestBodyLogLimit+512)
	req, err := http.NewRequest(http.MethodPost, "http://upstream.example/v1/chat/completions",
		strings.NewReader(payload))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	snapshot, err := snapshotOutboundRequestBody(req)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if len(snapshot) != len(payload) {
		t.Fatalf("快照应保留完整 body：%d != %d", len(snapshot), len(payload))
	}
	rest, err := io.ReadAll(req.Body)
	if err != nil || len(rest) != len(payload) {
		t.Fatalf("重挂后的 body 必须完整可发：%d (err=%v)", len(rest), err)
	}
}

// 截断保留原文前缀，不把凭据打成 [redacted]。标记里的总长是发出去的字节数。
func TestUpstreamRequestBodyTruncationKeepsVerbatimPrefix(t *testing.T) {
	prefix := strings.Repeat("-", upstreamRequestBodyLogLimit-16)
	secret := strings.Repeat("c", 40)
	body := []byte(`{"k":"` + prefix + secret + `"}`)
	metrics := NewRelayMetrics(0, 0, "", "", kimiInternalRequest())
	metrics.SetUpstreamRequestBody(body)

	if strings.Contains(metrics.upstreamRequestBody, "[redacted]") {
		t.Fatal("truncated upstream snapshot must not mask credentials")
	}
	if !strings.Contains(metrics.upstreamRequestBody, strings.Repeat("c", 10)) {
		t.Fatal("truncated snapshot must keep the verbatim secret prefix")
	}
	if !strings.Contains(metrics.upstreamRequestBody, fmt.Sprintf("%d bytes total", len(body))) {
		t.Fatal("truncation marker must report the original byte length")
	}
}

// request_content 不再脱敏（2026-12 起下游正文原样落库，见 metrics.go 文件头）：
// 同一条密钥同时出现在出站快照与请求内容列里，都不能有 [redacted]。
func TestRequestContentVerbatimWhenUpstreamBodyIsVerbatim(t *testing.T) {
	ctx := setupRelayErrorDB(t)
	const secret = "sk-should-now-be-logged-as-is"
	text := "hello " + secret
	req := kimiInternalRequest()
	req.Messages[0].Content.Content = &text
	metrics := NewRelayMetrics(0, 0, "127.0.0.1", req.Model, req)
	wire := []byte(`{"model":"` + req.Model + `","messages":[{"role":"user","content":"hello ` + secret + `"}]}`)
	metrics.SetUpstreamRequestBody(wire)

	metrics.saveLog(ctx, nil, time.Second, nil, 0, "verbatim-body")

	logs, err := op.RelayLogList(ctx, nil, nil, 1, 5, nil)
	if err != nil {
		t.Fatalf("list logs: %v", err)
	}
	if len(logs) == 0 {
		t.Fatal("expected a relay log")
	}
	full, err := op.RelayLogGetByID(ctx, logs[0].ID, nil)
	if err != nil {
		t.Fatalf("get log: %v", err)
	}
	if !strings.Contains(full.UpstreamRequestBody, secret) {
		t.Fatalf("upstream snapshot must keep the credential, got %s", full.UpstreamRequestBody)
	}
	if !strings.Contains(full.RequestContent, secret) {
		t.Fatalf("request_content must keep the client text verbatim, got %s", full.RequestContent)
	}
	if strings.Contains(full.RequestContent, "[redacted]") {
		t.Fatalf("client text must stay unredacted, got %s", full.RequestContent)
	}
}

// UTF-8 边界锁：中文正文被截断时不能产生半截字符。
func TestUpstreamRequestBodyTruncatesOnRuneBoundary(t *testing.T) {
	// 每个汉字 3 字节；总长刻意让截断点落在字符中间。
	body := strings.Repeat("啊", upstreamRequestBodyLogLimit)
	metrics := NewRelayMetrics(0, 0, "", "", kimiInternalRequest())
	metrics.SetUpstreamRequestBody([]byte(body))
	if !utf8.ValidString(metrics.upstreamRequestBody) {
		t.Fatal("截断后必须仍是合法 UTF-8，否则落库/渲染会乱码")
	}
}
