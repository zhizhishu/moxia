package relay

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/requestctx"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

const (
	neverPassthroughClientKey  = "sk-mw26-client-downstream-fake"
	neverPassthroughChannelKey = "sk-mw26-channel-upstream-fake"
)

func createNeverPassthroughChannel(t *testing.T, upstreamURL, modelName string, mutate func(*dbmodel.Channel)) dbmodel.Channel {
	t.Helper()
	channel := dbmodel.Channel{
		Name:     "never-passthrough-" + strings.ReplaceAll(t.Name(), "/", "-"),
		Type:     outbound.OutboundTypeOpenAIResponse,
		Enabled:  true,
		Model:    modelName,
		Priority: 1,
		Cloak:    dbmodel.ChannelCloak{Mode: "never"},
		BaseUrls: []dbmodel.BaseUrl{{URL: upstreamURL}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: neverPassthroughChannelKey}},
	}
	if mutate != nil {
		mutate(&channel)
	}
	if err := op.ChannelCreate(&channel, t.Context()); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	return channel
}

func doRawClientRequest(t *testing.T, path, rawBody string, rawNames []string, headers map[string][]string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(rawBody))
	for name, values := range headers {
		for _, value := range values {
			req.Header.Add(name, value)
		}
	}
	req = req.WithContext(requestctx.WithRawHeaderNames(req.Context(), rawNames))
	c.Request = req
	c.Set("api_key_id", 0)
	c.Set("user_id", 0)
	c.Set("request_ip", "127.0.0.1")
	Handler(inbound.InboundTypeOpenAIResponse, c)
	return rec
}

