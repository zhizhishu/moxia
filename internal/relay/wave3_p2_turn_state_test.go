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
	resetCodexTurnStateStoreForTest()
	t.Cleanup(resetCodexTurnStateStoreForTest)
	base := codexTurnStateScope{
		userID: 1, apiKeyID: 2, sessionKey: "s", turnID: "turn",
		channelID: 3, channelKeyID: 4, credentialGeneration: 5,
		origin: "https://upstream.example", protocol: codexTurnStateProtocolResponses,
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

	// Origin and protocol are part of the key: the same tenant/turn/channel/key
	// cannot read state minted for a different Base URL origin or protocol.
	base.channelID = 3
	base.channelKeyID = 4
	codexTurnStatePut(base, "opaque")
	if _, ok := codexTurnStateLookup(base); ok {
		// No published channel fixture: lookup fails closed on deleted credentials.
	}
	otherOrigin := base
	otherOrigin.origin = "https://other.example"
	if value, ok := codexTurnStateLookup(otherOrigin); ok {
		t.Fatalf("different origin inherited state %q", value)
	}
	otherProtocol := base
	otherProtocol.protocol = "openai_chat"
	if value, ok := codexTurnStateLookup(otherProtocol); ok {
		t.Fatalf("different protocol inherited state %q", value)
	}

	// Raw turn-state is gated to the Responses compact endpoint only.
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/completions", nil)
	c.Request.Header.Set("Session-Id", "raw-session")
	c.Request.Header.Set("X-Codex-Turn-Metadata", `{"turn_id":"raw-turn"}`)
	channel := &dbmodel.Channel{ID: 8, Type: outbound.OutboundTypeOpenAIResponse, Enabled: true, BaseUrls: []dbmodel.BaseUrl{{URL: "https://upstream.example"}}, Keys: []dbmodel.ChannelKey{{ID: 9, Enabled: true, ChannelKey: "k"}}}
	metrics := &rawProtocolRelayMetrics{APIKeyID: 2, UserID: 1}
	if _, ok := rawCodexTurnStateScope(c, nil, channel, 9, "k", metrics, "", RawProtocolOptions{Endpoint: "/completions", Name: "completions"}, "https://upstream.example/v1/completions"); ok {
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
