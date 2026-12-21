package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/jobs/creative_audit"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/router"
)

// Compatibility for model_audit_v6_test.go's moved execution symbol only.
func runOneCreative(ctx context.Context, row *model.ModelAuditCreative) {
	creative_audit.New(acquireModelAuditSlot).ExecuteClaimed(ctx, row)
}

// 鹈鹕图自动存 PNG 的上传/下载接口：走真实注册的路由与中间件链（Auth + AdminOnly），
// 不绕过鉴权（套路同 log_image_test.go）。

func newCreativePNGEngine(t *testing.T) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	RegisterRoutes()
	if err := router.RegisterAll(engine); err != nil {
		t.Fatalf("register routes: %v", err)
	}
	return engine
}

// creativePNGUploadBytes 造一段带 PNG 文件头的字节（与 op 侧的 creativePNGBytes 同思路，
// 两个包各自持有一份，别为测试互相 import）。
func creativePNGUploadBytes(n int) []byte {
	data := make([]byte, 8+n)
	copy(data, []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A})
	for i := 8; i < len(data); i++ {
		data[i] = byte(i)
	}
	return data
}

func seedCreativePNGRow(t *testing.T, status string) int64 {
	t.Helper()
	row := model.ModelAuditCreative{
		RoundID: "r-png", ChannelID: 1, ChannelName: "c", Model: "m", Kind: op.CreativeKindPelican,
		Prompt: op.CreativePelicanPrompt, Status: status, CreatedAt: time.Now(),
	}
	if err := db.GetDB().Create(&row).Error; err != nil {
		t.Fatalf("seed creative: %v", err)
	}
	return row.ID
}

func doCreativePNG(engine *gin.Engine, method, target, bearer string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, bytes.NewReader(body))
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if body != nil {
		req.Header.Set("Content-Type", "image/png")
	}
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	return rec
}

func creativePNGPath(id int64) string {
	return fmt.Sprintf("/api/v1/model-audit/creative/items/%d/png", id)
}

