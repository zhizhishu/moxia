package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

const (
	outboundGoldenSession    = "11111111-2222-4333-8444-555555555555"
	outboundGoldenSeed       = "outbound-shape-golden-fixed-seed"
	outboundGoldenClaudeUA   = "claude-cli/2.1.296 (external, cli)"
	outboundGoldenCodexUA    = "codex_cli_rs/0.163.0 (Ubuntu 24.04; x86_64)"
	outboundGoldenMetadata   = `{"x-codex-installation-id":"fixed-installation","x-codex-window-id":"11111111-2222-4333-8444-555555555555:0","x-codex-turn-metadata":"{\"turn_id\":\"fixed-turn\",\"session_id\":\"11111111-2222-4333-8444-555555555555\",\"timestamp\":1700000000000}"}`
	outboundGoldenClaudeBeta = "claude-code-20250219,interleaved-thinking-2025-05-14,context-management-2025-06-27,thinking-token-count-2026-05-13,prompt-caching-scope-2026-01-05,mid-conversation-system-2026-04-07,per-turn-control-2026-07-01,mid-conversation-tool-changes-2026-07-01,inline-tools-2026-09-15,advisor-tool-2026-03-01,advanced-tool-use-2025-11-20,effort-2025-11-24"
)

// Serial by design: DB/settings/profile caches are process-wide. These fixtures
// own their setup rather than borrowing helpers from unrelated test files.
// No upstream server or sendRequest call is needed to inspect outbound contracts.
func TestOutboundShapeGolden(t *testing.T) {
	gin.SetMode(gin.TestMode)
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "outbound-golden.db"), false); err != nil {
		t.Fatalf("init DB: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close DB: %v", err)
		}
	})
	if err := op.InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	for key, value := range map[dbmodel.SettingKey]string{
		dbmodel.SettingKeyRelayClaudeCLIShapeKeys:     "true",
		dbmodel.SettingKeyClaudeCLIReasoningEffort:    "high",
		dbmodel.SettingKeyClaudeHeaderOS:              "Linux",
		dbmodel.SettingKeyClaudeBetaStripFlags:        "",
		dbmodel.SettingKeyAnthropicAutoCacheControl:   "false",
		dbmodel.SettingKeyOpenAIAutoPromptCacheKey:    "false",
		dbmodel.SettingKeyCodexDefaultReasoningEffort: "none",
		dbmodel.SettingKeyRelayCodexTextVerbosity:     "true",
		dbmodel.SettingKeyCodexFastMode:               "false",
	} {
		if err := op.SettingSetString(key, value); err != nil {
			t.Fatalf("set %s: %v", key, err)
		}
	}
	profile := dbmodel.FingerprintProfile{
		Name: "outbound-golden", Seed: outboundGoldenSeed,
		ClaudeUserAgent: outboundGoldenClaudeUA, ClaudePackageVersion: "0.128.0",
		ClaudeRuntimeVersion: "v26.3.0", ClaudeOS: "Linux", ClaudeArch: "x64", ClaudeTimeout: "600",
		CodexUserAgent: outboundGoldenCodexUA, CodexOriginator: "codex_cli_rs", CodexBetaFeatures: "fixed-feature",
		GenericUA: "golden-desktop/1.0",
	}
	if err := op.FingerprintProfileCreate(&profile, context.Background()); err != nil {
		t.Fatalf("create fixed profile: %v", err)
	}
	emptyProfile := dbmodel.FingerprintProfile{Name: "outbound-golden-empty", Seed: "outbound-golden-empty-seed"}
	if err := op.FingerprintProfileCreate(&emptyProfile, context.Background()); err != nil {
		t.Fatalf("create empty-UA profile: %v", err)
	}

	t.Run("Claude", func(t *testing.T) { outboundGoldenClaude(t, profile.ID) })
	t.Run("CodexResponses", func(t *testing.T) { outboundGoldenCodex(t, profile.ID) })
	t.Run("GenericUA", func(t *testing.T) { outboundGoldenGenericUA(t, profile.ID, emptyProfile.ID) })
	t.Run("TLSFace", outboundGoldenTLSFace)
}

