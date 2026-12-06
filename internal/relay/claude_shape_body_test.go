package relay

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// A genuine Claude CLI sends thinking / context_management / output_config on every request
// (22/22 in the archived golden captures). A non-CLI caller does not, so the relay used to emit a
// body that was missing keys the upstream expects from a CLI-shaped client. These tests pin the
// completion, the values, and — just as important — everything it must NOT touch.

func claudeShapeAttempt(t *testing.T, userAgent string, channelType outbound.OutboundType) *relayAttempt {
	t.Helper()
	gin.SetMode(gin.TestMode)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	if userAgent != "" {
		req.Header.Set("User-Agent", userAgent)
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = req
	text := "hi"
	streaming := true
	return &relayAttempt{
		relayRequest: &relayRequest{
			c: c,
			internalRequest: &model.InternalLLMRequest{
				Model:    "claude-sonnet-4-6",
				Stream:   &streaming,
				Messages: []model.Message{{Role: "user", Content: model.MessageContent{Content: &text}}},
			},
			requestModel: "claude-sonnet-4-6",
		},
		channel: &dbmodel.Channel{Type: channelType},
	}
}

func TestNonCLICallerGetsTheClaudeCLIShapeTopLevelKeys(t *testing.T) {
	setupRescueDeadlineDB(t)
	if err := op.SettingSetString(dbmodel.SettingKeyRelayClaudeCLIShapeKeys, "true"); err != nil {
		t.Fatalf("enable switch: %v", err)
	}

	ra := claudeShapeAttempt(t, "python-requests/2.31.0", outbound.OutboundTypeAnthropic)
	ra.applyClaudeDefaultEffort() // default 默认思考强度 = high
	ra.ensureClaudeCLIShapeTopLevelKeys()

	// Values are the measured golden ones; comparing bytes keeps an invented value from passing.
	if got, want := string(ra.internalRequest.AnthropicThinking), `{"type":"adaptive","display":"omitted"}`; got != want {
		t.Errorf("thinking = %s, want %s", got, want)
	}
	if got, want := string(ra.internalRequest.AnthropicContextManagement), `{"edits":[{"type":"clear_thinking_20251015","keep":"all"}]}`; got != want {
		t.Errorf("context_management = %s, want %s", got, want)
	}
	if got, want := string(ra.internalRequest.AnthropicOutputConfig), `{"effort":"high"}`; got != want {
		t.Errorf("output_config = %s, want %s", got, want)
	}
}

// The point of the whole exercise: what actually leaves for an Anthropic upstream.
func TestNonCLICallerOutboundCarriesTheCLIShapedKeyOrder(t *testing.T) {
	setupRescueDeadlineDB(t)
	if err := op.SettingSetString(dbmodel.SettingKeyRelayClaudeCLIShapeKeys, "true"); err != nil {
		t.Fatalf("enable switch: %v", err)
	}
	// The fixture's own advertised OS, so the safeguards platform below is a fixed expectation
	// instead of whatever the instance default happens to be.
	if err := op.SettingSetString(dbmodel.SettingKeyClaudeHeaderOS, "Linux"); err != nil {
		t.Fatalf("set claude OS: %v", err)
	}

	ra := claudeShapeAttempt(t, "python-requests/2.31.0", outbound.OutboundTypeAnthropic)
	ra.applyClaudeDefaultEffort() // default 默认思考强度 = high
	ra.ensureClaudeCLIShapeTopLevelKeys()

	body := outboundBody(t, ra)
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("outbound body is not JSON: %v (%s)", err, body)
	}
	for _, key := range []string{"thinking", "context_management", "output_config"} {
		if _, ok := decoded[key]; !ok {
			t.Fatalf("outbound body is missing %q: %s", key, body)
		}
	}
	// 2026-10-10 大领导口径更新: safeguards 也补(真 CLI 22 份抓包里 12 份带它 = 54.5%, 隔次出现;
	// 值取黄金样本, platform 是夹具里设的 Linux 按 Node process.platform 写成 linux)。
	// tool_choice/temperature/top_p 仍不补(0/22)。
	if _, ok := decoded["safeguards"]; !ok {
		t.Errorf("outbound body is missing \"safeguards\" (the golden CLI samples carry it in 12/22 captures): %s", body)
	} else if !strings.Contains(string(body), `"platform":"linux"`) {
		t.Errorf("safeguards.platform must be the fixture's Linux OS written as Node's \"linux\": %s", body)
	}
	for _, key := range []string{"tool_choice", "temperature", "top_p"} {
		if _, ok := decoded[key]; ok {
			t.Errorf("outbound body must not add %q (a real CLI sends it in 0%% of captures): %s", key, body)
		}
	}
	// The measured CLI order, with `system` present because the relay injects the agent-identity
	// system block for a non-CLI caller (a separate, pre-existing behaviour).
	if got, want := topLevelKeyOrder(t, body), []string{"model", "messages", "system", "max_tokens", "thinking", "context_management", "safeguards", "output_config", "stream"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("outbound key order = %v, want the CLI order %v", got, want)
	}
}

