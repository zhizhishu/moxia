package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/auth"
	"github.com/zhizhishu/moxia/internal/server/router"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func TestRequestAuditLegacyConfigUpgrade(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupSettingAuthTestDB(t)
	admin, err := op.UserCreate(model.UserCreateRequest{
		Username: "legacy-audit-admin", Password: "test-password",
		Role: model.UserRoleAdmin, Status: model.UserStatusActive,
	}, ctx)
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := auth.GenerateJWTToken(admin, 10)
	if err != nil {
		t.Fatal(err)
	}
	key := model.APIKey{
		Name: "legacy-audit-caller", APIKey: auth.GenerateAPIKey(), UserID: admin.ID, Enabled: true,
	}
	if err := op.APIKeyCreate(&key, ctx); err != nil {
		t.Fatal(err)
	}

	var auditCalls, businessCalls atomic.Int32
	audit := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auditCalls.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer audit.Close()
	business := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		businessCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"fixture","object":"chat.completion","model":"legacy-audit-business","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer business.Close()
	createChannel := func(name, models, url string) model.Channel {
		t.Helper()
		ch := model.Channel{
			Name: name, Model: models, Type: outbound.OutboundTypeOpenAIChat, Enabled: true, Priority: 1,
			BaseUrls: []model.BaseUrl{{URL: url}},
			Keys:     []model.ChannelKey{{Enabled: true, ChannelKey: "fixture-" + name}},
		}
		if err := op.ChannelCreate(&ch, ctx); err != nil {
			t.Fatal(err)
		}
		return ch
	}
	// Advertising the former default makes it possible to detect a fallback to it.
	auditChannel := createChannel("legacy-audit-decisions", "gpt-6-luna,fixture-audit-model", audit.URL)
	createChannel("legacy-audit-business", "legacy-audit-business", business.URL)

	makeConfig := func(modelJSON string, channelID int) string {
		return fmt.Sprintf(`{"enabled":true,"scope":"global","channel_id":%d%s,"rules":[{"id":"legacy","instructions":"fixture policy","action":"block","threshold":0.7}]}`, channelID, modelJSON)
	}
	loadStored := func(raw string) {
		t.Helper()
		// Simulate a pre-upgrade database row, bypassing today's save validation.
		if err := db.GetDB().WithContext(ctx).Model(&model.Setting{}).
			Where(model.SettingKeyIs(model.SettingKeyRequestAudit)).Update("value", raw).Error; err != nil {
			t.Fatal(err)
		}
		if err := op.InitCache(); err != nil {
			t.Fatal(err)
		}
	}

	engine := gin.New()
	RegisterRoutes()
	if err := router.RegisterAll(engine); err != nil {
		t.Fatal(err)
	}
	do := func(method, path, bearer, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+bearer)
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, r)
		return rec
	}

	const chat = `{"model":"legacy-audit-business","messages":[{"role":"user","content":"same fixture body"}]}`
	configs := []string{makeConfig("", auditChannel.ID), makeConfig(`,"model":""`, auditChannel.ID), makeConfig(`,"model":"  "`, auditChannel.ID)}
	for i, raw := range configs {
		loadStored(raw)
		rec := do(http.MethodGet, "/api/v1/setting/list", token, "")
		var settings struct {
			Data []model.Setting `json:"data"`
		}
		decodeAuditLegacyResponse(t, rec, &settings)
		var loaded string
		for _, item := range settings.Data {
			if item.Key == model.SettingKeyRequestAudit {
				loaded = item.Value
				break
			}
		}
		if loaded != raw {
			t.Errorf("legacy config %d did not survive loading: got %q", i, loaded)
		}
		rec = do(http.MethodPost, "/v1/chat/completions", key.APIKey, chat)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"content":"ok"`) {
			t.Errorf("legacy config %d stopped the business request: %d %s", i, rec.Code, rec.Body)
		}
	}
	if got := businessCalls.Load(); got != int32(len(configs)) {
		t.Errorf("business calls=%d, want %d", got, len(configs))
	}
	if got := auditCalls.Load(); got != 0 {
		t.Errorf("audit calls=%d, want 0 for missing models", got)
	}

	const configIncomplete = "config_incomplete"
	recordDates := make(map[string]int)
	t.Run("every_request_is_visible_as_unaudited", func(t *testing.T) {
		path := fmt.Sprintf("/api/v1/request-audit/records?api_key_id=%d", key.ID)
		var records struct {
			Data requestAuditRecordListResponse `json:"data"`
		}
		decodeAuditLegacyResponse(t, do(http.MethodGet, path, token, ""), &records)
		if records.Data.Total != int64(len(configs)) || len(records.Data.Items) != len(configs) {
			t.Errorf("visible audit records total=%d items=%d, want %d", records.Data.Total, len(records.Data.Items), len(configs))
		}
		for _, row := range records.Data.Items {
			if row.APIKeyID != key.ID || row.ChannelID != auditChannel.ID || row.Verdict != "unaudited" || row.Reason != configIncomplete ||
				row.Called || row.AuditModel != "" || row.InputTokens != 0 || row.SampleText != "" {
				t.Errorf("record %d should be unaudited due to incomplete config without an upstream call: %+v", row.ID, row)
			}
			recordDates[row.CreatedAt.UTC().Format(time.DateOnly)]++
		}
	})

	t.Run("daily_total_has_its_own_incomplete_bucket", func(t *testing.T) {
		// A separate unaudited row must not inflate the incomplete count. A
		// real call must remain in the decisions bucket.
		control := []model.RequestAuditRecord{
			{APIKeyID: key.ID, ChannelID: auditChannel.ID, Verdict: "unaudited", Reason: "fixture_upstream_error"},
			{APIKeyID: key.ID, ChannelID: auditChannel.ID, Verdict: "pass", Called: true, AuditModel: "fixture-audit-model"},
		}
		if err := db.GetDB().WithContext(ctx).Create(&control).Error; err != nil {
			t.Fatal(err)
		}
		var daily struct {
			Data struct {
				Rows []struct {
					Date             string `json:"date"`
					ConfigIncomplete int    `json:"config_incomplete"`
					DecisionsCalls   int    `json:"decisions_calls"`
					Blocked          int    `json:"blocked"`
				} `json:"rows"`
			} `json:"data"`
		}
		decodeAuditLegacyResponse(t, do(http.MethodGet, "/api/v1/request-audit/cost?days=7", token, ""), &daily)
		var incomplete, calls, blocked int
		for _, row := range daily.Data.Rows {
			incomplete += row.ConfigIncomplete
			calls += row.DecisionsCalls
			blocked += row.Blocked
			if row.ConfigIncomplete != recordDates[row.Date] {
				t.Errorf("date=%s incomplete=%d, want %d from visible records", row.Date, row.ConfigIncomplete, recordDates[row.Date])
			}
		}
		if incomplete != len(configs) || calls != 1 || blocked != 0 {
			t.Errorf("daily totals incomplete=%d calls=%d blocked=%d, want %d/1/0", incomplete, calls, blocked, len(configs))
		}
	})

	t.Run("save_still_requires_channel_and_model", func(t *testing.T) {
		save := func(raw string) *httptest.ResponseRecorder {
			t.Helper()
			current, err := op.ReadAuditSetting(ctx, model.SettingKeyRequestAudit)
			if err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(gin.H{"key": model.SettingKeyRequestAudit, "value": raw, "expected_revision": current.Revision})
			if err != nil {
				t.Fatal(err)
			}
			return do(http.MethodPost, "/api/v1/setting/set", token, string(body))
		}
		incomplete := append(append([]string(nil), configs...), makeConfig(`,"model":"fixture-audit-model"`, 0))
		for _, raw := range incomplete {
			rec := save(raw)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("incomplete enabled save got %d, want 400: %s", rec.Code, rec.Body)
			}
		}
		stored, err := op.SettingGetString(model.SettingKeyRequestAudit)
		if err != nil || stored != configs[len(configs)-1] {
			t.Errorf("rejected saves changed the stored config: %q (%v)", stored, err)
		}
		complete := makeConfig(`,"model":"fixture-audit-model"`, auditChannel.ID)
		rec := save(complete)
		if rec.Code != http.StatusOK {
			t.Fatalf("complete enabled save got %d, want 200: %s", rec.Code, rec.Body)
		}
		stored, err = op.SettingGetString(model.SettingKeyRequestAudit)
		if err != nil || stored != complete {
			t.Errorf("complete save did not persist the chosen channel and model: %q (%v)", stored, err)
		}
		rec = do(http.MethodPost, "/v1/chat/completions", key.APIKey, chat)
		if rec.Code != http.StatusOK || auditCalls.Load() != 1 {
			t.Errorf("complete config control: business status=%d audit calls=%d, want 200 and one audit call", rec.Code, auditCalls.Load())
		}
	})
}

func decodeAuditLegacyResponse(t *testing.T, rec *httptest.ResponseRecorder, dest any) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("got HTTP %d, want 200: %s", rec.Code, rec.Body)
	}
	if err := json.NewDecoder(bytes.NewReader(rec.Body.Bytes())).Decode(dest); err != nil {
		t.Fatalf("decode response: %v", err)
	}
}
