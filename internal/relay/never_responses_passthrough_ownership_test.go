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
	"github.com/zhizhishu/moxia/internal/requestctx"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
)

func doNeverPassthroughRequestAs(t *testing.T, path, rawBody string, rawNames []string, headers map[string][]string, apiKeyID, userID int) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(rawBody))
	for name, values := range headers {
		for _, value := range values {
			req.Header.Add(name, value)
		}
	}
	req = req.WithContext(requestctx.WithRawHeaderNames(req.Context(), rawNames))
	c.Request = req
	c.Set("api_key_id", apiKeyID)
	c.Set("user_id", userID)
	c.Set("request_ip", "127.0.0.1")
	if strings.HasSuffix(path, "/responses/compact") {
		RawProtocolHandler(RawProtocolOptions{Endpoint: "/responses/compact", Name: "responses_compact", NonBilling: true}, c)
	} else {
		Handler(inbound.InboundTypeOpenAIResponse, c)
	}
	return rec
}

func neverPassthroughSessionHeaders() ([]string, map[string][]string) {
	rawNames := []string{"content-type", "authorization", "accept", "user-agent", "host", "content-length"}
	headers := map[string][]string{
		"content-type":  {"application/json"},
		"authorization": {"Bearer " + neverPassthroughClientKey},
		"accept":        {"text/event-stream"},
		"user-agent":    {"mw26_wire/0.180.0"},
	}
	return rawNames, headers
}

func createNeverPassthroughTestKey(t *testing.T, username, keyName string) (int, int) {
	t.Helper()
	user, err := op.UserCreate(dbmodel.UserCreateRequest{
		Username: username,
		Password: "never-passthrough-password",
		Role:     dbmodel.UserRoleUser,
		Status:   dbmodel.UserStatusActive,
		Balance:  10,
	}, context.Background())
	if err != nil {
		t.Fatalf("create user %s: %v", username, err)
	}
	key := dbmodel.APIKey{UserID: user.ID, Name: keyName, APIKey: "sk-moxia-" + keyName, Enabled: true}
	if err := op.APIKeyCreate(&key, context.Background()); err != nil {
		t.Fatalf("create api key %s: %v", keyName, err)
	}
	return key.ID, user.ID
}

func reloadNeverPassthroughKeyID(t *testing.T, ctx context.Context, channelID int) int {
	t.Helper()
	reloaded, err := op.ChannelGet(channelID, ctx)
	if err != nil {
		t.Fatalf("reload channel %d: %v", channelID, err)
	}
	if len(reloaded.Keys) == 0 || reloaded.Keys[0].ID == 0 {
		t.Fatalf("channel %d has no key id: %#v", channelID, reloaded.Keys)
	}
	return reloaded.Keys[0].ID
}

func TestNeverResponsesPassthroughSessionOwnershipKeepsSameOwnerBytes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	clearResponsesSessionCacheForTest()
	t.Cleanup(clearResponsesSessionCacheForTest)

	upstream := newProdWireUpstream(t, prodWireResponsesSSEReply)
	channel := createNeverPassthroughChannel(t, upstream.baseURL(), "gpt-5.6-sol", nil)
	keyID := reloadNeverPassthroughKeyID(t, ctx, channel.ID)

	ownerKeyID, ownerUserID := createNeverPassthroughTestKey(t, "mw26-never-owner-a", "mw26-never-owner-a-key")
	const cursor = "resp_owner_a_main_same"
	const encrypted = "gAAAAABownerA_main_same"
	recordResponsesSessionOwned(context.Background(), cursor, channel.ID, keyID, ownerKeyID, ownerUserID, "", responseSessionSourceResponses)

	rawNames, headers := neverPassthroughSessionHeaders()
	rawBody := `{"model":"gpt-5.6-sol","stream":true,"previous_response_id":"` + cursor + `","input":[{"type":"reasoning","encrypted_content":"` + encrypted + `"},{"type":"message","role":"user","content":"continue"}]}`

	rec := doNeverPassthroughRequestAs(t, "/v1/responses", rawBody, rawNames, headers, ownerKeyID, ownerUserID)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner status=%d body=%s", rec.Code, rec.Body.String())
	}
	shots := upstream.captured()
	if len(shots) != 1 {
		t.Fatalf("upstream calls=%d, want 1", len(shots))
	}
	if string(shots[0].body) != rawBody {
		t.Fatalf("same owner/channel/key raw body changed:\n got=%q\nwant=%q", string(shots[0].body), rawBody)
	}
}