func outboundGoldenAttempt(channelType outbound.OutboundType, profileID int, ua string) *relayAttempt {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	c.Request.Header.Set("User-Agent", ua)
	text, stream, cacheKey := "ping", true, outboundGoldenSession
	return &relayAttempt{
		relayRequest: &relayRequest{
			c: c, inboundType: inbound.InboundTypeAnthropic,
			internalRequest: &model.InternalLLMRequest{
				Model: "claude-sonnet-4-6", RawAPIFormat: model.APIFormatAnthropicMessage,
				Stream: &stream, PromptCacheKey: &cacheKey,
				Messages: []model.Message{{Role: "user", Content: model.MessageContent{Content: &text}}},
			},
			userID: 17, apiKeyID: 23, requestModel: "claude-sonnet-4-6", clientSessionKey: outboundGoldenSession,
		},
		channel: &dbmodel.Channel{Type: channelType, Cloak: dbmodel.ChannelCloak{ProfileID: profileID}},
	}
}

func outboundGoldenWire(t *testing.T, ra *relayAttempt) (*http.Request, map[string]json.RawMessage) {
	t.Helper()
	wire, err := outbound.Get(ra.channel.Type).TransformRequest(context.Background(), ra.internalRequest, "https://upstream.example", "golden-key")
	if err != nil {
		t.Fatalf("transform outbound: %v", err)
	}
	defer wire.Body.Close()
	body, err := io.ReadAll(wire.Body)
	if err != nil {
		t.Fatalf("read outbound: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatalf("decode outbound: %v; body=%s", err, body)
	}
	ra.copyHeaders(wire)
	return wire, fields
}

func outboundGoldenField(t *testing.T, fields map[string]json.RawMessage, key, want string) {
	t.Helper()
	var compact bytes.Buffer
	if err := json.Compact(&compact, fields[key]); err != nil {
		t.Fatalf("field %s missing/invalid: %s (%v)", key, fields[key], err)
	}
	if got := compact.String(); got != want {
		t.Errorf("%s = %s, want %s", key, got, want)
	}
}

func outboundGoldenClaude(t *testing.T, profileID int) {
	for _, cli := range []bool{false, true} {
		name, ua := "plain", "python-requests/2.31.0"
		if cli {
			name, ua = "CLI", outboundGoldenClaudeUA
		}
		t.Run(name, func(t *testing.T) {
			ra := outboundGoldenAttempt(outbound.OutboundTypeAnthropic, profileID, ua)
			wantBeta := outboundGoldenClaudeBeta
			if cli {
				wantBeta = "claude-code-20250219,caller-beta-2026-01-01"
				ra.c.Request.Header.Set("Anthropic-Beta", wantBeta)
				ra.internalRequest.Metadata = map[string]string{"user_id": "caller-owned-user-id"}
				ra.internalRequest.AnthropicThinking = json.RawMessage(`{"type":"adaptive","display":"omitted"}`)
				ra.internalRequest.AnthropicContextManagement = json.RawMessage(`{"edits":[]}`)
				ra.internalRequest.AnthropicOutputConfig = json.RawMessage(`{"effort":"low"}`)
			}
			if err := ra.applyResolvedModelOutboundShaping(false); err != nil {
				t.Fatalf("shape Claude: %v", err)
			}
			if ra.internalRequest.TransformOptions.SuppressClaudeIdentity {
				t.Fatal("cloaked Claude unexpectedly suppresses identity")
			}
			wire, fields := outboundGoldenWire(t, ra)
			if got := wire.Header.Get("Anthropic-Beta"); got != wantBeta {
				t.Errorf("Anthropic-Beta = %q, want %q", got, wantBeta)
			}
			if got := wire.Header.Get("User-Agent"); got != outboundGoldenClaudeUA {
				t.Errorf("User-Agent = %q, want profile UA", got)
			}
			wantUserID := "caller-owned-user-id"
			if !cli {
				wantUserID = `{"device_id":"` + op.ClaudeFingerprintDeviceIDForSeed(outboundGoldenSeed) + `","account_uuid":"","session_id":"` + claudeSessionUUID(outboundGoldenSession) + `"}`
			}
			var metadata map[string]string
			if err := json.Unmarshal(fields["metadata"], &metadata); err != nil {
				t.Fatalf("decode metadata: %v", err)
			}
			if got := metadata["user_id"]; got != wantUserID {
				t.Errorf("metadata.user_id = %q, want %q", got, wantUserID)
			}
			outboundGoldenField(t, fields, "thinking", `{"type":"adaptive","display":"omitted"}`)
			if cli {
				outboundGoldenField(t, fields, "context_management", `{"edits":[]}`)
				outboundGoldenField(t, fields, "output_config", `{"effort":"low"}`)
				if _, exists := fields["safeguards"]; exists {
					t.Error("CLI caller must not acquire synthetic safeguards")
				}
			} else {
				outboundGoldenField(t, fields, "context_management", `{"edits":[{"type":"clear_thinking_20251015","keep":"all"}]}`)
				outboundGoldenField(t, fields, "output_config", `{"effort":"high"}`)
				// Current production fills safeguards for plain callers; older comments
				// saying it is never synthesized are not the executable contract.
				if !bytes.Contains(fields["safeguards"], []byte(`"platform":"linux"`)) {
					t.Errorf("plain safeguards missing advertised platform: %s", fields["safeguards"])
				}
				if got := wire.Header.Get("X-Claude-Code-Session-Id"); got != claudeSessionUUID(outboundGoldenSession) {
					t.Errorf("header/body session mismatch: %q", got)
				}
			}
			for _, key := range []string{"model", "messages", "system", "max_tokens", "stream", "metadata", "thinking", "context_management", "output_config"} {
				if _, ok := fields[key]; !ok {
					t.Errorf("missing top-level key %s", key)
				}
			}
			for _, key := range []string{"temperature", "top_p"} {
				if _, ok := fields[key]; ok {
					t.Errorf("unexpected top-level key %s", key)
				}
			}
			lowercaseAnthropicCLIHeaderNames(wire.Header)
			for canonical, lower := range map[string]string{
				"Anthropic-Beta": "anthropic-beta", "Anthropic-Version": "anthropic-version",
				"Anthropic-Dangerous-Direct-Browser-Access": "anthropic-dangerous-direct-browser-access", "X-App": "x-app",
			} {
				if _, exists := wire.Header[canonical]; exists || len(wire.Header[lower]) != 1 {
					t.Errorf("wire casing %s -> %s: %v", canonical, lower, wire.Header)
				}
			}
			if got := wire.Header["anthropic-beta"]; !reflect.DeepEqual(got, []string{wantBeta}) {
				t.Errorf("lowercase beta values = %v", got)
			}
			if _, exists := wire.Header["X-Stainless-Os"]; exists || !reflect.DeepEqual(wire.Header["X-Stainless-OS"], []string{"Linux"}) {
				t.Error("X-Stainless-OS wire spelling/value changed")
			}
		})
	}
	t.Run("cloakNever", func(t *testing.T) {
		ra := outboundGoldenAttempt(outbound.OutboundTypeAnthropic, profileID, "plain-client/1.0")
		ra.channel.Cloak.Mode = "never"
		ra.c.Request.Header.Set("Anthropic-Beta", "leaked-beta")
		ra.channel.CustomHeader = []dbmodel.CustomHeader{{HeaderKey: "Anthropic-Beta", HeaderValue: "operator-beta"}, {HeaderKey: "User-Agent", HeaderValue: "leaked-cli/1.0"}}
		if err := ra.applyResolvedModelOutboundShaping(false); err != nil {
			t.Fatal(err)
		}
		if !ra.internalRequest.TransformOptions.SuppressClaudeIdentity {
			t.Fatal("cloak=never must suppress synthetic Claude identity")
		}
		wire, fields := outboundGoldenWire(t, ra)
		if wire.Header.Get("Anthropic-Beta") != "" || wire.Header.Get("User-Agent") != "leaked-cli/1.0" {
			t.Errorf("cloak-off headers (operator custom UA must survive): %v", wire.Header)
		}
		for _, key := range []string{"system", "metadata", "context_management", "safeguards"} {
			if _, exists := fields[key]; exists {
				t.Errorf("cloak-off synthesized %s: %s", key, fields[key])
			}
		}
		// Cloak off suppresses identity, NOT the configured default thinking effort.
		outboundGoldenField(t, fields, "thinking", `{"type":"adaptive"}`)
		outboundGoldenField(t, fields, "output_config", `{"effort":"high"}`)
		ra.internalRequest.TransformOptions.AnthropicOneMillionBeta = true
		ra.applyHeaderDefaults(wire)
		if got := wire.Header.Get("Anthropic-Beta"); got != "context-1m-2025-08-07" {
			t.Errorf("cloak-off capability-only beta = %q", got)
		}
	})
}

func outboundGoldenCodex(t *testing.T, profileID int) {
	for _, tc := range []struct{ name, downstreamUA, wantUA, wantOriginator string }{
		{"foreign", "python-requests/2.31.0", outboundGoldenCodexUA, "codex_cli_rs"},
		{"empty", "", outboundGoldenCodexUA, "codex_cli_rs"},
		{"deprecatedTUI", "codex-tui/0.161.0 (Mac OS X; arm64)", outboundGoldenCodexUA, "codex_cli_rs"},
		{"exec", "codex_exec/0.161.0 (Mac OS X; arm64)", "codex_exec/0.161.0 (Mac OS X; arm64)", "codex_exec"},
		{"rust", "codex_cli_rs/0.161.0 (Linux; x86_64)", "codex_cli_rs/0.161.0 (Linux; x86_64)", "codex_cli_rs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ra := outboundGoldenAttempt(outbound.OutboundTypeOpenAIResponse, profileID, tc.downstreamUA)
			ra.inboundType = inbound.InboundTypeOpenAIResponse
			ra.requestModel, ra.internalRequest.Model = "gpt-5.6-sol", "gpt-5.6-sol"
			ra.internalRequest.RawAPIFormat = model.APIFormatOpenAIResponse
			ra.internalRequest.ClientMetadata = json.RawMessage(outboundGoldenMetadata)
			// Recover the fixed session from metadata: removing fingerprint preparation
			// must fail the non-nil prompt-cache-key assertion below.
			ra.internalRequest.PromptCacheKey = nil
			store, parallel := true, true
			ra.internalRequest.Store, ra.internalRequest.ParallelToolCalls = &store, &parallel
			ra.c.Request.Header.Set("Originator", "mismatched-client")
			ra.c.Request.Header.Set("Accept-Encoding", "gzip")
			ra.channel.CustomHeader = []dbmodel.CustomHeader{{HeaderKey: "User-Agent", HeaderValue: "operator/1.0"}, {HeaderKey: "Originator", HeaderValue: "wrong"}, {HeaderKey: "Accept-Encoding", HeaderValue: "br"}}
			ra.prepareCodexRequestFingerprint()
			ra.prepareCodexRequestShape()
			if ra.internalRequest.PromptCacheKey == nil || *ra.internalRequest.PromptCacheKey != outboundGoldenSession || string(ra.internalRequest.ClientMetadata) != outboundGoldenMetadata {
				t.Fatal("fingerprint preparation must recover the fixed session and preserve complete client metadata")
			}
			ua, originator := codexIdentityPair(tc.downstreamUA, resolveFingerprintForChannel(ra.channel))
			if ua != tc.wantUA || originator != tc.wantOriginator {
				t.Errorf("identity pair = %q/%q, want %q/%q", ua, originator, tc.wantUA, tc.wantOriginator)
			}
			wire, fields := outboundGoldenWire(t, ra)
			if wire.Header.Get("User-Agent") != tc.wantUA || wire.Header.Get("Originator") != tc.wantOriginator {
				t.Errorf("downstream/custom identity not repaired: %v", wire.Header)
			}
			leading, _, _ := strings.Cut(wire.Header.Get("User-Agent"), "/")
			if leading != wire.Header.Get("Originator") {
				t.Error("UA leading token and Originator must match")
			}
			if wire.Header.Get("Accept-Encoding") != "gzip" || wire.Header.Get("X-Openai-Internal-Codex-Responses-Lite") != "true" {
				t.Errorf("Codex passthrough client Accept-Encoding/Lite contract: %v", wire.Header)
			}
			outboundGoldenField(t, fields, "store", "false")
			outboundGoldenField(t, fields, "parallel_tool_calls", "false")
			outboundGoldenField(t, fields, "reasoning", `{"effort":"high","context":"all_turns"}`)
			outboundGoldenField(t, fields, "include", `["reasoning.encrypted_content"]`)
			outboundGoldenField(t, fields, "text", `{"verbosity":"low"}`)
			outboundGoldenField(t, fields, "prompt_cache_key", `"`+outboundGoldenSession+`"`)
			// Complete metadata avoids uuid.NewString/time.Now in synthesized turns.
			outboundGoldenField(t, fields, "client_metadata", outboundGoldenMetadata)
			ra.channel.Cloak.Mode = "never"
			ra.applyHeaderDefaults(wire)
			if wire.Header.Get("User-Agent") != "operator/1.0" {
				t.Errorf("cloak-off must preserve explicit operator CustomHeader UA, got %q", wire.Header.Get("User-Agent"))
			}
			for _, key := range []string{"Originator", "Thread-Id", "X-Codex-Beta-Features", "X-Codex-Turn-Metadata", "X-Codex-Window-Id", "X-Openai-Internal-Codex-Responses-Lite"} {
				if wire.Header.Get(key) != "" {
					t.Errorf("cloak-off leaked %s", key)
				}
			}
		})
	}
}

