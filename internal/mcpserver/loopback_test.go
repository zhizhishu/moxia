package mcpserver

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/requestsource"
)

func TestCallLoopbackForwardsMetadata(t *testing.T) {
	caller := httptest.NewRequest("POST", "/mcp", nil)
	caller.RemoteAddr = "192.0.2.9:4567"
	caller.Header.Set("Authorization", "Bearer fake-token")
	caller.Header.Set("CF-Connecting-IP", "198.51.100.9")
	caller.Header.Add("X-Forwarded-For", "198.51.100.9")
	caller.Header.Add("X-Forwarded-For", "203.0.113.10")
	caller.Header.Set("X-Real-IP", "198.51.100.10")
	caller.Header.Set("X-Access-Plan", "plan-a")
	caller.Header.Set("X-Session-ID", "session-a")
	caller.Header.Set("X-Conversation-ID", "conversation-a")
	caller.Header.Set("X-Moxia-Plan", "  Team Alpha/Blue  ")
	caller.Header.Set("X-Moxia-Group", "group alpha ")
	caller.Header.Set("X-Octopus-Plan", "legacy-plan")
	caller.Header.Set("X-Octopus-Group", "legacy-group")
	caller.Header.Set("Cookie", "secret=1")
	caller.Header.Set("User-Agent", "unit-client")
	seen := false
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = true
		if r.Method != http.MethodPost || r.URL.Path != "/v1/images/generations" || r.URL.RawQuery != "trace=1" {
			t.Fatalf("request = %s %s", r.Method, r.URL.String())
		}
		if r.RemoteAddr != caller.RemoteAddr {
			t.Fatalf("RemoteAddr = %q", r.RemoteAddr)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer fake-token" {
			t.Fatalf("Authorization = %q", got)
		}
		if got := r.Header.Get("CF-Connecting-IP"); got != "198.51.100.9" {
			t.Fatalf("CF-Connecting-IP = %q", got)
		}
		if values := r.Header.Values("X-Forwarded-For"); len(values) != 2 || values[0] != "198.51.100.9" || values[1] != "203.0.113.10" {
			t.Fatalf("X-Forwarded-For = %#v", values)
		}
		if got := r.Header.Get("X-Real-IP"); got != "198.51.100.10" {
			t.Fatalf("X-Real-IP = %q", got)
		}
		if got := r.Header.Get("X-Access-Plan"); got != "plan-a" {
			t.Fatalf("X-Access-Plan = %q", got)
		}
		if got := r.Header.Get("X-Session-ID"); got != "session-a" {
			t.Fatalf("X-Session-ID = %q", got)
		}
		if got := r.Header.Get("X-Conversation-ID"); got != "conversation-a" {
			t.Fatalf("X-Conversation-ID = %q", got)
		}
		if values := r.Header.Values("X-Moxia-Plan"); len(values) != 1 || values[0] != "  Team Alpha/Blue  " {
			t.Fatalf("X-Moxia-Plan = %#v", values)
		}
		if values := r.Header.Values("X-Moxia-Group"); len(values) != 1 || values[0] != "group alpha " {
			t.Fatalf("X-Moxia-Group = %#v", values)
		}
		if r.Header.Get("X-Octopus-Plan") != "" || r.Header.Get("X-Octopus-Group") != "" || r.Header.Get("Cookie") != "" {
			t.Fatalf("non-whitelisted headers forwarded: %#v", r.Header)
		}
		if got := r.UserAgent(); got != "moxia-mcp/1.0 unit-client" {
			t.Fatalf("User-Agent = %q", got)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Fatalf("Content-Type = %q", got)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != `{"prompt":"a"}` {
			t.Fatalf("body = %q, %v", body, err)
		}
		if source := requestsource.FromContext(r.Context()); source == nil || *source != "mcp" {
			t.Fatalf("source = %#v", source)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	status, payload, err := callLoopback(context.Background(), handler, caller, http.MethodPost, "/v1/images/generations?trace=1", "application/json", strings.NewReader(`{"prompt":"a"}`), 4096)
	if err != nil {
		t.Fatal(err)
	}
	if !seen || status != http.StatusCreated || string(payload) != `{"ok":true}` {
		t.Fatalf("seen=%v status=%d payload=%q", seen, status, payload)
	}
}

func TestCallLoopbackGetWithoutCaller(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" {
			t.Fatalf("request = %s %s", r.Method, r.URL.Path)
		}
		if got := r.UserAgent(); got != "moxia-mcp/1.0" {
			t.Fatalf("User-Agent = %q", got)
		}
		if got := r.Header.Get("Content-Type"); got != "" {
			t.Fatalf("Content-Type = %q", got)
		}
		_, _ = io.WriteString(w, `{"data":[]}`)
	})
	status, payload, err := callLoopback(context.Background(), handler, nil, http.MethodGet, "/v1/models", "", nil, 1024)
	if err != nil || status != http.StatusOK || string(payload) != `{"data":[]}` {
		t.Fatalf("status=%d payload=%q err=%v", status, payload, err)
	}
}

