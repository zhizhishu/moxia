package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/server/router"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

func TestPolicyReplayAdminRelease(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupGeminiModelsDB(t)
	admin := createGeminiModelsUser(t, ctx)
	user, err := op.UserCreate(model.UserCreateRequest{
		Username: "policy-release-fixture", Password: "fixture-password",
		Role: model.UserRoleUser, Status: model.UserStatusActive, Balance: 10,
	}, ctx)
	if err != nil {
		t.Fatalf("create request owner: %v", err)
	}
	key := createGeminiModelsAPIKey(t, ctx, user)
	adminJWT, userJWT := dashJWT(t, admin), dashJWT(t, user)
	engine := gin.New()
	RegisterRoutes()
	if err := router.RegisterAll(engine); err != nil {
		t.Fatalf("register routes: %v", err)
	}
	const (
		blockPath = "/api/v1/request-audit/policy-blocks/"
		chatPath  = "/v1/chat/completions"
		modelName = "policy-release-fixture"
		firstBody = `{"model":"policy-release-fixture","messages":[{"role":"user","content":"A postcard of the park."}]}`
		otherBody = `{"model":"policy-release-fixture","messages":[{"role":"user","content":"A postcard of the library."}]}`
	)
	send := func(method, path, token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		return rec
	}

	var businessCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if businessCalls.Add(1) <= 3 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"type":"invalid_request_error","code":"cyber_policy","message":"fixture refusal"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"chatcmpl-fixture","object":"chat.completion","model":"policy-release-fixture","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	t.Cleanup(upstream.Close)
	channel := model.Channel{
		Name: modelName, Type: outbound.OutboundTypeOpenAIChat, Enabled: true, Model: modelName,
		BaseUrls: []model.BaseUrl{{URL: upstream.URL}},
		Keys:     []model.ChannelKey{{Enabled: true, ChannelKey: "fixture-upstream-key"}},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create fake upstream channel: %v", err)
	}
	assertChat := func(label, body string, wantStatus int, wantCalls int32) {
		t.Helper()
		before := businessCalls.Load()
		rec := send(http.MethodPost, chatPath, key.APIKey, body)
		if delta := businessCalls.Load() - before; rec.Code != wantStatus || delta != wantCalls {
			t.Fatalf("%s: status=%d, upstream calls=%d; want %d and %d", label, rec.Code, delta, wantStatus, wantCalls)
		}
	}
	type blockRecord struct {
		PolicyBlockID any       `json:"policy_block_id"`
		ExpiresAt     time.Time `json:"expires_at"`
	}
	readLatestBlock := func() blockRecord {
		t.Helper()
		rec := send(http.MethodGet, "/api/v1/request-audit/records", adminJWT, "")
		var envelope struct {
			Data struct {
				Items []blockRecord `json:"items"`
			} `json:"data"`
		}
		decoder := json.NewDecoder(rec.Body)
		decoder.UseNumber()
		if err := decoder.Decode(&envelope); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("read admin records: status=%d, decode error=%v", rec.Code, err)
		}
		for _, record := range envelope.Data.Items {
			if record.PolicyBlockID != nil {
				return record
			}
		}
		t.Fatal("first upstream policy rejection did not produce an admin record with its policy_block_id")
		return blockRecord{}
	}
	release := func(id, jwt string, allowed bool) {
		t.Helper()
		rec := send(http.MethodDelete, blockPath+id, jwt, "")
		if allowed && (rec.Code < 200 || rec.Code >= 300) || !allowed && rec.Code != http.StatusForbidden {
			t.Fatalf("release with admin=%t: status=%d", allowed, rec.Code)
		}
	}

	started := time.Now()
	assertChat("first content initially refused", firstBody, http.StatusBadRequest, 1)
	firstFinished := time.Now()
	first := readLatestBlock()
	const ttl = 10 * time.Minute
	// Allow a timestamp serialized at second precision.
	if first.ExpiresAt.Before(started.Truncate(time.Second).Add(ttl)) || first.ExpiresAt.After(firstFinished.Add(ttl)) {
		t.Errorf("expiry=%v, want first refusal plus %v", first.ExpiresAt, ttl)
	}
	firstID := blockIDString(t, first.PolicyBlockID)
	assertChat("same content blocked locally", firstBody, http.StatusForbidden, 0)
	if replay := readLatestBlock(); blockIDString(t, replay.PolicyBlockID) != firstID || !replay.ExpiresAt.Equal(first.ExpiresAt) {
		t.Errorf("local replay changed the block generation or expiry")
	}

	assertChat("other content initially refused", otherBody, http.StatusBadRequest, 1)
	release(firstID, userJWT, false)
	assertChat("ordinary user cannot release a block", firstBody, http.StatusForbidden, 0)
	release(firstID, adminJWT, true)
	assertChat("admin release allows a new upstream decision", firstBody, http.StatusBadRequest, 1)
	secondID := blockIDString(t, readLatestBlock().PolicyBlockID)
	if secondID == firstID {
		t.Fatal("a new upstream refusal reused the old block generation")
	}
	release(firstID, adminJWT, true)
	assertChat("releasing old generation leaves the new block active", firstBody, http.StatusForbidden, 0)
	release(secondID, adminJWT, true)
	assertChat("released content can succeed", firstBody, http.StatusOK, 1)
	assertChat("release leaves separately blocked content untouched", otherBody, http.StatusForbidden, 0)
}

func blockIDString(t *testing.T, value any) string {
	t.Helper()
	switch id := value.(type) {
	case string:
		if id != "" {
			return id
		}
	case json.Number:
		return id.String()
	}
	t.Fatalf("expected a nonempty policy_block_id, got %v", value)
	return ""
}
