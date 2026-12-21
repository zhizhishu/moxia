package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestExplicitCORSOriginPolicy(t *testing.T) {
	const list = " https://Panel.Example.test/, reports.example.test:8443, [::1]:8443 "
	for _, tc := range []struct {
		allowed, origin string
		want            bool
	}{
		{"", "https://panel.example.test", false},
		{"*", "https://panel.example.test", false},
		{list, "", false},
		{list, "null", false},
		{list, "https://PANEL.example.test", true},
		{list, "http://panel.example.test", false},
		{list, "https://reports.example.test:8443/", true},
		{list, "http://reports.example.test:8443", true},
		{list, "https://reports.example.test", false},
		{list, "https://[::1]:8443", true},
		{list, "ftp://reports.example.test:8443", false},
		{list, "reports.example.test:8443", false},
		{list, "https://other.example.test", false},
		{list, "https://reports.example.test:8443/subpath", false},
		{list, "https://reports.example.test:8443?x=1", false},
		{list, "https://reports.example.test:8443#note", false},
		{"*, https://panel.example.test", "https://other.example.test", false},
	} {
		if got := matchesCORSOrigin(tc.allowed, tc.origin); got != tc.want {
			t.Errorf("policy(%q, %q) = %t, want %t", tc.allowed, tc.origin, got, tc.want)
		}
	}
}

// corsFixture calls the same policy implementation used by Cors, without any
// settings database or network listener. Accepted ordinary requests must continue.
func corsFixture(t *testing.T, allowed, origin, method, requestedMethod, requestedHeaders string) *http.Response {
	t.Helper()
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		c.Writer.Header().Add("Vary", "Accept-Encoding")
		applyCORS(c, allowed, c.GetHeader("Origin"))
	})
	engine.Any("/sample", func(c *gin.Context) { c.Status(http.StatusAccepted) })
	req := httptest.NewRequest(method, "/sample", nil)
	req.Header.Set("Origin", origin)
	req.Header.Set("Access-Control-Request-Method", requestedMethod)
	req.Header.Set("Access-Control-Request-Headers", requestedHeaders)
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	res := rec.Result()
	t.Cleanup(func() { _ = res.Body.Close() })
	return res
}

func TestCredentialedAndPublicCORS(t *testing.T) {
	const origin = "https://panel.example.test"
	const expose = "Content-Disposition, Mcp-Session-Id, MCP-Protocol-Version"
	for _, tc := range []struct {
		allowed, wantOrigin, credentials, exposed string
	}{
		{"", "", "", ""},
		{"other.example.test", "", "", ""},
		{"*", "*", "", expose},
		{"panel.example.test", origin, "true", expose},
	} {
		res := corsFixture(t, tc.allowed, origin, http.MethodGet, "", "")
		if res.StatusCode != http.StatusAccepted {
			t.Errorf("setting %q: normal request did not continue", tc.allowed)
		}
		for header, want := range map[string]string{
			"Access-Control-Allow-Origin":      tc.wantOrigin,
			"Access-Control-Allow-Credentials": tc.credentials,
			"Access-Control-Expose-Headers":    tc.exposed,
		} {
			if got := res.Header.Get(header); got != want {
				t.Errorf("setting %q: %s = %q, want %q", tc.allowed, header, got, want)
			}
		}
		if tc.credentials != "" {
			got := strings.Join(res.Header.Values("Vary"), ",")
			if !strings.Contains(got, "Origin") || !strings.Contains(got, "Accept-Encoding") {
				t.Errorf("Vary replaced or missing: %q", got)
			}
		}
	}
}

func TestCORSPreflight(t *testing.T) {
	const origin = "https://panel.example.test"
	const customHeaders = "Authorization, Mcp-Session-Id"
	for _, tc := range []struct {
		allowed, requested, wantHeaders string
	}{
		{"*", customHeaders, customHeaders},
		{"*", "", "*"},
		{origin, customHeaders, customHeaders},
		{origin, "", "Accept, Authorization, Content-Type, Mcp-Session-Id, MCP-Protocol-Version"},
	} {
		res := corsFixture(t, tc.allowed, origin, http.MethodOptions, "PATCH", tc.requested)
		if res.StatusCode != http.StatusNoContent ||
			res.Header.Get("Access-Control-Allow-Methods") != "GET, POST, PUT, PATCH, DELETE, OPTIONS" ||
			res.Header.Get("Access-Control-Allow-Headers") != tc.wantHeaders ||
			res.Header.Get("Access-Control-Max-Age") != "43200" {
			t.Errorf("unexpected preflight for %q: %d %v", tc.allowed, res.StatusCode, res.Header)
		}
	}
	if res := corsFixture(t, "*", origin, http.MethodOptions, "", ""); res.StatusCode != http.StatusAccepted {
		t.Fatalf("ordinary OPTIONS request was treated as a preflight: %d", res.StatusCode)
	}
}

func TestCORSRequestWithoutOriginContinues(t *testing.T) {
	engine := gin.New()
	engine.Use(Cors())
	engine.GET("/sample", func(c *gin.Context) { c.Status(http.StatusAccepted) })
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sample", nil))
	if rec.Code != http.StatusAccepted || rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("request without Origin: status %d, headers %v", rec.Code, rec.Header())
	}
}
