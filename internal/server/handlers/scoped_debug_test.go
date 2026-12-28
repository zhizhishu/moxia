package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	adminlogs "github.com/zhizhishu/moxia/internal/admin/logs"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/auth"
	"github.com/zhizhishu/moxia/internal/server/router"
)

const (
	scopedDebugStatusPath  = "/api/v1/log/scoped-debug"
	scopedDebugEnablePath  = "/api/v1/log/scoped-debug/enable"
	scopedDebugDisablePath = "/api/v1/log/scoped-debug/disable"
)

type scopedDebugHandlerFixture struct {
	admin  model.User
	user   model.User
	key    model.APIKey
	other  model.APIKey
	engine *gin.Engine
}

func newScopedDebugHandlerFixture(t *testing.T) scopedDebugHandlerFixture {
	t.Helper()
	ctx := setupSettingAuthTestDB(t)
	admin := seedSettingAuthSiteSecrets(t, ctx)
	user, err := op.UserCreate(model.UserCreateRequest{
		Username: "scoped-debug-viewer",
		Password: "fixture-password",
		Role:     model.UserRoleUser,
		Status:   model.UserStatusActive,
	}, ctx)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	createKey := func(owner model.User, name string) model.APIKey {
		t.Helper()
		key := model.APIKey{UserID: owner.ID, Name: name, APIKey: auth.GenerateAPIKey(), Enabled: true}
		if err := op.APIKeyCreate(&key, ctx); err != nil {
			t.Fatalf("create api key %s: %v", name, err)
		}
		t.Cleanup(func() { _, _ = adminlogs.DisableScopedDebug(key.ID) })
		return key
	}
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	RegisterRoutes()
	if err := router.RegisterAll(engine); err != nil {
		t.Fatalf("register routes: %v", err)
	}
	return scopedDebugHandlerFixture{
		admin:  admin,
		user:   user,
		key:    createKey(admin, "scoped-debug-key"),
		other:  createKey(user, "scoped-debug-other"),
		engine: engine,
	}
}

func scopedDebugRequest(engine *gin.Engine, method, target, bearer, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, bytes.NewReader([]byte(body)))
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	return rec
}

