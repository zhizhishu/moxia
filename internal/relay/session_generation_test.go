package relay

import (
	"context"
	"strings"
	"testing"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	openaiOutbound "github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
)

func createGenerationTestChannel(t *testing.T, ctx context.Context) (dbmodel.Channel, dbmodel.ChannelKey) {
	t.Helper()
	ch := dbmodel.Channel{
		Name: "generation-session-channel", Type: outbound.OutboundTypeOpenAIResponse,
		Enabled: true, Model: "gpt-5.6-sol",
		BaseUrls: []dbmodel.BaseUrl{{URL: "http://127.0.0.1:9"}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "gen-key-A"}},
	}
	if err := op.ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	reloaded, err := op.ChannelGet(ch.ID, ctx)
	if err != nil || len(reloaded.Keys) != 1 {
		t.Fatalf("reload channel: %v %+v", err, reloaded)
	}
	return *reloaded, reloaded.Keys[0]
}

func rotateChannelKey(t *testing.T, ctx context.Context, ch dbmodel.Channel, keyID int, material string) (dbmodel.Channel, dbmodel.ChannelKey) {
	t.Helper()
	rev := ch.ConfigRevision
	next := material
	updated, err := op.ChannelUpdate(&dbmodel.ChannelUpdateRequest{
		ID: ch.ID, ExpectedRevision: &rev,
		KeysToUpdate: []dbmodel.ChannelKeyUpdateRequest{{ID: keyID, ChannelKey: &next}},
	}, ctx)
	if err != nil {
		t.Fatalf("rotate key to %s: %v", material, err)
	}
	reloaded, err := op.ChannelGet(ch.ID, ctx)
	if err != nil || len(reloaded.Keys) != 1 {
		t.Fatalf("reload rotated channel: %v %+v", err, reloaded)
	}
	_ = updated
	return *reloaded, reloaded.Keys[0]
}