func filterWireNames(names []string) []string {
	out := make([]string, 0, len(names))
	for _, name := range names {
		if strings.EqualFold(name, "host") || strings.EqualFold(name, "content-length") {
			continue
		}
		out = append(out, name)
	}
	return out
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestNeverResponsesPassthroughPreservesOfficialClientWire(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupRelayChannelGateDB(t)
	upstream := newProdWireUpstream(t, prodWireResponsesSSEReply)
	createNeverPassthroughChannel(t, upstream.baseURL(), "gpt-5.6-sol", nil)

	rawNames := []string{
		"x-codex-exclude-stream-fields",
		"x-codex-exclude",
		"x-codex-beta-features",
		"x-codex-window-id",
		"x-codex-turn-metadata",
		"x-client-request-id",
		"session-id",
		"thread-id",
		"accept",
		"content-type",
		"authorization",
		"originator",
		"user-agent",
		"accept-encoding",
		"host",
		"content-length",
	}
	headers := map[string][]string{
		"x-codex-exclude-stream-fields": {"delta.sequence_number,reasoning.added.encrypted_content"},
		"x-codex-exclude":               {"tools,usage.attribution"},
		"x-codex-beta-features":         {"remote_compaction_v2"},
		"x-codex-window-id":             {"01a2ac79-3c50-7c80-815c-408eb888a3b1:0"},
		"x-codex-turn-metadata":         {`{"installation_id":"fake-installation","session_id":"fake-session","thread_id":"fake-thread","model":"gpt-5.6-sol"}`},
		"x-client-request-id":           {"01a2ac79-3c50-7c80-815c-408eb888a3b1"},
		"session-id":                    {"01a2ac79-3c50-7c80-815c-408eb888a3b1"},
		"thread-id":                     {"01a2ac79-3c50-7c80-815c-408eb888a3b1"},
		"accept":                        {"text/event-stream"},
		"content-type":                  {"application/json"},
		"authorization":                 {"Bearer " + neverPassthroughClientKey},
		"originator":                    {"mw26_wire"},
		"user-agent":                    {"mw26_wire/0.180.0 (Debian 13.0.0; x86_64) dumb (mw26_wire; 1)"},
		"accept-encoding":               {"zstd,gzip"},
	}
	rawBody := "{\n  \"model\": \"gpt-5.6-sol\",\n  \"stream\": true,\n  \"input\": [\n    {\"type\":\"message\",\"role\":\"developer\",\"content\":[{\"type\":\"input_text\",\"text\":\"You are a careful coding agent.\"}]},\n    {\"type\":\"message\",\"role\":\"user\",\"content\":[{\"type\":\"input_text\",\"text\":\"remember the codeword\"}]}\n  ],\n  \"parallel_tool_calls\": true,\n  \"store\": false\n}"
	rec := doRawClientRequest(t, "/v1/responses", rawBody, rawNames, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	shots := upstream.captured()
	if len(shots) != 1 {
		t.Fatalf("upstream calls=%d, want 1", len(shots))
	}
	shot := shots[0]
	if string(shot.body) != rawBody {
		t.Fatalf("upstream body changed:\n got=%q\nwant=%q", string(shot.body), rawBody)
	}
	wantNames := filterWireNames(rawNames)
	gotNames := filterWireNames(shot.rawNames)
	if !equalStringSlices(gotNames, wantNames) {
		t.Fatalf("upstream header names/order/case drifted:\n got=%v\nwant=%v\nall=%v", gotNames, wantNames, shot.rawNames)
	}
	if !equalStringSlices(shot.rawNames, rawNames) {
		t.Fatalf("upstream header names/order/case drifted including host/content-length:\n got=%v\nwant=%v", shot.rawNames, rawNames)
	}
	for _, name := range wantNames {
		got := shot.header.Values(name)
		if strings.EqualFold(name, "authorization") {
			if len(got) != 1 || got[0] != "Bearer "+neverPassthroughChannelKey {
				t.Fatalf("authorization values=%v, want channel key only", got)
			}
			continue
		}
		want := headers[strings.ToLower(name)]
		if !equalStringSlices(got, want) {
			t.Fatalf("header %s values=%v, want %v", name, got, want)
		}
	}
	for _, values := range shot.header {
		for _, value := range values {
			if strings.Contains(value, neverPassthroughClientKey) {
				t.Fatalf("client credential leaked upstream in %q", value)
			}
		}
	}
	if strings.Contains(string(shot.body), neverPassthroughClientKey) {
		t.Fatal("client credential leaked into upstream body")
	}
	if strings.Contains(strings.ToLower(string(shot.body)), `"instructions"`) {
		t.Fatalf("raw body was re-shaped with hoisted instructions: %s", shot.body)
	}
}

func TestNeverResponsesPassthroughFiltersHopSensitiveAndProxyHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupRelayChannelGateDB(t)
	upstream := newProdWireUpstream(t, prodWireResponsesSSEReply)
	createNeverPassthroughChannel(t, upstream.baseURL(), "gpt-5.6-sol", nil)

	rawNames := []string{
		"x-codex-test", "x-codex-test",
		"connection", "keep-alive", "proxy-connection", "proxy-authorization", "te", "trailer", "transfer-encoding", "upgrade",
		"x-forwarded-for", "x-forwarded-host", "x-forwarded-proto", "forwarded", "x-real-ip", "via", "cf-ray", "cf-connecting-ip",
		"cookie", "x-api-key", "x-moxia-internal", "x-octopus-plan",
		"originator", "user-agent", "accept-encoding", "content-type", "authorization", "host", "content-length",
	}
	headers := map[string][]string{
		"x-codex-test":        {"one", "two"},
		"connection":          {"keep-alive, X-Drop"},
		"keep-alive":          {"timeout=5"},
		"proxy-connection":    {"keep-alive"},
		"proxy-authorization": {"Basic fake"},
		"te":                  {"trailers"},
		"trailer":             {"X-Trailer"},
		"transfer-encoding":   {"chunked"},
		"upgrade":             {"websocket"},
		"x-forwarded-for":     {"203.0.113.9"},
		"x-forwarded-host":    {"proxy.example"},
		"x-forwarded-proto":   {"https"},
		"forwarded":           {"for=203.0.113.9"},
		"x-real-ip":           {"203.0.113.9"},
		"via":                 {"1.1 proxy"},
		"cf-ray":              {"fake-ray"},
		"cf-connecting-ip":    {"203.0.113.9"},
		"cookie":              {"session=fake"},
		"x-api-key":           {"client-fake-key"},
		"x-moxia-internal":    {"secret"},
		"x-octopus-plan":      {"legacy"},
		"originator":          {"mw26_wire"},
		"user-agent":          {"mw26_wire/0.180.0"},
		"accept-encoding":     {"zstd,gzip"},
		"content-type":        {"application/json"},
		"authorization":       {"Bearer " + neverPassthroughClientKey},
	}
	rawBody := `{"model":"gpt-5.6-sol","stream":true,"input":[{"role":"user","content":"hi"}]}`
	rec := doRawClientRequest(t, "/v1/responses", rawBody, rawNames, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	shots := upstream.captured()
	if len(shots) != 1 {
		t.Fatalf("upstream calls=%d, want 1", len(shots))
	}
	shot := shots[0]
	wantNames := []string{"x-codex-test", "x-codex-test", "originator", "user-agent", "accept-encoding", "content-type", "authorization"}
	if got := filterWireNames(shot.rawNames); !equalStringSlices(got, wantNames) {
		t.Fatalf("filtered upstream names=%v, want %v (all=%v)", got, wantNames, shot.rawNames)
	}
	if got := shot.header.Values("x-codex-test"); !equalStringSlices(got, []string{"one", "two"}) {
		t.Fatalf("x-codex-test values=%v, want [one two]", got)
	}
	if got := shot.header.Values("authorization"); !equalStringSlices(got, []string{"Bearer " + neverPassthroughChannelKey}) {
		t.Fatalf("authorization=%v", got)
	}
	for _, dropped := range []string{"connection", "keep-alive", "proxy-connection", "proxy-authorization", "te", "trailer", "transfer-encoding", "upgrade", "x-forwarded-for", "x-forwarded-host", "x-forwarded-proto", "forwarded", "x-real-ip", "via", "cf-ray", "cf-connecting-ip", "cookie", "x-api-key", "x-moxia-internal", "x-octopus-plan"} {
		for name := range shot.header {
			if strings.EqualFold(name, dropped) {
				t.Fatalf("header %s must be stripped, got %v", dropped, shot.header.Values(name))
			}
		}
	}
}

func TestNeverResponsesPassthroughFallsBackWhenMappingOrRedactConfigured(t *testing.T) {
	t.Run("model_mapping_keeps_existing_conversion", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		setupRelayChannelGateDB(t)
		upstream := newProdWireUpstream(t, prodWireResponsesSSEReply)
		createNeverPassthroughChannel(t, upstream.baseURL(), "upstream-model", func(ch *dbmodel.Channel) {
			ch.ModelMapping = map[string]string{"client-model": "upstream-model"}
		})
		rawNames := []string{"content-type", "authorization", "originator", "user-agent", "host", "content-length"}
		headers := map[string][]string{
			"content-type":  {"application/json"},
			"authorization": {"Bearer " + neverPassthroughClientKey},
			"originator":    {"mw26_wire"},
			"user-agent":    {"mw26_wire/0.180.0"},
		}
		rawBody := `{"model":"client-model","stream":false,"input":[{"role":"user","content":"hi"}]}`
		rec := doRawClientRequest(t, "/v1/responses", rawBody, rawNames, headers)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		shots := upstream.captured()
		if len(shots) != 1 {
			t.Fatalf("upstream calls=%d, want 1", len(shots))
		}
		shot := shots[0]
		if string(shot.body) == rawBody {
			t.Fatal("mapping channel must keep existing body conversion, not raw passthrough")
		}
		var payload map[string]any
		if err := json.Unmarshal(shot.body, &payload); err != nil {
			t.Fatalf("upstream body invalid JSON: %v body=%s", err, shot.body)
		}
		if payload["model"] != "upstream-model" {
			t.Fatalf("upstream model=%v, want mapped upstream-model", payload["model"])
		}
		if payload["stream"] != true {
			t.Fatalf("existing conversion must still force upstream stream=true, got %v", payload["stream"])
		}
		if got := shot.header.Get("User-Agent"); got != dbmodel.DefaultGenericUA {
			t.Fatalf("fallback must keep existing generic UA, got %q", got)
		}
		if got := shot.header.Get("Originator"); got != "" {
			t.Fatalf("fallback must keep stripping Originator, got %q", got)
		}
	})

	t.Run("redact_keeps_existing_conversion", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		setupRelayChannelGateDB(t)
		if err := op.SettingSetString(dbmodel.SettingKeyRedactEnabled, "true"); err != nil {
			t.Fatalf("enable redaction: %v", err)
		}
		t.Cleanup(func() { _ = op.SettingSetString(dbmodel.SettingKeyRedactEnabled, "false") })
		upstream := newProdWireUpstream(t, prodWireResponsesSSEReply)
		createNeverPassthroughChannel(t, upstream.baseURL(), "gpt-5.6-sol", func(ch *dbmodel.Channel) {
			ch.RedactEnabled = true
			ch.RedactFlags = "E"
		})
		rawNames := []string{"content-type", "authorization", "originator", "user-agent", "host", "content-length"}
		headers := map[string][]string{
			"content-type":  {"application/json"},
			"authorization": {"Bearer " + neverPassthroughClientKey},
			"originator":    {"mw26_wire"},
			"user-agent":    {"mw26_wire/0.180.0"},
		}
		rawBody := `{"model":"gpt-5.6-sol","stream":false,"input":[{"role":"user","content":"mail alice@example.com"}]}`
		rec := doRawClientRequest(t, "/v1/responses", rawBody, rawNames, headers)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		shots := upstream.captured()
		if len(shots) != 1 {
			t.Fatalf("upstream calls=%d, want 1", len(shots))
		}
		shot := shots[0]
		if strings.Contains(string(shot.body), "alice@example.com") {
			t.Fatalf("redact channel leaked original email: %s", shot.body)
		}
		if !redactTokenRe.Match(shot.body) {
			t.Fatalf("redact channel did not apply placeholder: %s", shot.body)
		}
		if got := shot.header.Get("User-Agent"); got != dbmodel.DefaultGenericUA {
			t.Fatalf("fallback must keep existing generic UA, got %q", got)
		}
	})
}