func TestNeverResponsesPassthroughSessionOwnershipDropsForeignOwnerData(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	clearResponsesSessionCacheForTest()
	t.Cleanup(clearResponsesSessionCacheForTest)

	upstream := newProdWireUpstream(t, prodWireResponsesSSEReply)
	channel := createNeverPassthroughChannel(t, upstream.baseURL(), "gpt-5.6-sol", nil)
	keyID := reloadNeverPassthroughKeyID(t, ctx, channel.ID)

	ownerKeyID, ownerUserID := createNeverPassthroughTestKey(t, "mw26-never-owner-a", "mw26-never-owner-a-key")
	borrowerKeyID, borrowerUserID := createNeverPassthroughTestKey(t, "mw26-never-borrower-b", "mw26-never-borrower-b-key")
	const cursor = "resp_owner_a_main_foreign"
	const encrypted = "gAAAAABownerA_main_foreign"
	recordResponsesSessionOwned(context.Background(), cursor, channel.ID, keyID, ownerKeyID, ownerUserID, "", responseSessionSourceResponses)

	rawNames, headers := neverPassthroughSessionHeaders()
	rawBody := `{"model":"gpt-5.6-sol","stream":true,"previous_response_id":"` + cursor + `","input":[{"type":"reasoning","encrypted_content":"` + encrypted + `"},{"type":"message","role":"user","content":"continue"}]}`

	// User B borrows user A's cursor + encrypted reasoning item: neither may reach upstream.
	rec := doNeverPassthroughRequestAs(t, "/v1/responses", rawBody, rawNames, headers, borrowerKeyID, borrowerUserID)
	if rec.Code != http.StatusOK {
		t.Fatalf("foreign tenant status=%d body=%s", rec.Code, rec.Body.String())
	}
	shots := upstream.captured()
	if len(shots) != 1 {
		t.Fatalf("upstream calls=%d, want 1", len(shots))
	}
	body := string(shots[0].body)
	if strings.Contains(body, cursor) {
		t.Fatalf("foreign tenant cursor reached upstream: %s", body)
	}
	if strings.Contains(body, encrypted) {
		t.Fatalf("foreign tenant encrypted content reached upstream: %s", body)
	}
	var payload map[string]any
	if err := json.Unmarshal(shots[0].body, &payload); err != nil {
		t.Fatalf("fallback upstream body invalid JSON: %v body=%s", err, body)
	}
	if _, ok := payload["previous_response_id"]; ok {
		t.Fatalf("foreign tenant previous_response_id reached upstream: %s", body)
	}
}

func TestNeverResponsesPassthroughSessionOwnershipDropsOtherChannelKeyData(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	clearResponsesSessionCacheForTest()
	t.Cleanup(clearResponsesSessionCacheForTest)

	upstream := newProdWireUpstream(t, prodWireResponsesSSEReply)
	channel := createNeverPassthroughChannel(t, upstream.baseURL(), "gpt-5.6-sol", nil)
	keyID := reloadNeverPassthroughKeyID(t, ctx, channel.ID)

	ownerKeyID, ownerUserID := createNeverPassthroughTestKey(t, "mw26-never-owner-a", "mw26-never-owner-a-key")
	const cursor = "resp_owner_a_main_other_key"
	const encrypted = "gAAAAABownerA_main_other_key"
	// Same tenant, but the recorded owner belongs to a different channel key.
	recordResponsesSessionOwned(context.Background(), cursor, channel.ID, keyID+777, ownerKeyID, ownerUserID, "", responseSessionSourceResponses)

	rawNames, headers := neverPassthroughSessionHeaders()
	rawBody := `{"model":"gpt-5.6-sol","stream":true,"previous_response_id":"` + cursor + `","input":[{"type":"reasoning","encrypted_content":"` + encrypted + `"},{"type":"message","role":"user","content":"continue"}]}`

	rec := doNeverPassthroughRequestAs(t, "/v1/responses", rawBody, rawNames, headers, ownerKeyID, ownerUserID)
	if rec.Code != http.StatusOK {
		t.Fatalf("other key status=%d body=%s", rec.Code, rec.Body.String())
	}
	shots := upstream.captured()
	if len(shots) != 1 {
		t.Fatalf("upstream calls=%d, want 1", len(shots))
	}
	body := string(shots[0].body)
	if strings.Contains(body, cursor) {
		t.Fatalf("other-key cursor reached upstream: %s", body)
	}
	if strings.Contains(body, encrypted) {
		t.Fatalf("other-key encrypted content reached upstream: %s", body)
	}
}

