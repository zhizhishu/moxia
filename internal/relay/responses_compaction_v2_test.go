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

func TestCodexAutoConversionPreservesV2CompactionTrigger(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupRelayChannelGateDB(t)
	upstream := newProdWireUpstream(t, prodWireResponsesSSEReply)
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
	upstream := newProdWireUpstream(t, prodWireResponsesSSEReply)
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
