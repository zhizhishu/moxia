package relay

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func readCompactV2FixtureBody(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("testdata/compact_v2_conn2_body.json")
	if err != nil {
		t.Fatalf("read compact_v2 fixture: %v", err)
	}
	sum := sha256.Sum256(raw)
	const want = "7f11d0e7c5adfcf897cd2478af8d3206d686d8da7969314acc9925e7a823c9c7"
	if got := hex.EncodeToString(sum[:]); got != want {
		t.Fatalf("compact_v2 fixture body sha256=%s, want %s", got, want)
	}
	return string(raw)
}

func decodeUpstreamInputItems(t *testing.T, body []byte) []map[string]any {
	t.Helper()
	var payload struct {
		Input []map[string]any `json:"input"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode upstream body: %v body=%s", err, body)
	}
	return payload.Input
}

const compactTestItem = `{"id":"cmp_47","type":"compaction","encrypted_content":"fixture-47","extension":74}`

func compactTestStream(output string, events ...string) string {
	start := `{"type":"response.created","response":{"id":"resp_47","object":"response","created_at":1,"status":"in_progress","output":[]}}`
	end := `{"type":"response.completed","response":{"id":"resp_47","object":"response","created_at":1,"status":"completed","output":[` + output + `],"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}}`
	return sseDataLines(append(append([]string{start}, events...), end, "[DONE]")...)
}

func compactTestReply(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = io.WriteString(w, compactTestStream(compactTestItem))
}

func TestCompactionV2MustNotRetryWithoutPreviousContext(t *testing.T) {
	previous := "resp_parent"
	req := &model.InternalLLMRequest{
		Model:              "gpt-5.5",
		RawAPIFormat:       model.APIFormatOpenAIResponse,
		PreviousResponseID: &previous,
		Messages:           []model.Message{{Role: "user"}},
	}
	ra := &relayAttempt{
		relayRequest: &relayRequest{inboundType: inbound.InboundTypeOpenAIResponse, internalRequest: req},
		channel:      &dbmodel.Channel{Type: outbound.OutboundTypeOpenAIResponse},
	}
	err := newUpstreamError(400, []byte(`{"error":{"code":"previous_response_not_found","message":"previous response not found"}}`))
	if !ra.shouldRecoverOpenAIResponsesPreviousResponseNotFound(400, err) || !ra.shouldRecoverSynthesizedCodexResponsesCursor(400, err) {
		t.Fatal("fixture must exercise both recovery paths on ordinary turns")
	}
	req.ResponsesCompactionTrigger = true
	if ra.shouldRecoverOpenAIResponsesPreviousResponseNotFound(400, err) || ra.shouldRecoverSynthesizedCodexResponsesCursor(400, err) {
		t.Fatal("compaction must not silently drop previous_response_id")
	}
}

func TestCompactionV2CompletedRequiresOneUsableDone(t *testing.T) {
	const done = `{"type":"response.output_item.done","output_index":0,"item":` + compactTestItem + `}`
	const added = `{"type":"response.output_item.added","output_index":0,"item":{"id":"cmp_47","type":"compaction","encrypted_content":""}}`
	const metadata = `{"type":"response.metadata","response":{"id":"resp_47"}}`
	const anonymous = `{"type":"response.output_item.done","sequence_number":17,"item":{"type":"compaction","encrypted_content":"fixture-47","extension":74}}`
	unidentified := strings.Replace(anonymous, `"sequence_number":17,`, "", 1)
	zero := strings.Replace(anonymous, ":17,", ":0,", 1)
	indexed := strings.Replace(anonymous, `"item":`, `"output_index":0,"item":`, 1)
	for _, tc := range []struct {
		name, wire, terminal string
	}{
		{"native", compactTestStream(compactTestItem, added, done), "response.completed"},
		{"repeatedDone", compactTestStream(compactTestItem, done, done), "response.completed"},
		{"rebuilt", compactTestStream(compactTestItem, metadata, done), "response.completed"},
		{"terminal", compactTestStream(compactTestItem), "response.completed"},
		{"terminalAfterAdded", compactTestStream(compactTestItem, added), "response.completed"},
		{"doneOnly", compactTestStream("", done), "response.completed"},
		{"empty", compactTestStream(""), "response.failed"},
		{"addedOnly", compactTestStream("", added), "response.failed"},
		{"missingState", compactTestStream(`{"type":"compaction"}`), "response.failed"},
		{"multiple", compactTestStream(compactTestItem + "," + strings.ReplaceAll(compactTestItem, "47", "48")), "response.failed"},
		{"truncated", sseDataLines(done, "[DONE]"), "response.failed"},
		{"wrongProtocolStop", sseDataLines(done, `{"type":"message_stop"}`, "[DONE]"), "response.failed"},
		{"cancelled", strings.Replace(compactTestStream("", done), `"status":"completed"`, `"status":"cancelled"`, 1), "response.failed"},
		{"incomplete", strings.Replace(compactTestStream("", done), `"status":"completed"`, `"status":"incomplete"`, 1), "response.failed"},
		{"conflictingSnapshot", compactTestStream(strings.Replace(compactTestItem, "fixture-47", "other", 1), done), "response.failed"},
		{"emptySnapshotState", compactTestStream(strings.Replace(compactTestItem, "fixture-47", "", 1), done), "response.failed"},
		{"incompleteEvent", sseDataLines(done, `{"type":"response.incomplete","response":{"status":"incomplete"}}`, "[DONE]"), "response.incomplete"},
		{"changedStateReplay", compactTestStream("", done, strings.Replace(done, "fixture-47", "different", 1)), "response.failed"},
		{"noIdentityReplay", compactTestStream("", unidentified, unidentified), "response.failed"},
		{"sameSequenceReplay", compactTestStream("", anonymous, anonymous), "response.completed"},
		{"zeroSequenceReplay", compactTestStream("", zero, zero), "response.completed"},
		{"missingThenZero", compactTestStream("", unidentified, zero), "response.failed"},
		{"differentIndex", compactTestStream("", indexed, strings.Replace(indexed, `"output_index":0`, `"output_index":1`, 1)), "response.failed"},
		{"distinctSequences", compactTestStream("", anonymous, strings.Replace(anonymous, ":17,", ":18,", 1)), "response.failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			setupRelayChannelGateDB(t)
			key, user := seedRelayTestPrincipal(t)
			up := newProdWireUpstream(t, func(w http.ResponseWriter) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, tc.wire)
			})
			createNeverPassthroughChannel(t, up.baseURL(), "compact-fixture", nil)
			body := strings.Replace(mixedCompactionTriggerBody("compact-fixture"), `"stream":false`, `"stream":true`, 1)
			rec := wave3P2Post(t, inbound.InboundTypeOpenAIResponse, "/v1/responses", body, nil, key.ID, user.ID)
			var items int
			var terminal string
			for _, event := range parseNativeSSE(t, rec.Body.String()) {
				if event.data == "[DONE]" {
					continue
				}
				data := decodeNativeEvent(t, event.data)
				switch data["type"] {
				case "response.output_item.done":
					item, _ := data["item"].(map[string]any)
					if terminal != "" || item["type"] != "compaction" || item["encrypted_content"] != "fixture-47" || item["extension"] != float64(74) {
						t.Fatalf("invalid or late item: %v", item)
					}
					items++
				case "response.completed", "response.failed", "response.incomplete":
					if terminal != "" {
						t.Fatalf("duplicate terminal after %s: %v", terminal, data["type"])
					}
					terminal = data["type"].(string)
				}
			}
			if len(up.captured()) != 1 || terminal != tc.terminal || (terminal == "response.completed" && items != 1) {
				t.Fatalf("calls=%d done=%d terminal=%s want=%s: %s", len(up.captured()), items, terminal, tc.terminal, rec.Body.String())
			}
		})
	}
}

