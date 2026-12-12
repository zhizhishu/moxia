package relay

// Unsigned chat reasoning (lane 1 goal 3). A chat history assistant turn can carry
// its own reasoning text next to the answer (`reasoning_content` / `reasoning`).
// That text travels to the upstream, so a credential quoted inside it used to
// reach the upstream raw; the per-field pass never looked at those two fields.
//
// Policy: SIGNED model state stays byte-identical (any non-empty
// reasoning_signature — bare provider signature, OpenAI encrypted_content,
// Anthropic redacted_thinking), unsigned reasoning text is scanned like normal
// content and restored the same way. Both halves are pinned here.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// redactReasoningSecret matches the S detector (\bsk-[A-Za-z0-9]{60,}\b).
const redactReasoningSecret = "sk-" + "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789ab"

// redactReasoningSignedSignature is a BARE (untagged) provider signature: the chat
// outbound re-emits it together with the reasoning content it signs, which is the
// case the "leave signed state alone" rule protects.
const redactReasoningSignedSignature = "EqQBCkYIBRgCKkB0V1uY2m3n4p5q6r7s8t9u0v1w2x3y4z5A6B7C8D9E0F1G2H3I4J5K6L7M8N9O0P"

// TestRelayRedactUnsignedReasoningContentRedacted: an unsigned assistant
// reasoning_content holding a key must reach the upstream as a placeholder and be
// restored for the client from the model's echo.
func TestRelayRedactUnsignedReasoningContentRedacted(t *testing.T) {
	setupRedactDB(t)

	var mu sync.Mutex
	var upstreamBody string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, 1<<20)
		n, _ := r.Body.Read(buf)
		body := string(buf[:n])
		token := redactTokenRe.FindString(body)
		mu.Lock()
		upstreamBody = body
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		// The model echoes the placeholder back inside its own reasoning.
		w.Write([]byte(`{"id":"chatcmpl-reasoning","object":"chat.completion","created":1,"model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok","reasoning_content":"I had used ` +
			token + ` earlier"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":3,"total_tokens":8}}`))
	}))
	t.Cleanup(upstream.Close)
	newRedactChannelFull(t, "redact-unsigned-reasoning", upstream.URL, outbound.OutboundTypeOpenAIChat, true, "S", 1)

	engine := newRedactGinEngine()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	body := `{"model":"request-model","messages":[` +
		`{"role":"user","content":"carry on"},` +
		`{"role":"assistant","content":"the answer","reasoning_content":"I found the key ` + redactReasoningSecret + ` in the config"}]}`
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	engine.ServeHTTP(rec, c.Request)

	mu.Lock()
	sent := upstreamBody
	mu.Unlock()
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s\noutbound body: %s", rec.Code, rec.Body.String(), sent)
	}
	if strings.Contains(sent, redactReasoningSecret) {
		t.Fatalf("unsigned reasoning text reached the upstream raw: %s", sent)
	}
	if !strings.Contains(sent, `"reasoning_content":"I found the key {{Redact:`) {
		t.Fatalf("expected the placeholder inside reasoning_content, got: %s", sent)
	}
	if strings.Contains(rec.Body.String(), "{{Redact:") {
		t.Fatalf("a placeholder leaked to the client: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), redactReasoningSecret) {
		t.Fatalf("the client must get the reasoning placeholder restored: %s", rec.Body.String())
	}
}

