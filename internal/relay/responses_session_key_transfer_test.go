package relay

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	openaiOutbound "github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
)

type keyTransferUpstream struct {
	server        *httptest.Server
	mu            sync.Mutex
	bodies        []string
	responseCalls int
}

func newKeyTransferUpstream(t *testing.T, responseID string) *keyTransferUpstream {
	t.Helper()
	u := &keyTransferUpstream{}
	u.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		u.bodies = append(u.bodies, string(body))
		u.mu.Unlock()
		if strings.Contains(r.URL.Path, "/compact") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"resp_transfer_compact","object":"response","created_at":123,"model":"gpt-5.6-sol","status":"completed","output":[],"usage":{"input_tokens":5,"output_tokens":1,"total_tokens":6}}`)
			return
		}
		u.mu.Lock()
		u.responseCalls++
		replyID := responseID
		if u.responseCalls > 2 {
			replyID = responseID + "_new_owner"
		}
		u.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w,
			`data: {"type":"response.created","response":{"id":"`+replyID+`","object":"response","created_at":123,"model":"gpt-5.6-sol","status":"in_progress","output":[]}}`+"\n\n"+
				`data: {"type":"response.completed","response":{"id":"`+replyID+`","object":"response","created_at":123,"model":"gpt-5.6-sol","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"OK"}]}],"usage":{"input_tokens":2,"input_tokens_details":{"cached_tokens":0},"output_tokens":1,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":3}}}`+"\n\n"+
				"data: [DONE]\n\n")
	}))
	t.Cleanup(u.server.Close)
	return u
}

func (u *keyTransferUpstream) capturedBodies() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.bodies...)
}

func createKeyTransferUser(t *testing.T, username string, role dbmodel.UserRole) dbmodel.User {
	t.Helper()
	user, err := op.UserCreate(dbmodel.UserCreateRequest{
		Username: username,
		Password: "key-transfer-password",
		Role:     role,
		Status:   dbmodel.UserStatusActive,
		Balance:  10,
	}, context.Background())
	if err != nil {
		t.Fatalf("create user %s: %v", username, err)
	}
	return user
}

func TestResponsesSessionKeyTransferBlocksOldOwnerCursorAndEncryptedContent(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	clearResponsesSessionCacheForTest()
	t.Cleanup(clearResponsesSessionCacheForTest)

	const responseID = "resp_transfer_a_round1"
	upstream := newKeyTransferUpstream(t, responseID)
	channel := createNeverPassthroughChannel(t, upstream.server.URL, "gpt-5.6-sol", nil)
	channelKeyID := reloadNeverPassthroughKeyID(t, ctx, channel.ID)

	admin := createKeyTransferUser(t, "mw26-transfer-admin", dbmodel.UserRoleAdmin)
	userA := createKeyTransferUser(t, "mw26-transfer-a", dbmodel.UserRoleUser)
	userB := createKeyTransferUser(t, "mw26-transfer-b", dbmodel.UserRoleUser)
	key := dbmodel.APIKey{UserID: userA.ID, Name: "mw26-transfer-key", APIKey: "sk-moxia-mw26-transfer-key", Enabled: true}
	if err := op.APIKeyCreate(&key, context.Background()); err != nil {
		t.Fatalf("create api key: %v", err)
	}

	rawNames, headers := neverPassthroughSessionHeaders()
	firstBody := `{"model":"gpt-5.6-sol","stream":true,"input":[{"type":"message","role":"user","content":"hello"}]}`
	rec := doNeverPassthroughRequestAs(t, "/v1/responses", firstBody, rawNames, headers, key.ID, userA.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner first round status=%d body=%s", rec.Code, rec.Body.String())
	}
	owner, ok := responsesSessionOwner(responseID)
	if !ok {
		t.Fatalf("expected response owner after owner first round")
	}
	if owner.ownerTokenID != key.ID || owner.ownerUserID != userA.ID || owner.channelID != channel.ID || owner.channelKeyID != channelKeyID {
		t.Fatalf("unexpected owner: %#v key=%d user=%d channel=%d keyID=%d", owner, key.ID, userA.ID, channel.ID, channelKeyID)
	}

	const encrypted = "gAAAAABtransfer_owner_a"
	secondBody := `{"model":"gpt-5.6-sol","stream":true,"previous_response_id":"` + responseID + `","input":[{"type":"reasoning","encrypted_content":"` + encrypted + `"},{"type":"message","role":"user","content":"continue"}]}`
	rec = doNeverPassthroughRequestAs(t, "/v1/responses", secondBody, rawNames, headers, key.ID, userA.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner second round status=%d body=%s", rec.Code, rec.Body.String())
	}
	bodies := upstream.capturedBodies()
	if len(bodies) != 2 || bodies[1] != secondBody {
		t.Fatalf("same owner second round must keep raw body:\n got=%q\nwant=%q", bodies[len(bodies)-1], secondBody)
	}

	keyRow, err := op.APIKeyGet(key.ID, ctx)
	if err != nil {
		t.Fatalf("get key before transfer: %v", err)
	}
	keyRow.UserID = userB.ID
	if err := op.APIKeyUpdate(&keyRow, admin, ctx); err != nil {
		t.Fatalf("transfer key to user B: %v", err)
	}
	transferred, err := op.APIKeyGet(key.ID, ctx)
	if err != nil || transferred.UserID != userB.ID {
		t.Fatalf("key transfer did not land: key=%+v err=%v", transferred, err)
	}

	rec = doNeverPassthroughRequestAs(t, "/v1/responses", secondBody, rawNames, headers, key.ID, transferred.UserID)
	if rec.Code != http.StatusOK {
		t.Fatalf("new owner responses status=%d body=%s", rec.Code, rec.Body.String())
	}
	bodies = upstream.capturedBodies()
	if len(bodies) != 3 {
		t.Fatalf("upstream calls=%d, want 3", len(bodies))
	}
	newOwnerBody := bodies[2]
	if strings.Contains(newOwnerBody, responseID) {
		t.Fatalf("transferred key's new owner received old cursor upstream: %s", newOwnerBody)
	}
	if strings.Contains(newOwnerBody, encrypted) {
		t.Fatalf("transferred key's new owner sent old encrypted content upstream: %s", newOwnerBody)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(newOwnerBody), &payload); err != nil {
		t.Fatalf("new owner upstream body invalid JSON: %v body=%s", err, newOwnerBody)
	}
	if _, exists := payload["previous_response_id"]; exists {
		t.Fatalf("new owner previous_response_id reached upstream: %s", newOwnerBody)
	}

	headers["accept"] = []string{"application/json"}
	compactBody := `{"model":"gpt-5.6-sol","previous_response_id":"` + responseID + `","input":[{"type":"reasoning","encrypted_content":"` + encrypted + `"},{"type":"message","role":"user","content":"compact this"}]}`
	rec = doNeverPassthroughRequestAs(t, "/v1/responses/compact", compactBody, rawNames, headers, key.ID, transferred.UserID)
	if rec.Code != http.StatusOK {
		t.Fatalf("new owner compact status=%d body=%s", rec.Code, rec.Body.String())
	}
	bodies = upstream.capturedBodies()
	if len(bodies) != 4 {
		t.Fatalf("upstream calls=%d, want 4", len(bodies))
	}
	compactSent := bodies[3]
	if strings.Contains(compactSent, responseID) {
		t.Fatalf("transferred key's new owner received old compact cursor upstream: %s", compactSent)
	}
	if strings.Contains(compactSent, encrypted) {
		t.Fatalf("transferred key's new owner sent old compact encrypted content upstream: %s", compactSent)
	}
	if err := json.Unmarshal([]byte(compactSent), &payload); err != nil {
		t.Fatalf("compact upstream body invalid JSON: %v body=%s", err, compactSent)
	}
	if _, exists := payload["previous_response_id"]; exists {
		t.Fatalf("new owner compact previous_response_id reached upstream: %s", compactSent)
	}
}

func TestResponsesSessionPersistentTranscriptRequiresKeyAndUserMatch(t *testing.T) {
	setupResponsesSessionDB(t)
	clearResponsesSessionCacheForTest()
	const responseID = "resp_transfer_persist"
	recordResponsesSessionOwned(context.Background(), responseID, 6, 7, 77, 11, "", responseSessionSourceResponses)
	recordResponsesSessionTranscriptOwned(responseID, []transformerModel.Message{
		{Role: "user", Content: textMessageContent("old owner secret")},
	}, nil, 77, 11)
	clearResponsesSessionCacheForTest()

	if history, ok := responsesSessionTranscript(responseID, 77, 22); ok || len(history) > 0 {
		t.Fatalf("same token but different user must not read transcript, ok=%v history=%#v", ok, history)
	}
	if _, ok, err := op.ResponseSessionTranscriptOwned(context.Background(), responseID, 77, 22); err != nil || ok {
		t.Fatalf("persistent store must reject same token with different user, ok=%v err=%v", ok, err)
	}
	history, ok := responsesSessionTranscript(responseID, 77, 11)
	if !ok || len(history) == 0 {
		t.Fatalf("matching key and user must read transcript, ok=%v history=%#v", ok, history)
	}

	const legacyID = "resp_transfer_legacy"
	recordResponsesSessionOwned(context.Background(), legacyID, 6, 7, 0, 0, "", responseSessionSourceResponses)
	recordResponsesSessionTranscriptOwned(legacyID, []transformerModel.Message{
		{Role: "user", Content: textMessageContent("legacy transcript")},
	}, nil, 0, 0)
	clearResponsesSessionCacheForTest()
	if _, ok, err := op.ResponseSessionTranscriptOwned(context.Background(), legacyID, 123, 456); err != nil || ok {
		t.Fatalf("legacy 0/0 transcript must be rejected (fail-closed), ok=%v err=%v", ok, err)
	}
}

func TestPrepareResponsesSessionCursorStripsForeignOwnerEncryptedContent(t *testing.T) {
	clearResponsesSessionCacheForTest()
	previous := "resp_transfer_cursor_strip"
	encrypted := "gAAAAABtransfer_strip"
	recordResponsesSessionOwned(context.Background(), previous, 6, 7, 100, 11, "", responseSessionSourceResponses)
	req := &transformerModel.InternalLLMRequest{
		PreviousResponseID: &previous,
		Messages: []transformerModel.Message{{
			Role:               "assistant",
			ReasoningSignature: &encrypted,
		}},
		ResponsesInputRaw: []byte(`[{"type":"reasoning","encrypted_content":"gAAAAABtransfer_strip"},{"type":"message","role":"user","content":"hi"}]`),
	}
	ra := &relayAttempt{
		relayRequest: &relayRequest{
			inboundType:     inbound.InboundTypeOpenAIResponse,
			internalRequest: req,
			apiKeyID:        100,
			userID:          22,
		},
		channel: &dbmodel.Channel{ID: 6, Type: outbound.OutboundTypeOpenAIResponse},
		usedKey: dbmodel.ChannelKey{ID: 7},
	}
	ra.prepareResponsesSessionCursor(&openaiOutbound.ResponseOutbound{})
	if req.PreviousResponseID != nil {
		t.Fatalf("foreign user cursor must be dropped, got %#v", req.PreviousResponseID)
	}
	if req.Messages[0].ReasoningSignature != nil {
		t.Fatalf("foreign user encrypted content must be stripped, got %#v", req.Messages[0].ReasoningSignature)
	}
	if strings.Contains(string(req.ResponsesInputRaw), encrypted) {
		t.Fatalf("foreign user raw encrypted content survived: %s", req.ResponsesInputRaw)
	}
}