func TestCodexAutoConversionPreservesV2CompactionTrigger(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupRelayChannelGateDB(t)
	upstream := newProdWireUpstream(t, compactTestReply)
	createNeverPassthroughChannel(t, upstream.baseURL(), "gpt-6.2-sol", func(ch *dbmodel.Channel) {
		ch.Cloak = dbmodel.ChannelCloak{Mode: "auto"}
	})
	body := readCompactV2FixtureBody(t)
	rawNames := []string{"x-codex-beta-features", "content-type", "authorization", "accept", "user-agent"}
	headers := map[string][]string{
		"x-codex-beta-features": {"remote_compaction_v2"},
		"content-type":          {"application/json"},
		"authorization":         {"Bearer " + neverPassthroughClientKey},
		"accept":                {"text/event-stream"},
		"user-agent":            {"mw26_wire/0.180.0"},
	}
	rec := doRawClientRequest(t, "/v1/responses", body, rawNames, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	shots := upstream.captured()
	if len(shots) != 1 {
		t.Fatalf("upstream calls=%d, want 1", len(shots))
	}
	if got := shots[0].header.Get("X-Codex-Beta-Features"); got != "remote_compaction_v2" {
		t.Fatalf("upstream x-codex-beta-features=%q, want remote_compaction_v2", got)
	}
	items := decodeUpstreamInputItems(t, shots[0].body)
	if len(items) == 0 {
		t.Fatalf("upstream input empty: %s", shots[0].body)
	}
	if got := strings.TrimSpace(strings.ToLower(stringAny(items[len(items)-1]["type"]))); got != "compaction_trigger" {
		t.Fatalf("last upstream input item type=%q, want compaction_trigger (items=%d)", got, len(items))
	}
}

func stringAny(value any) string {
	text, _ := value.(string)
	return text
}

func TestCodexAutoConversionPreservesCompactionTriggerOnlyInput(t *testing.T) {
	if !responsesInputRawLooksCodexShaped(json.RawMessage(`[{"type":"compaction_trigger"}]`)) {
		t.Fatal("compaction_trigger-only input must be recognized as codex-shaped")
	}
	if !responsesInputRawLooksCodexShaped(json.RawMessage(`[{"type":"compaction","encrypted_content":"opaque"}]`)) {
		t.Fatal("compaction-only input must be recognized as codex-shaped")
	}
	gin.SetMode(gin.TestMode)
	setupRelayChannelGateDB(t)
	upstream := newProdWireUpstream(t, compactTestReply)
	createNeverPassthroughChannel(t, upstream.baseURL(), "gpt-6.2-sol", func(ch *dbmodel.Channel) {
		ch.Cloak = dbmodel.ChannelCloak{Mode: "auto"}
	})
	rawBody := `{"model":"gpt-6.2-sol","stream":true,"input":[{"type":"message","role":"user","content":"compact this"},{"type":"compaction_trigger"}]}`
	rawNames := []string{"content-type", "authorization", "accept", "user-agent"}
	headers := map[string][]string{
		"content-type":  {"application/json"},
		"authorization": {"Bearer " + neverPassthroughClientKey},
		"accept":        {"text/event-stream"},
		"user-agent":    {"mw26_wire/0.180.0"},
	}
	rec := doRawClientRequest(t, "/v1/responses", rawBody, rawNames, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	shots := upstream.captured()
	if len(shots) != 1 {
		t.Fatalf("upstream calls=%d, want 1", len(shots))
	}
	items := decodeUpstreamInputItems(t, shots[0].body)
	if len(items) != 2 || stringAny(items[len(items)-1]["type"]) != "compaction_trigger" {
		t.Fatalf("compaction_trigger input was not preserved: %s", shots[0].body)
	}
}

func TestCodexAutoConversionPreservesCompactionOutputItemNonStream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupRelayChannelGateDB(t)
	const upstreamReply = `{"id":"resp_compact_auto","object":"response","created_at":123,"model":"gpt-6.2-sol","status":"completed","output":[{"id":"cmp_auto","type":"compaction","encrypted_content":"gAAAAopaque_compaction_auto"}],"usage":{"input_tokens":5,"output_tokens":1,"total_tokens":6}}`
	upstream := newProdWireUpstream(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, upstreamReply)
	})
	createNeverPassthroughChannel(t, upstream.baseURL(), "gpt-6.2-sol", func(ch *dbmodel.Channel) {
		ch.Cloak = dbmodel.ChannelCloak{Mode: "auto"}
	})
	rawBody := `{"model":"gpt-6.2-sol","stream":false,"input":[{"type":"message","role":"user","content":"compact this"},{"type":"compaction_trigger"}]}`
	rawNames := []string{"content-type", "authorization", "accept", "user-agent"}
	headers := map[string][]string{
		"content-type":  {"application/json"},
		"authorization": {"Bearer " + neverPassthroughClientKey},
		"accept":        {"application/json"},
		"user-agent":    {"mw26_wire/0.180.0"},
	}
	rec := doRawClientRequest(t, "/v1/responses", rawBody, rawNames, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var downstream struct {
		Output []map[string]any `json:"output"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &downstream); err != nil {
		t.Fatalf("downstream invalid JSON: %v body=%s", err, rec.Body.String())
	}
	if len(downstream.Output) != 1 {
		t.Fatalf("downstream output=%#v, want one compaction item (body=%s)", downstream.Output, rec.Body.String())
	}
	if stringAny(downstream.Output[0]["type"]) != "compaction" || stringAny(downstream.Output[0]["encrypted_content"]) != "gAAAAopaque_compaction_auto" {
		t.Fatalf("downstream compaction item changed: %s", rec.Body.String())
	}
}

func TestCodexAutoConversionPreservesCompactionOutputItemStreamFallback(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupRelayChannelGateDB(t)
	upstreamBody := strings.Join([]string{
		`data: {"type":"response.created","response":{"id":"resp_compact_stream_auto","object":"response","created_at":123,"model":"gpt-6.2-sol","status":"in_progress","output":[]}}`,
		`data: {"type":"response.metadata","response":{"id":"resp_compact_stream_auto"}}`,
		`data: {"type":"response.output_item.done","output_index":0,"item":{"id":"cmp_stream_auto","type":"compaction","encrypted_content":"gAAAAopaque_compaction_stream"}}`,
		`data: {"type":"response.completed","response":{"id":"resp_compact_stream_auto","object":"response","created_at":123,"model":"gpt-6.2-sol","status":"completed","output":[{"id":"cmp_stream_auto","type":"compaction","encrypted_content":"gAAAAopaque_compaction_stream"}],"usage":{"input_tokens":5,"output_tokens":1,"total_tokens":6}}}`,
		"",
	}, "\n\n")
	upstream := newProdWireUpstream(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, upstreamBody)
	})
	createNeverPassthroughChannel(t, upstream.baseURL(), "gpt-6.2-sol", func(ch *dbmodel.Channel) {
		ch.Cloak = dbmodel.ChannelCloak{Mode: "auto"}
	})
	rawBody := `{"model":"gpt-6.2-sol","stream":true,"input":[{"type":"message","role":"user","content":"compact this"},{"type":"compaction_trigger"}]}`
	rawNames := []string{"content-type", "authorization", "accept", "user-agent"}
	headers := map[string][]string{
		"content-type":  {"application/json"},
		"authorization": {"Bearer " + neverPassthroughClientKey},
		"accept":        {"text/event-stream"},
		"user-agent":    {"mw26_wire/0.180.0"},
	}
	rec := doRawClientRequest(t, "/v1/responses", rawBody, rawNames, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Count(body, `"type":"compaction"`) < 2 {
		t.Fatalf("downstream rebuilt stream lost compaction item: %s", body)
	}
	if !strings.Contains(body, `"encrypted_content":"gAAAAopaque_compaction_stream"`) {
		t.Fatalf("downstream rebuilt stream lost compaction encrypted_content: %s", body)
	}
}

func compactionRouteResponsesReply(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"id":"resp_compaction_route","object":"response","created_at":1,"model":"gpt-6.2-sol","status":"completed","output":[{"id":"msg_compaction_route","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"OK"}]}],"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}`)
}

