package modeltest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/modelverify"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// Exercise the relay, not just its synthetic inbound body. Deliberately reject
// the effort: a creative request must never retry without the user's selection.
func TestCreativeThinkingDefaultsReachUpstream(t *testing.T) {
	ctx := setupModelTestDB(t)
	chat, responses := outbound.OutboundTypeOpenAIChat, outbound.OutboundTypeOpenAIResponse
	anthropic, gemini := outbound.OutboundTypeAnthropic, outbound.OutboundTypeGemini
	type tc struct {
		name, model, effort string
		typ                 outbound.OutboundType
		effective           string
		fields              map[string]any // nil means absent; paths refer to wire JSON
	}
	cases := []tc{
		{"chat-default", "deepseek-v4-pro", "", chat, "high", map[string]any{"reasoning_effort": "high", "thinking.type": "enabled"}},
		{"chat-off", "deepseek-v4-pro", "off", chat, "off", map[string]any{"reasoning_effort": "none", "thinking.type": "disabled"}},
		{"chat-glm", "glm-4.6", "high", chat, "enabled", map[string]any{"thinking.type": "enabled", "reasoning_effort": nil}},
		{"chat-kimi", "kimi-k3", "xhigh", chat, "max", map[string]any{"thinking.effort": "max", "reasoning_effort": nil}},
		{"chat-reasoner", "deepseek-reasoner", "max", chat, "unsupported", map[string]any{"reasoning_effort": nil, "thinking": nil}},
		{"chat-4o", "gpt-4o-mini", "max", chat, "unsupported", map[string]any{"reasoning_effort": nil}},
		{"chat-ordinary", "gpt-4o-mini", "ordinary", chat, "", map[string]any{"reasoning_effort": nil}},
		{"responses-off", "gpt-5-codex", "off", responses, "off", map[string]any{"reasoning.effort": "none"}},
		{"responses-detail", "gpt-5-mini", "high", responses, "high", map[string]any{"reasoning.effort": "high", "text.verbosity": "medium"}},
		{"responses-high", "gpt-5-codex", "", responses, "high", map[string]any{"reasoning.effort": "high", "text.verbosity": "medium"}},
		{"responses-astra", "gpt-6-astra", "low", responses, "low", map[string]any{"text.verbosity": "medium"}},
		{"responses-sol", "gpt-6.2-sol", "high", responses, "high", map[string]any{"text.verbosity": "medium"}},
		{"responses-6.3-astra-max", "gpt-6.3-astra", "max", responses, "max", map[string]any{"reasoning.effort": "max", "text.verbosity": "medium"}},
		{"responses-chat", "gpt-5-chat-latest", "high", responses, "unsupported", map[string]any{"text.verbosity": nil}},
		{"responses-o3", "o3", "high", responses, "high", map[string]any{"text.verbosity": nil}},
		{"responses-grok", "grok-4", "high", responses, "high", map[string]any{"text.verbosity": nil}},
		{"chat-override", "deepseek-v4-pro", "high", chat, "", map[string]any{"reasoning_effort": "low"}},
		{"anthropic-lookalike", "not-claude-sonnet-4", "max", anthropic, "unsupported", map[string]any{"thinking": nil}},
		{"anthropic-next-number", "claude-sonnet-40", "high", anthropic, "unsupported", map[string]any{"thinking": nil}},
		{"anthropic-adaptive", "claude-opus-4-6", "xhigh", anthropic, "high", map[string]any{"thinking.type": "adaptive", "output_config.effort": "high", "thinking.budget_tokens": nil}},
		{"anthropic-lowest", "claude-opus-5-5", "off", anthropic, "low", map[string]any{"thinking.type": "adaptive", "output_config.effort": "low"}},
		{"anthropic-manual", "claude-sonnet-4-5", "max", anthropic, "budget:24576", map[string]any{"thinking.type": "enabled", "thinking.budget_tokens": float64(24576), "max_tokens": float64(32000)}},
		{"gemini-flash-off", "gemini-2.5-flash", "off", gemini, "off", map[string]any{"generationConfig.thinkingConfig.thinkingBudget": float64(0), "generationConfig.thinkingConfig.thinkingLevel": nil}},
		{"gemini-pro-off", "gemini-2.5-pro", "off", gemini, "unsupported", map[string]any{"generationConfig.thinkingConfig": nil}},
		{"gemini-default", "gemini-2.5-pro", "", gemini, "budget:24576", map[string]any{"generationConfig.thinkingConfig.thinkingBudget": float64(24576), "generationConfig.thinkingConfig.includeThoughts": true}},
		{"gemini-max", "gemini-2.5-pro", "max", gemini, "budget:32768", map[string]any{"generationConfig.thinkingConfig.thinkingBudget": float64(32768)}},
		{"gemini-minimal", "gemini-3-flash", "off", gemini, "minimal", map[string]any{"generationConfig.thinkingConfig.thinkingLevel": "MINIMAL", "generationConfig.thinkingConfig.thinkingBudget": nil}},
		{"gemini-pro-lowest", "gemini-3-pro", "off", gemini, "low", map[string]any{"generationConfig.thinkingConfig.thinkingLevel": "LOW"}},
		{"gemini-hydrogen", "gemini-4-hydrogen", "max", gemini, "xhigh", map[string]any{"generationConfig.thinkingConfig.thinkingLevel": "XHIGH", "generationConfig.thinkingConfig.thinkingBudget": nil}},
		{"gemini-old", "gemini-1.5-pro", "high", gemini, "unsupported", map[string]any{"generationConfig.thinkingConfig": nil}},
	}
	for _, effort := range []string{"low", "medium", "high", "xhigh", "max"} {
		cases = append(cases, tc{"responses-" + effort + "-explicit", "gpt-5-codex", effort, responses, effort, map[string]any{"reasoning.effort": effort}})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bodies := make(chan map[string]any, 4)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("decode upstream request: %v", err)
				}
				select {
				case bodies <- body:
				default:
					t.Error("too many upstream requests")
				}
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"unsupported reasoning effort"}}`))
			}))
			t.Cleanup(upstream.Close)
			channel := dbmodel.Channel{
				Name: "creative-thinking-" + c.name, Type: c.typ,
				BaseUrls:     []dbmodel.BaseUrl{{URL: upstream.URL}},
				Keys:         []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "local-test"}},
				Cloak:        dbmodel.ChannelCloak{Mode: "never"},
				ModelMapping: map[string]string{"drawing-model": c.model},
			}
			if c.name == "chat-override" {
				override := `{"reasoning_effort":"low"}`
				channel.ParamOverride = &override
			}
			if err := op.ChannelCreate(&channel, ctx); err != nil {
				t.Fatal(err)
			}
			endpoint := map[outbound.OutboundType]string{chat: "openai_chat", responses: "openai_responses", anthropic: "anthropic_messages", gemini: "gemini_generate_content"}[c.typ]
			sender, err := NewRelaySender(channel, "drawing-model", endpoint)
			if err != nil {
				t.Fatal(err)
			}
			if c.effort != "ordinary" {
				sender.SetCreativeThinkingEffort(c.effort)
			}
			_, _ = sender.Ask(ctx, modelverify.Ask{Prompt: "画一只猫"})
			if got := len(bodies); got != 1 {
				t.Fatalf("upstream requests = %d, want exactly one", got)
			}
			body := <-bodies
			for path, want := range c.fields {
				var got any = body
				for _, k := range strings.Split(path, ".") {
					obj, _ := got.(map[string]any)
					got = obj[k]
				}
				if got != want {
					t.Errorf("%s = %v, want %v; body=%v", path, got, want, body)
				}
			}
			if got := sender.LastCreativeEffectiveEffort(); got != c.effective {
				t.Errorf("effective = %q, want %q", got, c.effective)
			}
			if sender.LastThinkingOffRejected() {
				t.Error("unexpected thinking-off retry")
			}
		})
	}
}
