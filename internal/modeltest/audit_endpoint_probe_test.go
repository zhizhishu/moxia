package modeltest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	transformermodel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// ── 审计端点探针（/v1/decisions、/v1/moderations）───────────────────────────
//
// 这些用例全部走真实的 RunChannel → tryChannel → tryAuditEndpointChannel 分支，
// 假上游只当上游：没有「跳过探针直接断言」的捷径。

// auditHit 是一次上游实际收到的审计探针请求。
type auditHit struct {
	method        string
	path          string
	query         string
	authorization string
	userAgent     string
	accept        string
	contentType   string
	org           string
	body          map[string]any
}

type auditRecorder struct {
	mu   sync.Mutex
	hits []auditHit
}

func (r *auditRecorder) snapshot() []auditHit {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]auditHit(nil), r.hits...)
}

// recordingAuditUpstream answers every request with reply(hit) after recording it.
// HEAD is passed through untouched: the admin post-save hook measures base-url
// latency with HEAD, which is not a probe and must not look like one.
func recordingAuditUpstream(t *testing.T, reply func(hit auditHit) (int, string)) (*httptest.Server, *auditRecorder) {
	t.Helper()
	recorder := &auditRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			body = map[string]any{"__decode_error": err.Error()}
		}
		hit := auditHit{
			method:        r.Method,
			path:          r.URL.Path,
			query:         r.URL.RawQuery,
			authorization: r.Header.Get("Authorization"),
			userAgent:     r.Header.Get("User-Agent"),
			accept:        r.Header.Get("Accept"),
			contentType:   r.Header.Get("Content-Type"),
			org:           r.Header.Get("X-Org"),
			body:          body,
		}
		recorder.mu.Lock()
		recorder.hits = append(recorder.hits, hit)
		recorder.mu.Unlock()
		status, payload := reply(hit)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(payload))
	}))
	t.Cleanup(server.Close)
	return server, recorder
}

// decisionsOKBody 是上游 /v1/decisions 的真实回包形状：答案按 answers[].name 对应题名，
// probability 是浮点概率，usage 带 *_tokens_details。
func decisionsOKBody() string {
	return `{"model":"gpt-6-luna","answers":[{"type":"predicate","name":"ping","probability":1.0}],"usage":{"input_tokens":155,"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":0},"output_tokens":0,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":155}}`
}

func moderationOKBody() string {
	return `{"id":"modr_1","model":"m","results":[{"flagged":false,"categories":{}}]}`
}

// 端点解析：名字、别名、路径、inbound/apiFormat。别名放宽不能变成「什么都收」。
func TestNormalizeEndpointSupportsAuditEndpoints(t *testing.T) {
	for _, raw := range []string{"openai_decisions", "decisions", "OpenAI-Decisions", " openai/decisions "} {
		endpoint, err := normalizeEndpoint(raw)
		if err != nil {
			t.Fatalf("normalizeEndpoint(%q): %v", raw, err)
		}
		if endpoint.name != decisionsTestEndpointName {
			t.Fatalf("normalizeEndpoint(%q).name = %q, want %q", raw, endpoint.name, decisionsTestEndpointName)
		}
		if endpoint.inbound != inbound.InboundTypeOpenAIChat {
			t.Fatalf("normalizeEndpoint(%q).inbound = %d, want the OpenAI chat inbound", raw, endpoint.inbound)
		}
		if endpoint.apiFormat != transformermodel.APIFormatOpenAIChatCompletion {
			t.Fatalf("normalizeEndpoint(%q).apiFormat = %q", raw, endpoint.apiFormat)
		}
		if got := endpoint.path("any-model"); got != "/v1/decisions" {
			t.Fatalf("normalizeEndpoint(%q).path = %q, want /v1/decisions", raw, got)
		}
	}
	for _, raw := range []string{"openai_moderations", "moderations", "moderation", "OpenAI-Moderations"} {
		endpoint, err := normalizeEndpoint(raw)
		if err != nil {
			t.Fatalf("normalizeEndpoint(%q): %v", raw, err)
		}
		if endpoint.name != moderationTestEndpointName {
			t.Fatalf("normalizeEndpoint(%q).name = %q, want %q", raw, endpoint.name, moderationTestEndpointName)
		}
		if endpoint.inbound != inbound.InboundTypeOpenAIChat {
			t.Fatalf("normalizeEndpoint(%q).inbound = %d, want the OpenAI chat inbound", raw, endpoint.inbound)
		}
		if got := endpoint.path("any-model"); got != "/v1/moderations" {
			t.Fatalf("normalizeEndpoint(%q).path = %q, want /v1/moderations", raw, got)
		}
	}
	// 老端点一个都不许被挪走。
	for raw, want := range map[string]string{
		"systemone":               "systemone",
		"openai_chat":             "openai_chat",
		"openai_responses":        "openai_responses",
		"anthropic_messages":      "anthropic_messages",
		"gemini_generate_content": "gemini_generate_content",
		embeddingTestEndpointName: embeddingTestEndpointName,
	} {
		endpoint, err := normalizeEndpoint(raw)
		if err != nil || endpoint.name != want {
			t.Fatalf("normalizeEndpoint(%q) = (%q, %v), want %q", raw, endpoint.name, err, want)
		}
	}
	if _, err := normalizeEndpoint("openai_decisionz"); err == nil {
		t.Fatal("an unknown endpoint must still be rejected")
	}
	if isDecisionsTestEndpoint("openai_chat") || isModerationTestEndpoint("systemone") || isAuditTestEndpoint("systemone") {
		t.Fatal("audit endpoint predicates must not match other endpoints")
	}
	if !isAuditTestEndpoint("decisions") || !isAuditTestEndpoint("moderation") {
		t.Fatal("audit endpoint predicates must accept the aliases")
	}
}