func decodeScopedDebugData[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var envelope struct {
		Data T `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode response: %v body=%s", err, rec.Body.String())
	}
	return envelope.Data
}

func TestScopedDebugAdminEndpointsAuthAndValidation(t *testing.T) {
	fx := newScopedDebugHandlerFixture(t)
	adminJWT := jwtBearer(t, fx.admin)
	userJWT := jwtBearer(t, fx.user)

	for _, tc := range []struct {
		name   string
		method string
		path   string
		bearer string
		want   int
	}{
		{"status no auth", http.MethodGet, scopedDebugStatusPath, "", http.StatusUnauthorized},
		{"status bad token", http.MethodGet, scopedDebugStatusPath, "invalid", http.StatusUnauthorized},
		{"status non-admin", http.MethodGet, scopedDebugStatusPath, userJWT, http.StatusForbidden},
		{"status admin jwt", http.MethodGet, scopedDebugStatusPath, adminJWT, http.StatusOK},
		{"status admin token", http.MethodGet, scopedDebugStatusPath, adminTokenBearer(), http.StatusOK},
		{"enable no auth", http.MethodPost, scopedDebugEnablePath, "", http.StatusUnauthorized},
		{"enable non-admin", http.MethodPost, scopedDebugEnablePath, userJWT, http.StatusForbidden},
		{"disable no auth", http.MethodPost, scopedDebugDisablePath, "", http.StatusUnauthorized},
		{"disable non-admin", http.MethodPost, scopedDebugDisablePath, userJWT, http.StatusForbidden},
	} {
		rec := scopedDebugRequest(fx.engine, tc.method, tc.path, tc.bearer, "")
		if rec.Code != tc.want {
			t.Fatalf("%s: status=%d want=%d body=%s", tc.name, rec.Code, tc.want, rec.Body.String())
		}
	}

	for _, tc := range []struct {
		name   string
		path   string
		body   string
		bearer string
		want   int
	}{
		{"enable malformed json", scopedDebugEnablePath, "{", adminJWT, http.StatusBadRequest},
		{"enable missing id", scopedDebugEnablePath, `{}`, adminJWT, http.StatusBadRequest},
		{"enable zero id", scopedDebugEnablePath, `{"api_key_id":0}`, adminJWT, http.StatusBadRequest},
		{"enable negative id", scopedDebugEnablePath, `{"api_key_id":-3}`, adminJWT, http.StatusBadRequest},
		{"enable string id", scopedDebugEnablePath, `{"api_key_id":"1"}`, adminJWT, http.StatusBadRequest},
		{"enable fractional id", scopedDebugEnablePath, `{"api_key_id":1.5}`, adminJWT, http.StatusBadRequest},
		{"enable negative ttl", scopedDebugEnablePath, fmt.Sprintf(`{"api_key_id":%d,"ttl_seconds":-1}`, fx.key.ID), adminJWT, http.StatusBadRequest},
		{"enable over max ttl", scopedDebugEnablePath, fmt.Sprintf(`{"api_key_id":%d,"ttl_seconds":%d}`, fx.key.ID, adminlogs.ScopedDebugMaxTTLSeconds+1), adminJWT, http.StatusBadRequest},
		{"enable missing key", scopedDebugEnablePath, `{"api_key_id":999999}`, adminJWT, http.StatusNotFound},
		{"disable malformed json", scopedDebugDisablePath, "not-json", adminJWT, http.StatusBadRequest},
		{"disable zero id", scopedDebugDisablePath, `{"api_key_id":0}`, adminJWT, http.StatusBadRequest},
		{"disable negative id", scopedDebugDisablePath, `{"api_key_id":-2}`, adminJWT, http.StatusBadRequest},
	} {
		rec := scopedDebugRequest(fx.engine, http.MethodPost, tc.path, tc.bearer, tc.body)
		if rec.Code != tc.want {
			t.Fatalf("%s: status=%d want=%d body=%s", tc.name, rec.Code, tc.want, rec.Body.String())
		}
	}

	rec := scopedDebugRequest(fx.engine, http.MethodGet, scopedDebugStatusPath, adminJWT, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status after rejected requests: status=%d body=%s", rec.Code, rec.Body.String())
	}
	status := decodeScopedDebugData[adminlogs.ScopedDebugSnapshot](t, rec)
	if len(status.Entries) != 0 {
		t.Fatalf("rejected requests must not create grants: %+v", status.Entries)
	}

	rec = scopedDebugRequest(fx.engine, http.MethodPost, scopedDebugDisablePath, adminJWT, `{"api_key_id":999999}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("disable unknown key: status=%d body=%s", rec.Code, rec.Body.String())
	}
	result := decodeScopedDebugData[adminlogs.ScopedDebugDisableResult](t, rec)
	if result.APIKeyID != 999999 || result.Disabled {
		t.Fatalf("disable unknown key result: %+v", result)
	}
}