func outboundGoldenGenericUA(t *testing.T, profileID, emptyProfileID int) {
	for _, tc := range []struct {
		name    string
		channel *dbmodel.Channel
		want    string
	}{
		{"nil", nil, dbmodel.DefaultGenericUA},
		{"noProfile", &dbmodel.Channel{}, dbmodel.DefaultGenericUA},
		{"danglingProfile", &dbmodel.Channel{Cloak: dbmodel.ChannelCloak{ProfileID: 2147483647}}, dbmodel.DefaultGenericUA},
		{"emptyProfileUA", &dbmodel.Channel{Cloak: dbmodel.ChannelCloak{ProfileID: emptyProfileID}}, dbmodel.DefaultGenericUA},
		{"selectedProfile", &dbmodel.Channel{Cloak: dbmodel.ChannelCloak{ProfileID: profileID}}, "golden-desktop/1.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := genericUAForChannel(tc.channel); got != tc.want {
				t.Errorf("resolved UA = %q, want %q", got, tc.want)
			}
			wire := httptest.NewRequest(http.MethodPost, "https://upstream.example", nil)
			applyGenericHeaderDefaultsForChannel(wire, tc.channel)
			if got := wire.Header.Get("User-Agent"); got != tc.want {
				t.Errorf("default UA = %q, want %q", got, tc.want)
			}
			wire.Header.Set("User-Agent", "operator/2.0")
			applyGenericHeaderDefaultsForChannel(wire, tc.channel)
			if got := wire.Header.Get("User-Agent"); got != "operator/2.0" {
				t.Errorf("generic defaults must preserve explicit UA: %q", got)
			}
		})
	}
	for _, channelType := range []outbound.OutboundType{outbound.OutboundTypeAnthropic, outbound.OutboundTypeOpenAIResponse, outbound.OutboundTypeOpenAIChat} {
		ra := outboundGoldenAttempt(channelType, profileID, "private-client/1.0")
		ra.channel.Cloak.Mode = "never"
		ra.channel.CustomHeader = []dbmodel.CustomHeader{{HeaderKey: "User-Agent", HeaderValue: "operator-cli/1.0"}}
		wire := httptest.NewRequest(http.MethodPost, "https://upstream.example", nil)
		ra.copyHeaders(wire)
		if got := wire.Header.Get("User-Agent"); got != "operator-cli/1.0" {
			t.Errorf("cloak-off type %v must preserve operator custom UA: %q", channelType, got)
		}
		// Without an operator custom UA, cloak=never still forces the generic profile UA.
		plain := outboundGoldenAttempt(channelType, profileID, "private-client/1.0")
		plain.channel.Cloak.Mode = "never"
		plainWire := httptest.NewRequest(http.MethodPost, "https://upstream.example", nil)
		plain.copyHeaders(plainWire)
		if got := plainWire.Header.Get("User-Agent"); got != "golden-desktop/1.0" {
			t.Errorf("cloak-off type %v without custom UA did not enforce generic UA: %q", channelType, got)
		}
	}
}

