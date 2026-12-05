package middleware

import (
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/auth"
	"github.com/zhizhishu/moxia/internal/server/resp"
)

// API Key 前缀（Route B「纯血 Moxia」）：
//
//   - 唯一接受的前缀是 sk-moxia-；
//   - 旧前缀 sk-octopus- 一律 401 —— 连"存量 Key 仍在库里、enabled、归属用户在岗"这种
//     全绿的行也不放行（拒绝发生在前缀门，与行状态无关）；
//   - 没有任何设置能把它放回来：legacy_octopus_key_compat 的读取已从鉴权路径整体删除，
//     本文件同时用源码口径钉住"middleware 里不再出现旧前缀/旧开关"；
//   - 前缀本身认证不了任何东西：过门之后照样按完整 key 值查库，enabled / 过期 / 吊销 /
//     归属用户 / 限额全部沿用既有判定；
//   - 没有别名：sk-moxia- + 旧 Key 的随机段不会命中任何一把旧 Key。

const (
	moxiaKeyFixture      = "sk-moxia-abcdefghijklmnopqrstuvwxyz0123456789"
	legacyKeyFixture     = "sk-octopus-abcdefghijklmnopqrstuvwxyz0123456789"
	legacyKeyFixtureTail = "0123456789"
)

// 新前缀照旧工作：过前缀门 + 完整 key 值查库 + 归属用户全部对得上。
func TestValidateAPIKeyAcceptsMoxiaPrefix(t *testing.T) {
	ctx := setupMiddlewareAuthDB(t)
	user := createMiddlewareAuthUser(t, ctx)
	moxiaKey := createMiddlewareAuthAPIKey(t, ctx, user, "new", moxiaKeyFixture, nil)

	got, owner, err := ValidateAPIKey(ctx, moxiaKey.APIKey)
	if err != nil {
		t.Fatalf("sk-moxia- key must authenticate: %v", err)
	}
	if got.ID != moxiaKey.ID || owner.ID != user.ID {
		t.Fatalf("moxia key resolved to key=%d owner=%d, want key=%d owner=%d", got.ID, owner.ID, moxiaKey.ID, user.ID)
	}
	if !strings.HasPrefix(auth.APIKeySecretPrefix, "sk-moxia-") {
		t.Fatalf("the one accepted prefix must be sk-moxia-, got %q", auth.APIKeySecretPrefix)
	}
}

// 旧前缀一律 401：即使那一行完全健康（enabled、未过期、未吊销、归属在岗用户）。
func TestValidateAPIKeyRejectsLegacyPrefix(t *testing.T) {
	ctx := setupMiddlewareAuthDB(t)
	user := createMiddlewareAuthUser(t, ctx)
	legacyKey := createMiddlewareAuthAPIKey(t, ctx, user, "old", legacyKeyFixture, nil)
	moxiaKey := createMiddlewareAuthAPIKey(t, ctx, user, "new", moxiaKeyFixture, nil)

	_, _, err := ValidateAPIKey(ctx, legacyKey.APIKey)
	if err == nil {
		t.Fatal("stored sk-octopus- key must be rejected: legacy prefix auth was removed")
	}
	// 同一条错误文案说明它是被前缀门挡回去的，而不是"库里找不到"或"用户被禁用"这类别的拒绝。
	if err.Error() != resp.ErrUnauthorized {
		t.Fatalf("legacy prefix must be refused at the prefix gate, got %v", err)
	}
	if _, _, err := ValidateAPIKey(ctx, moxiaKey.APIKey); err != nil {
		t.Fatalf("a legacy rejection must not affect sk-moxia- keys: %v", err)
	}
	// 行本身没被改写也没被删除：拒绝归拒绝，存量行还在，管理员仍能在控制台看到并轮换它。
	stored, err := op.APIKeyGetByAPIKey(legacyKeyFixture, ctx)
	if err != nil {
		t.Fatalf("the legacy row must still exist untouched: %v", err)
	}
	if stored.ID != legacyKey.ID || !stored.Enabled {
		t.Fatalf("legacy row changed: id=%d enabled=%v, want id=%d enabled=true", stored.ID, stored.Enabled, legacyKey.ID)
	}
}

// 鉴权路径不许再出现旧前缀与旧开关：行为测试只能证明"这次没放行"，源码口径才能钉住
// "没有任何开关能把它放回来"。删掉任何一处兼容读取都必须同时通过本用例。
func TestValidateAPIKeyNoLegacyPrefixOrCompatSwitchInAuthPath(t *testing.T) {
	src, err := os.ReadFile("auth.go")
	if err != nil {
		t.Fatalf("read middleware/auth.go: %v", err)
	}
	text := string(src)
	// 旧兼容开关的名字（读了就能被放回来）、旧前缀常量名（留着就会有人接回认证）、
	// 旧前缀放行分支本身。
	banned := []string{
		"legacy_octopus_key_compat",
		"LegacyOctopusKeyCompat",
		"LegacyAPIKeySecretPrefix",
		`HasPrefix(secret, "sk-octopus-")`,
	}
	for _, marker := range banned {
		if strings.Contains(text, marker) {
			t.Fatalf("middleware/auth.go must not mention %q any more (Route B only accepts sk-moxia-)", marker)
		}
	}
	if !strings.Contains(text, "auth.APIKeySecretPrefix") {
		t.Fatal("middleware/auth.go must gate on auth.APIKeySecretPrefix")
	}
}

