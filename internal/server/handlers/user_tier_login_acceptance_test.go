package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/server/middleware"
)

func TestSuccessfulWebLoginStoresLatestTrustedIP(t *testing.T) {
	for _, tc := range []struct {
		name, peer, forwarded, want string
	}{
		{"DirectIPv4", "192.0.2.27:12345", "", "192.0.2.27"},
		{"IPv6WithUntrustedForwardedHeader", "[2001:db8::27]:12345", "192.0.2.166", "2001:db8::27"},
		{"TrustedProxy", "172.20.0.8:12345", "198.51.100.27, 172.20.0.7", "198.51.100.27"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertTierSuccessfulWebLogin(t, tc.peer, tc.forwarded, tc.want)
		})
	}
}

func assertTierSuccessfulWebLogin(t *testing.T, peer, forwarded, wantIP string) {
	t.Helper()
	setupUserJWTExpireTestDB(t)
	if err := op.SettingSetString(model.SettingKeyTrustedProxies, "172.20.0.0/16"); err != nil {
		t.Fatal(err)
	}
	engine := newLoginRouter()
	engine.GET("/api/v1/user/list", middleware.Auth(), middleware.AdminOnly(), listUser)

	start := time.Now().Unix()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/user/login", strings.NewReader(`{"username":"admin","password":"password"}`))
	req.Header.Set("Content-Type", "application/json")
	if forwarded != "" {
		req.Header.Set("X-Forwarded-For", forwarded)
	}
	req.RemoteAddr = peer
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("fixture login returned %d", rec.Code)
	}
	var signedIn struct {
		Data struct {
			Token string                     `json:"token"`
			User  map[string]json.RawMessage `json:"user"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &signedIn); err != nil || signedIn.Data.Token == "" {
		t.Fatalf("decode successful login: %v", err)
	}
	for _, field := range []string{"last_login_ip", "last_login_at"} {
		if _, ok := signedIn.Data.User[field]; ok {
			t.Errorf("login response exposes admin-only field %q", field)
		}
	}

	req = httptest.NewRequest(http.MethodPost, "/api/v1/user/login", strings.NewReader(`{"username":"admin","password":"wrong-test-password"}`))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "192.0.2.9:12345"
	rec = httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password returned %d, want 401", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/user/list", nil)
	req.Header.Set("Authorization", "Bearer "+signedIn.Data.Token)
	rec = httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("fixture admin list returned %d", rec.Code)
	}
	var listed struct {
		Data []struct {
			Username    string `json:"username"`
			LastLoginIP string `json:"last_login_ip"`
			LastLoginAt int64  `json:"last_login_at"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode admin list: %v", err)
	}
	for _, user := range listed.Data {
		if user.Username == "admin" {
			if user.LastLoginIP != wantIP || user.LastLoginAt < start || user.LastLoginAt > time.Now().Unix() {
				t.Errorf("latest successful web login = (%q, %d), want %q and a timestamp within the test", user.LastLoginIP, user.LastLoginAt, wantIP)
			}
			return
		}
	}
	t.Fatal("fixture user not found in admin list")
}