// The advertised header says MacOS / Windows / Linux, while the CLI writes Node's
// process.platform (darwin / win32 / linux) into safeguards.classifier_context.platform, so the
// mapping is pinned through the real emitter.
func TestClaudeShapeSafeguardsPlatformFollowsNodeProcessPlatform(t *testing.T) {
	for _, tc := range []struct {
		name       string
		resolvedOS string
		want       string
	}{
		{"macos", "MacOS", "darwin"},
		{"macos-padded-lowercase", "  macos  ", "darwin"},
		{"darwin", "Darwin", "darwin"},
		{"windows", "Windows", "win32"},
		{"win32", "win32", "win32"},
		{"linux", "Linux", "linux"},
		{"unknown-keeps-the-trimmed-lowercase", "  FreeBSD ", "freebsd"},
		// A blank resolution falls back to the instance OS, so the expectation is derived from
		// that constant instead of pinning today's default.
		{"blank-falls-back-to-the-instance-os", "", testSafeguardsPlatform(dbmodel.DefaultClaudeHeaderOS)},
		{"whitespace-falls-back-to-the-instance-os", "  ", testSafeguardsPlatform(dbmodel.DefaultClaudeHeaderOS)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := safeguardsPlatform(t, safeguardsEntry(t, claudeCLIShapeSafeguards(tc.resolvedOS))); got != tc.want {
				t.Errorf("platform for %q = %q, want %q", tc.resolvedOS, got, tc.want)
			}
		})
	}
}

// testSafeguardsPlatform is the expected mapping, written independently of production so the
// table cannot pass by agreeing with a wrong implementation.
func testSafeguardsPlatform(resolvedOS string) string {
	normalized := strings.ToLower(strings.TrimSpace(resolvedOS))
	switch normalized {
	case "macos", "darwin":
		return "darwin"
	case "windows", "win32":
		return "win32"
	case "":
		return "linux"
	}
	return normalized
}

// claudeShapeSafeguardsEntry mirrors the emitted safeguards element: type plus classifier_context,
// which itself carries classifier_facts / refused_calls.
type claudeShapeSafeguardsEntry struct {
	Type              string                     `json:"type"`
	ClassifierContext map[string]json.RawMessage `json:"classifier_context"`
}

func safeguardsEntry(t *testing.T, raw json.RawMessage) claudeShapeSafeguardsEntry {
	t.Helper()
	var rawEntries []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rawEntries); err != nil {
		t.Fatalf("decode safeguards: %v (%s)", err, raw)
	}
	if len(rawEntries) != 1 {
		t.Fatalf("safeguards = %s, want exactly the one dangerous_tool_use entry", raw)
	}
	// classifier_facts / refused_calls belong INSIDE classifier_context; a top-level copy — even a
	// null one — is a shape a genuine CLI never sends.
	for _, key := range []string{"classifier_facts", "refused_calls"} {
		if _, exists := rawEntries[0][key]; exists {
			t.Fatalf("safeguards[0].%s must not exist at the top level (it belongs inside classifier_context): %s", key, raw)
		}
	}
	var safeguards []claudeShapeSafeguardsEntry
	if err := json.Unmarshal(raw, &safeguards); err != nil {
		t.Fatalf("decode safeguards: %v (%s)", err, raw)
	}
	return safeguards[0]
}