func mixedCompactionTriggerBody(modelName string) string {
	return `{"model":"` + modelName + `","stream":false,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"compact this"}]},{"type":"compaction_trigger"}]}`
}

func TestMixedCompactionTriggerSerialRejectsChatOnlyWithZeroDispatch(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	key, user := seedRelayTestPrincipal(t)
	const modelName = "mixed-trigger-chat-only-model"
	chatUpstream := newProdWireUpstream(t, prodWireChatReply)
	createPathTestChannel(t, ctx, "mixed-trigger-chat-only", outbound.OutboundTypeOpenAIChat, chatUpstream.baseURL(), modelName, func(ch *dbmodel.Channel) {
		ch.Cloak = dbmodel.ChannelCloak{Mode: "never"}
	})

	rec := wave3P2Post(t, inbound.InboundTypeOpenAIResponse, "/v1/responses",
		mixedCompactionTriggerBody(modelName), nil, key.ID, user.ID)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s, want 400", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "compaction_trigger") {
		t.Fatalf("unsupported candidate must explain compaction_trigger unsupported: %s", rec.Body.String())
	}
	if got := len(chatUpstream.captured()); got != 0 {
		t.Fatalf("chat upstream dispatched %d times, want 0", got)
	}
}

func TestMixedCompactionTriggerSerialSkipsPreferredChatCandidate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	key, user := seedRelayTestPrincipal(t)
	const modelName = "mixed-trigger-serial-model"
	chatUpstream := newProdWireUpstream(t, prodWireChatReply)
	responsesUpstream := newProdWireUpstream(t, compactionRouteResponsesReply)
	createPathTestChannel(t, ctx, "mixed-trigger-serial-chat", outbound.OutboundTypeOpenAIChat, chatUpstream.baseURL(), modelName, func(ch *dbmodel.Channel) {
		ch.Priority = 1
		ch.Cloak = dbmodel.ChannelCloak{Mode: "never"}
	})
	createPathTestChannel(t, ctx, "mixed-trigger-serial-responses", outbound.OutboundTypeOpenAIResponse, responsesUpstream.baseURL(), modelName, func(ch *dbmodel.Channel) {
		ch.Priority = 2
		ch.Cloak = dbmodel.ChannelCloak{Mode: "never"}
	})

	rec := wave3P2Post(t, inbound.InboundTypeOpenAIResponse, "/v1/responses",
		mixedCompactionTriggerBody(modelName), nil, key.ID, user.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s, want 200", rec.Code, rec.Body.String())
	}
	if got := len(chatUpstream.captured()); got != 0 {
		t.Fatalf("preferred chat channel dispatched %d times, want 0", got)
	}
	shots := responsesUpstream.captured()
	if len(shots) != 1 {
		t.Fatalf("responses upstream dispatched %d times, want 1", len(shots))
	}
	items := decodeUpstreamInputItems(t, shots[0].body)
	if len(items) != 2 || items[0]["type"] != "message" || items[1]["type"] != "compaction_trigger" {
		t.Fatal("lost history or trigger")
	}
}