// Decisions 探针：方法/路径/鉴权/报文/头部全部按契约，结果与日志字段记录的是
// 操作者真正选中的端点。
func TestRunChannelDecisionsProbeSendsAuditBody(t *testing.T) {
	ctx := setupModelTestDB(t)
	upstream, recorder := recordingAuditUpstream(t, func(auditHit) (int, string) {
		return http.StatusOK, decisionsOKBody()
	})

	channel := dbmodel.Channel{
		Name:         "decisions-openai",
		Type:         outbound.OutboundTypeOpenAIChat,
		Enabled:      true,
		BaseUrls:     []dbmodel.BaseUrl{{URL: upstream.URL + "/v1"}},
		Keys:         []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "decisions-key"}},
		CustomHeader: []dbmodel.CustomHeader{{HeaderKey: "X-Org", HeaderValue: "octopus"}},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}

	result, err := RunChannel(ctx, channel, dbmodel.ModelTestRequest{
		Model:    "gpt-6-luna",
		Endpoint: "decisions",
	})
	if err != nil {
		t.Fatalf("RunChannel: %v", err)
	}
	if len(result.Results) != 1 || !result.Results[0].Success {
		t.Fatalf("decision probe must succeed, got %#v", result.Results)
	}
	got := result.Results[0]
	if got.RequestEndpoint != decisionsTestEndpointName {
		t.Fatalf("request_endpoint = %q, want %q (the exact selected endpoint)", got.RequestEndpoint, decisionsTestEndpointName)
	}
	if got.RequestPath != "/v1/decisions" {
		t.Fatalf("request_path = %q, want /v1/decisions", got.RequestPath)
	}
	if got.UpstreamPath != "/v1/decisions" {
		t.Fatalf("upstream_path = %q, want /v1/decisions", got.UpstreamPath)
	}
	if got.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", got.StatusCode)
	}
	if !strings.Contains(got.ResponsePreview, "answers") {
		t.Fatalf("response preview = %q, want the bounded upstream body", got.ResponsePreview)
	}

	hits := recorder.snapshot()
	if len(hits) != 1 {
		t.Fatalf("upstream requests = %d, want exactly 1", len(hits))
	}
	hit := hits[0]
	if hit.method != http.MethodPost {
		t.Fatalf("method = %q, want POST", hit.method)
	}
	if hit.path != "/v1/decisions" {
		t.Fatalf("path = %q, want /v1/decisions (base ended in /v1)", hit.path)
	}
	if hit.authorization != "Bearer decisions-key" {
		t.Fatalf("authorization = %q, want the channel key", hit.authorization)
	}
	if hit.contentType != "application/json" || hit.accept != "application/json" {
		t.Fatalf("content-type/accept = %q/%q, want JSON", hit.contentType, hit.accept)
	}
	if hit.userAgent != dbmodel.DefaultGenericUA {
		t.Fatalf("user-agent = %q, want the generic UA %q", hit.userAgent, dbmodel.DefaultGenericUA)
	}
	if hit.org != "octopus" {
		t.Fatalf("custom header lost: %#v", hit)
	}
	assertNoCLIIdentity(t, hit.userAgent)
	if hit.body["model"] != "gpt-6-luna" {
		t.Fatalf("model = %#v, want the upstream model", hit.body["model"])
	}
	if hit.body["input"] != "ping" {
		t.Fatalf("input = %#v, want ping", hit.body["input"])
	}
	if _, ok := hit.body["state"]; ok {
		t.Fatalf("decisions body must not carry the systemone state field: %#v", hit.body)
	}
	if _, ok := hit.body["messages"]; ok {
		t.Fatalf("decisions body must not carry chat messages: %#v", hit.body)
	}
	questions, ok := hit.body["questions"].([]any)
	if !ok || len(questions) != 1 {
		t.Fatalf("questions = %#v, want one question", hit.body["questions"])
	}
	question, _ := questions[0].(map[string]any)
	if question["name"] != "ping" || question["type"] != "predicate" || question["instructions"] != "Is this a ping?" {
		t.Fatalf("question = %#v, want name/type/instructions", question)
	}
	// 官方契约只收 name/type/instructions：带 id 的请求被上游以 400 unknown_parameter 拒。
	for _, legacy := range []string{"id", "text"} {
		if _, has := question[legacy]; has {
			t.Fatalf("decisions question must not carry the legacy %q field: %#v", legacy, question)
		}
	}
	if len(question) != 3 {
		t.Fatalf("decisions question has extra fields: %#v", question)
	}
}

// decisionsAuditProbe 的报文必须是官方契约的逐字快照：题目只有 name/type/instructions，
// 不带 id/text（上游对 id 回 400 unknown_parameter），也没有 chat 的 messages 或 state。
func TestDecisionsAuditProbeBodyContract(t *testing.T) {
	spec := decisionsAuditProbe()
	if spec.endpointName != decisionsTestEndpointName || spec.path != "/v1/decisions" || spec.responseField != "answers" {
		t.Fatalf("spec = %#v, want the decisions endpoint keyed by answers", spec)
	}
	want := `{"input":"ping","model":"gpt-6-luna","questions":[{"instructions":"Is this a ping?","name":"ping","type":"predicate"}]}`
	raw, err := json.Marshal(spec.body("gpt-6-luna"))
	if err != nil {
		t.Fatalf("marshal probe body: %v", err)
	}
	if string(raw) != want {
		t.Fatalf("probe body = %s, want %s", raw, want)
	}
	questions, ok := spec.body("gpt-6-luna")["questions"].([]any)
	if !ok || len(questions) != 1 {
		t.Fatalf("questions = %#v, want exactly one question", spec.body("gpt-6-luna")["questions"])
	}
	question, ok := questions[0].(map[string]any)
	if !ok {
		t.Fatalf("question = %#v, want an object", questions[0])
	}
	if question["name"] != "ping" || question["type"] != "predicate" || question["instructions"] != "Is this a ping?" {
		t.Fatalf("question = %#v, want name/type/instructions", question)
	}
	for _, legacy := range []string{"id", "text"} {
		if _, has := question[legacy]; has {
			t.Fatalf("decisions question must not carry the legacy %q field: %#v", legacy, question)
		}
	}
	if len(question) != 3 {
		t.Fatalf("decisions question has extra fields: %#v", question)
	}
}

// 真实 OpenAI 200 回包（answers 里是 type/name/probability 1.0，usage 带 *_tokens_details）
// 必须判成功；上游把题名回成 name:null 时同样算成功。validator 只要求 answers 里有一个非
// null 元素，这条用例把「真报文能过」钉死，不需要为它改 validator。
func TestAuditEndpointDecisionsAcceptsRealOpenAIAnswers(t *testing.T) {
	ctx := setupModelTestDB(t)
	for _, tc := range []struct {
		name   string
		answer string
	}{
		{"named-answer", `{"type":"predicate","name":"ping","probability":1.0}`},
		{"null-name-answer", `{"type":"predicate","name":null,"probability":1.0}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := `{"model":"gpt-6-luna","answers":[` + tc.answer + `],"usage":{"input_tokens":155,"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":0},"output_tokens":0,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":155}}`
			if err := validateAuditProbeResponse(decisionsAuditProbe(), []byte(payload)); err != nil {
				t.Fatalf("validator must accept the real OpenAI answers payload: %v", err)
			}
			upstream, recorder := recordingAuditUpstream(t, func(auditHit) (int, string) {
				return http.StatusOK, payload
			})
			channel := dbmodel.Channel{
				Name:     "decisions-real-" + tc.name,
				Type:     outbound.OutboundTypeOpenAIChat,
				Enabled:  true,
				BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL}},
				Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "decisions-real-key"}},
			}
			if err := op.ChannelCreate(&channel, ctx); err != nil {
				t.Fatalf("create channel: %v", err)
			}
			result, err := RunChannel(ctx, channel, dbmodel.ModelTestRequest{
				Model:    "gpt-6-luna",
				Endpoint: decisionsTestEndpointName,
			})
			if err != nil {
				t.Fatalf("RunChannel: %v", err)
			}
			if len(result.Results) != 1 || !result.Results[0].Success {
				t.Fatalf("a real OpenAI answers payload must succeed, got %#v", result.Results)
			}
			got := result.Results[0]
			if got.StatusCode != http.StatusOK || !strings.Contains(got.ResponsePreview, "answers") {
				t.Fatalf("status/preview = %d/%q, want 200 with the upstream body", got.StatusCode, got.ResponsePreview)
			}
			if hits := recorder.snapshot(); len(hits) != 1 || hits[0].path != "/v1/decisions" || hits[0].authorization != "Bearer decisions-real-key" {
				t.Fatalf("hits = %#v, want exactly one probe on /v1/decisions", hits)
			}
		})
	}
}