func safeguardsPlatform(t *testing.T, entry claudeShapeSafeguardsEntry) string {
	t.Helper()
	var platform string
	if err := json.Unmarshal(entry.ClassifierContext["platform"], &platform); err != nil {
		t.Fatalf("decode safeguards platform: %v (%v)", err, entry.ClassifierContext)
	}
	return platform
}

// One request must not advertise two platforms: the channel's profile says macOS while the
// instance-wide setting stays Linux, so the body must follow the profile like X-Stainless-OS does.
func TestClaudeShapeSafeguardsFollowTheChannelsProfileOS(t *testing.T) {
	ctx := setupRelayErrorDB(t)
	if err := op.SettingSetString(dbmodel.SettingKeyRelayClaudeCLIShapeKeys, "true"); err != nil {
		t.Fatalf("enable switch: %v", err)
	}
	if err := op.SettingSetString(dbmodel.SettingKeyClaudeHeaderOS, "Linux"); err != nil {
		t.Fatalf("set instance-wide claude OS: %v", err)
	}
	macProfile := dbmodel.FingerprintProfile{
		Name:            "claude-shape-macos",
		Seed:            "claude-shape-macos-seed",
		ClaudeUserAgent: dbmodel.DefaultClaudeHeaderUserAgent,
		ClaudeOS:        "MacOS",
		ClaudeArch:      "arm64",
	}
	if err := op.FingerprintProfileCreate(&macProfile, ctx); err != nil {
		t.Fatalf("create macOS profile: %v", err)
	}

	ra := claudeShapeAttempt(t, "python-requests/2.31.0", outbound.OutboundTypeAnthropic)
	ra.channel.Cloak.ProfileID = macProfile.ID
	ra.applyClaudeDefaultEffort()
	ra.ensureClaudeCLIShapeTopLevelKeys()

	wire, err := outbound.Get(outbound.OutboundTypeAnthropic).TransformRequest(
		context.Background(), ra.internalRequest, "https://upstream.example", "sk-test")
	if err != nil {
		t.Fatalf("outbound TransformRequest: %v", err)
	}
	defer wire.Body.Close()
	body, err := io.ReadAll(wire.Body)
	if err != nil {
		t.Fatalf("read outbound body: %v", err)
	}
	ra.copyHeaders(wire)
	if got := wire.Header.Get("X-Stainless-OS"); got != macProfile.ClaudeOS {
		t.Fatalf("X-Stainless-OS = %q, want the profile's %q", got, macProfile.ClaudeOS)
	}

	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("outbound body is not JSON: %v (%s)", err, body)
	}
	entry := safeguardsEntry(t, decoded["safeguards"])
	if entry.Type != "dangerous_tool_use" {
		t.Errorf("safeguards type = %q, want dangerous_tool_use", entry.Type)
	}
	// darwin, not the "MacOS" header spelling: Node's process.platform is what the body carries.
	if got := safeguardsPlatform(t, entry); got != "darwin" {
		t.Errorf("safeguards.platform = %q, want \"darwin\" for the channel's macOS profile (the instance setting says Linux)", got)
	}
	// Both new keys live inside classifier_context (Claude 2.1.337); safeguardsEntry already
	// rejected a top-level copy, null included.
	var facts map[string]json.RawMessage
	if err := json.Unmarshal(entry.ClassifierContext["classifier_facts"], &facts); err != nil {
		t.Fatalf("decode classifier_context.classifier_facts: %v (%s)", err, entry.ClassifierContext["classifier_facts"])
	}
	if got := string(facts["bashPrescreenRetry"]); got != `"true"` {
		t.Errorf("classifier_facts.bashPrescreenRetry = %s, want the string \"true\"", got)
	}
	var refusedCalls []json.RawMessage
	if err := json.Unmarshal(entry.ClassifierContext["refused_calls"], &refusedCalls); err != nil {
		t.Fatalf("decode classifier_context.refused_calls: %v (%s)", err, entry.ClassifierContext["refused_calls"])
	}
	if refusedCalls == nil || len(refusedCalls) != 0 {
		t.Errorf("refused_calls = %s, want a non-null empty array", entry.ClassifierContext["refused_calls"])
	}
	// The two added keys must not cost any golden classifier_context key.
	for _, key := range []string{
		"v", "permission_mode", "platform", "live_cwd", "home_dir", "rule_roots", "trusted_directories",
		"rules", "auto_mode", "artifact_consent_holdback", "case_insensitive_paths", "restricted",
		"is_remote_mode", "classify_all_shell", "user_identity", "git_state",
		"classifier_facts", "refused_calls",
	} {
		if _, ok := entry.ClassifierContext[key]; !ok {
			t.Errorf("classifier_context lost the golden key %q: %s", key, decoded["safeguards"])
		}
	}
}