func TestNeverResponsesCompactPassthroughSessionOwnership(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	clearResponsesSessionCacheForTest()
	t.Cleanup(clearResponsesSessionCacheForTest)

	const upstreamReply = `{"id":"resp_compact_owner","object":"response","created_at":123,"model":"gpt-5.6-sol","status":"completed","service_tier":"priority","system_fingerprint":"fp_up","output":[],"usage":{"input_tokens":5,"output_tokens":1,"total_tokens":6}}`
	upstream := newProdWireUpstream(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, upstreamReply)
	})
	channel := createNeverPassthroughChannel(t, upstream.baseURL(), "gpt-5.6-sol", nil)
	keyID := reloadNeverPassthroughKeyID(t, ctx, channel.ID)

	ownerKeyID, ownerUserID := createNeverPassthroughTestKey(t, "mw26-never-owner-a", "mw26-never-owner-a-key")
	borrowerKeyID, borrowerUserID := createNeverPassthroughTestKey(t, "mw26-never-borrower-b", "mw26-never-borrower-b-key")
	const cursor = "resp_owner_a_compact"
	const encrypted = "gAAAAABownerA_compact"
	recordResponsesSessionOwned(context.Background(), cursor, channel.ID, keyID, ownerKeyID, ownerUserID, "", responseSessionSourceResponses)

	rawNames, headers := neverPassthroughSessionHeaders()
	headers["accept"] = []string{"application/json"}
	rawBody := `{"model":"gpt-5.6-sol","previous_response_id":"` + cursor + `","input":[{"type":"reasoning","encrypted_content":"` + encrypted + `"},{"type":"message","role":"user","content":"compact this"}]}`

	// Same owner/channel/key keeps the compact raw body byte-for-byte.
	rec := doNeverPassthroughRequestAs(t, "/v1/responses/compact", rawBody, rawNames, headers, ownerKeyID, ownerUserID)
	if rec.Code != http.StatusOK {
		t.Fatalf("compact owner status=%d body=%s", rec.Code, rec.Body.String())
	}
	shots := upstream.captured()
	if len(shots) != 1 {
		t.Fatalf("upstream calls=%d, want 1", len(shots))
	}
	if string(shots[0].body) != rawBody {
		t.Fatalf("compact same owner raw body changed:\n got=%q\nwant=%q", string(shots[0].body), rawBody)
	}

	// User B borrows user A's compact cursor + encrypted reasoning item.
	rec = doNeverPassthroughRequestAs(t, "/v1/responses/compact", rawBody, rawNames, headers, borrowerKeyID, borrowerUserID)
	if rec.Code != http.StatusOK {
		t.Fatalf("compact foreign tenant status=%d body=%s", rec.Code, rec.Body.String())
	}
	shots = upstream.captured()
	if len(shots) != 2 {
		t.Fatalf("upstream calls=%d, want 2", len(shots))
	}
	body := string(shots[1].body)
	if strings.Contains(body, cursor) {
		t.Fatalf("compact foreign tenant cursor reached upstream: %s", body)
	}
	if strings.Contains(body, encrypted) {
		t.Fatalf("compact foreign tenant encrypted content reached upstream: %s", body)
	}
	var payload map[string]any
	if err := json.Unmarshal(shots[1].body, &payload); err != nil {
		t.Fatalf("compact fallback upstream body invalid JSON: %v body=%s", err, body)
	}
	if _, ok := payload["previous_response_id"]; ok {
		t.Fatalf("compact foreign tenant previous_response_id reached upstream: %s", body)
	}

	// Same tenant but recorded owner key differs: also falls back and strips A's data.
	const otherCursor = "resp_owner_a_compact_other_key"
	const otherEncrypted = "gAAAAABownerA_compact_other_key"
	recordResponsesSessionOwned(context.Background(), otherCursor, channel.ID, keyID+777, ownerKeyID, ownerUserID, "", responseSessionSourceResponses)
	otherBody := `{"model":"gpt-5.6-sol","previous_response_id":"` + otherCursor + `","input":[{"type":"reasoning","encrypted_content":"` + otherEncrypted + `"},{"type":"message","role":"user","content":"compact this"}]}`
	rec = doNeverPassthroughRequestAs(t, "/v1/responses/compact", otherBody, rawNames, headers, ownerKeyID, ownerUserID)
	if rec.Code != http.StatusOK {
		t.Fatalf("compact other key status=%d body=%s", rec.Code, rec.Body.String())
	}
	shots = upstream.captured()
	if len(shots) != 3 {
		t.Fatalf("upstream calls=%d, want 3", len(shots))
	}
	otherSent := string(shots[2].body)
	if strings.Contains(otherSent, otherCursor) {
		t.Fatalf("compact other-key cursor reached upstream: %s", otherSent)
	}
	if strings.Contains(otherSent, otherEncrypted) {
		t.Fatalf("compact other-key encrypted content reached upstream: %s", otherSent)
	}
}

