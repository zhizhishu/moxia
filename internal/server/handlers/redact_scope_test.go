package handlers

// /api/v1/redact/scope 的契约测试：走真实路由表 + 真实 Auth/AdminOnly 链，覆盖
// 旧口径推导、「方案 × 渠道」矩阵的归一化回写、坏模式 400 且设置值不变，以及
// RequireJSON 闸门。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/policyscope"
)

// redactScopeViewPayload 是 GET/POST /api/v1/redact/scope 的 data 形状：六个范围字段
// 平铺（内嵌 struct 没有 json tag，encoding/json 会展平）+ legacy_derived。
// 切片用 nil 判定「服务端回了 null」：回写必须是 []。
type redactScopeViewPayload struct {
	Scope               string                          `json:"scope"`
	PlanIDs             []int                           `json:"plan_ids"`
	ChannelIDs          []int                           `json:"channel_ids"`
	PlanChannels        []policyscope.PlanChannelTarget `json:"plan_channels"`
	ExcludePlanIDs      []int                           `json:"exclude_plan_ids"`
	ExcludeChannelIDs   []int                           `json:"exclude_channel_ids"`
	ExcludePlanChannels []policyscope.PlanChannelTarget `json:"exclude_plan_channels"`
	LegacyDerived       bool                            `json:"legacy_derived"`
}

