package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/auth"
)

func TestCookieWriteProvenance(t *testing.T) {
	const host = "panel.example.test:8443"
	const local = "https://" + host
	const allowed = "https://console.example.test"
	allow := func(origin string) bool { return origin == allowed }
	for _, tc := range []struct {
		name, site, origin, referer string
		want                        bool
	}{
		{"same origin", "", local, "", true},
		{"case insensitive host", "", "https://PANEL.example.test:8443", "", true},
		{"fetch metadata only", " SAME-ORIGIN ", "", "", true},
		{"referer with path and query", "", "", local + "/app?page=2", true},
		{"allowlisted origin", "same-site", allowed, "", true},
		{"allowlisted cross-site", "cross-site", allowed, "", true},
		{"allowlisted referer", "", "", allowed + "/app?page=2", true},
		{"no provenance", "", "", "", false},
		{"opaque origin", "same-origin", "null", local, false},
		{"missing port", "", "https://panel.example.test", "", false},
		{"http downgrade", "", "http://" + host, "", false},
		{"referer downgrade", "", "", "http://" + host + "/page", false},
		{"same-site is not authority", "same-site", local, "", false},
		{"cross-site is not authority", "cross-site", local, "", false},
		{"cross-site no origin", "cross-site", "", allowed + "/page", false},
		{"unknown origin outranks referer", "same-origin", "https://other.test", local, false},
		{"unsupported scheme", "", "about:blank", "", false},
		{"origin cannot have userinfo", "", "https://name@" + host, "", false},
		{"origin cannot have a path", "", local + "/path", "", false},
		{"origin cannot have a query", "", local + "?", "", false},
		{"origin cannot have a fragment", "", local + "#", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := make(http.Header)
			h.Set("Sec-Fetch-Site", tc.site)
			h.Set("Origin", tc.origin)
			h.Set("Referer", tc.referer)
			if got := cookieWriteAllowed(host, true, h, allow); got != tc.want {
				t.Fatalf("cookie write allowed = %v; want %v", got, tc.want)
			}
		})
	}
}

func TestVerifyCookieCSRFMethodsAndHost(t *testing.T) {
	for _, method := range []string{"GET", "HEAD", "OPTIONS", "POST", "PUT", "PATCH", "DELETE", "TRACE"} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(method, "http://panel.test/api", nil)
		if got, want := VerifyCookieCSRF(c), method == "GET" || method == "HEAD" || method == "OPTIONS"; got != want {
			t.Errorf("%s without provenance = %v, want %v", method, got, want)
		}
	}
	setupMiddlewareAuthDB(t)
	if err := op.SettingSetString(model.SettingKeyTrustedProxies, "192.0.2.40/32"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := op.SettingSetString(model.SettingKeyTrustedProxies, ""); err != nil {
			t.Error(err)
		}
	})
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "http://inside.example.test/api", nil)
	c.Request.RemoteAddr = "192.0.2.40:8000"
	c.Request.Header.Set("X-Forwarded-Host", " Front.example.test:443 , inside.example.test")
	c.Request.Header.Set("X-Forwarded-Proto", "https")
	c.Request.Header.Set("Origin", "https://front.example.test:443")
	if !VerifyCookieCSRF(c) {
		t.Fatal("trusted proxy origin was not recognized")
	}
	c.Request.Header.Set("Origin", "http://front.example.test:443")
	if VerifyCookieCSRF(c) {
		t.Fatal("trusted HTTPS origin accepted an HTTP source")
	}
	// No parseable immediate peer: forwarding headers do not select the target.
	c.Request.RemoteAddr = ""
	if got := effectiveRequestHost(c); got != "inside.example.test" {
		t.Errorf("direct authority = %q", got)
	}
	c.Request.Header.Set("Origin", "http://inside.example.test")
	c.Request.Header.Add("Origin", "https://front.example.test:443")
	if VerifyCookieCSRF(c) {
		t.Fatal("ambiguous Origin accepted")
	}
}

