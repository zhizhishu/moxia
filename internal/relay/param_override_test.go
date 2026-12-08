package relay

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// TestApplyParamOverrideMap 锁住 param_override 的合并语义：
// 非 null 值覆盖/新增该键，null 值删除该键（用于剥离上游不支持的参数）。
// 这是渠道级参数覆盖的对外契约，被人无意改回纯覆盖会破坏“删键”能力。
func TestApplyParamOverrideMap(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		override string
		want     map[string]any
	}{
		{
			name:     "override existing value",
			body:     `{"temperature":1,"model":"gpt-5.5"}`,
			override: `{"temperature":0.5}`,
			want:     map[string]any{"temperature": 0.5, "model": "gpt-5.5"},
		},
		{
			name:     "add new key",
			body:     `{"model":"gpt-5.5"}`,
			override: `{"top_p":0.9}`,
			want:     map[string]any{"model": "gpt-5.5", "top_p": 0.9},
		},
		{
			name:     "null deletes key (jianzhile max_output_tokens case)",
			body:     `{"model":"gpt-5.5","max_output_tokens":2048}`,
			override: `{"max_output_tokens":null}`,
			want:     map[string]any{"model": "gpt-5.5"},
		},
		{
			name:     "null on absent key is a no-op",
			body:     `{"model":"gpt-5.5"}`,
			override: `{"max_output_tokens":null}`,
			want:     map[string]any{"model": "gpt-5.5"},
		},
		{
			name:     "mixed set and delete in one override",
			body:     `{"model":"gpt-5.5","max_output_tokens":2048,"temperature":1}`,
			override: `{"max_output_tokens":null,"temperature":0.2,"stream":true}`,
			want:     map[string]any{"model": "gpt-5.5", "temperature": 0.2, "stream": true},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var body map[string]any
			if err := json.Unmarshal([]byte(tc.body), &body); err != nil {
				t.Fatalf("unmarshal body: %v", err)
			}
			var override map[string]any
			if err := json.Unmarshal([]byte(tc.override), &override); err != nil {
				t.Fatalf("unmarshal override: %v", err)
			}

			applyParamOverrideMap(body, override)

			// 用 JSON 往返比较，规避 float64 与字面量的类型差异噪音。
			gotJSON, err := json.Marshal(body)
			if err != nil {
				t.Fatalf("marshal got: %v", err)
			}
			wantJSON, err := json.Marshal(tc.want)
			if err != nil {
				t.Fatalf("marshal want: %v", err)
			}
			var gotNorm, wantNorm map[string]any
			_ = json.Unmarshal(gotJSON, &gotNorm)
			_ = json.Unmarshal(wantJSON, &wantNorm)
			if !jsonEqual(gotNorm, wantNorm) {
				t.Fatalf("param override mismatch\n got: %s\nwant: %s", gotJSON, wantJSON)
			}

			// 删键必须是真的删掉，而不是留一个显式 null。
			if _, hasNull := override["max_output_tokens"]; hasNull && override["max_output_tokens"] == nil {
				if _, stillThere := body["max_output_tokens"]; stillThere {
					t.Fatalf("expected max_output_tokens removed, but it survived: %s", gotJSON)
				}
			}
		})
	}
}

// jsonEqual 比较两个已经过 JSON 往返归一化的 map 是否深度相等。
func jsonEqual(a, b map[string]any) bool {
	if len(a) != len(b) {
		return false
	}
	aj, _ := json.Marshal(a)
	bj, _ := json.Marshal(b)
	// map 的 Marshal 会按键排序，故字节相等即语义相等。
	return string(aj) == string(bj)
}

// Rewriting a body for param_override must not HTML-escape its content. Go's
// json.Marshal turns <, > and & into \u003c / \u003e / \u0026, so a request carrying
// markup or a shell `&&` would leave with different bytes than the client produced —
// a body-shape delta introduced purely by our own rewrite.
func TestApplyParamOverrideDoesNotHTMLEscapeBody(t *testing.T) {
	const body = `{"model":"m","messages":[{"role":"user","content":"a < b && c > d"}]}`

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	override := `{"temperature":0.5}`
	if err := ApplyParamOverride(req, &override); err != nil {
		t.Fatalf("ApplyParamOverride error: %v", err)
	}

	rewritten, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatalf("read rewritten body: %v", err)
	}
	if strings.Contains(string(rewritten), `\u003c`) ||
		strings.Contains(string(rewritten), `\u0026`) ||
		strings.Contains(string(rewritten), `\u003e`) {
		t.Fatalf("param_override rewrite HTML-escaped the body: %s", rewritten)
	}
	if !strings.Contains(string(rewritten), `a < b && c > d`) {
		t.Fatalf("expected the client's literal text to survive the rewrite: %s", rewritten)
	}
	if !strings.Contains(string(rewritten), `"temperature":0.5`) {
		t.Fatalf("expected the override to be applied: %s", rewritten)
	}
}

