package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/octopus/internal/conf"
	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/server/router"
)

// 风控审查（request_audit / request_audit_threshold）按角色分离（next-1129b）：
//   - 普通用户调 /apikey/update 时带了审查字段 → 静默忽略，不报错、不生效；
//   - 普通用户读 Key（list / create / update 的响应）里没有这两个字段；
//   - 管理员接口不受影响（能读能改）。
func TestAPIKeyAuditFieldsAreAdminOnly(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv(strings.ToUpper(conf.APP_NAME)+"_ADMIN_TOKEN", "")
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "apikey_audit_scope.db"), false); err != nil {
		t.Fatalf("init db: %v", err)
	}
	ctx := context.Background()
	t.Cleanup(func() { _ = db.Close() })
	if err := op.InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	mkUser := func(name string, role model.UserRole) model.User {
		u, err := op.UserCreate(model.UserCreateRequest{Username: name, Password: "password-" + name, Role: role, Status: model.UserStatusActive}, ctx)
		if err != nil {
			t.Fatalf("create user %s: %v", name, err)
		}
		return u
	}
	admin := mkUser("audit-admin", model.UserRoleAdmin)
	alice := mkUser("audit-alice", model.UserRoleUser)

	// 管理员在风控审查页给 alice 这把 Key 开了审查、阈值 0.6。
	key := model.APIKey{UserID: alice.ID, Name: "audited", APIKey: "sk-octopus-audit-scope", Enabled: true, RequestAudit: true, RequestAuditThreshold: 0.6}
	if err := op.APIKeyCreate(&key, ctx); err != nil {
		t.Fatalf("create key: %v", err)
	}

	engine := gin.New()
	if err := router.RegisterAll(engine); err != nil {
		t.Fatalf("register: %v", err)
	}
	aliceJWT := dashJWT(t, alice)
	adminJWT := dashJWT(t, admin)
	do := func(method, path, jwt string, body any) (int, string) {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+jwt)
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		var env struct {
			Data json.RawMessage `json:"data"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
		return rec.Code, string(env.Data)
	}
	auditInDB := func(id int) (bool, float64) {
		t.Helper()
		var row model.APIKey
		if err := db.GetDB().First(&row, id).Error; err != nil {
			t.Fatalf("read key %d: %v", id, err)
		}
		return row.RequestAudit, row.RequestAuditThreshold
	}
	updateBody := func(id int, extra map[string]any) map[string]any {
		body := map[string]any{
			"id":               id,
			"name":             "renamed-by-user",
			"enabled":          true,
			"expire_at":        0,
			"max_cost":         0,
			"supported_models": "",
		}
		for k, v := range extra {
			body[k] = v
		}
		return body
	}

	// ① 普通用户带审查字段更新：静默忽略（200，别的字段照常存，审查字段保持原值）。
	code, data := do(http.MethodPost, "/api/v1/apikey/update", aliceJWT, updateBody(key.ID, map[string]any{
		"request_audit":           false,
		"request_audit_threshold": 0,
	}))
	if code != http.StatusOK {
		t.Fatalf("普通用户更新应被接受（静默忽略审查字段），got %d: %s", code, data)
	}
	if strings.Contains(data, "request_audit") {
		t.Fatalf("普通用户的更新响应不该带审查字段: %s", data)
	}
	if on, threshold := auditInDB(key.ID); !on || threshold != 0.6 {
		t.Fatalf("普通用户把审查字段改掉了：db request_audit=%v threshold=%v", on, threshold)
	}
	if got, err := op.APIKeyGet(key.ID, ctx); err != nil || got.Name != "renamed-by-user" || !got.RequestAudit || got.RequestAuditThreshold != 0.6 {
		t.Fatalf("普通用户保存其它字段/缓存里的审查字段不对：%+v %v", got, err)
	}

	// ② 普通用户读 Key：list / create 的响应里都没有这两个字段。
	code, data = do(http.MethodGet, "/api/v1/apikey/list", aliceJWT, nil)
	if code != http.StatusOK || strings.Contains(data, "request_audit") {
		t.Fatalf("普通用户 Key 列表不该带审查字段：code=%d %s", code, data)
	}
	if !strings.Contains(data, `"api_key":"sk-octopus-audit-scope"`) {
		t.Fatalf("投影不能把别的字段一起丢掉：%s", data)
	}
	code, data = do(http.MethodPost, "/api/v1/apikey/create", aliceJWT, map[string]any{
		"name":                    "self-made",
		"enabled":                 true,
		"expire_at":               0,
		"request_audit":           true,
		"request_audit_threshold": 0.9,
	})
	if code != http.StatusOK || strings.Contains(data, "request_audit") {
		t.Fatalf("普通用户建 Key 的响应不该带审查字段：code=%d %s", code, data)
	}
	var created model.APIKey
	if err := json.Unmarshal([]byte(data), &created); err != nil {
		t.Fatalf("decode created key: %v (%s)", err, data)
	}
	if on, threshold := auditInDB(created.ID); on || threshold != 0 {
		t.Fatalf("普通用户建 Key 带了审查字段就该当没带：db request_audit=%v threshold=%v", on, threshold)
	}

	// ③ 管理员接口不受影响：能读到审查字段，也能改（这里是关掉再开、顺带换阈值）。
	code, data = do(http.MethodGet, "/api/v1/apikey/list", adminJWT, nil)
	if code != http.StatusOK || !strings.Contains(data, `"request_audit":true`) || !strings.Contains(data, `"request_audit_threshold":0.6`) {
		t.Fatalf("管理员列表应带审查字段：code=%d %s", code, data)
	}
	code, data = do(http.MethodPost, "/api/v1/apikey/update", adminJWT, updateBody(key.ID, map[string]any{
		"name":                    "audited",
		"user_id":                 alice.ID,
		"request_audit":           false,
		"request_audit_threshold": 0,
	}))
	if code != http.StatusOK || !strings.Contains(data, `"request_audit":false`) {
		t.Fatalf("管理员关审查：code=%d %s", code, data)
	}
	if on, threshold := auditInDB(key.ID); on || threshold != 0 {
		t.Fatalf("管理员关审查没落库：db request_audit=%v threshold=%v", on, threshold)
	}
	code, data = do(http.MethodPost, "/api/v1/apikey/update", adminJWT, updateBody(key.ID, map[string]any{
		"name":                    "audited",
		"user_id":                 alice.ID,
		"request_audit":           true,
		"request_audit_threshold": 0.75,
	}))
	if code != http.StatusOK || !strings.Contains(data, `"request_audit":true`) || !strings.Contains(data, `"request_audit_threshold":0.75`) {
		t.Fatalf("管理员开审查并换阈值：code=%d %s", code, data)
	}
	if on, threshold := auditInDB(key.ID); !on || threshold != 0.75 {
		t.Fatalf("管理员开的审查没落库：db request_audit=%v threshold=%v", on, threshold)
	}
}