func TestRawPassthroughSessionProbeParsesJSONSemantically(t *testing.T) {
	previous, storeDisabled, hasEncrypted := rawPassthroughSessionProbe([]byte(`{"model":"gpt-5.6-sol","previous\u005fresponse_id":"resp_semantic","store":false,"input":[{"type":"reasoning","encrypted\u005fcontent":"blob"}]}`))
	if previous != "resp_semantic" || !storeDisabled || !hasEncrypted {
		t.Fatalf("escaped semantic fields = previous=%q storeDisabled=%v hasEncrypted=%v", previous, storeDisabled, hasEncrypted)
	}

	previous, _, hasEncrypted = rawPassthroughSessionProbe([]byte(`{"model":"gpt-5.6-sol","input":[{"type":"message","role":"user","content":"literal \"previous_response_id\":\"resp_fake\" and \"encrypted_content\":\"blob\""}]}`))
	if previous != "" || hasEncrypted {
		t.Fatalf("prompt text must not look like semantic fields: previous=%q hasEncrypted=%v", previous, hasEncrypted)
	}

	previous, _, hasEncrypted = rawPassthroughSessionProbe([]byte(`{"model":"gpt-5.6-sol","input":[{"type":"compaction","encrypted_content":"opaque"}]}`))
	if previous != "" || !hasEncrypted {
		t.Fatalf("compaction opaque content = previous=%q hasEncrypted=%v", previous, hasEncrypted)
	}
}

func TestNeverResponsesPassthroughEscapedForeignCursorStripsOpaqueCompaction(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	clearResponsesSessionCacheForTest()
	t.Cleanup(clearResponsesSessionCacheForTest)

	upstream := newProdWireUpstream(t, prodWireResponsesSSEReply)
	channel := createNeverPassthroughChannel(t, upstream.baseURL(), "gpt-5.6-sol", nil)
	keyID := reloadNeverPassthroughKeyID(t, ctx, channel.ID)

	ownerKeyID, ownerUserID := createNeverPassthroughTestKey(t, "mw26-semantic-owner", "mw26-semantic-owner-key")
	borrowerKeyID, borrowerUserID := createNeverPassthroughTestKey(t, "mw26-semantic-borrower", "mw26-semantic-borrower-key")
	const cursor = "resp_semantic_owner"
	const opaque = "gAAAAABsemantic_owner_opaque_compaction"
	recordResponsesSessionOwned(context.Background(), cursor, channel.ID, keyID, ownerKeyID, ownerUserID, "", responseSessionSourceResponses)

	rawNames, headers := neverPassthroughSessionHeaders()
	rawBody := `{"model":"gpt-5.6-sol","stream":true,"previous\u005fresponse_id":"` + cursor + `","input":[{"type":"compaction","encrypted_content":"` + opaque + `"},{"type":"message","role":"user","content":"continue"}]}`

	rec := doNeverPassthroughRequestAs(t, "/v1/responses", rawBody, rawNames, headers, borrowerKeyID, borrowerUserID)
	if rec.Code != http.StatusOK {
		t.Fatalf("escaped foreign cursor status=%d body=%s", rec.Code, rec.Body.String())
	}
	shots := upstream.captured()
	if len(shots) != 1 {
		t.Fatalf("upstream calls=%d, want 1", len(shots))
	}
	body := string(shots[0].body)
	if strings.Contains(body, cursor) {
		t.Fatalf("escaped foreign cursor reached upstream: %s", body)
	}
	if strings.Contains(body, opaque) {
		t.Fatalf("foreign opaque compaction content reached upstream: %s", body)
	}
	var payload map[string]any
	if err := json.Unmarshal(shots[0].body, &payload); err != nil {
		t.Fatalf("fallback upstream body invalid JSON: %v body=%s", err, body)
	}
	if _, ok := payload["previous_response_id"]; ok {
		t.Fatalf("escaped foreign previous_response_id reached upstream: %s", body)
	}
}