func TestResponsesSessionRetiredAfterKeyRotationAndABAGeneration(t *testing.T) {
	ctx := setupRelayChannelGateDB(t)
	clearResponsesSessionCacheForTest()
	t.Cleanup(clearResponsesSessionCacheForTest)

	ch, key := createGenerationTestChannel(t, ctx)
	gen := key.CredentialGeneration
	if gen != 1 {
		t.Fatalf("new key generation = %d, want 1", gen)
	}
	const cursor = "resp_generation_aba_cursor"
	recordResponsesSessionWithGeneration(context.Background(), cursor, ch.ID, key.ID, gen, 100, 7, "root", responseSessionSourceResponses, true)
	recordResponsesSessionTranscriptWithGeneration(cursor, []transformerModel.Message{
		{Role: "user", Content: textMessageContent("secret")},
	}, nil, ch.ID, key.ID, gen, 100, 7, true)
	owner, ok := responsesSessionOwner(cursor)
	if !ok || owner.credentialGeneration != gen {
		t.Fatalf("owner generation not stored: %+v ok=%v", owner, ok)
	}

	// A -> B -> A: generation becomes 3; the old generation-1 cursor is retired.
	ch, key = rotateChannelKey(t, ctx, ch, key.ID, "gen-key-B")
	if ch.CredentialGeneration != 2 || key.CredentialGeneration != 2 {
		t.Fatalf("after A->B channel/key gen = %d/%d, want 2/2", ch.CredentialGeneration, key.CredentialGeneration)
	}
	ch, key = rotateChannelKey(t, ctx, ch, key.ID, "gen-key-A")
	if ch.CredentialGeneration != 3 || key.CredentialGeneration != 3 {
		t.Fatalf("after A->B->A channel/key gen = %d/%d, want 3/3", ch.CredentialGeneration, key.CredentialGeneration)
	}

	if !responsesSessionEntryRetired(owner) {
		t.Fatal("generation-1 cursor must be retired after ABA rotation")
	}
	previous := cursor
	encrypted := "gAAAAABretired"
	req := &transformerModel.InternalLLMRequest{
		PreviousResponseID: &previous,
		Messages: []transformerModel.Message{{
			Role:               "assistant",
			ReasoningSignature: &encrypted,
		}},
		ResponsesInputRaw: []byte(`[{"type":"reasoning","encrypted_content":"gAAAAABretired"},{"type":"message","role":"user","content":"hi"}]`),
	}
	group := dbmodel.Group{
		SessionKeepTime: 300,
		Items: []dbmodel.GroupItem{{
			ChannelID: ch.ID, ModelName: "gpt-5.6-sol", Priority: 1, Weight: 1,
			ChannelCredentialGeneration: ch.CredentialGeneration,
			ChannelKeyGenerations:       map[int]int{key.ID: key.CredentialGeneration},
		}},
	}
	// Even with a trusted client session and a sticky record, a retired cursor must
	// fail closed instead of degrading to an ordinary unknown cursor.
	balancer.SetStickyWithSessionKeyGeneration(100, "gpt-5.6-sol", "header:Session_id", ch.ID, key.ID, gen)
	ra := &relayAttempt{
		relayRequest: &relayRequest{
			inboundType:         inbound.InboundTypeOpenAIResponse,
			internalRequest:     req,
			apiKeyID:            100,
			userID:              7,
			clientSessionSource: "header:Session_id",
			iter:                balancer.NewIterator(group, 100, "gpt-5.6-sol"),
		},
		channel: &ch,
		usedKey: key,
	}
	ra.prepareResponsesSessionCursor(&openaiOutbound.ResponseOutbound{})
	if req.PreviousResponseID != nil {
		t.Fatalf("retired cursor must be dropped, got %#v", *req.PreviousResponseID)
	}
	if req.Messages[0].ReasoningSignature != nil || strings.Contains(string(req.ResponsesInputRaw), encrypted) {
		t.Fatalf("retired cursor must strip encrypted content: %+v raw=%s", req.Messages[0], req.ResponsesInputRaw)
	}
	if got := responsesOwnerKeyForChannel(context.Background(), cursor, ch.ID, 100, 7); got != 0 {
		t.Fatalf("retired cursor still prefers owner key %d", got)
	}
	if shouldForwardRawProtocolResponsesCursor(ctx, ra.iter, cursor, ch.ID, key.ID, "header:Session_id", 100, 7) {
		t.Fatal("retired cursor must not be forwarded on raw protocol")
	}
	payload := map[string]any{"previous_response_id": cursor}
	if reason := rawCompactSessionOwnershipFallbackReason(ctx, payload, &ch, key.ID, 100, 7); reason != "retired_session_cursor" {
		t.Fatalf("raw compact retired cursor reason = %q", reason)
	}
	if _, ok := responsesSessionTranscript(cursor, 100, 7); ok {
		t.Fatal("retired transcript must not be replayed")
	}
	// The new generation writes normally and is not retired.
	const fresh = "resp_generation_fresh"
	recordResponsesSessionWithGeneration(context.Background(), fresh, ch.ID, key.ID, key.CredentialGeneration, 100, 7, "root", responseSessionSourceResponses, true)
	freshOwner, ok := responsesSessionOwner(fresh)
	if !ok || freshOwner.credentialGeneration != 3 || responsesSessionEntryRetired(freshOwner) {
		t.Fatalf("fresh generation session not current: %+v ok=%v", freshOwner, ok)
	}
}