// TestRelayRedactSignedReasoningContentUntouched: with a signature on the same
// message, both the reasoning text and the signature must leave byte-identical —
// rewriting signed text would invalidate the model state the upstream signs.
func TestRelayRedactSignedReasoningContentUntouched(t *testing.T) {
	setupRedactDB(t)

	var mu sync.Mutex
	var upstreamBody string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, 1<<20)
		n, _ := r.Body.Read(buf)
		mu.Lock()
		upstreamBody = string(buf[:n])
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"chatcmpl-signed","object":"chat.completion","created":1,"model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":1,"total_tokens":6}}`))
	}))
	t.Cleanup(upstream.Close)
	newRedactChannelFull(t, "redact-signed-reasoning", upstream.URL, outbound.OutboundTypeOpenAIChat, true, "S", 1)

	engine := newRedactGinEngine()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	body := `{"model":"request-model","messages":[` +
		`{"role":"user","content":"carry on"},` +
		`{"role":"assistant","content":"the answer","reasoning_content":"I found the key ` + redactReasoningSecret + ` in the config",` +
		`"reasoning_signature":"` + redactReasoningSignedSignature + `"}]}`
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	engine.ServeHTTP(rec, c.Request)

	mu.Lock()
	sent := upstreamBody
	mu.Unlock()
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s\noutbound body: %s", rec.Code, rec.Body.String(), sent)
	}
	if sent == "" {
		t.Fatal("upstream never received a body")
	}
	if !strings.Contains(sent, redactReasoningSignedSignature) {
		t.Fatalf("the signature must leave byte-identical: %s", sent)
	}
	if !strings.Contains(sent, `"reasoning_content":"I found the key `+redactReasoningSecret+` in the config"`) {
		t.Fatalf("signed reasoning text must leave byte-identical: %s", sent)
	}
	if tokens := redactTokenRe.FindAllString(sent, -1); len(tokens) > 0 {
		t.Fatalf("nothing in this request may be redacted, got tokens %v in: %s", tokens, sent)
	}
}

// TestRelayRedactUnsignedReasoningContentStreamRestore: the same rewrite on a
// STREAMED response — the placeholder arrives inside a reasoning_content delta and
// must be restored before the client sees the event.
func TestRelayRedactUnsignedReasoningContentStreamRestore(t *testing.T) {
	setupRedactDB(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, 1<<20)
		n, _ := r.Body.Read(buf)
		token := redactTokenRe.FindString(string(buf[:n]))
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write([]byte(`data: {"id":"chatcmpl-rs","object":"chat.completion.chunk","created":1,"model":"upstream-model","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"thinking about ` + token + `"}}]}` + "\n\n"))
		w.Write([]byte(`data: {"id":"chatcmpl-rs","object":"chat.completion.chunk","created":1,"model":"upstream-model","choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}` + "\n\n"))
		w.Write([]byte("data: [DONE]\n\n"))
	}))
	t.Cleanup(upstream.Close)
	newRedactChannelFull(t, "redact-reasoning-stream", upstream.URL, outbound.OutboundTypeOpenAIChat, true, "S", 1)

	engine := newRedactGinEngine()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	body := `{"model":"request-model","stream":true,"messages":[` +
		`{"role":"user","content":"carry on"},` +
		`{"role":"assistant","content":"the answer","reasoning_content":"I found the key ` + redactReasoningSecret + ` in the config"}]}`
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	engine.ServeHTTP(rec, c.Request)

	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "{{Redact:") {
		t.Fatalf("a placeholder leaked into the stream: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"reasoning_content":"thinking about `+redactReasoningSecret+`"`) {
		t.Fatalf("the streamed reasoning placeholder was not restored: %s", rec.Body.String())
	}
}

// TestRedactMessagesUnsignedReasoningNeverMutatesSource pins the copy contract:
// the caller's messages (forward()/prepareRacerAttempt capture them for the
// restore log and the transcript) must come out of the per-field pass untouched.
func TestRedactMessagesUnsignedReasoningNeverMutatesSource(t *testing.T) {
	engine, err := sharedRedactEngine()
	if err != nil {
		t.Fatalf("engine: %v", err)
	}
	sess, err := engine.NewSession("S", "openai_chat", false)
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	defer sess.Close()

	unsigned := "reasoning quotes " + redactReasoningSecret
	signed := "signed reasoning also quotes " + redactReasoningSecret
	signedSig := redactReasoningSignedSignature
	src := []model.Message{
		{Role: "user", Content: model.MessageContent{Content: strPtr("carry on")}},
		{Role: "assistant", Content: model.MessageContent{Content: strPtr("answer")}, ReasoningContent: &unsigned},
		{Role: "assistant", Content: model.MessageContent{Content: strPtr("answer")}, ReasoningContent: &signed, ReasoningSignature: &signedSig},
	}
	// Snapshot the pointers we must keep byte-identical.
	srcReasoning := src[1].ReasoningContent
	srcSignedReasoning := src[2].ReasoningContent

	out, err := redactMessagesUnsignedReasoning(sess, src)
	if err != nil {
		t.Fatalf("redactMessagesUnsignedReasoning: %v", err)
	}
	if out[1].ReasoningContent == nil || strings.Contains(*out[1].ReasoningContent, redactReasoningSecret) {
		t.Fatalf("the copy must carry the redacted reasoning, got %#v", out[1].ReasoningContent)
	}
	if out[1].ReasoningContent == srcReasoning {
		t.Fatal("the redacted value must be a NEW pointer, not the source pointer")
	}
	if *srcReasoning != unsigned {
		t.Fatalf("source reasoning was mutated: %q", *srcReasoning)
	}
	if out[2].ReasoningContent != srcSignedReasoning || *srcSignedReasoning != signed {
		t.Fatalf("a signed message must keep its reasoning pointer and text, got %#v", out[2].ReasoningContent)
	}
	if out[2].ReasoningSignature == nil || *out[2].ReasoningSignature != redactReasoningSignedSignature {
		t.Fatalf("a signed message must keep its signature, got %#v", out[2].ReasoningSignature)
	}
}
