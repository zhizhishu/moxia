package relay

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/relay/bodycache"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// P2-6 / P2-7 / P2-8：出站 n 上限、Grok 参数白名单、Gemini 每个 candidate 全部成品图、
// 以及 JSON 大整数（seed）原样保留。

func TestParseImagesOutboundCountAcceptsSaneN(t *testing.T) {
	cases := []struct {
		value any
		want  int
	}{
		{nil, 1},
		{json.Number("1"), 1},
		{json.Number("10"), 10},
		{float64(2), 2},
		{int(3), 3},
		{int64(4), 4},
		{"5", 5},
		{" 6 ", 6},
	}
	for _, tc := range cases {
		got, err := parseImagesOutboundCount(tc.value)
		if err != nil || got != tc.want {
			t.Fatalf("parseImagesOutboundCount(%v) = (%d,%v), want %d", tc.value, got, err, tc.want)
		}
	}
}

func TestParseImagesOutboundCountRejectsInvalid(t *testing.T) {
	for _, value := range []any{
		json.Number("0"), json.Number("-1"), json.Number("1.5"), json.Number("11"),
		json.Number("1e9"), float64(11), true, "abc", "", map[string]any{},
	} {
		if got, err := parseImagesOutboundCount(value); err == nil {
			t.Fatalf("parseImagesOutboundCount(%v) = %d, want an error", value, got)
		}
	}
}

func TestParseMultipartModelAndStreamRejectsOutOfRangeNAndAcceptsSaneN(t *testing.T) {
	cases := []struct {
		n       string
		wantErr bool
	}{
		{"", false},
		{"2", false},
		{"11", true},
		{"0", true},
		{"abc", true},
	}
	for _, tc := range cases {
		var buf bytes.Buffer
		writer := multipart.NewWriter(&buf)
		_ = writer.WriteField("model", "m")
		_ = writer.WriteField("prompt", "p")
		if tc.n != "" {
			_ = writer.WriteField("n", tc.n)
		}
		filePart, _ := writer.CreateFormFile("image", "a.png")
		_, _ = filePart.Write(bytes.Repeat([]byte{0x89}, 16))
		_ = writer.Close()

		bc, err := bodycache.New(io.NopCloser(bytes.NewReader(buf.Bytes())))
		if err != nil {
			t.Fatalf("bodycache: %v", err)
		}
		_, _, parseErr := parseMultipartModelAndStream(bc, writer.Boundary())
		_ = bc.Close()
		if (parseErr != nil) != tc.wantErr {
			t.Fatalf("n=%q parse error = %v, wantErr %v", tc.n, parseErr, tc.wantErr)
		}
	}
}

func TestImagesHandlerRejectsOutOfRangeN(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupRelayErrorDB(t)
	for _, body := range []string{
		`{"model":"n-cap-model","prompt":"x","n":0}`,
		`{"model":"n-cap-model","prompt":"x","n":1.5}`,
		`{"model":"n-cap-model","prompt":"x","n":11}`,
		`{"model":"n-cap-model","prompt":"x","n":"abc"}`,
	} {
		rec, c := newPathTestGin(http.MethodPost, "/v1/images/generations", body)
		ImagesHandler("/images/generations", c)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 400 (%s)", body, rec.Code, rec.Body.String())
		}
	}
}

