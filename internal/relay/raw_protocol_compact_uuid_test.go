package relay

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
)

// Fix 3: Moxia-internal session anchors — the route prompt-anchor namespace
// (routeSessionKeyHashScope+":") and the auto prompt-cache key namespace
// (autoPromptCacheKeyPrefix) — must not reach the upstream as the codex identity. They
// collapse to a stable codex UUID, the same stableCodexUUID("auto-prompt-cache", ...)
// convention the normal relay path uses. Caller-supplied prompt_cache_key values (UUID or
// ordinary) pass through verbatim; other header-derived route scopes are out of scope.

type compactIdentityCapture struct {
	path            string
	sessionID       string
	threadID        string
	clientRequestID string
	windowID        string
	turnMetadata    string
	headers         http.Header
}

type compactIdentityProbe struct {
	mu       sync.Mutex
	captures []compactIdentityCapture
}

func newCompactIdentityProbe(t *testing.T) (*compactIdentityProbe, *httptest.Server) {
	t.Helper()
	probe := &compactIdentityProbe{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured := compactIdentityCapture{
			path:            r.URL.Path,
			sessionID:       r.Header.Get("Session-Id"),
			threadID:        r.Header.Get("Thread-Id"),
			clientRequestID: r.Header.Get("X-Client-Request-Id"),
			windowID:        r.Header.Get("X-Codex-Window-Id"),
			turnMetadata:    r.Header.Get("X-Codex-Turn-Metadata"),
			headers:         r.Header.Clone(),
		}
		probe.mu.Lock()
		probe.captures = append(probe.captures, captured)
		probe.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp_compact_uuid","usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`))
	}))
	t.Cleanup(upstream.Close)
	return probe, upstream
}

func (p *compactIdentityProbe) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.captures)
}

func (p *compactIdentityProbe) capture(t *testing.T, index int) compactIdentityCapture {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if index < 0 || index >= len(p.captures) {
		t.Fatalf("upstream captured %d compact requests, want at least %d", len(p.captures), index+1)
	}
	return p.captures[index]
}

// runCompactIdentityProbe drives the real raw /v1/responses/compact header setup
// (rawProtocolAttempt) with the same client-session derivation RawProtocolHandler uses.
func runCompactIdentityProbe(t *testing.T, upstreamURL string, payload map[string]any) {
	t.Helper()
	c := newRawGinContext(t, `{"model":"gpt-5.6-sol","input":[]}`)
	c.Request.URL.Path = "/v1/responses/compact"

	session := deriveClientSessionInfo(c.Request.Header, nil)
	if session.Key == "" && payload != nil {
		session = deriveRawProtocolClientSessionInfo(payload)
	}
	if _, _, _, _, _, err := rawProtocolAttempt(
		context.Background(),
		RawProtocolOptions{Endpoint: "/responses/compact", Name: "responses_compact", NonBilling: true},
		c, nil, false, "", payload, false,
		newResponsesChannelForRaw(upstreamURL), "sk-test", 0, nil, "gpt-5.6-sol", session.Key, false,
	); err != nil {
		t.Fatalf("rawProtocolAttempt(/v1/responses/compact): %v", err)
	}
}

func assertCompactIdentity(t *testing.T, captured compactIdentityCapture, want string, wantUUID bool) {
	t.Helper()
	if captured.path != "/v1/responses/compact" {
		t.Fatalf("upstream path = %q, want /v1/responses/compact", captured.path)
	}
	if wantUUID {
		if _, err := uuid.Parse(want); err != nil {
			t.Fatalf("want identity %q is not a UUID: %v", want, err)
		}
	}

	for _, header := range []struct{ name, got, want string }{
		{"Session-Id", captured.sessionID, want},
		{"Thread-Id", captured.threadID, want},
		{"X-Client-Request-Id", captured.clientRequestID, want},
		{"X-Codex-Window-Id", captured.windowID, want + ":0"},
	} {
		if header.got != header.want {
			t.Fatalf("%s = %q, want %q", header.name, header.got, header.want)
		}
	}

	if wantUUID {
		windowBase, ok := strings.CutSuffix(captured.windowID, ":0")
		if !ok {
			t.Fatalf("X-Codex-Window-Id = %q, want <uuid>:0", captured.windowID)
		}
		for name, value := range map[string]string{
			"Session-Id":          captured.sessionID,
			"Thread-Id":           captured.threadID,
			"X-Client-Request-Id": captured.clientRequestID,
			"X-Codex-Window-Id":   windowBase,
		} {
			if _, err := uuid.Parse(value); err != nil {
				t.Fatalf("%s = %q is not uuid.Parse-valid: %v", name, value, err)
			}
		}
	}

	var turn struct {
		SessionID string `json:"session_id"`
		ThreadID  string `json:"thread_id"`
		WindowID  string `json:"window_id"`
	}
	if err := json.Unmarshal([]byte(captured.turnMetadata), &turn); err != nil {
		t.Fatalf("X-Codex-Turn-Metadata is not JSON: %v (%q)", err, captured.turnMetadata)
	}
	if turn.SessionID != want || turn.ThreadID != want || turn.WindowID != want+":0" {
		t.Fatalf("turn metadata = %#v, want session/thread %q and window %q", turn, want, want+":0")
	}

	for _, prefix := range []string{routeSessionKeyHashScope + ":", autoPromptCacheKeyPrefix} {
		for name, values := range captured.headers {
			for _, value := range values {
				if strings.Contains(value, prefix) {
					t.Fatalf("generated header %s leaked internal prefix %q: %q", name, prefix, value)
				}
			}
		}
	}
}

func TestRawCompactCodexIdentityInternalAnchorsBecomeUUIDs(t *testing.T) {
	probe, upstream := newCompactIdentityProbe(t)
	callerUUID := "9f8c3b1e-4f5a-4c2d-8e71-0a1b2c3d4e5f"
	autoAnchor := autoPromptCacheKeyPrefix + "00112233445566778899aabbccddeeff"
	input := []any{map[string]any{"role": "user", "content": "compact this conversation"}}

	bare := map[string]any{"model": "gpt-5.6-sol", "input": input}
	routeAnchor := deriveRawProtocolClientSessionInfo(bare).Key
	if !strings.HasPrefix(routeAnchor, routeSessionKeyHashScope+":") {
		t.Fatalf("bare caller route anchor = %q, want %s<hex>", routeAnchor, routeSessionKeyHashScope+":")
	}

	cases := []struct {
		name     string
		payload  map[string]any
		want     string
		wantUUID bool
	}{
		{
			name:     "internal route anchor",
			payload:  bare,
			want:     stableCodexUUID("auto-prompt-cache", routeAnchor),
			wantUUID: true,
		},
		{
			name: "auto prompt cache anchor",
			payload: map[string]any{
				"model": "gpt-5.6-sol", "input": input, "prompt_cache_key": autoAnchor,
			},
			want:     stableCodexUUID("auto-prompt-cache", autoAnchor),
			wantUUID: true,
		},
		{
			name: "caller uuid preserved",
			payload: map[string]any{
				"model": "gpt-5.6-sol", "input": input, "prompt_cache_key": callerUUID,
			},
			want:     callerUUID,
			wantUUID: true,
		},
		{
			name: "ordinary caller key preserved",
			payload: map[string]any{
				"model": "gpt-5.6-sol", "input": input, "prompt_cache_key": "compact-session-1",
			},
			want: "compact-session-1",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			start := probe.count()
			runCompactIdentityProbe(t, upstream.URL, tc.payload)
			runCompactIdentityProbe(t, upstream.URL, tc.payload)
			if got := probe.count() - start; got != 2 {
				t.Fatalf("upstream captured %d compact requests, want 2 (non-vacuous loopback)", got)
			}
			first := probe.capture(t, start)
			second := probe.capture(t, start+1)
			assertCompactIdentity(t, first, tc.want, tc.wantUUID)
			assertCompactIdentity(t, second, tc.want, tc.wantUUID)
			if first.sessionID != second.sessionID || first.threadID != second.threadID ||
				first.clientRequestID != second.clientRequestID || first.windowID != second.windowID {
				t.Fatalf("identity headers are not deterministic across attempts: %#v vs %#v", first, second)
			}
		})
	}
}