// HTTP 口径（用户要看的就是这个）：健康行 + 旧前缀 = 401；同一条路由换成 sk-moxia-
// = 204。走真实 APIKeyAuth，不绕中间件直接调 ValidateAPIKey。
func TestAPIKeyAuthHTTPRejectsLegacyPrefixAndAcceptsMoxia(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	user := createMiddlewareAuthUser(t, ctx)
	// 两把都是「健康行」：enabled、未过期、未吊销、归属在岗管理员。
	legacyKey := createMiddlewareAuthAPIKey(t, ctx, user, "old", legacyKeyFixture, nil)
	moxiaKey := createMiddlewareAuthAPIKey(t, ctx, user, "new", moxiaKeyFixture, nil)
	router := newEndpointFamilyAuthRouter()

	rec := performAuthRequest(router, http.MethodPost, "/v1/messages", "x-api-key", legacyKey.APIKey)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("healthy row with sk-octopus- must be 401 at the HTTP layer, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = performAuthRequest(router, http.MethodPost, "/v1/messages", "x-api-key", moxiaKey.APIKey)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("the same route with sk-moxia- must authenticate, got %d: %s", rec.Code, rec.Body.String())
	}
	// Authorization 那一路同样只认新前缀（不是只有 x-api-key 被挡）。
	rec = performAuthRequest(router, http.MethodPost, "/v1/chat/completions", "Authorization", "Bearer "+legacyKey.APIKey)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("sk-octopus- over Authorization must be 401, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = performAuthRequest(router, http.MethodPost, "/v1/chat/completions", "Authorization", "Bearer "+moxiaKey.APIKey)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("sk-moxia- over Authorization must authenticate, got %d: %s", rec.Code, rec.Body.String())
	}
}

// 前缀本身认证不了任何东西：旧随机段换个新名前缀也不认，光一个前缀也不认。
func TestValidateAPIKeyPrefixAloneAuthenticatesNothing(t *testing.T) {
	ctx := setupMiddlewareAuthDB(t)
	user := createMiddlewareAuthUser(t, ctx)
	legacyKey := createMiddlewareAuthAPIKey(t, ctx, user, "old", legacyKeyFixture, nil)

	oldBody := strings.TrimPrefix(legacyKey.APIKey, "sk-octopus-")
	if !strings.HasSuffix(oldBody, legacyKeyFixtureTail) {
		t.Fatalf("fixture changed unexpectedly: %q", oldBody)
	}
	cases := []string{
		// No alias: the new prefix over the old random body must NOT resolve the old row.
		"sk-moxia-" + oldBody,
		// Prefix with nothing behind it.
		"sk-moxia-",
		"sk-octopus-",
		// Unrelated / wrong prefixes.
		"sk-octopusx" + oldBody,
		"sk-moxia" + oldBody,
		"Bearer sk-moxia-" + oldBody,
		"",
	}
	for _, secret := range cases {
		if _, _, err := ValidateAPIKey(ctx, secret); err == nil {
			t.Fatalf("secret %q must not authenticate", secret)
		}
	}
}

// 前缀门之后的一切行判定原样保留（前缀不是一条绕过 enabled/过期/吊销的后门）。
func TestValidateAPIKeyPrefixDoesNotWeakenRowChecks(t *testing.T) {
	ctx := setupMiddlewareAuthDB(t)
	admin := createMiddlewareAuthUser(t, ctx)

	disabled := createMiddlewareAuthAPIKey(t, ctx, admin, "disabled", "sk-moxia-disabled-0123456789abcdefghijklmn", nil)
	disabled.Enabled = false
	if err := op.APIKeyUpdate(&disabled, admin, ctx); err != nil {
		t.Fatalf("disable key: %v", err)
	}
	if _, _, err := ValidateAPIKey(ctx, disabled.APIKey); err == nil {
		t.Fatal("disabled key must be rejected regardless of its prefix")
	}

	expired := createMiddlewareAuthAPIKey(t, ctx, admin, "expired", "sk-moxia-expired-0123456789abcdefghijklmn", nil)
	if err := db.GetDB().Model(&model.APIKey{}).Where("id = ?", expired.ID).
		Update("expire_at", time.Now().Add(-time.Hour).Unix()).Error; err != nil {
		t.Fatalf("expire key row: %v", err)
	}
	if err := op.InitCache(); err != nil {
		t.Fatalf("refresh cache after expire: %v", err)
	}
	if _, _, err := ValidateAPIKey(ctx, expired.APIKey); err == nil {
		t.Fatal("expired key must be rejected regardless of its prefix")
	}

	// Revocation is not reachable through APIKeyUpdate on purpose (it preserves
	// revoked_at), so this pins the row state directly and reloads the cache.
	revoked := createMiddlewareAuthAPIKey(t, ctx, admin, "revoked", "sk-moxia-revoked-0123456789abcdefghijklmn", nil)
	if err := db.GetDB().Model(&model.APIKey{}).Where("id = ?", revoked.ID).
		Update("revoked_at", time.Now().Unix()).Error; err != nil {
		t.Fatalf("revoke key row: %v", err)
	}
	if err := op.InitCache(); err != nil {
		t.Fatalf("refresh cache: %v", err)
	}
	if _, _, err := ValidateAPIKey(ctx, revoked.APIKey); err == nil {
		t.Fatal("revoked key must be rejected regardless of its prefix")
	}
}
