package middleware

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestIsHTTPSRequestWithoutRequest(t *testing.T) {
	if IsHTTPSRequest(nil) || IsHTTPSRequest(&gin.Context{}) {
		t.Fatal("missing request must not be considered HTTPS")
	}
}

func TestSecurityHeadersBeforeHandler(t *testing.T) {
	wantPolicy := strings.Join([]string{
		"default-src 'self'",
		"script-src 'self' 'unsafe-inline'",
		"style-src 'self' 'unsafe-inline'",
		"img-src 'self' data: blob: https: http:",
		"font-src 'self' data:",
		"media-src 'self' data: blob: https: http:",
		"connect-src 'self' https: http: ws: wss:",
		"worker-src 'self' blob:",
		"frame-src 'self' blob: data:",
		"object-src 'none'",
		"base-uri 'self'",
		"form-action 'self'",
		"frame-ancestors 'none'",
	}, "; ")
	const hsts = "max-age=31536000; includeSubDomains"
	for _, tc := range []struct {
		name, peer, forwarded string
		tls                   bool
		wantHSTS              string
	}{
		{"http", "192.0.2.77:8080", "", false, ""},
		{"direct tls", "192.0.2.77:8080", "", true, hsts},
		{"untrusted peer", "192.0.2.77:8080", "https", false, ""},
		{"trusted first protocol", "173.245.48.7:8443", " HTTPS , http", false, hsts},
		{"trusted second protocol ignored", "173.245.48.7:8443", "http, https", false, ""},
		{"tls takes precedence", "173.245.48.7:8443", "http", true, hsts},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := gin.New()
			engine.Use(SecurityHeaders())
			engine.GET("/sample", func(c *gin.Context) {
				if got := c.Writer.Header().Get("Content-Security-Policy"); got != wantPolicy {
					t.Errorf("handler saw CSP %q; want %q", got, wantPolicy)
				}
				c.AbortWithStatus(http.StatusTeapot)
			})
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/sample", nil)
			req.RemoteAddr = tc.peer
			req.Header.Set("X-Forwarded-Proto", tc.forwarded)
			if tc.tls {
				req.TLS = &tls.ConnectionState{}
			}
			engine.ServeHTTP(rec, req)
			if rec.Code != http.StatusTeapot {
				t.Fatalf("handler did not run: %d", rec.Code)
			}
			for header, want := range map[string]string{
				"X-Content-Type-Options":    "nosniff",
				"X-Frame-Options":           "DENY",
				"Referrer-Policy":           "strict-origin-when-cross-origin",
				"Permissions-Policy":        "camera=(), microphone=(), geolocation=()",
				"Content-Security-Policy":   wantPolicy,
				"Strict-Transport-Security": tc.wantHSTS,
			} {
				if got := rec.Result().Header.Get(header); got != want {
					t.Errorf("%s = %q, want %q", header, got, want)
				}
			}
		})
	}
}
