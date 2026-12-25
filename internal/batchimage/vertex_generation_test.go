package batchimage

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
)

func TestVertexTokenCacheSeparatesCredentialGeneration(t *testing.T) {
	var tokenCalls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := tokenCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			_, _ = w.Write([]byte(`{"access_token":"token-gen-1","expires_in":3600}`))
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"token-gen-2","expires_in":3600}`))
	}))
	t.Cleanup(server.Close)

	provider := &vertexProvider{client: server.Client(), tokenCache: map[string]cachedVertexToken{}}
	account := vertexServiceAccount{
		ClientEmail: "svc@proj.iam.gserviceaccount.com",
		PrivateKey:  testPrivateKeyPEM(t),
		TokenURI:    server.URL,
	}
	settings1 := vertexSettings{account: account, credentialGeneration: 1}
	settings2 := vertexSettings{account: account, credentialGeneration: 2}
	token1, err := provider.accessToken(t.Context(), server.Client(), settings1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token1 != "token-gen-1" || tokenCalls.Load() != 1 {
		t.Fatalf("gen1 token=%q calls=%d", token1, tokenCalls.Load())
	}
	// Same generation cache hit: no new token request.
	if token, err := provider.accessToken(t.Context(), server.Client(), settings1, nil); err != nil || token != token1 || tokenCalls.Load() != 1 {
		t.Fatalf("gen1 cache miss: token=%q calls=%d err=%v", token, tokenCalls.Load(), err)
	}
	// New generation with the same client_email must not reuse the old token.
	token2, err := provider.accessToken(t.Context(), server.Client(), settings2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token2 != "token-gen-2" || tokenCalls.Load() != 2 {
		t.Fatalf("gen2 token=%q calls=%d", token2, tokenCalls.Load())
	}
	// ABA does not return to an old generation: channel generation is monotonic, but even
	// looking up gen1 must only see the gen1 slot, never the gen2 token.
	if token, err := provider.accessToken(t.Context(), server.Client(), settings1, nil); err != nil || token != token1 || tokenCalls.Load() != 2 {
		t.Fatalf("gen1 slot corrupted by gen2: token=%q calls=%d err=%v", token, tokenCalls.Load(), err)
	}
	provider.invalidateToken(settings1)
	if _, err := provider.accessToken(t.Context(), server.Client(), settings1, nil); err != nil {
		t.Fatal(err)
	}
	if tokenCalls.Load() != 3 {
		t.Fatalf("invalidate gen1 should force one new fetch, calls=%d", tokenCalls.Load())
	}
}

func TestBatchImageChannelContextCarriesCredentialGeneration(t *testing.T) {
	ch := &model.Channel{ID: 7, CredentialGeneration: 4}
	key := &model.ChannelKey{ID: 9, CredentialGeneration: 5, ChannelKey: "k"}
	ctx := channelContextOf(ch, key)
	if ctx.CredentialGeneration != 5 {
		t.Fatalf("key generation = %d, want 5", ctx.CredentialGeneration)
	}
	legacy := channelContextOf(&model.Channel{ID: 8, CredentialGeneration: 3}, &model.ChannelKey{ID: 10, ChannelKey: "k"})
	if legacy.CredentialGeneration != 3 {
		t.Fatalf("fallback channel generation = %d, want 3", legacy.CredentialGeneration)
	}
}
