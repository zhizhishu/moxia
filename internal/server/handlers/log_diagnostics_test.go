package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/server/router"
)

func TestLogDiagnosticsAuthAndValidation(t *testing.T) {
	ctx := setupSettingAuthTestDB(t)
	admin := seedSettingAuthSiteSecrets(t, ctx)
	if err := op.SettingSetString(model.SettingKeyRelayLogKeepEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	user, err := op.UserCreate(model.UserCreateRequest{Username: "diag-user", Password: "temporary-password", Role: model.UserRoleUser, Status: model.UserStatusActive}, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.GetDB().Create(&model.RelayLog{ID: 1009, Time: time.Now().Unix(), APIKeyID: 21, Severity: model.RelayLogSeverityError, Error: "upstream rejected Bearer " + settingAuthAdminToken, RequestContent: "PRIVATE_PROMPT_BODY", ResponseContent: "PRIVATE_RESPONSE_BODY"}).Error; err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	RegisterRoutes()
	if err := router.RegisterAll(engine); err != nil {
		t.Fatal(err)
	}
	const path = "/api/v1/log/diagnostics"
	call := func(query, token string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path+query, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s: status=%d want=%d", query, rec.Code, want)
		}
		return rec
	}
	rec := call("?hours=24&api_key_id=21", settingAuthAdminToken, 200)
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("diagnostics must not be cached")
	}
	var envelope struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"counts", "error_buckets", "retry_buckets", "hotspots", "database", "queue_health", "window"} {
		if _, ok := envelope.Data[name]; !ok {
			t.Errorf("missing %s", name)
		}
	}
	var buckets []struct {
		Count       int   `json:"count"`
		SampleLogID int64 `json:"sample_log_id"`
	}
	if err := json.Unmarshal(envelope.Data["error_buckets"], &buckets); err != nil || len(buckets) != 1 || buckets[0].Count != 1 || buckets[0].SampleLogID != 1009 {
		t.Fatalf("unexpected sample: %+v (%v)", buckets, err)
	}
	for _, s := range []string{settingAuthAdminToken, "PRIVATE_PROMPT_BODY", "PRIVATE_RESPONSE_BODY"} {
		if strings.Contains(rec.Body.String(), s) {
			t.Fatal("sensitive fixture leaked")
		}
	}
	assertRefusalBody(t, doSettingAuthRequest(engine, http.MethodGet, "/api/v1/setting/secret?key=admin_access_token", settingAuthAdminToken, nil), 403)
	call("", jwtBearer(t, admin), 200)
	call("", jwtBearer(t, user), 403)
	call("", "", 400)
	call("", "invalid", 401)
	for _, query := range []string{"hours=0", "hours=721", "hours=abc", "hours=1&start_time=1&end_time=2", "start_time=1", "start_time=200&end_time=100", "start_time=1&end_time=2678401", "limit=0", "limit=abc", "channel_id=abc", "api_key_id=-1", "user_id=0"} {
		call("?"+query, settingAuthAdminToken, 400)
	}
	call("?limit=500", settingAuthAdminToken, 200)
}