func TestNeverResponsesPassthroughNonStreamKeepsStreamFalseAndIdentityFields(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupRelayChannelGateDB(t)
	const upstreamReply = `{"id":"resp_nonstream","object":"response","created_at":123,"model":"gpt-5.6-sol","status":"completed","service_tier":"priority","system_fingerprint":"fp_up","output":[{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"OK","annotations":[]}]}],"usage":{"input_tokens":2,"input_tokens_details":{"cached_tokens":0},"output_tokens":1,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":3}}`
	upstream := newProdWireUpstream(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, upstreamReply)
	})
	createNeverPassthroughChannel(t, upstream.baseURL(), "gpt-5.6-sol", nil)
	rawNames := []string{"content-type", "authorization", "accept", "user-agent", "accept-encoding", "host", "content-length"}
	headers := map[string][]string{
		"content-type":    {"application/json"},
		"authorization":   {"Bearer " + neverPassthroughClientKey},
		"accept":          {"application/json"},
		"user-agent":      {"mw26_wire/0.180.0"},
		"accept-encoding": {"zstd,gzip"},
	}
	rawBody := "{ \"model\": \"gpt-5.6-sol\", \"stream\": false, \"input\": [{\"role\":\"user\",\"content\":\"hi\"}], \"parallel_tool_calls\": true }"
	rec := doRawClientRequest(t, "/v1/responses", rawBody, rawNames, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	shots := upstream.captured()
	if len(shots) != 1 {
		t.Fatalf("upstream calls=%d, want 1", len(shots))
	}
	if string(shots[0].body) != rawBody {
		t.Fatalf("non-stream raw body changed:\n got=%q\nwant=%q", string(shots[0].body), rawBody)
	}
	var downstream map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &downstream); err != nil {
		t.Fatalf("downstream invalid JSON: %v body=%s", err, rec.Body.String())
	}
	if downstream["service_tier"] != "priority" || downstream["system_fingerprint"] != "fp_up" {
		t.Fatalf("downstream identity projection removed fields: %s", rec.Body.String())
	}
	if downstream["model"] != "gpt-5.6-sol" {
		t.Fatalf("downstream model=%v", downstream["model"])
	}
}

