package handlers

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/middleware"
	"github.com/zhizhishu/moxia/internal/server/router"
	"github.com/zhizhishu/moxia/internal/utils/xurl"
)

const (
	sec21Login    = "/api/v1/user/login"
	sec21Status   = "/api/v1/user/status"
	sec21CheckIn  = "/api/v1/user/check-in"
	sec21Logout   = "/api/v1/user/logout"
	sec21Origin   = "http://panel.example.test"
	sec21Password = "fixture-only-passphrase"
)

// These tests own a disposable SQLite database. The production DB handle,
// setting cache and auth limiters are process-wide; do not run in parallel.
func sec21Engine(t *testing.T) *gin.Engine {
	t.Helper()
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "routes.sqlite"), false); err != nil {
		t.Fatalf("init fixture DB: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close fixture DB: %v", err)
		}
	})
	if err := op.InitCache(); err != nil {
		t.Fatalf("init fixture cache: %v", err)
	}
	middleware.ResetAuthLimitersForTest()
	t.Cleanup(middleware.ResetAuthLimitersForTest)
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(middleware.SecurityHeaders(), middleware.Cors())
	RegisterRoutes()
	if err := router.RegisterAll(engine); err != nil {
		t.Fatal(err)
	}
	return engine
}

func sec21Setting(t *testing.T, key model.SettingKey, value string) {
	t.Helper()
	if err := op.SettingSetString(key, value); err != nil {
		t.Fatalf("set fixture %s: %v", key, err)
	}
}

func sec21User(t *testing.T, name string, role model.UserRole) {
	t.Helper()
	_, err := op.UserCreate(model.UserCreateRequest{
		Username: name, Password: sec21Password, Role: role, Status: model.UserStatusActive,
	}, context.Background())
	if err != nil {
		t.Fatalf("create fixture %s: %v", name, err)
	}
}

func sec21JSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Send only to the in-memory engine. Never log response bodies: successful
// login replies contain a (disposable but still unnecessary to log) token.
func sec21Call(t *testing.T, engine *gin.Engine, method, target, body string, want int, headers ...string) *httptest.ResponseRecorder {
	t.Helper()
	if len(headers)%2 != 0 {
		t.Fatal("incomplete fixture header")
	}
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Host = "panel.example.test"
	req.RemoteAddr = "192.0.2.47:44321"
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	if rec.Code != want {
		t.Fatalf("%s %s: got %d, want %d", method, target, rec.Code, want)
	}
	return rec
}

func sec21Cookie(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	res := rec.Result()
	defer res.Body.Close()
	var found *http.Cookie
	for _, c := range res.Cookies() {
		if c.Name == "moxia_session" {
			if found != nil {
				t.Fatal("duplicate session cookie")
			}
			found = c
		}
	}
	if found == nil || found.Path != "/api" || !found.HttpOnly || found.SameSite != http.SameSiteLaxMode {
		t.Fatal("missing session cookie or incorrect Path, HttpOnly, or SameSite")
	}
	return found
}