func storedFromResponse(t *testing.T, rec *httptest.ResponseRecorder) bool {
	t.Helper()
	var payload struct {
		Data struct {
			Stored bool `json:"stored"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v (%s)", err, rec.Body.String())
	}
	return payload.Data.Stored
}

func TestCreativePNGEndpoints(t *testing.T) {
	ctx := setupSettingAuthTestDB(t)
	admin := seedSettingAuthSiteSecrets(t, ctx)
	doneID := seedCreativePNGRow(t, model.CreativeDone)
	runningID := seedCreativePNGRow(t, model.CreativeRunning)
	noPNGID := seedCreativePNGRow(t, model.CreativeDone)
	user, err := op.UserCreate(model.UserCreateRequest{
		Username: "viewer", Password: "password", Role: model.UserRoleUser, Status: model.UserStatusActive,
	}, ctx)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	engine := newCreativePNGEngine(t)
	adminJWT := jwtBearer(t, admin)
	userJWT := jwtBearer(t, user)
	png := creativePNGUploadBytes(128)

	t.Run("admin uploads once, re-upload is a no-op", func(t *testing.T) {
		rec := doCreativePNG(engine, http.MethodPost, creativePNGPath(doneID), adminJWT, png)
		if rec.Code != http.StatusOK {
			t.Fatalf("upload status %d body=%s", rec.Code, rec.Body.String())
		}
		if !storedFromResponse(t, rec) {
			t.Fatalf("first upload must store, got %s", rec.Body.String())
		}
		rec = doCreativePNG(engine, http.MethodPost, creativePNGPath(doneID), adminJWT, creativePNGUploadBytes(64))
		if rec.Code != http.StatusOK || storedFromResponse(t, rec) {
			t.Fatalf("second upload must be a no-op, got %d %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("admin downloads with safe headers", func(t *testing.T) {
		rec := doCreativePNG(engine, http.MethodGet, creativePNGPath(doneID), adminJWT, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("download status %d body=%s", rec.Code, rec.Body.String())
		}
		if !bytes.Equal(rec.Body.Bytes(), png) {
			t.Fatal("downloaded bytes differ from the upload")
		}
		if got := rec.Header().Get("Content-Type"); got != "image/png" {
			t.Fatalf("content-type %q", got)
		}
		if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatal("nosniff header missing")
		}
		if rec.Header().Get("Content-Disposition") == "" {
			t.Fatal("content-disposition missing")
		}
	})

	t.Run("non-admin is forbidden on both routes", func(t *testing.T) {
		for _, method := range []string{http.MethodPost, http.MethodGet} {
			rec := doCreativePNG(engine, method, creativePNGPath(doneID), userJWT, png)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("%s by non-admin = %d, want 403", method, rec.Code)
			}
		}
	})

	t.Run("no auth is refused as unauthorized", func(t *testing.T) {
		for _, method := range []string{http.MethodPost, http.MethodGet} {
			rec := doCreativePNG(engine, method, creativePNGPath(doneID), "", nil)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("%s without auth = %d, want 401", method, rec.Code)
			}
		}
	})

	t.Run("running item refuses a PNG", func(t *testing.T) {
		rec := doCreativePNG(engine, http.MethodPost, creativePNGPath(runningID), adminJWT, png)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("running item upload = %d %s, want 400", rec.Code, rec.Body.String())
		}
	})

	t.Run("done item without png downloads 404", func(t *testing.T) {
		rec := doCreativePNG(engine, http.MethodGet, creativePNGPath(noPNGID), adminJWT, nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("no-png download = %d, want 404", rec.Code)
		}
	})

	t.Run("missing item is 404", func(t *testing.T) {
		rec := doCreativePNG(engine, http.MethodPost, creativePNGPath(99999999), adminJWT, png)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("upload to missing item = %d, want 404", rec.Code)
		}
		rec = doCreativePNG(engine, http.MethodGet, creativePNGPath(99999999), adminJWT, nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("download of missing item = %d, want 404", rec.Code)
		}
	})

	t.Run("oversized upload is 413", func(t *testing.T) {
		rec := doCreativePNG(engine, http.MethodPost, creativePNGPath(noPNGID), adminJWT, creativePNGUploadBytes(model.CreativeMaxPNGBytes+1))
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("oversized upload = %d %s, want 413", rec.Code, rec.Body.String())
		}
	})

	t.Run("non-png upload is 400", func(t *testing.T) {
		rec := doCreativePNG(engine, http.MethodPost, creativePNGPath(noPNGID), adminJWT, []byte("GIF89a not a png"))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("non-png upload = %d %s, want 400", rec.Code, rec.Body.String())
		}
	})

	t.Run("pin route next to the png route still binds JSON only", func(t *testing.T) {
		// 同组的 JSON 路由不受影响：拿 PNG 字节去 pin 还是 400（ShouldBindJSON 解不了）。
		rec := doCreativePNG(engine, http.MethodPost, fmt.Sprintf("/api/v1/model-audit/creative/items/%d/pin", noPNGID), adminJWT, png)
		if rec.Code == http.StatusOK {
			t.Fatalf("pin with non-JSON body should not succeed, got %d", rec.Code)
		}
	})
}

func TestCreativeRoundRequestEffort(t *testing.T) {
	ctx := setupSettingAuthTestDB(t)
	admin := jwtBearer(t, seedSettingAuthSiteSecrets(t, ctx))
	channel := model.Channel{Name: "creative-effort", Enabled: true}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatal(err)
	}
	engine := newCreativePNGEngine(t)
	const path = "/api/v1/model-audit/creative/rounds"
	post := func(field string) *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{"kind":"pelican",%s"targets":[{"channel_id":%d,"model":"m"}]}`, field, channel.ID)
		return doSettingAuthRequest(engine, http.MethodPost, path, admin, []byte(body))
	}
	before, _ := op.ModelAuditBudgetStatus(time.Now())
	for _, field := range []string{`"reasoning_effort":"unknown",`, `"reasoning_effort":17,`} {
		rec := post(field)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid effort: %d %s", rec.Code, rec.Body.String())
		}
	}
	if after, _ := op.ModelAuditBudgetStatus(time.Now()); after != before {
		t.Fatalf("invalid effort charged quota: %d -> %d", before, after)
	}
	for _, tc := range []struct{ raw, want string }{{"", "high"}, {"off", "off"}, {"NONE", "off"}, {"low", "low"}, {"medium", "medium"}, {"high", "high"}, {"xhigh", "xhigh"}, {"extra-high", "xhigh"}, {"max", "max"}} {
		field := ""
		if tc.raw != "" {
			field = fmt.Sprintf(`"reasoning_effort":%q,`, tc.raw)
		}
		rec := post(field)
		if rec.Code != http.StatusOK {
			t.Fatalf("%q: %d %s", tc.raw, rec.Code, rec.Body.String())
		}
		var result struct {
			Data struct {
				RoundID string `json:"round_id"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || result.Data.RoundID == "" {
			t.Fatalf("create response: %s", rec.Body.String())
		}
		rec = doSettingAuthRequest(engine, http.MethodGet, path+"/"+result.Data.RoundID, admin, nil)
		var items struct {
			Data []map[string]json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &items); rec.Code != http.StatusOK || err != nil || len(items.Data) != 1 {
			t.Fatalf("get round: %d %s", rec.Code, rec.Body.String())
		}
		v := items.Data[0]
		if string(v["reasoning_effort"]) != fmt.Sprintf("%q", tc.want) || string(v["reasoning_tokens"]) != "null" {
			t.Fatalf("%q: %s", tc.raw, rec.Body.String())
		}
	}
}

func TestCreativeControlRoutesRequireAdminAndFencePNG(t *testing.T) {
	ctx := setupSettingAuthTestDB(t)
	admin := jwtBearer(t, seedSettingAuthSiteSecrets(t, ctx))
	viewer, err := op.UserCreate(model.UserCreateRequest{Username: "control-viewer", Password: "password", Role: model.UserRoleUser, Status: model.UserStatusActive}, ctx)
	if err != nil {
		t.Fatal(err)
	}
	engine := newCreativePNGEngine(t)
	done := seedCreativePNGRow(t, model.CreativeDone)
	const base = "/api/v1/model-audit/creative/"
	for _, tail := range []string{fmt.Sprintf("items/%d/cancel", done), fmt.Sprintf("items/%d/retry", done), "rounds/r-png/pause", "rounds/r-png/resume", "rounds/r-png/cancel", "rounds/r-png/retry-failed"} {
		rec := doSettingAuthRequest(engine, http.MethodPost, base+tail, jwtBearer(t, viewer), []byte("{}"))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s: %d", tail, rec.Code)
		}
		rec = doCreativePNG(engine, http.MethodPost, base+tail, admin, []byte("not JSON"))
		if rec.Code == http.StatusOK {
			t.Fatalf("%s accepted non-JSON", tail)
		}
	}
	for _, action := range []string{"cancel", "retry"} {
		rec := doSettingAuthRequest(engine, http.MethodPost, base+fmt.Sprintf("items/%d/%s", done, action), admin, []byte("{}"))
		if rec.Code != http.StatusConflict {
			t.Fatalf("done %s %d", action, rec.Code)
		}
	}
	rec := doCreativePNG(engine, http.MethodPost, creativePNGPath(done)+"?generation=2", admin, creativePNGUploadBytes(1))
	if rec.Code != http.StatusOK || storedFromResponse(t, rec) {
		t.Fatal(rec.Code, rec.Body.String())
	}
	rec = doSettingAuthRequest(engine, http.MethodGet, base+"rounds/r-png?view=progress", admin, nil)
	if rec.Code != http.StatusOK {
		t.Fatal(rec.Code, rec.Body.String())
	}
	var body struct {
		Data struct {
			RoundID string           `json:"round_id"`
			Items   []map[string]any `json:"items"`
		} `json:"data"`
	}
	if e := json.Unmarshal(rec.Body.Bytes(), &body); e != nil || body.Data.RoundID != "r-png" || len(body.Data.Items) != 1 {
		t.Fatal(rec.Body.String())
	}
	for _, field := range []string{"content", "raw", "png_data"} {
		if _, ok := body.Data.Items[0][field]; ok {
			t.Fatal(field, "unexpected")
		}
	}
}