// 嵌入报文恒非流：param_override 是唯一后门（任意 top-level 键，含 stream），
// 而嵌入报文没有 stream 字段。修复只摘掉 stream，其它键照旧生效。
func TestEmbeddingParamOverrideCannotInjectStreamIntoWireBody(t *testing.T) {
	internalRequest := newEmbeddingInternalRequest("embedding-model")
	adapter := outboundAdapterFor(internalRequest, outbound.OutboundTypeOpenAIEmbedding)
	req, err := adapter.TransformRequest(context.Background(), internalRequest, "https://upstream.example", "sk-test")
	if err != nil {
		t.Fatalf("TransformRequest: %v", err)
	}

	override := `{"stream":true,"user":"acme","dimensions":256}`
	if err := applyParamOverrideForRequest(req, &override, internalRequest); err != nil {
		t.Fatalf("applyParamOverrideForRequest: %v", err)
	}

	body := readOutboundJSONBody(t, req)
	if value, ok := body["stream"]; ok {
		t.Fatalf("嵌入报文里出现了 stream 键：%v（嵌入没有流式，必须在覆盖阶段挡掉）", value)
	}
	// 除 stream 之外的覆盖必须照旧生效，否则这次修复就变成了削功能。
	if body["user"] != "acme" {
		t.Fatalf("其它 param_override 必须照旧生效，user = %v", body["user"])
	}
	if body["dimensions"] != float64(256) {
		t.Fatalf("其它 param_override 必须照旧生效，dimensions = %v", body["dimensions"])
	}
	if body["model"] != "embedding-model" {
		t.Fatalf("嵌入报文的 model 被覆盖坏了：%v", body["model"])
	}
	if _, ok := body["input"]; !ok {
		t.Fatalf("嵌入报文的 input 丢了：%v", body)
	}
	// 内部判据本身没变：wire 上的 stream 只可能来自 param_override，路由/日志仍是非流。
	if internalRequest.Stream != nil {
		t.Fatalf("嵌入请求的 internalRequest.Stream 必须仍为 nil，got %v", *internalRequest.Stream)
	}
}

// 反向守门：非嵌入请求的 stream 覆盖一位不变。chat 渠道用 {"stream":false} 锁非流是
// 现网在用的用法，不能被这次嵌入修复顺手削掉。
func TestParamOverrideStillAppliesStreamToNonEmbeddingRequest(t *testing.T) {
	const body = `{"model":"gpt-5.5","messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	text := "hi"
	chatRequest := &model.InternalLLMRequest{
		Model:        "gpt-5.5",
		RawAPIFormat: model.APIFormatOpenAIChatCompletion,
		Messages:     []model.Message{{Role: "user", Content: model.MessageContent{Content: &text}}},
	}

	override := `{"stream":false}`
	if err := applyParamOverrideForRequest(req, &override, chatRequest); err != nil {
		t.Fatalf("applyParamOverrideForRequest: %v", err)
	}
	got := readOutboundJSONBody(t, req)
	value, ok := got["stream"]
	if !ok || value != false {
		t.Fatalf("chat 请求的 stream 覆盖必须照旧生效，got %v (present=%t)", value, ok)
	}
}

// 检测侧同一条红线：PrepareProbeOutbound 与生产共用同一份覆盖逻辑，嵌入探针报文里也不会有 stream。
func TestPrepareProbeOutboundEmbeddingDropsStreamOverride(t *testing.T) {
	override := `{"stream":true,"user":"probe-user"}`
	channel := &dbmodel.Channel{
		Name:          "probe-embedding",
		Type:          outbound.OutboundTypeOpenAIEmbedding,
		Enabled:       true,
		BaseUrls:      []dbmodel.BaseUrl{{URL: "https://upstream.example"}},
		Keys:          []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "sk-test"}},
		ParamOverride: &override,
	}
	prepared, err := PrepareProbeOutbound(
		context.Background(), channel, channel.Keys[0], "embedding-model",
		inbound.InboundTypeOpenAIEmbedding, newEmbeddingInternalRequest("embedding-model"), ProbeOutboundShape{},
	)
	if err != nil {
		t.Fatalf("PrepareProbeOutbound: %v", err)
	}
	body := readOutboundJSONBody(t, prepared.Request)
	if value, ok := body["stream"]; ok {
		t.Fatalf("嵌入探针报文里出现了 stream 键：%v", value)
	}
	if body["user"] != "probe-user" {
		t.Fatalf("其它 param_override 必须照旧生效，user = %v", body["user"])
	}
	if prepared.Stream {
		t.Fatal("嵌入探针的实际出站 stream 决策必须仍是非流")
	}
}

// 生产 attempt 的同一条后门：参数覆盖发生在 TransformRequest 之后，嵌入请求必须在这里就没有 stream。
func TestPrepareOutboundAttemptEmbeddingDropsStreamOverride(t *testing.T) {
	_, parent, channel := setupRaceTestRequest(t, "http://upstream.example")
	if err := op.InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	override := `{"stream":true,"user":"attempt-user"}`
	channel.ParamOverride = &override

	embeddingRequest := newEmbeddingInternalRequest("embedding-model")
	parent.internalRequest = embeddingRequest
	adapter := outboundAdapterFor(embeddingRequest, channel.Type)
	ra := &relayAttempt{
		relayRequest: parent,
		outAdapter:   adapter,
		channel:      channel,
		usedKey:      dbmodel.ChannelKey{ID: 1, ChannelKey: "sk-test"},
	}
	prepared, err := ra.prepareOutboundAttempt(context.Background(), adapter, &outboundRetryOptions{}, nil)
	if err != nil {
		t.Fatalf("prepareOutboundAttempt: %v", err)
	}
	body := readOutboundJSONBody(t, prepared.request)
	if value, ok := body["stream"]; ok {
		t.Fatalf("生产 attempt 的嵌入报文里出现了 stream 键：%v", value)
	}
	if body["user"] != "attempt-user" {
		t.Fatalf("其它 param_override 必须照旧生效，user = %v", body["user"])
	}
}

// readOutboundJSONBody 取出站请求体并按 JSON 归一，供上面几条覆盖路径的断言共用。
func readOutboundJSONBody(t *testing.T, req *http.Request) map[string]any {
	t.Helper()
	if req == nil || req.Body == nil {
		t.Fatal("outbound request has no body")
	}
	raw, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatalf("read outbound body: %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("unmarshal outbound body %q: %v", raw, err)
	}
	return body
}
