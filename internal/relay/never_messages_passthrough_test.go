package relay

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

// The client produces its own summary turn, then carries that reply into the
// next tool exchange. The gateway must not generate another summary request.
func TestClaudeCodeClientRequestedSummaryThenToolContinuationContract(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		claudeSummaryReplyText             = "Summary: alpha and beta were reviewed."
		claudeSummaryContinuationReplyText = "Continuation received."

		claudeSummaryRequestHead = `{"model":"claude-opus-5-5","max_tokens":1024,"stream":true,` +
			`"system":[` +
			`{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.358.f49; cc_entrypoint=sdk-cli;"},` +
			`{"type":"text","text":"You are a Claude agent, built on Anthropic's Claude Agent SDK."},` +
			`{"type":"text","text":"You are Claude Code, Anthropic's official CLI for Claude."}` +
			`],` +
			`"thinking":{"type":"adaptive","display":"omitted"},` +
			`"context_management":{"edits":[{"type":"clear_thinking_20251015","keep":"all"}]},` +
			`"output_config":{"effort":"high"},` +
			`"tools":[` +
			`{"name":"Read","description":"Read a file from the filesystem.","input_schema":{"type":"object","properties":{"file_path":{"type":"string"}},"required":["file_path"]},"defer_loading":true},` +
			`{"name":"Bash","description":"Run a shell command.","input_schema":{"type":"object","properties":{"command":{"type":"string"}},"required":["command"]}}` +
			`],`

		claudeSummaryTurnOneBody = claudeSummaryRequestHead +
			`"messages":[{"role":"user","content":[{"type":"text","text":"Summarize the following notes in two sentences: alpha and beta."}]}]}`

		claudeSummaryTurnTwoTailTemplate = `"messages":[` +
			`{"role":"user","content":[{"type":"text","text":__SUMMARY_JSON__}]},` +
			`{"role":"assistant","content":[` +
			`{"type":"text","text":"I will read notes.txt."},` +
			`{"type":"tool_use","id":"toolu_read_notes","name":"Read","input":{"file_path":"notes.txt"}}` +
			`]},` +
			`{"role":"user","content":[` +
			`{"type":"tool_result","tool_use_id":"toolu_read_notes","content":[{"type":"text","text":"alpha and beta"}]}` +
			`]}]}`
	)
	for _, mode := range []string{"never", "auto"} {
		t.Run(mode, func(t *testing.T) {
			setupRelayChannelGateDB(t)
			key, user := seedRelayTestPrincipal(t)
			var calls atomic.Int32
			up := newProdWireUpstream(t, func(w http.ResponseWriter) {
				text := claudeSummaryReplyText
				if calls.Add(1) > 1 {
					text = claudeSummaryContinuationReplyText
				}
				events := append([]string{anthropicSSEMessageStart()}, anthropicSSEText(text)...)
				writeAnthropicSSE(w, append(events, anthropicSSEMessageDelta(`{"stop_reason":"end_turn"}`), anthropicSSEMessageStop())...)
			})
			createMessagesD4Channel(t, up.baseURL(), "claude-opus-5-5", func(ch *dbmodel.Channel) {
				ch.Cloak = dbmodel.ChannelCloak{Mode: mode}
			})
			headers := map[string]string{"Anthropic-Version": "2023-06-01", "User-Agent": "claude-cli/2.1.358 (external, sdk-cli)"}
			body := claudeSummaryTurnOneBody
			for turn, expected := range []string{claudeSummaryReplyText, claudeSummaryContinuationReplyText} {
				rec := doMessagesD4RequestAs(t, body, headers, key.ID, user.ID)
				events := parseAnthropicClientSSE(t, rec.Body.String())
				var answer strings.Builder
				for _, block := range events["content_block_delta"] {
					delta, _ := block["delta"].(map[string]any)
					text, _ := delta["text"].(string)
					answer.WriteString(text)
				}
				shots := up.captured()
				if rec.Code != http.StatusOK || len(shots) != turn+1 || answer.String() != expected || len(events["message_stop"]) != 1 {
					t.Fatalf("turn %d: status=%d calls=%d answer=%q", turn, rec.Code, len(shots), answer.String())
				}
				shot := shots[turn]
				wantURI := "/v1/messages"
				if mode == "auto" {
					wantURI += "?beta=true"
				}
				if shot.method != http.MethodPost || shot.requestURI != wantURI || mode == "never" && string(shot.body) != body {
					t.Fatalf("turn %d: unexpected upstream request %s %s", turn, shot.method, shot.requestURI)
				}
				var want, got map[string]any
				if json.Unmarshal([]byte(body), &want) != nil || json.Unmarshal(shot.body, &got) != nil {
					t.Fatal("invalid Messages JSON")
				}
				for _, field := range []string{"model", "stream", "context_management", "thinking", "tools", "messages"} {
					if !reflect.DeepEqual(want[field], got[field]) {
						t.Fatalf("turn %d: %s changed: %v", turn, field, got[field])
					}
				}
				summary, _ := json.Marshal(answer.String())
				body = claudeSummaryRequestHead + strings.Replace(claudeSummaryTurnTwoTailTemplate, "__SUMMARY_JSON__", string(summary), 1)
			}
		})
	}
}