func TestNeverResponsesPassthroughNativeSSEPreservesIdentityFields(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupRelayChannelGateDB(t)
	upstreamBody := sseDataLines(
		`{"type":"response.created","sequence_number":0,"response":{"id":"resp_sse","object":"response","created_at":123,"model":"gpt-5.6-sol","status":"in_progress","output":[],"service_tier":"priority","system_fingerprint":"fp_up"}}`,
		`{"type":"response.output_text.delta","sequence_number":1,"item_id":"msg_sse","output_index":0,"content_index":0,"delta":"Hi"}`,
		`{"type":"response.completed","sequence_number":2,"response":{"id":"resp_sse","object":"response","created_at":123,"model":"gpt-5.6-sol","status":"completed","output":[{"id":"msg_sse","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Hi","annotations":[]}]}],"usage":{"input_tokens":2,"input_tokens_details":{"cached_tokens":0},"output_tokens":1,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":3},"service_tier":"priority","system_fingerprint":"fp_up"}}`,
	)
	upstream := newProdWireUpstream(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, upstreamBody)
	})
	createNeverPassthroughChannel(t, upstream.baseURL(), "gpt-5.6-sol", nil)
	rawNames := []string{"content-type", "authorization", "accept", "user-agent", "accept-encoding", "host", "content-length"}
	headers := map[string][]string{
		"content-type":    {"application/json"},
		"authorization":   {"Bearer " + neverPassthroughClientKey},
		"accept":          {"text/event-stream"},
		"user-agent":      {"mw26_wire/0.180.0"},
		"accept-encoding": {"zstd,gzip"},
	}
	rawBody := `{"model":"gpt-5.6-sol","stream":true,"input":[{"role":"user","content":"hi"}]}`
	rec := doRawClientRequest(t, "/v1/responses", rawBody, rawNames, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, `"service_tier"`) == false || !strings.Contains(body, `"service_tier":"priority"`) {
		t.Fatalf("native SSE projection removed service_tier: %s", body)
	}
	if !strings.Contains(body, `"system_fingerprint":"fp_up"`) {
		t.Fatalf("native SSE projection removed system_fingerprint: %s", body)
	}
	if body != upstreamBody {
		t.Fatalf("native SSE body changed:\n got=%q\nwant=%q", body, upstreamBody)
	}
}