func outboundGoldenTLSFace(t *testing.T) {
	for _, tc := range []struct {
		name              string
		kind              outbound.OutboundType
		mode, shape, want string
	}{
		{"anthropic", outbound.OutboundTypeAnthropic, "", "", "claude"},
		{"responses", outbound.OutboundTypeOpenAIResponse, "", "", "codex"},
		{"chat", outbound.OutboundTypeOpenAIChat, "", "", ""},
		{"embeddingChannel", outbound.OutboundTypeOpenAIEmbedding, "", "", ""},
		{"chatClaude", outbound.OutboundTypeOpenAIChat, "always", "claude", "claude"},
		{"customChatCodex", outbound.OutboundTypeCustomOpenAIChat, "auto", "codex", "codex"},
		{"anthropicOff", outbound.OutboundTypeAnthropic, "never", "", ""},
		{"responsesOff", outbound.OutboundTypeOpenAIResponse, "never", "", ""},
		{"chatShapeOff", outbound.OutboundTypeOpenAIChat, "never", "codex", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ra := &relayAttempt{relayRequest: &relayRequest{}, channel: &dbmodel.Channel{Type: tc.kind, Cloak: dbmodel.ChannelCloak{Mode: tc.mode, Shape: tc.shape}}}
			if got := ra.outboundTLSFace(); got != tc.want {
				t.Errorf("face = %q, want %q", got, tc.want)
			}
			text := "embedding"
			ra.internalRequest = &model.InternalLLMRequest{EmbeddingInput: &model.EmbeddingInput{Single: &text}}
			if got := ra.outboundTLSFace(); got != "" {
				t.Errorf("embedding traffic acquired CLI face %q", got)
			}
		})
	}
	for _, ra := range []*relayAttempt{nil, {}, {channel: &dbmodel.Channel{Type: outbound.OutboundTypeAnthropic}}} {
		want := ""
		if ra != nil && ra.channel != nil {
			want = "claude"
		}
		if got := ra.outboundTLSFace(); got != want {
			t.Errorf("nil/envelope-only attempt face = %q, want %q", got, want)
		}
	}
}

