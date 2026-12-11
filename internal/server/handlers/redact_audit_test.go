package handlers

// /api/v1/redact 审计接口的契约测试：走真实路由表 + 真实 Auth/AdminOnly 链，
// 覆盖管理员可读、普通用户 403、参数校验、统计/事件 JSON 结构、留存切换与清空。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

type redactAuditEnvelope struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func decodeRedactAuditEnvelope(t *testing.T, rec *httptest.ResponseRecorder) redactAuditEnvelope {
	t.Helper()
	var envelope redactAuditEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode envelope %q: %v", rec.Body.String(), err)
	}
	return envelope
}

func setupRedactAuditHandlers(t *testing.T) (context.Context, model.User, *gin.Engine) {
	t.Helper()
	ctx := setupSettingAuthTestDB(t)
	admin := seedSettingAuthSiteSecrets(t, ctx)
	return ctx, admin, newLogImageEngine(t)
}

func seedRedactEvents(t *testing.T, ctx context.Context) {
	t.Helper()
	now := time.Now().Unix()
	rows := []model.RedactEvent{
		{
			CreatedAt:     now - 10,
			ChannelID:     96,
			ChannelName:   "upstream-example",
			UserID:        1,
			APIKeyID:      22,
			RequestModel:  "request-model",
			Outcome:       model.RedactOutcomeRestored,
			HitCount:      2,
			RestoredCount: 1,
			DetectorsJSON: `["S","E"]`,
			SnippetsJSON:  `[{"detector":"E","before":"a@example.com","after":"{{Redact:` + strings.Repeat("c", 64) + `}}","context":"context {{Redact:` + strings.Repeat("c", 64) + `}}"}]`,
		},
		{
			CreatedAt:     now - 20,
			ChannelID:     96,
			ChannelName:   "upstream-example",
			Outcome:       model.RedactOutcomeClean,
			DetectorsJSON: "[]",
			SnippetsJSON:  "[]",
		},
		{
			CreatedAt:     now - 30,
			ChannelID:     42,
			ChannelName:   "other-upstream",
			Outcome:       model.RedactOutcomeFailed,
			ErrorMsg:      "engine unavailable",
			DetectorsJSON: "[]",
			SnippetsJSON:  "[]",
		},
	}
	for _, ev := range rows {
		if err := op.RedactEventRecord(ctx, ev); err != nil {
			t.Fatalf("record redact event: %v", err)
		}
	}
}