func TestNeverResponsesCompactPassthroughPreservesRawRequestAndResponse(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupRelayChannelGateDB(t)
	const upstreamReply = `{"id":"resp_compact_raw","object":"response","created_at":123,"model":"gpt-5.6-sol","status":"completed","service_tier":"priority","system_fingerprint":"fp_up","output":[],"usage":{"input_tokens":5,"output_tokens":1,"total_tokens":6}}`
	upstream := newProdWireUpstream(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, upstreamReply)
	})
	createNeverPassthroughChannel(t, upstream.baseURL(), "gpt-5.6-sol", nil)
	rawNames := []string{"x-codex-beta-features", "content-type", "authorization", "originator", "user-agent", "accept-encoding", "host", "content-length"}
	headers := map[string][]string{
		"x-codex-beta-features": {"remote_compaction_v2"},
		"content-type":          {"application/json"},
		"authorization":         {"Bearer " + neverPassthroughClientKey},
		"originator":            {"mw26_wire"},
		"user-agent":            {"mw26_wire/0.180.0"},
		"accept-encoding":       {"zstd,gzip"},
	}
	rawBody := "{ \"model\": \"gpt-5.6-sol\", \"input\": [ {\"role\":\"developer\",\"content\":\"keep me inline\"}, {\"role\":\"user\",\"content\":\"compact this\"} ], \"previous_response_id\": \"resp_prev_fake\" }"
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses/compact", strings.NewReader(rawBody))
	for name, values := range headers {
		for _, value := range values {
			req.Header.Add(name, value)
		}
	}
	req = req.WithContext(requestctx.WithRawHeaderNames(req.Context(), rawNames))
	c.Request = req
	c.Set("api_key_id", 0)
	c.Set("user_id", 0)
	c.Set("request_ip", "127.0.0.1")
	RawProtocolHandler(RawProtocolOptions{Endpoint: "/responses/compact", Name: "responses_compact", NonBilling: true}, c)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	shots := upstream.captured()
	if len(shots) != 1 {
		t.Fatalf("upstream calls=%d, want 1", len(shots))
	}
	shot := shots[0]
	if string(shot.body) != rawBody {
		t.Fatalf("compact raw body changed:\n got=%q\nwant=%q", string(shot.body), rawBody)
	}
	wantNames := []string{"x-codex-beta-features", "content-type", "authorization", "originator", "user-agent", "accept-encoding"}
	if got := filterWireNames(shot.rawNames); !equalStringSlices(got, wantNames) {
		t.Fatalf("compact header names/order/case=%v, want %v", got, wantNames)
	}
	if !equalStringSlices(shot.rawNames, rawNames) {
		t.Fatalf("compact header names/order/case drifted including host/content-length:\n got=%v\nwant=%v", shot.rawNames, rawNames)
	}
	if rec.Body.String() != upstreamReply {
		t.Fatalf("compact raw response changed:\n got=%q\nwant=%q", rec.Body.String(), upstreamReply)
	}
}