// Moderations 探针：只有 model+input，路径 /v1/moderations，results 数组判定。
func TestRunChannelModerationProbeSendsAuditBody(t *testing.T) {
	ctx := setupModelTestDB(t)
	upstream, recorder := recordingAuditUpstream(t, func(auditHit) (int, string) {
		return http.StatusOK, moderationOKBody()
	})

	channel := dbmodel.Channel{
		Name:     "moderation-openai",
		Type:     outbound.OutboundTypeOpenAIResponse,
		Enabled:  true,
		BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "moderation-key"}},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	result, err := RunChannel(ctx, channel, dbmodel.ModelTestRequest{
		Model:    "omni-moderation-latest",
		Endpoint: "moderations",
	})
	if err != nil {
		t.Fatalf("RunChannel: %v", err)
	}
	if len(result.Results) != 1 || !result.Results[0].Success {
		t.Fatalf("moderation probe must succeed, got %#v", result.Results)
	}
	got := result.Results[0]
	if got.RequestEndpoint != moderationTestEndpointName || got.RequestPath != "/v1/moderations" || got.UpstreamPath != "/v1/moderations" {
		t.Fatalf("endpoint/paths = %q/%q/%q", got.RequestEndpoint, got.RequestPath, got.UpstreamPath)
	}
	hits := recorder.snapshot()
	if len(hits) != 1 {
		t.Fatalf("upstream requests = %d, want 1", len(hits))
	}
	hit := hits[0]
	if hit.method != http.MethodPost || hit.path != "/v1/moderations" {
		t.Fatalf("method/path = %q/%q", hit.method, hit.path)
	}
	if hit.authorization != "Bearer moderation-key" {
		t.Fatalf("authorization = %q", hit.authorization)
	}
	if hit.body["model"] != "omni-moderation-latest" || hit.body["input"] != "ping" {
		t.Fatalf("body = %#v, want model+input", hit.body)
	}
	for _, forbidden := range []string{"questions", "messages", "state"} {
		if _, ok := hit.body[forbidden]; ok {
			t.Fatalf("moderation body must not carry %q: %#v", forbidden, hit.body)
		}
	}
}

func assertNoCLIIdentity(t *testing.T, userAgent string) {
	t.Helper()
	lower := strings.ToLower(userAgent)
	if strings.Contains(lower, "codex") || strings.Contains(lower, "claude") {
		t.Fatalf("audit probe must not wear a CLI identity, got UA %q", userAgent)
	}
}

// 每个合格渠道类型都能被审计端点问到（Anthropic/Gemini 见拒绝用例）。
func TestAuditProbeEligibleChannelTypes(t *testing.T) {
	ctx := setupModelTestDB(t)
	for _, tc := range []struct {
		name        string
		channelType outbound.OutboundType
	}{
		{"openai-chat", outbound.OutboundTypeOpenAIChat},
		{"openai-responses", outbound.OutboundTypeOpenAIResponse},
		{"openai-embedding", outbound.OutboundTypeOpenAIEmbedding},
		{"systemone", outbound.OutboundTypeSystemOne},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream, recorder := recordingAuditUpstream(t, func(auditHit) (int, string) {
				return http.StatusOK, decisionsOKBody()
			})
			channel := dbmodel.Channel{
				Name:     "audit-" + tc.name,
				Type:     tc.channelType,
				Enabled:  true,
				BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL}},
				Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "audit-key"}},
			}
			if err := op.ChannelCreate(&channel, ctx); err != nil {
				t.Fatalf("create channel: %v", err)
			}
			for _, selected := range []bool{false, true} {
				result, err := RunChannel(ctx, channel, dbmodel.ModelTestRequest{
					Model:                "probe-model",
					Endpoint:             decisionsTestEndpointName,
					TestUpstreamEndpoint: selected,
				})
				if err != nil {
					t.Fatalf("selected=%t RunChannel: %v", selected, err)
				}
				if len(result.Results) != 1 || !result.Results[0].Success {
					t.Fatalf("selected=%t result = %#v", selected, result.Results)
				}
			}
			hits := recorder.snapshot()
			if len(hits) != 2 {
				t.Fatalf("upstream requests = %d, want 2", len(hits))
			}
			for _, hit := range hits {
				if hit.path != "/v1/decisions" || hit.authorization != "Bearer audit-key" {
					t.Fatalf("hit = %#v", hit)
				}
			}
		})
	}
}

// 类型 7 显式选审计端点时，探的是 /v1/decisions、/v1/moderations，绝不回落
// /v1/systemone；不选端点时老 systemone 探针一字不变（含 base 里带 /v1/systemone）。
func TestType7AuditSelectionDoesNotFallBackToSystemOne(t *testing.T) {
	ctx := setupModelTestDB(t)
	cases := []struct {
		name           string
		endpoint       string
		basePath       string
		wantPath       string
		wantState      bool
		wantInput      bool
		wantDecisionQs bool
		reply          string
	}{
		{"decisions", decisionsTestEndpointName, "", "/v1/decisions", false, true, true, decisionsOKBody()},
		{"moderations", moderationTestEndpointName, "", "/v1/moderations", false, true, false, moderationOKBody()},
		{"legacy-systemone", "systemone", "", "/v1/systemone", true, false, false, `{"state":"pong"}`},
		{"legacy-default-chat-selection", "openai_chat", "", "/v1/systemone", true, false, false, `{"state":"pong"}`},
		{"decisions-on-systemone-base", decisionsTestEndpointName, "/v1/systemone", "/v1/decisions", false, true, true, decisionsOKBody()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream, recorder := recordingAuditUpstream(t, func(auditHit) (int, string) {
				return http.StatusOK, tc.reply
			})
			channel := dbmodel.Channel{
				Name:     "decision-" + tc.name,
				Type:     outbound.OutboundTypeSystemOne,
				Enabled:  true,
				BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL + tc.basePath}},
				Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "decision-key"}},
			}
			if err := op.ChannelCreate(&channel, ctx); err != nil {
				t.Fatalf("create channel: %v", err)
			}
			result, err := RunChannel(ctx, channel, dbmodel.ModelTestRequest{
				Model:                "jev-1",
				Endpoint:             tc.endpoint,
				TestUpstreamEndpoint: true,
			})
			if err != nil {
				t.Fatalf("RunChannel: %v", err)
			}
			if len(result.Results) != 1 || !result.Results[0].Success {
				t.Fatalf("result = %#v", result.Results)
			}
			if got := result.Results[0].UpstreamPath; got != tc.wantPath {
				t.Fatalf("upstream_path = %q, want %q", got, tc.wantPath)
			}
			hits := recorder.snapshot()
			if len(hits) != 1 || hits[0].path != tc.wantPath {
				t.Fatalf("hits = %#v, want the %s path", hits, tc.wantPath)
			}
			if hits[0].authorization != "Bearer decision-key" {
				t.Fatalf("authorization = %q", hits[0].authorization)
			}
			_, hasState := hits[0].body["state"]
			if hasState != tc.wantState {
				t.Fatalf("state field present = %t, want %t (%#v)", hasState, tc.wantState, hits[0].body)
			}
			_, hasInput := hits[0].body["input"]
			if hasInput != tc.wantInput {
				t.Fatalf("input field present = %t, want %t (%#v)", hasInput, tc.wantInput, hits[0].body)
			}
			_, hasDecisionQs := hits[0].body["questions"].([]any)
			if hasDecisionQs != tc.wantDecisionQs {
				t.Fatalf("decisions questions slice present = %t, want %t (%#v)", hasDecisionQs, tc.wantDecisionQs, hits[0].body)
			}
			if tc.wantState {
				if _, hasSystemOneQs := hits[0].body["questions"].(map[string]any); !hasSystemOneQs {
					t.Fatalf("systemone questions map missing (%#v)", hits[0].body)
				}
			}
		})
	}
}