func TestMixedCompactionTriggerRaceExcludesChatPeer(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	key, user := seedRelayTestPrincipal(t)
	const modelName = "mixed-trigger-race-model"
	responsesUpstream := newProdWireUpstream(t, compactionRouteResponsesReply)
	chatUpstream := newProdWireUpstream(t, prodWireChatReply)
	// Responses is created first so it is the current candidate and the Chat peer
	// sits next in the same tier; without the race gate the peer joins the wave.
	createPathTestChannel(t, ctx, "mixed-trigger-race-responses", outbound.OutboundTypeOpenAIResponse, responsesUpstream.baseURL(), modelName, func(ch *dbmodel.Channel) {
		ch.RaceMode = true
		ch.Cloak = dbmodel.ChannelCloak{Mode: "never"}
	})
	createPathTestChannel(t, ctx, "mixed-trigger-race-chat", outbound.OutboundTypeOpenAIChat, chatUpstream.baseURL(), modelName, func(ch *dbmodel.Channel) {
		ch.RaceMode = true
		ch.Cloak = dbmodel.ChannelCloak{Mode: "never"}
	})

	rec := wave3P2Post(t, inbound.InboundTypeOpenAIResponse, "/v1/responses",
		mixedCompactionTriggerBody(modelName), nil, key.ID, user.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s, want 200", rec.Code, rec.Body.String())
	}
	if got := len(chatUpstream.captured()); got != 0 {
		t.Fatalf("chat race peer dispatched %d times, want 0", got)
	}
	if got := len(responsesUpstream.captured()); got != 1 {
		t.Fatalf("responses race candidate dispatched %d times, want 1", got)
	}
}