func TestNeverResponsesCompactPassthroughStripsForeignOpaqueCompaction(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	clearResponsesSessionCacheForTest()
	t.Cleanup(clearResponsesSessionCacheForTest)

	const upstreamReply = `{"id":"resp_compact_opaque","object":"response","created_at":123,"model":"gpt-5.6-sol","status":"completed","output":[],"usage":{"input_tokens":5,"output_tokens":1,"total_tokens":6}}`
	upstream := newProdWireUpstream(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, upstreamReply)
	})
	channel := createNeverPassthroughChannel(t, upstream.baseURL(), "gpt-5.6-sol", nil)
	keyID := reloadNeverPassthroughKeyID(t, ctx, channel.ID)

	ownerKeyID, ownerUserID := createNeverPassthroughTestKey(t, "mw26-compact-opaque-owner", "mw26-compact-opaque-owner-key")
	borrowerKeyID, borrowerUserID := createNeverPassthroughTestKey(t, "mw26-compact-opaque-borrower", "mw26-compact-opaque-borrower-key")
	const cursor = "resp_compact_opaque_owner"
	const opaque = "gAAAAABcompact_owner_opaque"
	recordResponsesSessionOwned(context.Background(), cursor, channel.ID, keyID, ownerKeyID, ownerUserID, "", responseSessionSourceResponses)

	rawNames, headers := neverPassthroughSessionHeaders()
	headers["accept"] = []string{"application/json"}
	rawBody := `{"model":"gpt-5.6-sol","previous_response_id":"` + cursor + `","input":[{"type":"compaction","encrypted_content":"` + opaque + `"},{"type":"message","role":"user","content":"compact this"}]}`

	rec := doNeverPassthroughRequestAs(t, "/v1/responses/compact", rawBody, rawNames, headers, ownerKeyID, ownerUserID)
	if rec.Code != http.StatusOK {
		t.Fatalf("compact owner status=%d body=%s", rec.Code, rec.Body.String())
	}
	shots := upstream.captured()
	if len(shots) != 1 || string(shots[0].body) != rawBody {
		t.Fatalf("same owner compact raw body changed: calls=%d body=%q want=%q", len(shots), string(shots[0].body), rawBody)
	}

	rec = doNeverPassthroughRequestAs(t, "/v1/responses/compact", rawBody, rawNames, headers, borrowerKeyID, borrowerUserID)
	if rec.Code != http.StatusOK {
		t.Fatalf("compact foreign opaque status=%d body=%s", rec.Code, rec.Body.String())
	}
	shots = upstream.captured()
	if len(shots) != 2 {
		t.Fatalf("upstream calls=%d, want 2", len(shots))
	}
	sent := string(shots[1].body)
	if strings.Contains(sent, cursor) {
		t.Fatalf("foreign compact cursor reached upstream: %s", sent)
	}
	if strings.Contains(sent, opaque) {
		t.Fatalf("foreign compact opaque compaction reached upstream: %s", sent)
	}
	if strings.Contains(sent, `"encrypted_content"`) {
		t.Fatalf("foreign compact encrypted_content field reached upstream: %s", sent)
	}
}