func TestNeverMessagesPassthroughKeepsRawBodyByteExact(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupRelayChannelGateDB(t)
	upstream := newMessagesCaptureUpstream(t, messagesAnthropicJSONReply)
	createMessagesD4Channel(t, upstream.baseURL(), "claude-opus-5-5", nil)

	rawBody := "{\n  \"messages\": [{\"role\":\"user\",\"content\":\"hi\"}],\n  \"model\": \"claude-opus-5-5\",\n  \"max_tokens\": 16,\n  \"safeguards\": {\"b\": 1, \"a\": 2}\n}"
	rec := doMessagesD4Request(t, rawBody, map[string]string{
		"Anthropic-Version": "2023-06-01",
		"X-Api-Key":         "sk-messages-d4-client-secret",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	shots := upstream.captured()
	if len(shots) != 1 {
		t.Fatalf("upstream calls=%d", len(shots))
	}
	if string(shots[0].body) != rawBody {
		t.Fatalf("raw messages body changed:\n got=%q\nwant=%q", string(shots[0].body), rawBody)
	}
	for name, values := range shots[0].header {
		for _, v := range values {
			if strings.Contains(v, "sk-messages-d4-client-secret") {
				t.Fatalf("client credential leaked upstream in header %s", name)
			}
		}
	}
}

func TestNeverMessagesPassthroughPreservesClientProtocolHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupRelayChannelGateDB(t)
	up := newMessagesCaptureUpstream(t, messagesAnthropicJSONReply)
	createMessagesD4Channel(t, up.baseURL(), "claude-opus-5.5", nil)
	const body = `{"model":"claude-opus-5.5","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`
	headers := map[string]string{
		"User-Agent":                  "claude-cli/2.1.358 (external, sdk-cli)",
		"Anthropic-Beta":              "claude-code-20250219,interleaved-thinking-2025-05-14,effort-2025-11-24",
		"X-Stainless-Lang":            "js",
		"X-Stainless-Arch":            "x64",
		"X-Stainless-OS":              "Linux",
		"X-Stainless-Package-Version": "0.128.0",
		"X-Stainless-Retry-Count":     "0",
		"X-Stainless-Runtime":         "node",
		"X-Stainless-Runtime-Version": "v26.12.1",
	}
	in := http.Header{}
	for k, v := range headers {
		in.Set(k, v)
	}
	for _, k := range []string{"Cookie", "X-Stainless-Secret", "Authorization", "X-Api-Key"} {
		headers[k] = "private-test-marker"
	}
	rec := doMessagesD4Request(t, body, headers)
	shots := up.captured()
	if rec.Code != http.StatusOK || len(shots) != 1 || string(shots[0].body) != body {
		t.Fatalf("native messages status=%d calls=%d", rec.Code, len(shots))
	}
	for k := range in {
		if shots[0].header.Get(k) != in.Get(k) {
			t.Fatalf("protocol header changed: %s", k)
		}
	}
	for name, values := range shots[0].header {
		if strings.Contains(strings.Join(values, ","), "private-test-marker") {
			t.Fatalf("sensitive header forwarded: %s", name)
		}
	}
}

func TestNeverMessagesPassthroughRespectsConfiguredBetaRemoval(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupRelayChannelGateDB(t)
	up := newMessagesCaptureUpstream(t, messagesAnthropicJSONReply)
	createMessagesD4Channel(t, up.baseURL(), "claude-opus-5.5", nil)
	if err := op.SettingSetString(dbmodel.SettingKeyClaudeBetaStripFlags, "drop-test"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = op.SettingSetString(dbmodel.SettingKeyClaudeBetaStripFlags, "") })
	const body = `{"model":"claude-opus-5.5","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`
	rec := doMessagesD4Request(t, body, map[string]string{"Anthropic-Beta": "one,drop-test,two"})
	shots := up.captured()
	if rec.Code != http.StatusOK || len(shots) != 1 || shots[0].header.Get("Anthropic-Beta") != "one,two" {
		t.Fatal("explicit operator beta filter was not respected")
	}
}