// 定制渠道（type 6）：两个审计端点都从完整 URL 的同源根派生（query 保留），
// 原始渠道一个字段都不改。
func TestCustomChannelAuditEndpointDerivesSameOrigin(t *testing.T) {
	ctx := setupModelTestDB(t)
	upstream, recorder := recordingAuditUpstream(t, func(hit auditHit) (int, string) {
		if hit.path == "/v1/decisions" {
			return http.StatusOK, decisionsOKBody()
		}
		return http.StatusOK, moderationOKBody()
	})

	fullURL := upstream.URL + "/gateway/proxy/chat/completions?api-version=v9"
	channel := dbmodel.Channel{
		Name:             "custom-audit",
		Type:             outbound.OutboundTypeCustomOpenAIChat,
		BaseUrls:         []dbmodel.BaseUrl{{URL: fullURL}},
		OpenAIImagesPath: "https://cdn.example/openai/images",
		Keys:             []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "custom-key"}},
		Cloak:            dbmodel.ChannelCloak{Mode: "never"},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}

	for _, endpoint := range []string{decisionsTestEndpointName, moderationTestEndpointName} {
		result, err := RunChannel(ctx, channel, dbmodel.ModelTestRequest{
			Model:                "gpt-6-luna",
			Endpoint:             endpoint,
			TestUpstreamEndpoint: true,
		})
		if err != nil {
			t.Fatalf("%s RunChannel: %v", endpoint, err)
		}
		if len(result.Results) != 1 || !result.Results[0].Success {
			t.Fatalf("%s result = %#v", endpoint, result.Results)
		}
	}
	hits := recorder.snapshot()
	if len(hits) != 2 {
		t.Fatalf("upstream requests = %d, want 2", len(hits))
	}
	for i, want := range []struct {
		path string
		qs   bool
	}{{"/v1/decisions", true}, {"/v1/moderations", false}} {
		hit := hits[i]
		if hit.path != want.path {
			t.Fatalf("request %d path = %q, want %q (the stored custom path must not survive)", i, hit.path, want.path)
		}
		if hit.query != "api-version=v9" {
			t.Fatalf("request %d query = %q, want the stored query preserved", i, hit.query)
		}
		if hit.authorization != "Bearer custom-key" {
			t.Fatalf("request %d authorization = %q", i, hit.authorization)
		}
		if _, hasQuestions := hit.body["questions"]; hasQuestions != want.qs {
			t.Fatalf("request %d questions present = %t, want %t", i, hasQuestions, want.qs)
		}
		if hit.body["input"] != "ping" {
			t.Fatalf("request %d input = %#v, want ping", i, hit.body["input"])
		}
	}

	// 存的渠道与它的切片/覆盖一个都没动。
	if channel.Type != outbound.OutboundTypeCustomOpenAIChat || len(channel.BaseUrls) != 1 || channel.BaseUrls[0].URL != fullURL {
		t.Fatalf("stored channel mutated: %#v", channel)
	}
	if channel.OpenAIImagesPath != "https://cdn.example/openai/images" {
		t.Fatalf("stored path overrides mutated: %#v", channel)
	}
	saved, err := op.ChannelGet(channel.ID, ctx)
	if err != nil {
		t.Fatalf("read back channel: %v", err)
	}
	if saved.Type != outbound.OutboundTypeCustomOpenAIChat || saved.BaseUrls[0].URL != fullURL {
		t.Fatalf("saved channel mutated: %#v", saved)
	}
}

// 定制渠道的 URL 不可用时：派生失败要报清楚，且既不发请求也不回显那条 URL。
func TestCustomChannelAuditEndpointWithoutUsableURLFailsWithoutRequest(t *testing.T) {
	ctx := setupModelTestDB(t)
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(decisionsOKBody()))
	}))
	t.Cleanup(upstream.Close)

	const unusable = "not-a-url"
	channel := dbmodel.Channel{
		Name:     "custom-audit-unusable",
		Type:     outbound.OutboundTypeCustomOpenAIChat,
		Enabled:  true,
		BaseUrls: []dbmodel.BaseUrl{{URL: unusable}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "custom-key"}},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}

	// selected=false 直接走探针自己的同源派生（路由/草稿路径）。
	result, err := RunChannel(ctx, channel, dbmodel.ModelTestRequest{
		Model:    "gpt-6-luna",
		Endpoint: decisionsTestEndpointName,
	})
	if err != nil {
		t.Fatalf("RunChannel: %v", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("an unusable stored URL must not send a request, got %d", calls.Load())
	}
	if len(result.Results) != 1 || result.Results[0].Success {
		t.Fatalf("result = %#v", result.Results)
	}
	got := result.Results[0]
	if !strings.Contains(got.Error, "cannot derive a") {
		t.Fatalf("error = %q, want a derivation complaint", got.Error)
	}
	if strings.Contains(got.Error, unusable) {
		t.Fatalf("error = %q, must not echo the stored URL", got.Error)
	}
}