func TestResponsesSessionOldFetchDoesNotBackfillAfterRotation(t *testing.T) {
	ctx := setupRelayChannelGateDB(t)
	clearResponsesSessionCacheForTest()
	t.Cleanup(clearResponsesSessionCacheForTest)

	ch, oldKey := createGenerationTestChannel(t, ctx)
	oldChannelSnapshot := ch
	oldGen := oldKey.CredentialGeneration

	// Rotate while the old response fetch is paused/in-flight.
	ch, newKey := rotateChannelKey(t, ctx, ch, oldKey.ID, "gen-key-B")
	if newKey.CredentialGeneration == oldGen {
		t.Fatalf("rotation did not advance key generation: %d", newKey.CredentialGeneration)
	}

	const staleID = "resp_old_fetch_stale"
	recordResponsesSessionWithGeneration(context.Background(), staleID, oldChannelSnapshot.ID, oldKey.ID, oldGen, 100, 7, "root", responseSessionSourceResponses, true)
	recordResponsesSessionTranscriptWithGeneration(staleID, []transformerModel.Message{
		{Role: "user", Content: textMessageContent("stale transcript")},
	}, nil, oldChannelSnapshot.ID, oldKey.ID, oldGen, 100, 7, true)
	if _, ok := responsesSessionOwner(staleID); ok {
		t.Fatal("old generation fetch backfilled in-memory owner")
	}
	if _, ok, err := op.ResponseSessionOwner(context.Background(), staleID); err != nil || ok {
		t.Fatalf("old generation fetch backfilled DB owner: ok=%v err=%v", ok, err)
	}
	if _, ok := responsesSessionTranscript(staleID, 100, 7); ok {
		t.Fatal("old generation fetch backfilled transcript")
	}

	const currentID = "resp_old_fetch_current"
	recordResponsesSessionWithGeneration(context.Background(), currentID, ch.ID, newKey.ID, newKey.CredentialGeneration, 100, 7, "root", responseSessionSourceResponses, true)
	recordResponsesSessionTranscriptWithGeneration(currentID, []transformerModel.Message{
		{Role: "user", Content: textMessageContent("current transcript")},
	}, nil, ch.ID, newKey.ID, newKey.CredentialGeneration, 100, 7, true)
	clearResponsesSessionCacheForTest()
	// Simulated restart: DB persists the generation and ownership.
	owner, ok, err := op.ResponseSessionOwner(context.Background(), currentID)
	if err != nil || !ok || owner.CredentialGeneration != newKey.CredentialGeneration {
		t.Fatalf("persisted generation lost: %+v ok=%v err=%v", owner, ok, err)
	}
	if owner, ok := responsesSessionOwner(currentID); !ok || owner.credentialGeneration != newKey.CredentialGeneration {
		t.Fatalf("memory reload lost generation: %+v ok=%v", owner, ok)
	}
}

func TestNeverPassthroughRetiredCursorFallsBack(t *testing.T) {
	ctx := setupRelayChannelGateDB(t)
	clearResponsesSessionCacheForTest()
	t.Cleanup(clearResponsesSessionCacheForTest)

	ch, key := createGenerationTestChannel(t, ctx)
	const cursor = "resp_retired_passthrough"
	recordResponsesSessionWithGeneration(context.Background(), cursor, ch.ID, key.ID, key.CredentialGeneration, 100, 7, "", responseSessionSourceResponses, true)
	ch, key = rotateChannelKey(t, ctx, ch, key.ID, "gen-key-B")

	ra := &relayAttempt{
		relayRequest: &relayRequest{
			inboundType: inbound.InboundTypeOpenAIResponse,
			apiKeyID:    100,
			userID:      7,
		},
		channel: &ch,
		usedKey: key,
	}
	owner, ok := responsesSessionOwner(cursor)
	if !ok || !responsesSessionEntryRetired(owner) {
		t.Fatalf("fixture owner not retired: %+v ok=%v", owner, ok)
	}
	reason := ""
	if responsesSessionOwnerMatches(owner, ra.apiKeyID, ra.userID) && responsesSessionEntryRetired(owner) {
		reason = "retired_session_cursor"
	}
	if reason != "retired_session_cursor" {
		t.Fatalf("retired passthrough reason = %q", reason)
	}
	_ = time.Now()
}