func TestCallLoopbackBoundedCapture(t *testing.T) {
	for _, tc := range []struct {
		name        string
		limit       int
		chunks      []string
		wantPayload string
		wantError   bool
	}{
		{name: "exact-limit", limit: 16, chunks: []string{"0123456789abcdef"}, wantPayload: "0123456789abcdef"},
		{name: "chunked-within-limit", limit: 16, chunks: []string{"01234567", "89abcdef"}, wantPayload: "0123456789abcdef"},
		{name: "single-oversized-write", limit: 16, chunks: []string{"0123456789abcdefg"}, wantError: true},
		{name: "chunked-over-limit", limit: 16, chunks: []string{"01234567", "89abcdefg"}, wantError: true},
		{name: "zero-limit-empty-body", limit: 0, chunks: []string{""}, wantPayload: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var writeErr error
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				for _, chunk := range tc.chunks {
					if _, err := w.Write([]byte(chunk)); err != nil {
						writeErr = err
					}
				}
			})
			status, payload, err := callLoopback(context.Background(), handler, httptest.NewRequest("POST", "/mcp", nil), http.MethodPost, "/v1/images/generations", "application/json", strings.NewReader("{}"), tc.limit)
			if tc.wantError {
				if !errors.Is(err, errResponseTooLarge) || payload != nil {
					t.Fatalf("status=%d payload=%q err=%v", status, payload, err)
				}
				if !errors.Is(writeErr, errResponseTooLarge) {
					t.Fatalf("handler write error = %v", writeErr)
				}
				if status != http.StatusOK {
					t.Fatalf("status = %d", status)
				}
				return
			}
			if err != nil || string(payload) != tc.wantPayload {
				t.Fatalf("status=%d payload=%q err=%v", status, payload, err)
			}
		})
	}
}

func TestCallLoopbackRejectsNonLocalTargets(t *testing.T) {
	for _, tc := range []struct {
		name, method, path string
	}{
		{name: "absolute-url", method: http.MethodPost, path: "https://evil.example/v1/images/generations"},
		{name: "protocol-relative", method: http.MethodPost, path: "//evil.example/v1/images/generations"},
		{name: "relative", method: http.MethodPost, path: "v1/images/generations"},
		{name: "traversal", method: http.MethodPost, path: "/v1/../secret"},
		{name: "encoded-traversal", method: http.MethodPost, path: "/v1/%2e%2e/secret"},
		{name: "control-characters", method: http.MethodPost, path: "/v1/images/generations\r\nX-Injected: 1"},
		{name: "empty", method: http.MethodPost, path: ""},
		{name: "unsupported-method", method: "CONNECT", path: "/v1/models"},
		{name: "trace-method", method: "TRACE", path: "/v1/models"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			handler := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true })
			_, _, err := callLoopback(context.Background(), handler, httptest.NewRequest("POST", "/mcp", nil), tc.method, tc.path, "", nil, 1024)
			if err == nil || called {
				t.Fatalf("err=%v called=%v", err, called)
			}
		})
	}
	if _, _, err := callLoopback(context.Background(), nil, httptest.NewRequest("GET", "/v1/models", nil), http.MethodGet, "/v1/models", "", nil, 1024); err == nil {
		t.Fatal("nil loopback accepted")
	}
}

func TestCallLoopbackCancellation(t *testing.T) {
	for _, cancelCaller := range []bool{false, true} {
		t.Run(map[bool]string{false: "sdk-context", true: "caller-context"}[cancelCaller], func(t *testing.T) {
			started := make(chan struct{})
			finished := make(chan struct{})
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(started)
				<-r.Context().Done()
				close(finished)
			})
			sdkCtx, cancelSDK := context.WithCancel(context.Background())
			defer cancelSDK()
			callerCtx, cancelCallerCtx := context.WithCancel(context.Background())
			defer cancelCallerCtx()
			caller := httptest.NewRequest("GET", "/v1/models", nil).WithContext(callerCtx)
			go func() {
				<-started
				if cancelCaller {
					cancelCallerCtx()
				} else {
					cancelSDK()
				}
			}()
			status, payload, err := callLoopback(sdkCtx, handler, caller, http.MethodGet, "/v1/models", "", nil, 1024)
			if !errors.Is(err, context.Canceled) || payload != nil {
				t.Fatalf("status=%d payload=%q err=%v", status, payload, err)
			}
			select {
			case <-finished:
			default:
				t.Fatal("handler did not observe cancellation")
			}
		})
	}
}