func TestCLIShapedCallerBodyIsLeftAlone(t *testing.T) {
	setupRescueDeadlineDB(t)
	if err := op.SettingSetString(dbmodel.SettingKeyRelayClaudeCLIShapeKeys, "true"); err != nil {
		t.Fatalf("enable switch: %v", err)
	}

	ra := claudeShapeAttempt(t, "claude-cli/2.1.301 (external, sdk-cli)", outbound.OutboundTypeAnthropic)
	ra.ensureClaudeCLIShapeTopLevelKeys()
	if len(ra.internalRequest.AnthropicThinking) != 0 || len(ra.internalRequest.AnthropicContextManagement) != 0 || len(ra.internalRequest.AnthropicOutputConfig) != 0 {
		t.Fatalf("a CLI-shaped caller owns its shape; the relay must not add anything (thinking=%s context=%s output=%s)",
			ra.internalRequest.AnthropicThinking, ra.internalRequest.AnthropicContextManagement, ra.internalRequest.AnthropicOutputConfig)
	}
}

func TestClaudeShapeCompletionRespectsTheSwitchAndCallerValues(t *testing.T) {
	setupRescueDeadlineDB(t)

	// Switch off: exactly what the caller asked for goes out, nothing added.
	if err := op.SettingSetString(dbmodel.SettingKeyRelayClaudeCLIShapeKeys, "false"); err != nil {
		t.Fatalf("disable switch: %v", err)
	}
	off := claudeShapeAttempt(t, "python-requests/2.31.0", outbound.OutboundTypeAnthropic)
	off.ensureClaudeCLIShapeTopLevelKeys()
	if len(off.internalRequest.AnthropicThinking) != 0 || len(off.internalRequest.AnthropicContextManagement) != 0 || len(off.internalRequest.AnthropicOutputConfig) != 0 {
		t.Fatalf("with the switch off nothing may be added")
	}

	if err := op.SettingSetString(dbmodel.SettingKeyRelayClaudeCLIShapeKeys, "true"); err != nil {
		t.Fatalf("enable switch: %v", err)
	}
	// Caller-supplied values survive: the completion fills gaps, it does not overwrite.
	keep := claudeShapeAttempt(t, "python-requests/2.31.0", outbound.OutboundTypeAnthropic)
	keep.internalRequest.AnthropicThinking = json.RawMessage(`{"type":"enabled","budget_tokens":4096}`)
	keep.internalRequest.AnthropicOutputConfig = json.RawMessage(`{"effort":"low"}`)
	keep.ensureClaudeCLIShapeTopLevelKeys()
	if got := string(keep.internalRequest.AnthropicThinking); got != `{"type":"enabled","budget_tokens":4096}` {
		t.Errorf("caller thinking was overwritten: %s", got)
	}
	if got := string(keep.internalRequest.AnthropicOutputConfig); got != `{"effort":"low"}` {
		t.Errorf("caller output_config was overwritten: %s", got)
	}
	if len(keep.internalRequest.AnthropicContextManagement) == 0 {
		t.Errorf("the absent member must still be filled")
	}

	// Another protocol's channel is none of this function's business.
	other := claudeShapeAttempt(t, "python-requests/2.31.0", outbound.OutboundTypeOpenAIChat)
	other.ensureClaudeCLIShapeTopLevelKeys()
	if len(other.internalRequest.AnthropicThinking) != 0 {
		t.Errorf("a non-Anthropic channel must be untouched")
	}
}