func sec21SignedIn(t *testing.T, engine *gin.Engine, name string) (cookieHeader, bearerHeader string) {
	t.Helper()
	body := sec21JSON(t, map[string]string{"username": name, "password": sec21Password})
	rec := sec21Call(t, engine, "POST", sec21Login, body, http.StatusOK)
	c := sec21Cookie(t, rec)
	var reply struct {
		Data model.UserLoginResponse `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}
	if c.Value == "" || c.Value != reply.Data.Token || c.MaxAge <= 0 || c.Secure {
		t.Fatal("HTTP login cookie and CLI token did not match the session contract")
	}
	return c.Name + "=" + c.Value, "Bearer " + reply.Data.Token
}

func TestSEC21RouteHeadersAndCORS(t *testing.T) {
	e := sec21Engine(t)
	const route = "/api/v1/user/registration-options"
	for _, tc := range []struct {
		name, target, forwarded, hsts string
	}{
		{"plain", route, "", ""},
		{"direct TLS", "https://panel.example.test" + route, "", "max-age=31536000; includeSubDomains"},
		{"untrusted peer", route, "https", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := sec21Call(t, e, "GET", tc.target, "", 200, "X-Forwarded-Proto", tc.forwarded).Header()
			for key, want := range map[string]string{
				"Strict-Transport-Security": tc.hsts,
				"X-Content-Type-Options":    "nosniff",
				"X-Frame-Options":           "DENY",
				"Referrer-Policy":           "strict-origin-when-cross-origin",
				"Permissions-Policy":        "camera=(), microphone=(), geolocation=()",
			} {
				if got := h.Get(key); got != want {
					t.Errorf("%s=%q, want %q", key, got, want)
				}
			}
			csp := h.Get("Content-Security-Policy")
			if strings.Contains(csp, "'unsafe-eval'") || !strings.Contains(csp, "frame-ancestors 'none'") {
				t.Errorf("unexpected CSP: %q", csp)
			}
		})
	}

	const origin = "https://ui.example.test"
	for _, tc := range []struct {
		name, setting, client, allowOrigin, credentials string
	}{
		{"wildcard", "*", origin, "*", ""},
		{"explicit host", "ui.example.test", origin, origin, "true"},
		{"not listed", "ui.example.test", "https://other.example.test", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sec21Setting(t, model.SettingKeyCORSAllowOrigins, tc.setting)
			h := sec21Call(t, e, "GET", route, "", 200, "Origin", tc.client).Header()
			if h.Get("Access-Control-Allow-Origin") != tc.allowOrigin || h.Get("Access-Control-Allow-Credentials") != tc.credentials {
				t.Fatal("CORS access headers did not match configured policy")
			}
			if tc.credentials != "" && !strings.Contains(strings.Join(h.Values("Vary"), ","), "Origin") {
				t.Error("credentialed response missing Vary: Origin")
			}
			if tc.allowOrigin == "" {
				return
			}
			pre := sec21Call(t, e, "OPTIONS", route, "", 204,
				"Origin", tc.client, "Access-Control-Request-Method", "GET",
				"Access-Control-Request-Headers", "X-Fixture").Header()
			if pre.Get("Access-Control-Allow-Origin") != tc.allowOrigin || pre.Get("Access-Control-Allow-Credentials") != tc.credentials ||
				pre.Get("Access-Control-Allow-Headers") != "X-Fixture" || pre.Get("X-Content-Type-Options") != "nosniff" {
				t.Error("preflight lost its CORS policy or global security headers")
			}
		})
	}
}

func TestSEC21RouteRoles(t *testing.T) {
	e := sec21Engine(t)
	for _, path := range []string{"/api/v1/user/list", sec21Status, "/api/v1/channel/list"} {
		sec21Call(t, e, "GET", path, "", 401)
	}
	sec21User(t, "ordinary", model.UserRoleUser)
	sec21User(t, "operator", model.UserRoleAdmin)
	ordinary, _ := sec21SignedIn(t, e, "ordinary")
	admin, _ := sec21SignedIn(t, e, "operator")
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/v1/log/storage"}, {"DELETE", "/api/v1/log/clear"},
	} {
		// Supply a valid same-origin context so 403 tests the role, not CSRF.
		sec21Call(t, e, tc.method, tc.path, "", 403, "Cookie", ordinary, "Origin", sec21Origin)
		sec21Call(t, e, tc.method, tc.path, "", 200, "Cookie", admin, "Origin", sec21Origin)
	}
}

func TestSEC21RouteLoginLimit(t *testing.T) {
	e := sec21Engine(t)
	sec21User(t, "limited", model.UserRoleUser)
	const wrong = `{"username":"limited","password":"fixture-incorrect"}`
	for i := 0; i < 10; i++ {
		sec21Call(t, e, "POST", sec21Login, wrong, 401)
	}
	body := sec21JSON(t, map[string]string{"username": "limited", "password": sec21Password})
	locked := sec21Call(t, e, "POST", sec21Login, body, 429)
	retry, err := strconv.Atoi(locked.Header().Get("Retry-After"))
	if err != nil || retry < 1 {
		t.Fatal("429 did not supply a positive Retry-After")
	}
	var reply struct {
		Code string `json:"error_code"`
	}
	if err := json.Unmarshal(locked.Body.Bytes(), &reply); err != nil || reply.Code != "rate_limited" {
		t.Fatal("429 did not supply the rate_limited code")
	}
	middleware.ResetAuthLimitersForTest()
	sec21SignedIn(t, e, "limited")
}

func TestSEC21RouteCookieAndCLI(t *testing.T) {
	e := sec21Engine(t)
	sec21Setting(t, model.SettingKeyCORSAllowOrigins, "*")
	sec21Setting(t, model.SettingKeyCheckInEnabled, "true")
	sec21Setting(t, model.SettingKeyCheckInRewardAmount, "1")
	sec21User(t, "browser", model.UserRoleAdmin)
	sec21User(t, "cli", model.UserRoleUser)
	cookie, _ := sec21SignedIn(t, e, "browser")
	_, bearer := sec21SignedIn(t, e, "cli")
	sec21Call(t, e, "GET", sec21Status, "", 200, "Cookie", cookie)
	// Exercise a real admin-only read without requesting any secret value.
	sec21Call(t, e, "GET", "/api/v1/user/list", "", 200, "Cookie", cookie)
	// Independently pin the stronger settings-login guard and the transport
	// marker using an empty response, without accessing a secret or backup.
	const marker = "/api/sec21/fixture-session"
	e.GET(marker, middleware.Auth(), middleware.AdminOnly(), func(c *gin.Context) {
		if !requireAdminLogin(c) {
			return
		}
		if c.GetString("auth_transport") != "cookie" {
			t.Error("cookie session has incorrect transport marker")
		}
		c.Status(http.StatusNoContent)
	})
	sec21Call(t, e, "GET", marker, "", 204, "Cookie", cookie)
	for _, tc := range []struct{ name, origin, site string }{
		{"different origin", "https://other.example.test", ""},
		{"cross-site", "", "cross-site"},
		{"same-site but not same-origin", "", "same-site"},
		{"opaque origin", "null", ""},
		{"no browser evidence", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			headers := []string{"Cookie", cookie}
			if tc.origin != "" {
				headers = append(headers, "Origin", tc.origin)
			}
			if tc.site != "" {
				headers = append(headers, "Sec-Fetch-Site", tc.site)
			}
			sec21Call(t, e, "POST", sec21CheckIn, "{}", 403, headers...)
		})
	}
	sec21Call(t, e, "POST", sec21CheckIn, "{}", 200, "Origin", sec21Origin, "Cookie", cookie)
	sec21Call(t, e, "POST", sec21CheckIn, "{}", 200, "Authorization", bearer)

	denied := sec21Call(t, e, "POST", sec21Logout, "", 403, "Cookie", cookie)
	if len(denied.Header().Values("Set-Cookie")) != 0 {
		t.Fatal("rejected logout changed the browser cookie")
	}
	c := sec21Cookie(t, sec21Call(t, e, "POST", sec21Logout, "", 200, "Origin", sec21Origin, "Cookie", cookie))
	if c.Value != "" || c.MaxAge >= 0 {
		t.Fatal("logout did not expire the cookie")
	}
}

func TestSEC21RouteOutboundPolicy(t *testing.T) {
	e := sec21Engine(t)
	sec21User(t, "probe-admin", model.UserRoleAdmin)
	_, bearer := sec21SignedIn(t, e, "probe-admin")

	// Both listeners are owned by this test. The proxy stub NEVER forwards;
	// the target returns only synthetic discovery data. No DNS or real proxy.
	var targetHits, proxyHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"id":"fixture-model"}]}`)
	}))
	t.Cleanup(target.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		if r.Method != http.MethodHead || r.URL.String() != target.URL+"/" {
			t.Error("unexpected request at non-forwarding proxy fixture")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(proxy.Close)

	const fetchRoute = "/api/v1/channel/fetch-model"
	const proxyRoute = "/api/v1/channel/test-proxy"
	for _, tc := range []struct {
		name, policy, base string
		allow              bool
	}{
		{"default permits local fixture", "", target.URL, true},
		{"reject non-HTTP scheme", "", strings.Replace(target.URL, "http:", "fixture:", 1), false},
		{"strict denies local fixture", "true", target.URL, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(xurl.OutboundBlockPrivateNetEnv, tc.policy)
			startTarget, startProxy := targetHits.Load(), proxyHits.Load()
			wantHTTP := http.StatusInternalServerError
			if tc.allow {
				wantHTTP = http.StatusOK
			}
			// The real fetch route binds model.Channel (base_urls, not base_url).
			body := sec21JSON(t, model.Channel{
				Type: model.ChannelTypeOpenAIChat, BaseUrls: []model.BaseUrl{{URL: tc.base}},
			})
			rec := sec21Call(t, e, "POST", fetchRoute, body, wantHTTP, "Authorization", bearer)
			var models struct {
				Message string   `json:"message"`
				Data    []string `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &models); err != nil {
				t.Fatal(err)
			}
			if tc.allow {
				if len(models.Data) != 1 || models.Data[0] != "fixture-model" {
					t.Fatal("model-list route did not return the local fixture model")
				}
			} else if !strings.Contains(models.Message, xurl.ErrBlockedOutboundTarget.Error()) {
				t.Fatal("model-list refused for a reason other than the outbound policy")
			}

			// The real proxy route reports BOTH success and rejection in an HTTP
			// 200 envelope: an HTTP-status-only assertion misses its policy result.
			body = sec21JSON(t, map[string]string{"channel_proxy": proxy.URL, "base_url": tc.base})
			rec = sec21Call(t, e, "POST", proxyRoute, body, 200, "Authorization", bearer)
			var probe struct {
				Data struct {
					OK      *bool  `json:"ok"`
					Message string `json:"message"`
				} `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &probe); err != nil {
				t.Fatal(err)
			}
			if probe.Data.OK == nil || *probe.Data.OK != tc.allow {
				t.Fatal("proxy result did not match policy")
			}
			if !tc.allow && !strings.Contains(probe.Data.Message, xurl.ErrBlockedOutboundTarget.Error()) {
				t.Fatal("proxy refused for a reason other than the outbound policy")
			}
			var wantHits int32
			if tc.allow {
				wantHits = 1
			}
			if targetHits.Load()-startTarget != wantHits || proxyHits.Load()-startProxy != wantHits {
				t.Fatalf("expected %d request(s) at each local fixture", wantHits)
			}
		})
	}
}