func decodeRedactScopePayload(t *testing.T, rec *httptest.ResponseRecorder) redactScopeViewPayload {
	t.Helper()
	var envelope struct {
		Code int                    `json:"code"`
		Data redactScopeViewPayload `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode envelope %q: %v", rec.Body.String(), err)
	}
	if envelope.Code != http.StatusOK {
		t.Fatalf("envelope code %d, want 200: %s", envelope.Code, rec.Body.String())
	}
	return envelope.Data
}

// assertRedactScopeArraysNotNull 钉住「六个切片永远是 []，不是 null」：前端直接遍历，
// null 会让页面崩在 .map 上。
func assertRedactScopeArraysNotNull(t *testing.T, payload redactScopeViewPayload) {
	t.Helper()
	if payload.PlanIDs == nil || payload.ChannelIDs == nil || payload.PlanChannels == nil ||
		payload.ExcludePlanIDs == nil || payload.ExcludeChannelIDs == nil || payload.ExcludePlanChannels == nil {
		t.Fatalf("every scope array must be [] (never null), got %+v", payload)
	}
}

// TestRedactScopeGetDerivesLegacyFromChannelOptIn：设置值为空（出厂默认）时，GET 回
// 旧口径推导的视图——已开通 redact_enabled 的渠道清单，legacy_derived=true。
func TestRedactScopeGetDerivesLegacyFromChannelOptIn(t *testing.T) {
	ctx, admin, engine := setupRedactAuditHandlers(t)
	optedIn := model.Channel{
		Name:          "redact-scope-opted-in",
		Enabled:       true,
		Keys:          []model.ChannelKey{{Enabled: true, ChannelKey: "scope-key"}},
		RedactEnabled: true,
	}
	if err := op.ChannelCreate(&optedIn, ctx); err != nil {
		t.Fatalf("create opted-in channel: %v", err)
	}

	rec := doSettingAuthRequest(engine, http.MethodGet, "/api/v1/redact/scope", jwtBearer(t, admin), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200: %s", rec.Code, rec.Body.String())
	}
	payload := decodeRedactScopePayload(t, rec)
	if !payload.LegacyDerived {
		t.Fatal("an empty setting must be reported as derived from the per-channel opt-in")
	}
	if payload.Scope != policyscope.ScopeChannels {
		t.Fatalf("scope = %q, want %q", payload.Scope, policyscope.ScopeChannels)
	}
	if len(payload.ChannelIDs) != 1 || payload.ChannelIDs[0] != optedIn.ID {
		t.Fatalf("channel_ids = %v, want [%d] (only the opted-in channel)", payload.ChannelIDs, optedIn.ID)
	}
	assertRedactScopeArraysNotNull(t, payload)
}

// TestRedactScopePostNormalizesAndPersists：合法矩阵保存成功后回写归一化视图
// （[] 数组、legacy_derived=false），并且 GET 读回同一份。
func TestRedactScopePostNormalizesAndPersists(t *testing.T) {
	_, admin, engine := setupRedactAuditHandlers(t)
	adminJWT := jwtBearer(t, admin)

	body := []byte(`{"scope":"channels","plan_channels":[{"plan_id":1,"channel_id":12}]}`)
	rec := doSettingAuthRequest(engine, http.MethodPost, "/api/v1/redact/scope", adminJWT, body)
	t.Cleanup(func() { _ = op.SettingSetString(model.SettingKeyRedactScope, "") })
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200: %s", rec.Code, rec.Body.String())
	}
	saved := decodeRedactScopePayload(t, rec)
	if saved.LegacyDerived {
		t.Fatal("a saved matrix must not be reported as derived from the per-channel opt-in")
	}
	if saved.Scope != policyscope.ScopeChannels {
		t.Fatalf("scope = %q, want %q", saved.Scope, policyscope.ScopeChannels)
	}
	if len(saved.PlanChannels) != 1 || saved.PlanChannels[0] != (policyscope.PlanChannelTarget{PlanID: 1, ChannelID: 12}) {
		t.Fatalf("plan_channels = %+v, want [{1 12}]", saved.PlanChannels)
	}
	assertRedactScopeArraysNotNull(t, saved)
	if !strings.Contains(rec.Body.String(), `"plan_ids":[]`) {
		t.Fatalf("empty arrays must serialize as [], got %s", rec.Body.String())
	}

	rec = doSettingAuthRequest(engine, http.MethodGet, "/api/v1/redact/scope", adminJWT, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200: %s", rec.Code, rec.Body.String())
	}
	reread := decodeRedactScopePayload(t, rec)
	if reread.LegacyDerived || reread.Scope != policyscope.ScopeChannels ||
		len(reread.PlanChannels) != 1 || reread.PlanChannels[0] != saved.PlanChannels[0] {
		t.Fatalf("GET must return the saved scope, got %+v", reread)
	}
}

// TestRedactScopePostRejectsBadBodyWithoutTouchingSetting：模式不认识 / 缺模式 /
// body 不是合法 JSON 一律 400，且设置值一个字节都不动。
func TestRedactScopePostRejectsBadBodyWithoutTouchingSetting(t *testing.T) {
	_, admin, engine := setupRedactAuditHandlers(t)
	adminJWT := jwtBearer(t, admin)
	const original = `{"scope":"off"}`
	if err := op.SettingSetString(model.SettingKeyRedactScope, original); err != nil {
		t.Fatalf("seed redact scope: %v", err)
	}
	t.Cleanup(func() { _ = op.SettingSetString(model.SettingKeyRedactScope, "") })

	for _, body := range []string{`{"scope":"bogus"}`, `{"scope":""}`, `{"scope":`} {
		rec := doSettingAuthRequest(engine, http.MethodPost, "/api/v1/redact/scope", adminJWT, []byte(body))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body %s: status %d, want 400: %s", body, rec.Code, rec.Body.String())
		}
		stored, err := op.SettingGetString(model.SettingKeyRedactScope)
		if err != nil {
			t.Fatalf("read back redact scope: %v", err)
		}
		if stored != original {
			t.Fatalf("body %s: a rejected save must leave the setting untouched, got %q want %q", body, stored, original)
		}
	}
}

// TestRedactScopePostRequiresJSONContentType：POST 带表单 Content-Type 会被
// RequireJSON 闸门挡下（415），请求根本到不了 handler。
func TestRedactScopePostRequiresJSONContentType(t *testing.T) {
	_, admin, engine := setupRedactAuditHandlers(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/redact/scope", strings.NewReader("scope=channels"))
	req.Header.Set("Authorization", "Bearer "+jwtBearer(t, admin))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("status %d, want 415: %s", rec.Code, rec.Body.String())
	}
}