// Anthropic / Gemini 没有这套协议：准入就拒，一个 HTTP 请求都不发。
func TestAuditEndpointsRejectAnthropicAndGeminiWithoutRequest(t *testing.T) {
	ctx := setupModelTestDB(t)
	for _, channelType := range []outbound.OutboundType{outbound.OutboundTypeAnthropic, outbound.OutboundTypeGemini} {
		for _, endpoint := range []string{decisionsTestEndpointName, moderationTestEndpointName} {
			name := fmt.Sprintf("type-%d/%s", channelType, endpoint)
			t.Run(name, func(t *testing.T) {
				var calls atomic.Int32
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(decisionsOKBody()))
				}))
				t.Cleanup(upstream.Close)

				channel := dbmodel.Channel{
					Name:     name,
					Type:     channelType,
					Enabled:  true,
					BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL}},
					Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "audit-key"}},
				}
				if err := op.ChannelCreate(&channel, ctx); err != nil {
					t.Fatalf("create channel: %v", err)
				}
				result, err := RunChannel(ctx, channel, dbmodel.ModelTestRequest{
					Model:                "probe-model",
					Endpoint:             endpoint,
					TestUpstreamEndpoint: true,
				})
				if err != nil {
					t.Fatalf("RunChannel: %v", err)
				}
				if calls.Load() != 0 {
					t.Fatalf("an ineligible channel type must not reach the upstream, got %d requests", calls.Load())
				}
				if len(result.Results) != 1 || result.Results[0].Success {
					t.Fatalf("result = %#v", result.Results)
				}
				got := result.Results[0]
				if !strings.Contains(got.Error, "cannot be tested with the") || !strings.Contains(got.Error, endpoint) {
					t.Fatalf("error = %q, want a clear ineligibility message naming %s", got.Error, endpoint)
				}
				if len(got.Attempts) != 1 || got.Attempts[0].Status != dbmodel.AttemptSkipped {
					t.Fatalf("attempts = %#v, want one skipped attempt", got.Attempts)
				}
			})
		}
	}
}