func TestNeverMessagesPassthroughFallsBackForMapping(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupRelayChannelGateDB(t)
	upstream := newMessagesCaptureUpstream(t, messagesAnthropicJSONReply)
	createMessagesD4Channel(t, upstream.baseURL(), "claude-opus-5-5", func(ch *dbmodel.Channel) {
		ch.ModelMapping = map[string]string{"claude-client": "claude-opus-5-5"}
	})
	rawBody := "{ \"messages\": [{\"role\":\"user\",\"content\":\"hi\"}], \"model\": \"claude-client\", \"max_tokens\": 16 }"
	rec := doMessagesD4Request(t, rawBody, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	shots := upstream.captured()
	if len(shots) != 1 {
		t.Fatalf("upstream calls=%d", len(shots))
	}
	if string(shots[0].body) == rawBody {
		t.Fatal("mapping channel must not use raw messages passthrough")
	}
	var payload map[string]any
	if err := json.Unmarshal(shots[0].body, &payload); err != nil {
		t.Fatalf("upstream body invalid: %v body=%s", err, shots[0].body)
	}
	if payload["model"] != "claude-opus-5-5" {
		t.Fatalf("upstream model=%v, want mapped claude-opus-5-5", payload["model"])
	}
}

func TestNeverMessagesPassthroughFallsBackForPromptRewrite(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	upstream := newMessagesCaptureUpstream(t, messagesAnthropicJSONReply)
	createMessagesD4Channel(t, upstream.baseURL(), "claude-opus-5-5", nil)
	rule := dbmodel.PromptRule{
		Name:        "d4-prompt-rule",
		Enabled:     true,
		Text:        "D4_PROMPT_MARKER",
		Position:    dbmodel.PromptRulePositionBefore,
		PlanMode:    dbmodel.PromptRulePlanModeAll,
		ChannelMode: dbmodel.PromptRuleChannelModeAll,
		ModelMode:   dbmodel.PromptRuleModelModeAll,
		Audience:    dbmodel.PromptAudienceAll,
	}
	if err := op.PromptRuleCreate(&rule, ctx); err != nil {
		t.Fatalf("create prompt rule: %v", err)
	}
	rawBody := "{ \"messages\": [{\"role\":\"user\",\"content\":\"hi\"}], \"model\": \"claude-opus-5-5\", \"max_tokens\": 16 }"
	rec := doMessagesD4Request(t, rawBody, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	shots := upstream.captured()
	if len(shots) != 1 {
		t.Fatalf("upstream calls=%d", len(shots))
	}
	if string(shots[0].body) == rawBody {
		t.Fatal("prompt rewrite must disable raw messages passthrough")
	}
	if !strings.Contains(string(shots[0].body), "D4_PROMPT_MARKER") {
		t.Fatalf("prompt rewrite missing from upstream body: %s", shots[0].body)
	}
}

func TestNeverMessagesPassthroughFallsBackForOwnershipConflict(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	clearResponsesSessionCacheForTest()
	t.Cleanup(clearResponsesSessionCacheForTest)
	upstream := newMessagesCaptureUpstream(t, messagesAnthropicJSONReply)
	channel := createMessagesD4Channel(t, upstream.baseURL(), "claude-opus-5-5", nil)
	reloaded, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || len(reloaded.Keys) == 0 {
		t.Fatalf("reload channel: %v", err)
	}
	keyID := reloaded.Keys[0].ID
	ownerKeyID, ownerUserID := createNeverPassthroughTestKey(t, "d4-owner", "d4-owner-key")
	borrowerKeyID, borrowerUserID := createNeverPassthroughTestKey(t, "d4-borrower", "d4-borrower-key")
	const cursor = "resp_d4_foreign_owner"
	const encrypted = "gAAAAABd4foreignowner"
	recordResponsesSessionOwned(context.Background(), cursor, channel.ID, keyID, ownerKeyID, ownerUserID, "", responseSessionSourceResponses)

	rawBody := `{"model":"claude-opus-5-5","max_tokens":16,"previous_response_id":"` + cursor + `","encrypted_content":"` + encrypted + `","messages":[{"role":"user","content":"hi"}]}`
	rec := doMessagesD4RequestAs(t, rawBody, nil, borrowerKeyID, borrowerUserID)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	shots := upstream.captured()
	if len(shots) != 1 {
		t.Fatalf("upstream calls=%d", len(shots))
	}
	if string(shots[0].body) == rawBody {
		t.Fatal("ownership conflict must disable raw messages passthrough")
	}
	if strings.Contains(string(shots[0].body), cursor) || strings.Contains(string(shots[0].body), encrypted) {
		t.Fatalf("foreign ownership data reached upstream: %s", shots[0].body)
	}
}

func TestNeverMessagesPassthroughFallsBackForAuditAndReplyGuard(t *testing.T) {
	t.Run("request_audit_required_uses_conversion_and_still_blocks", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		setupRelayChannelGateDB(t)
		upstream := newMessagesCaptureUpstream(t, messagesAnthropicJSONReply)
		createMessagesD4Channel(t, upstream.baseURL(), "claude-opus-5-5", nil)
		cfg := `{"enabled":true,"scope":"global","block_response_mode":"http_400","rules":[{"id":"d4","enabled":true,"literals":["D4_AUDIT_BLOCK"],"action":"block","threshold":0.5}]}`
		if err := op.SettingSetString(dbmodel.SettingKeyRequestAudit, cfg); err != nil {
			t.Fatalf("set audit: %v", err)
		}
		t.Cleanup(func() { _ = op.SettingSetString(dbmodel.SettingKeyRequestAudit, "") })

		passingBody := "{ \"messages\": [{\"role\":\"user\",\"content\":\"hi\"}], \"model\": \"claude-opus-5-5\", \"max_tokens\": 16 }"
		rec := doMessagesD4Request(t, passingBody, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("passing audit status=%d body=%s", rec.Code, rec.Body.String())
		}
		shots := upstream.captured()
		if len(shots) != 1 || string(shots[0].body) == passingBody {
			t.Fatalf("audited channel must use conversion path, shots=%d body=%s", len(shots), shots)
		}

		blockingBody := "{ \"messages\": [{\"role\":\"user\",\"content\":\"D4_AUDIT_BLOCK\"}], \"model\": \"claude-opus-5-5\", \"max_tokens\": 16 }"
		rec = doMessagesD4Request(t, blockingBody, nil)
		if rec.Code == http.StatusOK || !strings.Contains(rec.Body.String(), "request_audit_blocked") {
			t.Fatalf("audit block was bypassed: status=%d body=%s", rec.Code, rec.Body.String())
		}
		if upstream.hitCount() != 1 {
			t.Fatalf("blocked request dispatched upstream: hits=%d", upstream.hitCount())
		}
	})

	t.Run("reply_guard_required_uses_conversion", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		setupRelayChannelGateDB(t)
		upstream := newMessagesCaptureUpstream(t, messagesAnthropicJSONReply)
		createMessagesD4Channel(t, upstream.baseURL(), "claude-opus-5-5", nil)
		cfg := `{"enabled":true,"scope":"global","reply_guard":{"enabled":true,"rules":[{"id":"brand","name":"brand","enabled":true,"keywords":["DeepSeek"]}]}}`
		if err := op.SettingSetString(dbmodel.SettingKeyRequestAudit, cfg); err != nil {
			t.Fatalf("set reply guard: %v", err)
		}
		t.Cleanup(func() { _ = op.SettingSetString(dbmodel.SettingKeyRequestAudit, "") })

		rawBody := "{ \"messages\": [{\"role\":\"user\",\"content\":\"hi\"}], \"model\": \"claude-opus-5-5\", \"max_tokens\": 16 }"
		rec := doMessagesD4Request(t, rawBody, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		shots := upstream.captured()
		if len(shots) != 1 || string(shots[0].body) == rawBody {
			t.Fatalf("reply-guard channel must use conversion path: shots=%d body=%s", len(shots), shots)
		}
	})
}

func TestNativeMessagesPreserveOnlyActualClientUA(t *testing.T) {
	const ua = "compat-test/1.2"
	for _, tc := range []struct {
		name string
		raw  bool
	}{{"native", true}, {"mapped", false}} {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			setupRelayChannelGateDB(t)
			up := newMessagesCaptureUpstream(t, messagesAnthropicJSONReply)
			const model = "claude-opus-5-5"
			clientModel := model
			createMessagesD4Channel(t, up.baseURL(), model, func(ch *dbmodel.Channel) {
				if !tc.raw {
					clientModel = "alias"
					ch.ModelMapping = map[string]string{clientModel: model}
				}
			})
			body := `{"model":"` + clientModel + `","max_tokens":16,"system":"cc_version=9.9.9.test","messages":[{"role":"user","content":"hi"}]}`
			rec := doMessagesD4Request(t, body, map[string]string{"User-Agent": ua})
			shots := up.captured()
			if rec.Code != http.StatusOK || len(shots) != 1 {
				t.Fatalf("status=%d upstream calls=%d", rec.Code, len(shots))
			}
			got := shots[0].header.Get("User-Agent")
			if (got == ua) != tc.raw || strings.Contains(got, "9.9.9") {
				t.Fatalf("raw=%v unexpected UA: %q", tc.raw, got)
			}
			if tc.raw && string(shots[0].body) != body {
				t.Fatal("native body changed")
			}
		})
	}
}