// A non-CLI caller can express thinking/effort through the internal ReasoningEffort field instead
// of a raw Anthropic object. The outbound derives the same members from it, so the completion must
// not pre-empt that with the golden constants — otherwise the caller's effort silently becomes high.
func TestClaudeShapeCompletionDoesNotOverrideCallerEffort(t *testing.T) {
	setupRescueDeadlineDB(t)
	if err := op.SettingSetString(dbmodel.SettingKeyRelayClaudeCLIShapeKeys, "true"); err != nil {
		t.Fatalf("enable switch: %v", err)
	}

	ra := claudeShapeAttempt(t, "python-requests/2.31.0", outbound.OutboundTypeAnthropic)
	ra.internalRequest.ReasoningEffort = "medium"
	ra.internalRequest.AdaptiveThinking = true
	ra.ensureClaudeCLIShapeTopLevelKeys()

	if len(ra.internalRequest.AnthropicThinking) != 0 || len(ra.internalRequest.AnthropicOutputConfig) != 0 {
		t.Fatalf("the caller's own effort form must be left to the outbound: thinking=%s output=%s",
			ra.internalRequest.AnthropicThinking, ra.internalRequest.AnthropicOutputConfig)
	}
	if len(ra.internalRequest.AnthropicContextManagement) == 0 {
		t.Fatalf("the still-absent member must be filled")
	}
	body := string(outboundBody(t, ra))
	if !strings.Contains(body, `"effort":"medium"`) {
		t.Errorf("the caller's effort must survive: %s", body)
	}
	// Cloaked conversion synthesizes the CLI golden adaptive form (display:omitted)
	// around the caller's effort; that is shape completion, not effort pre-emption.
	if !strings.Contains(body, `"thinking":{"type":"adaptive","display":"omitted"}`) {
		t.Errorf("cloaked conversion should emit CLI golden adaptive thinking: %s", body)
	}
}

func outboundBody(t *testing.T, ra *relayAttempt) []byte {
	t.Helper()
	req, err := outbound.Get(outbound.OutboundTypeAnthropic).TransformRequest(
		context.Background(), ra.internalRequest, "http://upstream.example", "sk-test")
	if err != nil {
		t.Fatalf("outbound TransformRequest: %v", err)
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatalf("read outbound body: %v", err)
	}
	return body
}

// topLevelKeyOrder reads the member order straight out of the emitted bytes, so a reordering
// cannot hide behind a decoded map. At depth 1 the decoder alternates key, value, key, value —
// tracking that alternation is what keeps a string *value* (e.g. the model name) out of the list.
func topLevelKeyOrder(t *testing.T, body []byte) []string {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(string(body)))
	if _, err := dec.Token(); err != nil { // the root '{'
		t.Fatalf("decode body: %v", err)
	}
	var order []string
	depth := 1
	expectKey := true
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("decode token: %v", err)
		}
		switch v := tok.(type) {
		case json.Delim:
			if v == '{' || v == '[' {
				depth++
				continue
			}
			depth--
			if depth == 1 {
				// A container acting as a value just finished.
				expectKey = true
			}
			if depth == 0 {
				return order
			}
		case string:
			if depth != 1 {
				continue
			}
			if expectKey {
				order = append(order, v)
				expectKey = false
			} else {
				expectKey = true
			}
		default:
			if depth == 1 {
				expectKey = true
			}
		}
	}
	return order
}