func TestParseJSONModelAndStreamKeepsBigIntegerSeed(t *testing.T) {
	payload, modelName, _, err := parseJSONModelAndStreamBytes([]byte(`{"model":"m","seed":9007199254740993,"n":2}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if modelName != "m" || imageRequestCount(payload) != 2 {
		t.Fatalf("model/n = %q/%d", modelName, imageRequestCount(payload))
	}
	number, ok := payload["seed"].(json.Number)
	if !ok || number.String() != "9007199254740993" {
		t.Fatalf("seed = %#v, want the exact big integer", payload["seed"])
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(raw), `"seed":9007199254740993`) {
		t.Fatalf("seed lost precision on the way out: %s", raw)
	}
}

// 端到端：客户端发来的大整数 seed 必须逐字节到达上游（不是 9007199254740992）。
func TestImagesHandlerForwardsBigIntegerSeedVerbatim(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)

	var upstreamBody []byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"created":1,"data":[{"url":"https://img.example/seed.png"}]}`))
	}))
	t.Cleanup(upstream.Close)

	const modelName = "img-seed-model"
	createPathTestChannel(t, ctx, "img-seed", outbound.OutboundTypeOpenAIChat, upstream.URL, modelName, nil)

	rec, c := newPathTestGin(http.MethodPost, "/v1/images/generations",
		`{"model":"`+modelName+`","prompt":"a cat","seed":9007199254740993,"n":1}`)
	ImagesHandler("/images/generations", c)

	if rec.Code != http.StatusOK {
		t.Fatalf("images failed: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(string(upstreamBody), `"seed":9007199254740993`) {
		t.Fatalf("seed lost precision upstream: %s", upstreamBody)
	}
}

func TestNormalizeGrokImagesPayloadKeepsSizeAspectAndQuality(t *testing.T) {
	payload := map[string]any{
		"model":           "grok-2-image",
		"prompt":          "a cat",
		"n":               2,
		"response_format": "url",
		"size":            "1024x1024",
		"aspect_ratio":    "16:9",
		"resolution":      "2k",
		"quality":         "high",
		"stream":          true,
		"user":            "someone",
		"background":      "opaque",
	}
	normalized := normalizeGrokImagesPayload(payload)
	for _, key := range []string{"model", "prompt", "n", "response_format", "size", "aspect_ratio", "resolution", "quality"} {
		if _, ok := normalized[key]; !ok {
			t.Errorf("supported field %q was dropped: %#v", key, normalized)
		}
	}
	for _, key := range []string{"stream", "user", "background"} {
		if _, ok := normalized[key]; ok {
			t.Errorf("unsupported field %q must not be forwarded: %#v", key, normalized)
		}
	}
	if normalized["size"] != "1024x1024" || normalized["aspect_ratio"] != "16:9" || normalized["quality"] != "high" {
		t.Fatalf("size/aspect/quality changed: %#v", normalized)
	}
}

// P2-7：一个 candidate 里所有非 thought 图都是成品，全部按序保留；thought 图只在
// 该 candidate 一张成品都没有时保底用最大的一张。
func TestOpenAIImagesResponseFromGeminiKeepsEveryNonThoughtImagePerCandidate(t *testing.T) {
	body := `{"candidates":[` +
		`{"content":{"parts":[` +
		`{"text":"plan","thought":true},` +
		`{"inlineData":{"mimeType":"image/png","data":"THOUGHT-BIG"},"thought":true},` +
		`{"inlineData":{"mimeType":"image/png","data":"FINAL-A"}},` +
		`{"inlineData":{"mimeType":"image/webp","data":"FINAL-B"}}` +
		`]}},` +
		`{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"THOUGHT-ONLY"},"thought":true}]}},` +
		`{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"FINAL-C"}}]}}` +
		`],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":6,"totalTokenCount":10}}`

	response, usage, err := openAIImagesResponseFromGemini(strings.NewReader(body), "gemini-3-pro-image", map[string]any{"response_format": "b64_json"})
	if err != nil {
		t.Fatalf("gemini bridge: %v", err)
	}
	if usage == nil || usage.PromptTokens != 4 {
		t.Fatalf("usage = %+v, want prompt tokens 4", usage)
	}
	want := []string{"FINAL-A", "FINAL-B", "THOUGHT-ONLY", "FINAL-C"}
	if len(response.Data) != len(want) {
		t.Fatalf("kept %d images, want %d: %+v", len(response.Data), len(want), response.Data)
	}
	for i, wantB64 := range want {
		if response.Data[i].B64JSON != wantB64 {
			t.Fatalf("image %d = %q, want %q (all non-thought images kept in part order)", i, response.Data[i].B64JSON, wantB64)
		}
	}
}