func TestSessionCookieLifecycle(t *testing.T) {
	const value = "session-fixture"
	for _, tc := range []struct {
		scheme, expiry string
		fallback       bool
	}{
		{"https", time.Now().Add(2 * time.Hour).Format(time.RFC3339), false},
		{"http", "not-a-time", true},
		{"http", time.Unix(0, 0).UTC().Format(time.RFC3339), true},
	} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("POST", tc.scheme+"://panel.test/api", nil)
		if got := ReadSessionCookie(c); got != "" {
			t.Fatal("unexpected initial session")
		}
		SetSessionCookie(c, value, tc.expiry)
		ClearSessionCookie(c)
		cookies := w.Result().Cookies()
		if len(cookies) != 2 {
			t.Fatalf("got %d cookie headers, want 2", len(cookies))
		}
		for _, ck := range cookies {
			if ck.Name != SessionCookieName || ck.Path != "/api" || ck.Domain != "" || !ck.HttpOnly ||
				ck.Secure != (tc.scheme == "https") || ck.SameSite != http.SameSiteLaxMode {
				t.Fatal("incorrect cookie scope or browser flags")
			}
		}
		issued, cleared := cookies[0], cookies[1]
		if issued.Value != value || issued.MaxAge <= 0 || issued.MaxAge > 7200 ||
			(tc.fallback && issued.MaxAge != 900) || (!tc.fallback && issued.MaxAge <= 900) {
			t.Errorf("incorrect issue value or lifetime (MaxAge=%d)", issued.MaxAge)
		}
		if cleared.Value != "" || cleared.MaxAge >= 0 || !cleared.Expires.Equal(time.Unix(0, 0)) {
			t.Fatal("clear must expire the same cookie")
		}
		c.Request.AddCookie(issued)
		if ReadSessionCookie(c) != value {
			t.Fatal("issued cookie did not round-trip")
		}
	}
}

func TestAuthSessionTransportPolicy(t *testing.T) {
	ctx := setupMiddlewareAuthDB(t)
	user := createMiddlewareAuthUser(t, ctx)
	jwt, _, err := auth.GenerateJWTToken(user, 5)
	if err != nil {
		t.Fatal(err)
	}
	const adminFixture = "unit-test-only-automation-credential"
	if err := op.SettingSetString(model.SettingKeyAdminToken, adminFixture); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := op.SettingSetString(model.SettingKeyAdminToken, ""); err != nil {
			t.Error(err)
		}
	})
	engine := gin.New()
	engine.POST("/api/fixture", Auth(), func(c *gin.Context) {
		c.String(http.StatusOK, "%s/%s", c.GetString("auth_method"), c.GetString("auth_transport"))
	})
	for _, tc := range []struct {
		name, header, cookie, origin, marker string
		code                                 int
		clear                                bool
	}{
		{"no credentials", "", "", "", "", 401, false},
		{"invalid cookie", "", "unrecognized-fixture", "", "", 401, true},
		{"admin token not a session", "", adminFixture, "http://panel.test", "", 401, true},
		{"cookie requires provenance", "", jwt, "", "", 403, false},
		{"cookie with origin", "", jwt, "http://panel.test", "jwt/cookie", 200, false},
		{"header first", "Bearer invalid-fixture", jwt, "http://panel.test", "", 401, false},
		{"CLI jwt", " bEaReR  " + jwt + " ", "", "", "jwt/bearer", 200, false},
		{"CLI automation", "Bearer " + adminFixture, "", "", "admin_token/bearer", 200, false},
		{"header wins over cookie", "Bearer " + jwt, "invalid-fixture", "", "jwt/bearer", 200, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "http://panel.test/api/fixture", nil)
			req.Header.Set("Authorization", tc.header)
			req.Header.Set("Origin", tc.origin)
			if tc.cookie != "" {
				req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: tc.cookie})
			}
			w := httptest.NewRecorder()
			engine.ServeHTTP(w, req)
			if w.Code != tc.code || (tc.marker != "" && w.Body.String() != tc.marker) {
				t.Errorf("status or auth context mismatch: status=%d, want %d", w.Code, tc.code)
			}
			cookies := w.Result().Cookies()
			if tc.clear {
				if len(cookies) != 1 || cookies[0].Name != SessionCookieName ||
					cookies[0].MaxAge >= 0 || cookies[0].Value != "" {
					t.Error("expected removal of invalid session")
				}
			} else if len(cookies) != 0 {
				t.Error("unexpected session mutation")
			}
		})
	}
}