func TestMixedCompactionTriggerNeverFallsBackToChat(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	key, user := seedRelayTestPrincipal(t)
	const requestModel = "mixed-trigger-fallback-model"
	const upstreamModel = "mixed-trigger-fallback-upstream-model"
	upstream := newProdWireUpstream(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"responses endpoint is not supported by this compatible upstream","code":"invalid_request_error"}}`)
	})
	createPathTestChannel(t, ctx, "mixed-trigger-fallback", outbound.OutboundTypeOpenAIResponse, upstream.baseURL(), upstreamModel, func(ch *dbmodel.Channel) {
		ch.Cloak = dbmodel.ChannelCloak{Mode: "never"}
		// A model mapping disables never-mode raw passthrough so only the
		// compaction-trigger guard can block the Responses -> Chat downgrade.
		ch.ModelMapping = map[string]string{requestModel: upstreamModel}
	})

	rec := wave3P2Post(t, inbound.InboundTypeOpenAIResponse, "/v1/responses",
		mixedCompactionTriggerBody(requestModel), nil, key.ID, user.ID)
	if rec.Code == http.StatusOK {
		t.Fatalf("mixed trigger fallback unexpectedly succeeded: %s", rec.Body.String())
	}
	shots := upstream.captured()
	if len(shots) != 1 || shots[0].requestURI != "/v1/responses" {
		t.Fatalf("upstream calls=%+v, want only /v1/responses", shots)
	}
}

func TestResponsesCompactionTriggerFalsePositivesStayOnChatRouting(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	key, user := seedRelayTestPrincipal(t)
	const betaModel = "mixed-trigger-beta-header-model"
	const namedModel = "gpt-compaction_trigger-model"
	chatUpstream := newProdWireUpstream(t, prodWireChatReply)
	createPathTestChannel(t, ctx, "mixed-trigger-beta-header", outbound.OutboundTypeOpenAIChat, chatUpstream.baseURL(), betaModel, func(ch *dbmodel.Channel) {
		ch.Cloak = dbmodel.ChannelCloak{Mode: "never"}
	})
	createPathTestChannel(t, ctx, "mixed-trigger-model-name", outbound.OutboundTypeOpenAIChat, chatUpstream.baseURL(), namedModel, func(ch *dbmodel.Channel) {
		ch.Cloak = dbmodel.ChannelCloak{Mode: "never"}
	})

	cases := []struct {
		name    string
		body    string
		headers map[string]string
	}{
		{
			name:    "beta header with ordinary history",
			body:    `{"model":"` + betaModel + `","stream":false,"input":[{"type":"message","role":"user","content":"hello"}]}`,
			headers: map[string]string{"X-Codex-Beta-Features": "remote_compaction_v2"},
		},
		{
			name: "model name contains compaction_trigger",
			body: `{"model":"` + namedModel + `","stream":false,"input":[{"type":"message","role":"user","content":"hello"}]}`,
		},
		{
			name: "text input equals compaction_trigger",
			body: `{"model":"` + betaModel + `","stream":false,"input":"compaction_trigger"}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := wave3P2Post(t, inbound.InboundTypeOpenAIResponse, "/v1/responses", tc.body, tc.headers, key.ID, user.ID)
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s, want 200", rec.Code, rec.Body.String())
			}
		})
	}
	shots := chatUpstream.captured()
	if len(shots) != len(cases) {
		t.Fatalf("chat upstream dispatched %d times, want %d", len(shots), len(cases))
	}
	for i, shot := range shots {
		if shot.requestURI != "/v1/chat/completions" {
			t.Fatalf("shot[%d] path=%q, want /v1/chat/completions", i, shot.requestURI)
		}
	}
}