// 2xx 但报文不对（HTML、坏 JSON、null/空/错字段）必须失败——网关的 200 不是答案。
func TestAuditEndpointWrongShapeResponsesFail(t *testing.T) {
	ctx := setupModelTestDB(t)
	cases := []struct {
		name    string
		answers string
		results string
	}{
		{"html 200", `<html><body>gateway ok</body></html>`, `<html><body>gateway ok</body></html>`},
		{"malformed json", `{"answers":`, `{"results":`},
		{"null array", `{"answers":null}`, `{"results":null}`},
		{"missing field", `{"results":[{"flagged":false}]}`, `{"answers":[{"name":"ping"}]}`},
		{"empty array", `{"answers":[]}`, `{"results":[]}`},
		{"wrong field type", `{"answers":{"ping":{"probability":0.9}}}`, `{"results":{"flagged":false}}`},
		{"null entries only", `{"answers":[null,null]}`, `{"results":[null]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, probe := range []struct {
				endpoint string
				payload  string
			}{
				{decisionsTestEndpointName, tc.answers},
				{moderationTestEndpointName, tc.results},
			} {
				upstream, recorder := recordingAuditUpstream(t, func(auditHit) (int, string) {
					return http.StatusOK, probe.payload
				})
				channel := dbmodel.Channel{
					Name:     "wrong-shape-" + strings.ReplaceAll(tc.name, " ", "-") + "-" + probe.endpoint,
					Type:     outbound.OutboundTypeOpenAIChat,
					Enabled:  true,
					BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL}},
					Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "audit-key"}},
				}
				if err := op.ChannelCreate(&channel, ctx); err != nil {
					t.Fatalf("create channel: %v", err)
				}
				result, err := RunChannel(ctx, channel, dbmodel.ModelTestRequest{
					Model:    "probe-model",
					Endpoint: probe.endpoint,
				})
				if err != nil {
					t.Fatalf("%s RunChannel: %v", probe.endpoint, err)
				}
				if len(result.Results) != 1 || result.Results[0].Success {
					t.Fatalf("%s: a wrong-shape 200 must fail, got %#v", probe.endpoint, result.Results)
				}
				got := result.Results[0]
				if !strings.Contains(got.Error, "without a usable") {
					t.Fatalf("%s error = %q, want a shape complaint", probe.endpoint, got.Error)
				}
				if got.StatusCode != http.StatusOK {
					t.Fatalf("%s status = %d, want the real upstream status 200", probe.endpoint, got.StatusCode)
				}
				if len(recorder.snapshot()) != 1 {
					t.Fatalf("%s: the probe must still have hit the upstream exactly once", probe.endpoint)
				}
				if len(got.Attempts) != 1 || got.Attempts[0].Status != dbmodel.AttemptFailed ||
					got.Attempts[0].UpstreamPath != endpointPathOf(probe.endpoint) {
					t.Fatalf("%s attempts = %#v", probe.endpoint, got.Attempts)
				}
			}
		})
	}
}

func endpointPathOf(endpointName string) string {
	if endpointName == moderationTestEndpointName {
		return "/v1/moderations"
	}
	return "/v1/decisions"
}

// 非 2xx 失败：状态码/路径/耗时逐次落 attempt，错误里带上游状态且不泄漏 key。
func TestAuditEndpointUpstreamErrorFails(t *testing.T) {
	ctx := setupModelTestDB(t)
	upstream, recorder := recordingAuditUpstream(t, func(auditHit) (int, string) {
		return http.StatusInternalServerError, `{"error":"boom"}`
	})
	channel := dbmodel.Channel{
		Name:     "audit-500",
		Type:     outbound.OutboundTypeOpenAIChat,
		Enabled:  true,
		BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "audit-secret-key"}},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	result, err := RunChannel(ctx, channel, dbmodel.ModelTestRequest{
		Model:    "probe-model",
		Endpoint: decisionsTestEndpointName,
	})
	if err != nil {
		t.Fatalf("RunChannel: %v", err)
	}
	if len(result.Results) != 1 || result.Results[0].Success {
		t.Fatalf("a 500 must fail, got %#v", result.Results)
	}
	got := result.Results[0]
	if got.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", got.StatusCode)
	}
	if !strings.Contains(got.Error, "upstream status 500") {
		t.Fatalf("error = %q, want the upstream status", got.Error)
	}
	if strings.Contains(got.Error, "audit-secret-key") {
		t.Fatalf("error leaks the channel key: %q", got.Error)
	}
	if strings.Contains(got.Error, upstream.URL) {
		t.Fatalf("error leaks the request URL: %q", got.Error)
	}
	if len(recorder.snapshot()) != 1 {
		t.Fatalf("a 500 must not be retried on the next key")
	}
	if len(got.Attempts) != 1 {
		t.Fatalf("attempts = %#v", got.Attempts)
	}
	attempt := got.Attempts[0]
	if attempt.Status != dbmodel.AttemptFailed || attempt.UpstreamPath != "/v1/decisions" {
		t.Fatalf("attempt = %#v, want a failed attempt on /v1/decisions", attempt)
	}
}

// 429 换下一把 key（与其它探针同一口径），最终成功，逐次 attempt 都在。
func TestAuditEndpoint429FailoversToNextKey(t *testing.T) {
	ctx := setupModelTestDB(t)
	upstream, recorder := recordingAuditUpstream(t, func(hit auditHit) (int, string) {
		if hit.authorization == "Bearer key-one" {
			return http.StatusTooManyRequests, `{"error":"rate limited"}`
		}
		return http.StatusOK, moderationOKBody()
	})
	channel := dbmodel.Channel{
		Name:     "audit-429",
		Type:     outbound.OutboundTypeOpenAIChat,
		Enabled:  true,
		BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL}},
		Keys: []dbmodel.ChannelKey{
			{Enabled: true, ChannelKey: "key-one"},
			{Enabled: true, ChannelKey: "key-two"},
		},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	result, err := RunChannel(ctx, channel, dbmodel.ModelTestRequest{
		Model:    "probe-model",
		Endpoint: moderationTestEndpointName,
	})
	if err != nil {
		t.Fatalf("RunChannel: %v", err)
	}
	if len(result.Results) != 1 || !result.Results[0].Success {
		t.Fatalf("the second key must be tried after a 429, got %#v", result.Results)
	}
	hits := recorder.snapshot()
	if len(hits) != 2 {
		t.Fatalf("upstream requests = %d, want 2 (one 429, one success)", len(hits))
	}
	if hits[0].authorization != "Bearer key-one" || hits[1].authorization != "Bearer key-two" {
		t.Fatalf("keys tried = %q then %q", hits[0].authorization, hits[1].authorization)
	}
	if hits[0].path != "/v1/moderations" || hits[1].path != "/v1/moderations" {
		t.Fatalf("paths = %q/%q", hits[0].path, hits[1].path)
	}
	attempts := result.Results[0].Attempts
	if len(attempts) != 2 || attempts[0].Status != dbmodel.AttemptFailed || attempts[1].Status != dbmodel.AttemptSuccess {
		t.Fatalf("attempts = %#v, want failed then success", attempts)
	}
}

// NewRelaySender 与 systemone 同例：审计端点有专用探针，绝不能被塞进 relay 聊天链路。
func TestNewRelaySenderRefusesAuditEndpoints(t *testing.T) {
	channel := dbmodel.Channel{
		ID:       7,
		Name:     "relay-audit",
		Type:     outbound.OutboundTypeOpenAIChat,
		BaseUrls: []dbmodel.BaseUrl{{URL: "https://upstream.example/v1"}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "relay-key"}},
	}
	for _, endpoint := range []string{
		decisionsTestEndpointName, "decisions",
		moderationTestEndpointName, "moderations", "moderation",
	} {
		if _, err := NewRelaySender(channel, "probe-model", endpoint); err == nil {
			t.Fatalf("audit endpoint %q must be refused by the relay sender", endpoint)
		} else if !strings.Contains(err.Error(), "relay") {
			t.Fatalf("audit endpoint %q refusal = %q, want it to name the relay path", endpoint, err.Error())
		}
	}
	// 普通 chat 端点仍可构造（拒绝不能过度扩大）。
	if _, err := NewRelaySender(channel, "probe-model", "openai_chat"); err != nil {
		t.Fatalf("a normal chat endpoint must still be accepted: %v", err)
	}
}

// 合法但超过 2 KiB 的多类别 Moderations 响应必须完整解析并判成功，同时 preview 按 UTF-8
// rune 边界有界截断（不会把多字节汉字腰斩成 U+FFFD 乱码）。
func TestAuditEndpointAcceptsLargeModerationResponseAndTruncatesUTF8Preview(t *testing.T) {
	ctx := setupModelTestDB(t)
	// Prefix length up to first Chinese rune = 26 bytes -> rune #72 spans bytes [239..241], straddling 240.
	largeReply := fmt.Sprintf(
		`{"id":"modr-larg","note":%q,"results":[{"flagged":false,"categories":{"harassment":false,"violence":false}}]}`,
		strings.Repeat("汉", 1200),
	)
	if len(largeReply) <= 2048 {
		t.Fatalf("test fixture must exceed legacy 2048 limit, got %d bytes", len(largeReply))
	}
	upstream, _ := recordingAuditUpstream(t, func(auditHit) (int, string) {
		return http.StatusOK, largeReply
	})
	channel := dbmodel.Channel{
		Name:     "audit-large-utf8",
		Type:     outbound.OutboundTypeOpenAIChat,
		Enabled:  true,
		BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "audit-large-key"}},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	result, err := RunChannel(ctx, channel, dbmodel.ModelTestRequest{
		Model:    "omni-moderation-latest",
		Endpoint: moderationTestEndpointName,
	})
	if err != nil {
		t.Fatalf("RunChannel: %v", err)
	}
	if len(result.Results) != 1 || !result.Results[0].Success {
		t.Fatalf("large valid moderation response must succeed, got %#v", result.Results)
	}
	preview := result.Results[0].ResponsePreview
	if len(preview) == 0 || len(preview) > auditProbePreviewLimit {
		t.Fatalf("preview length = %d, want (0, %d]", len(preview), auditProbePreviewLimit)
	}
	if !utf8.ValidString(preview) {
		t.Fatalf("preview contains invalid UTF-8 rune split: %q", preview)
	}
}

// 渠道 base url 存成**完整审计端点**时（运维常见填法），两个端点都必须拼回标准路径。
//
// xurl.JoinOpenAIPath 的尾巴裁剪表里有 /v1/moderations 但没有 /v1/decisions，所以
// 「base=…/v1/decisions + 问 moderations」曾拼成 …/v1/decisions/v1/moderations：
// 一条好渠道拿到上游 404，被报成「上游坏了」。
func TestAuditProbeURLTrimsStoredFullEndpointBases(t *testing.T) {
	cases := []struct {
		name string
		base string
		spec auditProbeSpec
		want string
	}{
		{"decisions base, decisions", "https://upstream.example/v1/decisions", decisionsAuditProbe(), "https://upstream.example/v1/decisions"},
		{"decisions base, moderations", "https://upstream.example/v1/decisions", moderationAuditProbe(), "https://upstream.example/v1/moderations"},
		{"decisions base trailing slash, decisions", "https://upstream.example/v1/decisions/", decisionsAuditProbe(), "https://upstream.example/v1/decisions"},
		{"decisions base with query, moderations", "https://upstream.example/v1/decisions?api-version=1", moderationAuditProbe(), "https://upstream.example/v1/moderations?api-version=1"},
		{"leaf decisions base, moderations", "https://upstream.example/decisions", moderationAuditProbe(), "https://upstream.example/v1/moderations"},
		{"vendor prefixed decisions base, moderations", "https://upstream.example/api/paas/v4/decisions", moderationAuditProbe(), "https://upstream.example/api/paas/v4/v1/moderations"},
		{"moderations base, decisions", "https://upstream.example/v1/moderations", decisionsAuditProbe(), "https://upstream.example/v1/decisions"},
		{"systemone base, decisions", "https://upstream.example/v1/systemone", decisionsAuditProbe(), "https://upstream.example/v1/decisions"},
		{"root, moderations", "https://upstream.example", moderationAuditProbe(), "https://upstream.example/v1/moderations"},
		{"v1 base, decisions", "https://upstream.example/v1", decisionsAuditProbe(), "https://upstream.example/v1/decisions"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := joinAuditProbeURL(tc.base, tc.spec)
			if err != nil {
				t.Fatalf("joinAuditProbeURL(%q): %v", tc.base, err)
			}
			if got != tc.want {
				t.Fatalf("joinAuditProbeURL(%q, %s) = %q, want %q", tc.base, tc.spec.endpointName, got, tc.want)
			}
		})
	}
}

// 端到端钉住同一个 bug：base 存成完整 /v1/decisions 端点时，moderations 探针必须真的
// 打到 /v1/moderations（而不是 …/v1/decisions/v1/moderations 这种叠两遍的路径）。
func TestAuditProbeFromFullEndpointBaseHitsStandardPath(t *testing.T) {
	ctx := setupModelTestDB(t)
	cases := []struct {
		name        string
		baseSuffix  string
		endpoint    string
		reply       string
		wantPath    string
		wantRequest string
	}{
		{"decisions-shaped base, moderations", "/v1/decisions", moderationTestEndpointName, moderationOKBody(), "/v1/moderations", "/v1/moderations"},
		{"moderations-shaped base, decisions", "/v1/moderations", decisionsTestEndpointName, decisionsOKBody(), "/v1/decisions", "/v1/decisions"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream, recorder := recordingAuditUpstream(t, func(auditHit) (int, string) {
				return http.StatusOK, tc.reply
			})
			channel := dbmodel.Channel{
				Name:     "audit-full-endpoint-base-" + tc.wantPath,
				Type:     outbound.OutboundTypeOpenAIChat,
				Enabled:  true,
				BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL + tc.baseSuffix}},
				Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "audit-key"}},
			}
			if err := op.ChannelCreate(&channel, ctx); err != nil {
				t.Fatalf("create channel: %v", err)
			}
			result, err := RunChannel(ctx, channel, dbmodel.ModelTestRequest{
				Model:    "probe-model",
				Endpoint: tc.endpoint,
			})
			if err != nil {
				t.Fatalf("RunChannel: %v", err)
			}
			if len(result.Results) != 1 || !result.Results[0].Success {
				t.Fatalf("result = %#v, want one success", result.Results)
			}
			if got := result.Results[0].UpstreamPath; got != tc.wantPath {
				t.Fatalf("upstream_path = %q, want %q", got, tc.wantPath)
			}
			if got := result.Results[0].RequestPath; got != tc.wantRequest {
				t.Fatalf("request_path = %q, want %q", got, tc.wantRequest)
			}
			hits := recorder.snapshot()
			if len(hits) != 1 {
				t.Fatalf("upstream requests = %d, want 1", len(hits))
			}
			if hits[0].path != tc.wantPath {
				t.Fatalf("upstream path = %q, want %q (the stored endpoint must not be joined twice)", hits[0].path, tc.wantPath)
			}
		})
	}
}

// 「200 头到了、body 没读完」不是形状错：必须带真实状态码 + 读错误原因，不能被
// validateAuditProbeResponse 误诊成「上游回了不可用的 answers」（旧实现就是这个误诊断）。
// 测试上游声明比实际写入更长的 Content-Length 后正常 return（无 sleep / 无阻塞 /
// 不改全局 Transport 或 client 缓存），客户端 body 必然读不满：io.ErrUnexpectedEOF。
func TestAuditProbeBodyReadErrorIsNotAShapeFailure(t *testing.T) {
	ctx := setupModelTestDB(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", "256")
		w.WriteHeader(http.StatusOK)
		// 半截 answers 数组：读不完整时不是答案，也不该被归因为 JSON 形状问题。
		_, _ = w.Write([]byte(`{"answers":[{"type":"predicate"`))
	}))
	t.Cleanup(upstream.Close)

	channel := dbmodel.Channel{
		Name:     "audit-read-error",
		Type:     outbound.OutboundTypeOpenAIChat,
		Enabled:  true,
		BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "audit-key"}},
	}
	status, preview, probeErr := postAuditEndpointProbe(ctx, &channel, "audit-key", "probe-model", decisionsAuditProbe(), upstream.URL+"/v1/decisions")
	if probeErr == nil {
		t.Fatalf("a truncated body must fail (status=%d preview=%q)", status, preview)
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
	if !strings.Contains(probeErr.Error(), "read response body") {
		t.Fatalf("error = %q, want it to name the body read", probeErr.Error())
	}
	if strings.Contains(probeErr.Error(), "without a usable") {
		t.Fatalf("a body read error must not be reported as a shape failure: %q", probeErr.Error())
	}
	for _, banned := range []string{upstream.URL, "http://"} {
		if strings.Contains(probeErr.Error(), banned) {
			t.Fatalf("error echoes the request url: %q", probeErr.Error())
		}
	}
}

// 类型 8（决策）/ 9（风控）就是审计端点渠道：没选端点时按类型各走自己的专用探针，
// 显式选中同一端点（前端 test_upstream_endpoint）打到同一个标准路径。两种入口都只发
// 一个 POST，成功预览有界截断但仍带着答案字段。
func TestOpenAIDecisionsAndModerationChannelsProbeOwnEndpoint(t *testing.T) {
	ctx := setupModelTestDB(t)
	cases := []struct {
		name          string
		channelType   outbound.OutboundType
		endpoint      string
		wantEndpoint  string
		wantPath      string
		wantPreview   string
		wantQuestions bool
		reply         func() string
	}{
		{"decisions-default", outbound.OutboundTypeOpenAIDecisions, "", defaultProbeEndpoint, "/v1/decisions", `"answers":`, true, decisionsOKBody},
		{"decisions-selected", outbound.OutboundTypeOpenAIDecisions, decisionsTestEndpointName, decisionsTestEndpointName, "/v1/decisions", `"answers":`, true, decisionsOKBody},
		{"moderation-default", outbound.OutboundTypeOpenAIModeration, "", defaultProbeEndpoint, "/v1/moderations", `"results":`, false, moderationOKBody},
		{"moderation-selected", outbound.OutboundTypeOpenAIModeration, moderationTestEndpointName, moderationTestEndpointName, "/v1/moderations", `"results":`, false, moderationOKBody},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream, recorder := recordingAuditUpstream(t, func(auditHit) (int, string) {
				return http.StatusOK, tc.reply()
			})
			channel := dbmodel.Channel{
				Name:     "audit-only-" + tc.name,
				Type:     tc.channelType,
				Enabled:  true,
				BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL + "/v1"}},
				Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "audit-only-key"}},
			}
			if err := op.ChannelCreate(&channel, ctx); err != nil {
				t.Fatalf("create channel: %v", err)
			}
			result, err := RunChannel(ctx, channel, dbmodel.ModelTestRequest{
				Model:                "probe-model",
				Endpoint:             tc.endpoint,
				TestUpstreamEndpoint: tc.endpoint != "",
			})
			if err != nil {
				t.Fatalf("RunChannel: %v", err)
			}
			if len(result.Results) != 1 || !result.Results[0].Success {
				t.Fatalf("result = %#v, want one success", result.Results)
			}
			got := result.Results[0]
			if got.RequestEndpoint != tc.wantEndpoint {
				t.Fatalf("request_endpoint = %q, want %q", got.RequestEndpoint, tc.wantEndpoint)
			}
			if got.UpstreamPath != tc.wantPath || got.StatusCode != http.StatusOK {
				t.Fatalf("upstream_path/status = %q/%d, want %q/200", got.UpstreamPath, got.StatusCode, tc.wantPath)
			}
			// decisionsOKBody 超过预览上限会被有界截断：只要求答案字段还在，不比全包。
			if !strings.Contains(got.ResponsePreview, tc.wantPreview) {
				t.Fatalf("response preview = %q, want it to carry %s", got.ResponsePreview, tc.wantPreview)
			}
			hits := recorder.snapshot()
			if len(hits) != 1 {
				t.Fatalf("upstream requests = %d, want exactly 1", len(hits))
			}
			hit := hits[0]
			if hit.method != http.MethodPost || hit.path != tc.wantPath {
				t.Fatalf("method/path = %q/%q, want POST %s", hit.method, hit.path, tc.wantPath)
			}
			if hit.authorization != "Bearer audit-only-key" {
				t.Fatalf("authorization = %q, want the channel key", hit.authorization)
			}
			if hit.body["model"] != "probe-model" || hit.body["input"] != "ping" {
				t.Fatalf("body = %#v, want the model and the ping input", hit.body)
			}
			if _, hasQuestions := hit.body["questions"].([]any); hasQuestions != tc.wantQuestions {
				t.Fatalf("questions present = %t, want %t (%#v)", hasQuestions, tc.wantQuestions, hit.body)
			}
			for _, forbidden := range []string{"messages", "state"} {
				if _, has := hit.body[forbidden]; has {
					t.Fatalf("an audit probe must not carry %q: %#v", forbidden, hit.body)
				}
			}
		})
	}
}

// 8/9 只在没选端点时走自己的审计探针：显式选聊天/响应/systemone 端点一律拒绝，
// Attempt 里写明原因、一个上游请求都不发（不许静默改投到审计端点或 relay）。
func TestOpenAIDecisionsAndModerationChannelsRejectProtocolEndpoints(t *testing.T) {
	ctx := setupModelTestDB(t)
	for _, tc := range []struct {
		name        string
		channelType outbound.OutboundType
	}{
		{"decisions", outbound.OutboundTypeOpenAIDecisions},
		{"moderation", outbound.OutboundTypeOpenAIModeration},
	} {
		for _, endpoint := range []string{"openai_chat", "openai_responses", "systemone"} {
			t.Run(tc.name+"/"+endpoint, func(t *testing.T) {
				var calls atomic.Int32
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(decisionsOKBody()))
				}))
				t.Cleanup(upstream.Close)

				channel := dbmodel.Channel{
					Name:     "audit-only-reject-" + tc.name + "-" + endpoint,
					Type:     tc.channelType,
					Enabled:  true,
					BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL}},
					Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "audit-only-key"}},
				}
				if err := op.ChannelCreate(&channel, ctx); err != nil {
					t.Fatalf("create channel: %v", err)
				}
				result, err := RunChannel(ctx, channel, dbmodel.ModelTestRequest{
					Model:                "probe-model",
					Endpoint:             endpoint,
					TestUpstreamEndpoint: true,
				})
				if err != nil {
					t.Fatalf("RunChannel: %v", err)
				}
				if calls.Load() != 0 {
					t.Fatalf("a non-audit endpoint must not reach the upstream, got %d requests", calls.Load())
				}
				if len(result.Results) != 1 || result.Results[0].Success {
					t.Fatalf("result = %#v, want one failure", result.Results)
				}
				wantReason := fmt.Sprintf("channel type %d does not support model connectivity tests", tc.channelType)
				if endpoint == "systemone" {
					wantReason = "only a systemone channel can be tested with the systemone probe"
				}
				attempts := result.Results[0].Attempts
				if len(attempts) != 1 || attempts[0].Status != dbmodel.AttemptSkipped || attempts[0].Msg != wantReason {
					t.Fatalf("attempts = %#v, want one skipped attempt saying %q", attempts, wantReason)
				}
			})
		}
	}
}

// 模型校验与 relay 两条准入都按类型拒 8/9，并给出同一条指引：去渠道里的「测试」。
func TestOpenAIDecisionsAndModerationChannelsRefusedBySenders(t *testing.T) {
	for _, tc := range []struct {
		name        string
		channelType outbound.OutboundType
		wantProbe   string
		wantRelay   string
	}{
		{
			"decisions", outbound.OutboundTypeOpenAIDecisions,
			"OpenAI 决策渠道不走模型校验探针，请用渠道里的「测试」",
			"OpenAI 决策渠道不走 relay 检测，请用渠道里的「测试」",
		},
		{
			"moderation", outbound.OutboundTypeOpenAIModeration,
			"OpenAI 风控渠道不走模型校验探针，请用渠道里的「测试」",
			"OpenAI 风控渠道不走 relay 检测，请用渠道里的「测试」",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			channel := dbmodel.Channel{
				ID:       31,
				Name:     "audit-only-" + tc.name,
				Type:     tc.channelType,
				Enabled:  true,
				BaseUrls: []dbmodel.BaseUrl{{URL: "https://upstream.example/v1"}},
				Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "audit-only-key"}},
			}
			if _, err := NewProbeSender(channel, "probe-model", ""); err == nil || err.Error() != tc.wantProbe {
				t.Fatalf("NewProbeSender error = %v, want %q", err, tc.wantProbe)
			}
			if _, err := NewRelaySender(channel, "probe-model", ""); err == nil || err.Error() != tc.wantRelay {
				t.Fatalf("NewRelaySender error = %v, want %q", err, tc.wantRelay)
			}
		})
	}
}

// 断路器探测：8/9 与类型 7 同待遇——没有聊天形状就没有算术题，提前 skip、
// 非归责、一个字节都不发。
func TestCircuitProbeSkipsOpenAIDecisionsAndModerationChannels(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(decisionsOKBody()))
	}))
	t.Cleanup(upstream.Close)

	for _, tc := range []struct {
		name        string
		channelType outbound.OutboundType
	}{
		{"decisions", outbound.OutboundTypeOpenAIDecisions},
		{"moderation", outbound.OutboundTypeOpenAIModeration},
	} {
		t.Run(tc.name, func(t *testing.T) {
			channel := dbmodel.Channel{
				ID:       32,
				Name:     "circuit-audit-only-" + tc.name,
				Type:     tc.channelType,
				Enabled:  true,
				BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL}},
				Keys:     []dbmodel.ChannelKey{{ID: 33, Enabled: true, ChannelKey: "audit-only-key"}},
			}
			result := RunCircuitProbe(context.Background(), channel, 33, "probe-model", "openai_chat", "")
			if result.Outcome != CircuitProbeOutcomeSkipped {
				t.Fatalf("Outcome = %q, want %q", result.Outcome, CircuitProbeOutcomeSkipped)
			}
			if result.Attributable || result.Recovered {
				t.Fatalf("a skipped probe is not a verdict on the channel: %#v", result)
			}
			if !strings.Contains(result.Reason, "no arithmetic probe") {
				t.Fatalf("Reason = %q, want the no-arithmetic-probe reason", result.Reason)
			}
			if result.Prompt != "" || result.StatusCode != 0 {
				t.Fatalf("no prompt may be minted and no upstream status observed: %#v", result)
			}
		})
	}
	if calls.Load() != 0 {
		t.Fatalf("skipped probes must not reach the upstream, got %d requests", calls.Load())
	}
}