func TestRedactAuditEndpointsRequireAdmin(t *testing.T) {
	ctx, admin, engine := setupRedactAuditHandlers(t)
	viewer, err := op.UserCreate(model.UserCreateRequest{
		Username: "viewer", Password: "password", Role: model.UserRoleUser, Status: model.UserStatusActive,
	}, ctx)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	viewerJWT := jwtBearer(t, viewer)
	adminJWT := jwtBearer(t, admin)

	targets := []struct {
		method string
		target string
		body   []byte
	}{
		{http.MethodGet, "/api/v1/redact/stats", nil},
		{http.MethodGet, "/api/v1/redact/events", nil},
		{http.MethodPost, "/api/v1/redact/events/clear", []byte(`{}`)},
		{http.MethodPost, "/api/v1/redact/retention", []byte(`{"keep_days":7}`)},
	}
	for _, target := range targets {
		t.Run("normal user 403 "+target.target, func(t *testing.T) {
			rec := doSettingAuthRequest(engine, target.method, target.target, viewerJWT, target.body)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("status %d, want 403: %s", rec.Code, rec.Body.String())
			}
		})
		t.Run("admin allowed "+target.target, func(t *testing.T) {
			rec := doSettingAuthRequest(engine, target.method, target.target, adminJWT, target.body)
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d, want 200: %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestRedactAuditStatsContract(t *testing.T) {
	ctx, admin, engine := setupRedactAuditHandlers(t)
	seedRedactEvents(t, ctx)

	rec := doSettingAuthRequest(engine, http.MethodGet, "/api/v1/redact/stats?range=24h", jwtBearer(t, admin), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	envelope := decodeRedactAuditEnvelope(t, rec)
	if envelope.Code != http.StatusOK {
		t.Fatalf("envelope = %+v", envelope)
	}
	if !strings.Contains(string(envelope.Data), `"hit_rate"`) || !strings.Contains(string(envelope.Data), `"last_hit_at"`) {
		t.Fatalf("stats payload is missing contract fields: %s", envelope.Data)
	}
	var stats op.RedactStats
	if err := json.Unmarshal(envelope.Data, &stats); err != nil {
		t.Fatalf("decode stats: %v", err)
	}
	if stats.Range != "24h" || stats.Since == 0 || stats.KeepDays != model.RedactAuditKeepDaysDefault {
		t.Fatalf("stats header = %+v", stats)
	}
	if stats.Scans != 3 || stats.Hits != 1 || stats.Restored != 1 || stats.Failed != 1 || stats.Clean != 1 {
		t.Fatalf("unexpected counters: %+v", stats)
	}
	if stats.HitValues != 2 || stats.RestoredValues != 1 {
		t.Fatalf("unexpected value sums: %+v", stats)
	}
	if len(stats.Detectors) != len(model.RedactFlagLetters) {
		t.Fatalf("detectors must always be %d entries: %+v", len(model.RedactFlagLetters), stats.Detectors)
	}

	// Invalid range is a 400, not a 500.
	rec = doSettingAuthRequest(engine, http.MethodGet, "/api/v1/redact/stats?range=12h", jwtBearer(t, admin), nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid range status %d: %s", rec.Code, rec.Body.String())
	}
}

func TestRedactAuditEventsContract(t *testing.T) {
	ctx, admin, engine := setupRedactAuditHandlers(t)
	seedRedactEvents(t, ctx)
	adminJWT := jwtBearer(t, admin)

	rec := doSettingAuthRequest(engine, http.MethodGet, "/api/v1/redact/events?limit=2", adminJWT, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	envelope := decodeRedactAuditEnvelope(t, rec)
	if !strings.Contains(string(envelope.Data), `"raw_in_upstream"`) && !strings.Contains(string(envelope.Data), `"snippets"`) {
		t.Fatalf("events payload is missing contract fields: %s", envelope.Data)
	}
	var page op.RedactEventPage
	if err := json.Unmarshal(envelope.Data, &page); err != nil {
		t.Fatalf("decode page: %v", err)
	}
	if len(page.Items) != 2 || !page.HasMore || page.KeepDays != model.RedactAuditKeepDaysDefault {
		t.Fatalf("page = %+v", page)
	}
	first := page.Items[0]
	if first.Outcome != model.RedactOutcomeRestored || first.HitCount != 2 || first.RestoredCount != 1 {
		t.Fatalf("first item = %+v", first)
	}
	if first.ChannelID != 96 || first.ChannelName != "upstream-example" || first.RequestModel != "request-model" {
		t.Fatalf("first item identity = %+v", first)
	}
	if len(first.Detectors) != 2 || first.Detectors[0] != "S" || first.Detectors[1] != "E" {
		t.Fatalf("first item detectors = %+v", first.Detectors)
	}
	if len(first.Snippets) != 1 || first.Snippets[0].Before != "a@example.com" || first.Snippets[0].Detector != "E" {
		t.Fatalf("first item snippets = %+v", first.Snippets)
	}

	// Filters: hit, detector, channel_id.
	for target, want := range map[string]int{
		"/api/v1/redact/events?outcome=hit":         1,
		"/api/v1/redact/events?detector=E":          1,
		"/api/v1/redact/events?channel_id=42":       1,
		"/api/v1/redact/events?outcome=failed":      1,
		"/api/v1/redact/events?outcome=all&limit=1": 1,
	} {
		rec := doSettingAuthRequest(engine, http.MethodGet, target, adminJWT, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status %d: %s", target, rec.Code, rec.Body.String())
		}
		var filtered op.RedactEventPage
		if err := json.Unmarshal(decodeRedactAuditEnvelope(t, rec).Data, &filtered); err != nil {
			t.Fatalf("%s decode: %v", target, err)
		}
		if len(filtered.Items) != want {
			t.Fatalf("%s returned %d items, want %d", target, len(filtered.Items), want)
		}
	}

	// Invalid filters are 400s.
	for _, target := range []string{
		"/api/v1/redact/events?outcome=bogus",
		"/api/v1/redact/events?detector=Z",
		"/api/v1/redact/events?channel_id=-1",
		"/api/v1/redact/events?limit=abc",
	} {
		rec := doSettingAuthRequest(engine, http.MethodGet, target, adminJWT, nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s status %d, want 400: %s", target, rec.Code, rec.Body.String())
		}
	}
}

func TestRedactAuditRetentionAndClear(t *testing.T) {
	ctx, admin, engine := setupRedactAuditHandlers(t)
	seedRedactEvents(t, ctx)
	adminJWT := jwtBearer(t, admin)

	// Missing/non-integer/out-of-range keep_days are 400s.
	for _, body := range []string{`{}`, `{"keep_days":"seven"}`, `{"keep_days":91}`, `{"keep_days":-1}`} {
		rec := doSettingAuthRequest(engine, http.MethodPost, "/api/v1/redact/retention", adminJWT, []byte(body))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s status %d, want 400: %s", body, rec.Code, rec.Body.String())
		}
	}

	rec := doSettingAuthRequest(engine, http.MethodPost, "/api/v1/redact/retention", adminJWT, []byte(`{"keep_days":0}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	envelope := decodeRedactAuditEnvelope(t, rec)
	var retention struct {
		KeepDays int `json:"keep_days"`
	}
	if err := json.Unmarshal(envelope.Data, &retention); err != nil || retention.KeepDays != 0 {
		t.Fatalf("retention payload = %s err=%v", envelope.Data, err)
	}
	if got := op.RedactAuditKeepDays(); got != 0 {
		t.Fatalf("keep_days after save = %d, want 0", got)
	}

	rec = doSettingAuthRequest(engine, http.MethodPost, "/api/v1/redact/events/clear", adminJWT, []byte(`{}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("clear status %d: %s", rec.Code, rec.Body.String())
	}
	envelope = decodeRedactAuditEnvelope(t, rec)
	var cleared struct {
		Deleted int64 `json:"deleted"`
	}
	if err := json.Unmarshal(envelope.Data, &cleared); err != nil || cleared.Deleted != 3 {
		t.Fatalf("clear payload = %s err=%v", envelope.Data, err)
	}

	rec = doSettingAuthRequest(engine, http.MethodGet, "/api/v1/redact/events", adminJWT, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list after clear status %d: %s", rec.Code, rec.Body.String())
	}
	var page op.RedactEventPage
	if err := json.Unmarshal(decodeRedactAuditEnvelope(t, rec).Data, &page); err != nil {
		t.Fatalf("decode page: %v", err)
	}
	if len(page.Items) != 0 || page.HasMore {
		t.Fatalf("events after clear = %+v", page)
	}
}