// Eight files call genericUAForChannel directly. The ninth, raw_protocol.go,
// intentionally uses the existing indirect path instead: rawProtocolAttemptWithGate
// -> copyHeadersToUpstream (images.go) -> genericUAForChannel. Assert actual calls
// inside those function bodies, not comments, string literals, or declarations.
func TestOutboundShapeGoldenGenericUACallSites(t *testing.T) {
	for _, tc := range []struct{ file, function, callee string }{
		{"header_defaults.go", "applyGenericHeaderDefaultsForChannel", "genericUAForChannel"},
		{"images_request.go", "copyHeadersToUpstream", "genericUAForChannel"},
		{"images_async.go", "ImageTaskRunUpstream", "genericUAForChannel"},
		{"videos.go", "VideoTaskPollStatus", "genericUAForChannel"},
		{"midjourney.go", "midjourneyForward", "genericUAForChannel"},
		{"grok_realtime_dial.go", "dialGrokRealtimeUpstream", "genericUAForChannel"},
		{"gemini_images_bridge.go", "geminiImagesAttempt", "genericUAForChannel"},
		{"image_generation_bridge.go", "forwardGeminiImageGenerationViaImages", "genericUAForChannel"},
		{"raw_protocol_attempt.go", "rawProtocolAttemptWithGate", "copyHeadersToUpstream"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			file, err := parser.ParseFile(token.NewFileSet(), tc.file, nil, 0)
			if err != nil {
				t.Fatalf("parse production source: %v", err)
			}
			foundFunction, foundCall := false, false
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Name.Name != tc.function {
					continue
				}
				foundFunction = true
				ast.Inspect(fn.Body, func(node ast.Node) bool {
					call, ok := node.(*ast.CallExpr)
					if ok {
						if id, ok := call.Fun.(*ast.Ident); ok && id.Name == tc.callee {
							foundCall = true
						}
					}
					return true
				})
			}
			if !foundFunction || !foundCall {
				t.Errorf("required production call %s:%s -> %s missing (function=%v, call=%v)", tc.file, tc.function, tc.callee, foundFunction, foundCall)
			}
		})
	}
}
