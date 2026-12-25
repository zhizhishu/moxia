package relay

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func TestWave3P2TurnStateRequiresTurnIDOriginProtocolAndRawEndpoint(t *testing.T) {
	ctx := setupRelayChannelGateDB(t)
	resetCodexTurnStateStoreForTest()
	t.Cleanup(resetCodexTurnStateStoreForTest)
	channel := dbmodel.Channel{
		Name: "turn-state-scope", Type: outbound.OutboundTypeOpenAIResponse, Enabled: true, Model: "gpt-5.6-sol",
		BaseUrls: []dbmodel.BaseUrl{{URL: "https://upstream.example"}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "scope-key"}},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	reloaded, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || reloaded == nil || len(reloaded.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, reloaded)
	}
	base := codexTurnStateScope{
		userID: 1, apiKeyID: 2, sessionKey: "s", turnID: "turn",
		channelID: reloaded.ID, channelKeyID: reloaded.Keys[0].ID,
		credentialGeneration: reloaded.Keys[0].CredentialGeneration,
		origin:               "https://upstream.example", protocol: codexTurnStateProtocolResponses,
	}
	if !base.valid() {
		t.Fatal("complete scope must be valid")
	}
	for _, mutate := range []func(*codexTurnStateScope){
		func(s *codexTurnStateScope) { s.turnID = "" },
		func(s *codexTurnStateScope) { s.origin = "" },
		func(s *codexTurnStateScope) { s.protocol = "" },
	} {
		bad := base
		mutate(&bad)
		if bad.valid() {
			t.Fatalf("scope with missing identity field must be invalid: %+v", bad)
		}
		codexTurnStatePut(bad, "value")
	}
	codexTurnStateStore.Lock()
	entries := len(codexTurnStateStore.items)
	codexTurnStateStore.Unlock()
	if entries != 0 {
		t.Fatalf("invalid scopes stored %d entries", entries)
	}

	// Positive control: a valid published key must hit the original entry before
	// each single-dimension mutation is proven to miss.
	codexTurnStatePut(base, "opaque")
	if value, ok := codexTurnStateLookup(base); !ok || value != "opaque" {
		t.Fatalf("positive cache lookup failed: value=%q ok=%v", value, ok)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*codexTurnStateScope)
	}{
		{"user", func(s *codexTurnStateScope) { s.userID++ }},
		{"api_key", func(s *codexTurnStateScope) { s.apiKeyID++ }},
		{"session", func(s *codexTurnStateScope) { s.sessionKey = "other-session" }},
		{"turn", func(s *codexTurnStateScope) { s.turnID = "other-turn" }},
		{"channel", func(s *codexTurnStateScope) { s.channelID++ }},
		{"channel_key", func(s *codexTurnStateScope) { s.channelKeyID++ }},
		{"credential_generation", func(s *codexTurnStateScope) { s.credentialGeneration++ }},
		{"origin", func(s *codexTurnStateScope) { s.origin = "https://other.example" }},
		{"protocol", func(s *codexTurnStateScope) { s.protocol = "openai_chat" }},
	} {
		other := base
		tc.mutate(&other)
		if value, ok := codexTurnStateLookup(other); ok {
			t.Fatalf("dimension %s inherited state %q", tc.name, value)
		}
	}
	if value, ok := codexTurnStateLookup(base); !ok || value != "opaque" {
		t.Fatalf("original entry was lost after negative checks: value=%q ok=%v", value, ok)
	}

	// Raw turn-state is gated to the Responses compact endpoint only.
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/completions", nil)
	c.Request.Header.Set("Session-Id", "raw-session")
	c.Request.Header.Set("X-Codex-Turn-Metadata", `{"turn_id":"raw-turn"}`)
	rawChannel := &dbmodel.Channel{ID: 8, Type: outbound.OutboundTypeOpenAIResponse, Enabled: true, BaseUrls: []dbmodel.BaseUrl{{URL: "https://upstream.example"}}, Keys: []dbmodel.ChannelKey{{ID: 9, Enabled: true, ChannelKey: "k"}}}
	metrics := &rawProtocolRelayMetrics{APIKeyID: 2, UserID: 1}
	if _, ok := rawCodexTurnStateScope(c, nil, rawChannel, 9, "k", metrics, "", RawProtocolOptions{Endpoint: "/completions", Name: "completions"}, "https://upstream.example/v1/completions"); ok {
		t.Fatal("non-Responses raw endpoint must not load turn-state scope")
	}
}

func TestWave3P2TurnStateRejectsLateCommitAfterKeyDeletion(t *testing.T) {
	ctx := setupRelayChannelGateDB(t)
	key, user := seedRelayTestPrincipal(t)
	resetCodexTurnStateStoreForTest()
	t.Cleanup(resetCodexTurnStateStoreForTest)
	channel := dbmodel.Channel{
		Name: "turn-state-delete-key", Type: outbound.OutboundTypeOpenAIResponse, Enabled: true, Model: "gpt-5.6-sol",
		BaseUrls: []dbmodel.BaseUrl{{URL: "https://upstream.example"}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "delete-me"}},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	reloaded, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || reloaded == nil || len(reloaded.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, reloaded)
	}
	makeAttempt := func() *relayAttempt {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		c.Request.Header.Set("X-Codex-Turn-Metadata", `{"turn_id":"turn-delete"}`)
		return &relayAttempt{
			relayRequest: &relayRequest{
				c: c, apiKeyID: key.ID, userID: user.ID,
				clientSessionKey: "delete-session", clientSessionSource: "header:Session-Id",
				internalRequest: &transformerModel.InternalLLMRequest{},
			},
			channel:              reloaded,
			usedKey:              reloaded.Keys[0],
			codexTurnStateStaged: "opaque-late",
		}
	}
	scope, ok := makeAttempt().codexTurnStateScope()
	if !ok {
		t.Fatal("expected valid turn-state scope before deletion")
	}
	// Delete the key while the response is in flight.
	rev := reloaded.ConfigRevision
	if _, err := op.ChannelUpdate(&dbmodel.ChannelUpdateRequest{
		ID: reloaded.ID, ExpectedRevision: &rev,
		KeysToDelete: []int{reloaded.Keys[0].ID},
	}, ctx); err != nil {
		t.Fatalf("delete key: %v", err)
	}
	makeAttempt().commitCodexTurnState()
	if value, ok := codexTurnStateLookup(scope); ok {
		t.Fatalf("late commit after key deletion was stored: %q", value)
	}
}