func TestScopedDebugAdminEndpointsEnableStatusDisable(t *testing.T) {
	fx := newScopedDebugHandlerFixture(t)
	adminJWT := jwtBearer(t, fx.admin)

	rec := scopedDebugRequest(fx.engine, http.MethodPost, scopedDebugEnablePath, adminJWT,
		fmt.Sprintf(`{"api_key_id":%d,"ttl_seconds":60}`, fx.key.ID))
	if rec.Code != http.StatusOK {
		t.Fatalf("enable: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("enable response must not be cached")
	}
	entry := decodeScopedDebugData[adminlogs.ScopedDebugEntry](t, rec)
	if entry.APIKeyID != fx.key.ID || entry.EnabledAt <= 0 || entry.ExpiresAt <= entry.EnabledAt ||
		entry.RemainingSeconds < 1 || entry.RemainingSeconds > 60 {
		t.Fatalf("unexpected enable entry: %+v", entry)
	}
	for _, secret := range []string{fx.key.APIKey, fx.other.APIKey} {
		if strings.Contains(rec.Body.String(), secret) {
			t.Fatalf("enable response leaked key material: %s", rec.Body.String())
		}
	}

	rec = scopedDebugRequest(fx.engine, http.MethodGet, scopedDebugStatusPath, adminTokenBearer(), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("status response must not be cached")
	}
	status := decodeScopedDebugData[adminlogs.ScopedDebugSnapshot](t, rec)
	if status.DefaultTTLSeconds != adminlogs.ScopedDebugDefaultTTLSeconds ||
		status.MaxTTLSeconds != adminlogs.ScopedDebugMaxTTLSeconds ||
		len(status.Entries) != 1 || status.Entries[0].APIKeyID != fx.key.ID {
		t.Fatalf("unexpected status: %+v", status)
	}
	if op.LogModeDebugActive() {
		t.Fatal("scoped debug must not turn on global log_mode=debug")
	}
	for _, secret := range []string{fx.key.APIKey, fx.other.APIKey} {
		if strings.Contains(rec.Body.String(), secret) {
			t.Fatalf("status response leaked key material: %s", rec.Body.String())
		}
	}

	rec = scopedDebugRequest(fx.engine, http.MethodPost, scopedDebugDisablePath, adminJWT,
		fmt.Sprintf(`{"api_key_id":%d}`, fx.key.ID))
	if rec.Code != http.StatusOK {
		t.Fatalf("disable: status=%d body=%s", rec.Code, rec.Body.String())
	}
	result := decodeScopedDebugData[adminlogs.ScopedDebugDisableResult](t, rec)
	if result.APIKeyID != fx.key.ID || !result.Disabled {
		t.Fatalf("unexpected disable result: %+v", result)
	}

	rec = scopedDebugRequest(fx.engine, http.MethodGet, scopedDebugStatusPath, adminJWT, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status after disable: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"entries":[]`) {
		t.Fatalf("status after disable must serialize an empty entries array: %s", rec.Body.String())
	}
	status = decodeScopedDebugData[adminlogs.ScopedDebugSnapshot](t, rec)
	if len(status.Entries) != 0 {
		t.Fatalf("status after disable: %+v", status.Entries)
	}

	rec = scopedDebugRequest(fx.engine, http.MethodPost, scopedDebugDisablePath, adminJWT,
		fmt.Sprintf(`{"api_key_id":%d}`, fx.key.ID))
	if rec.Code != http.StatusOK {
		t.Fatalf("second disable: status=%d body=%s", rec.Code, rec.Body.String())
	}
	result = decodeScopedDebugData[adminlogs.ScopedDebugDisableResult](t, rec)
	if result.Disabled {
		t.Fatal("second disable must report disabled=false")
	}
}

func TestScopedDebugEnableDefaultsToShortTTL(t *testing.T) {
	fx := newScopedDebugHandlerFixture(t)
	adminJWT := jwtBearer(t, fx.admin)

	rec := scopedDebugRequest(fx.engine, http.MethodPost, scopedDebugEnablePath, adminJWT,
		fmt.Sprintf(`{"api_key_id":%d}`, fx.key.ID))
	if rec.Code != http.StatusOK {
		t.Fatalf("enable default ttl: status=%d body=%s", rec.Code, rec.Body.String())
	}
	entry := decodeScopedDebugData[adminlogs.ScopedDebugEntry](t, rec)
	if entry.RemainingSeconds < 1 || entry.RemainingSeconds > adminlogs.ScopedDebugDefaultTTLSeconds ||
		entry.ExpiresAt-entry.EnabledAt != int64(adminlogs.ScopedDebugDefaultTTLSeconds) {
		t.Fatalf("default ttl entry: %+v", entry)
	}
}

func TestScopedDebugEnableExpires(t *testing.T) {
	fx := newScopedDebugHandlerFixture(t)
	adminJWT := jwtBearer(t, fx.admin)

	rec := scopedDebugRequest(fx.engine, http.MethodPost, scopedDebugEnablePath, adminJWT,
		fmt.Sprintf(`{"api_key_id":%d,"ttl_seconds":1}`, fx.key.ID))
	if rec.Code != http.StatusOK {
		t.Fatalf("enable 1s grant: status=%d body=%s", rec.Code, rec.Body.String())
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		rec = scopedDebugRequest(fx.engine, http.MethodGet, scopedDebugStatusPath, adminJWT, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status: status=%d body=%s", rec.Code, rec.Body.String())
		}
		status := decodeScopedDebugData[adminlogs.ScopedDebugSnapshot](t, rec)
		if len(status.Entries) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("scoped debug grant did not expire: %+v", status.Entries)
		}
		time.Sleep(20 * time.Millisecond)
	}

	rec = scopedDebugRequest(fx.engine, http.MethodPost, scopedDebugDisablePath, adminJWT,
		fmt.Sprintf(`{"api_key_id":%d}`, fx.key.ID))
	if rec.Code != http.StatusOK {
		t.Fatalf("disable expired grant: status=%d body=%s", rec.Code, rec.Body.String())
	}
	result := decodeScopedDebugData[adminlogs.ScopedDebugDisableResult](t, rec)
	if result.Disabled {
		t.Fatal("expired grant must report disabled=false")
	}
}
