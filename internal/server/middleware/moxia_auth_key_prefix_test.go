package middleware

import (
	"strings"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/snapshot"
)

// API Key 前缀兼容（方案 B 车道 A）：
//
//   - 新前缀 sk-moxia- 永远接受；
//   - 旧前缀 sk-octopus- 只在 legacy_octopus_key_compat 打开时接受；
//   - 前缀本身认证不了任何东西：过门之后照样按完整 key 值查库，enabled / 过期 / 吊销 /
//     归属用户 / 限额全部沿用既有判定；
//   - 没有别名：sk-moxia- + 旧 Key 的随机段不会命中任何一把旧 Key。
//
// 兼容开关的解析口径（独立复审）：缓存有值按严格布尔；缓存缺这一行时才按主键查一次库——
// 库里也没有才是「老库缺行」（出厂默认 true），库里有值就以库为准，库读不到一律关闭。

const (
	legacyCompatKey      = model.SettingKeyLegacyOctopusKeyCompat
	moxiaKeyFixture      = "sk-moxia-abcdefghijklmnopqrstuvwxyz0123456789"
	legacyKeyFixture     = "sk-octopus-abcdefghijklmnopqrstuvwxyz0123456789"
	legacyKeyFixtureTail = "0123456789"
)

func setLegacyKeyCompat(t *testing.T, value string) {
	t.Helper()
	if err := op.SettingSetString(legacyCompatKey, value); err != nil {
		t.Fatalf("set legacy_octopus_key_compat=%q: %v", value, err)
	}
}

// setCompatSettingRow 直接改库里的值（不动缓存）：用来制造「缓存与库不一致」。
func setCompatSettingRow(t *testing.T, value string) {
	t.Helper()
	if err := db.GetDB().Model(&model.Setting{}).
		Where(model.SettingKeyIs(legacyCompatKey)).
		Update("value", value).Error; err != nil {
		t.Fatalf("update compat setting row to %q: %v", value, err)
	}
}

func deleteCompatSettingRow(t *testing.T) {
	t.Helper()
	if err := db.GetDB().Where(model.SettingKeyIs(legacyCompatKey)).Delete(&model.Setting{}).Error; err != nil {
		t.Fatalf("delete compat setting row: %v", err)
	}
}

// dropSettingFromCache 只把这一行从设置快照里摘掉（模拟缓存缺行），不动库。
func dropSettingFromCache(t *testing.T, key model.SettingKey) {
	t.Helper()
	if _, exists := snapshot.Settings.Get(key); !exists {
		t.Fatalf("setting %s was not in the cache; cannot simulate a cache miss", key)
	}
	snapshot.Settings.Update(key, func(value string, exists bool) (string, bool) { return "", false })
	if _, exists := snapshot.Settings.Get(key); exists {
		t.Fatalf("failed to drop %s from the settings cache", key)
	}
}

// restoreSettingsCache 重新从库发布设置快照（丢弃本用例对缓存的改动）。
func restoreSettingsCache(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		if err := op.InitCache(); err != nil {
			t.Fatalf("restore settings cache: %v", err)
		}
	})
}

func TestValidateAPIKeyAcceptsMoxiaAndLegacyPrefixesByDefault(t *testing.T) {
	ctx := setupMiddlewareAuthDB(t)
	user := createMiddlewareAuthUser(t, ctx)
	moxiaKey := createMiddlewareAuthAPIKey(t, ctx, user, "new", moxiaKeyFixture, nil)
	legacyKey := createMiddlewareAuthAPIKey(t, ctx, user, "old", legacyKeyFixture, nil)

	got, owner, err := ValidateAPIKey(ctx, moxiaKey.APIKey)
	if err != nil {
		t.Fatalf("sk-moxia- key must authenticate: %v", err)
	}
	if got.ID != moxiaKey.ID || owner.ID != user.ID {
		t.Fatalf("moxia key resolved to key=%d owner=%d, want key=%d owner=%d", got.ID, owner.ID, moxiaKey.ID, user.ID)
	}

	// Default is on (legacy_octopus_key_compat ships as true): stored legacy keys keep
	// working without any operator action.
	got, owner, err = ValidateAPIKey(ctx, legacyKey.APIKey)
	if err != nil {
		t.Fatalf("stored sk-octopus- key must authenticate while compat is on: %v", err)
	}
	if got.ID != legacyKey.ID {
		t.Fatalf("legacy key resolved to %d, want %d", got.ID, legacyKey.ID)
	}
	// Owner preservation: the legacy prefix resolves the very same row, so owner and every
	// other row field are exactly what the new prefix would see.
	if owner.ID != user.ID {
		t.Fatalf("legacy key owner: got %d want %d", owner.ID, user.ID)
	}
}

func TestValidateAPIKeyRejectsLegacyPrefixWhenCompatOff(t *testing.T) {
	ctx := setupMiddlewareAuthDB(t)
	user := createMiddlewareAuthUser(t, ctx)
	legacyKey := createMiddlewareAuthAPIKey(t, ctx, user, "old", legacyKeyFixture, nil)
	moxiaKey := createMiddlewareAuthAPIKey(t, ctx, user, "new", moxiaKeyFixture, nil)

	setLegacyKeyCompat(t, "false")

	if _, _, err := ValidateAPIKey(ctx, legacyKey.APIKey); err == nil {
		t.Fatal("compat off: stored sk-octopus- key must be rejected at the prefix gate")
	}
	if _, _, err := ValidateAPIKey(ctx, moxiaKey.APIKey); err != nil {
		t.Fatalf("compat off must not affect sk-moxia- keys: %v", err)
	}

	// Turning it back on restores the legacy key: nothing was rewritten or deleted.
	setLegacyKeyCompat(t, "true")
	if _, _, err := ValidateAPIKey(ctx, legacyKey.APIKey); err != nil {
		t.Fatalf("compat back on: stored sk-octopus- key must work again: %v", err)
	}
}

func TestValidateAPIKeyCompatMalformedCachedValueFailsClosed(t *testing.T) {
	ctx := setupMiddlewareAuthDB(t)
	user := createMiddlewareAuthUser(t, ctx)
	legacyKey := createMiddlewareAuthAPIKey(t, ctx, user, "old", legacyKeyFixture, nil)
	moxiaKey := createMiddlewareAuthAPIKey(t, ctx, user, "new", moxiaKeyFixture, nil)

	// The admin save path validates true/false, so a malformed cached value only comes from
	// a corrupted/imported row — and it must never resurrect the legacy prefix.
	for _, value := range []string{"not-a-boolean", "", "TRUE-ish"} {
		setLegacyKeyCompat(t, value)
		if _, _, err := ValidateAPIKey(ctx, legacyKey.APIKey); err == nil {
			t.Fatalf("malformed cached compat value %q must fail closed", value)
		}
	}
	if _, _, err := ValidateAPIKey(ctx, moxiaKey.APIKey); err != nil {
		t.Fatalf("a malformed compat value must not affect sk-moxia- keys: %v", err)
	}
	// Leave the row at its shipped default so the cache restore below is clean.
	setCompatSettingRow(t, "true")
	setLegacyKeyCompat(t, "true")
}

func TestValidateAPIKeyCompatGenuineAbsenceUsesFactoryDefaultOn(t *testing.T) {
	ctx := setupMiddlewareAuthDB(t)
	user := createMiddlewareAuthUser(t, ctx)
	legacyKey := createMiddlewareAuthAPIKey(t, ctx, user, "old", legacyKeyFixture, nil)
	restoreSettingsCache(t)

	// Pre-migration deployment: the row exists neither in the DB nor in the cache. That is
	// the ONE absent state allowed to fall back to the factory default (true).
	deleteCompatSettingRow(t)
	dropSettingFromCache(t, legacyCompatKey)
	if _, _, err := ValidateAPIKey(ctx, legacyKey.APIKey); err != nil {
		t.Fatalf("a genuinely absent compat row means the factory default (on): %v", err)
	}
}

// TestValidateAPIKeyCompatCacheMissUsesDBRow 钉住复审指出的那个错法：库里存着 false，
// 只是缓存里没有这一行 —— 不能当成「老库缺行」把旧凭证放回来。
func TestValidateAPIKeyCompatCacheMissUsesDBRow(t *testing.T) {
	ctx := setupMiddlewareAuthDB(t)
	user := createMiddlewareAuthUser(t, ctx)
	legacyKey := createMiddlewareAuthAPIKey(t, ctx, user, "old", legacyKeyFixture, nil)
	restoreSettingsCache(t)

	setCompatSettingRow(t, "false")
	dropSettingFromCache(t, legacyCompatKey)
	if _, _, err := ValidateAPIKey(ctx, legacyKey.APIKey); err == nil {
		t.Fatal("cache miss must read the stored false from the DB and reject the legacy prefix")
	}

	// Same path, stored value true: on again.
	setCompatSettingRow(t, "true")
	if _, exists := snapshot.Settings.Get(legacyCompatKey); exists {
		t.Fatalf("setting %s unexpectedly re-entered cache", legacyCompatKey)
	}
	if _, _, err := ValidateAPIKey(ctx, legacyKey.APIKey); err != nil {
		t.Fatalf("cache miss must honour the stored true: %v", err)
	}

	// Same path, stored value malformed: fail closed.
	setCompatSettingRow(t, "not-a-boolean")
	if _, exists := snapshot.Settings.Get(legacyCompatKey); exists {
		t.Fatalf("setting %s unexpectedly re-entered cache", legacyCompatKey)
	}
	if _, _, err := ValidateAPIKey(ctx, legacyKey.APIKey); err == nil {
		t.Fatal("a malformed DB row must fail closed")
	}
	// Leave the row at its shipped default so the cache restore below is clean.
	setCompatSettingRow(t, "true")
}

func TestValidateAPIKeyCompatCacheNotReadyReadsDBRow(t *testing.T) {
	ctx := setupMiddlewareAuthDB(t)
	user := createMiddlewareAuthUser(t, ctx)
	legacyKey := createMiddlewareAuthAPIKey(t, ctx, user, "old", legacyKeyFixture, nil)
	restoreSettingsCache(t)

	// Settings cache never published (startup order / cache hiccup). It is NOT evidence of a
	// pre-migration DB, so the exact stored row decides: true → on, false → off.
	snapshot.Settings.ReplaceAll(map[model.SettingKey]string{})
	if _, _, err := ValidateAPIKey(ctx, legacyKey.APIKey); err != nil {
		t.Fatalf("cache not ready must fall back to the stored true: %v", err)
	}

	setCompatSettingRow(t, "false")
	snapshot.Settings.ReplaceAll(map[model.SettingKey]string{})
	if _, _, err := ValidateAPIKey(ctx, legacyKey.APIKey); err == nil {
		t.Fatal("cache not ready must honour the stored false and reject the legacy prefix")
	}
	setCompatSettingRow(t, "true")
}

// TestValidateAPIKeyCompatCachedPathDoesNotTouchDB 钉住「热路径只读缓存」：把设置表打掉
// （库彻底读不了）之后，缓存的 true 仍然生效——若代码偷偷回库或把读失败当不可用，这里
// 会变成 401。
func TestValidateAPIKeyCompatCachedPathDoesNotTouchDB(t *testing.T) {
	ctx := setupMiddlewareAuthDB(t)
	user := createMiddlewareAuthUser(t, ctx)
	legacyKey := createMiddlewareAuthAPIKey(t, ctx, user, "old", legacyKeyFixture, nil)
	moxiaKey := createMiddlewareAuthAPIKey(t, ctx, user, "new", moxiaKeyFixture, nil)

	setLegacyKeyCompat(t, "true")
	// No cache restore below: the settings table is gone, so op.InitCache would fail too.
	if err := db.GetDB().Exec("DROP TABLE settings").Error; err != nil {
		t.Fatalf("drop settings table: %v", err)
	}

	if _, _, err := ValidateAPIKey(ctx, legacyKey.APIKey); err != nil {
		t.Fatalf("the cached compat value must be used without any DB read: %v", err)
	}
	if _, _, err := ValidateAPIKey(ctx, moxiaKey.APIKey); err != nil {
		t.Fatalf("an unreadable settings table must not affect sk-moxia- keys: %v", err)
	}
}

func TestValidateAPIKeyCompatUnreadableDBFailsClosed(t *testing.T) {
	ctx := setupMiddlewareAuthDB(t)
	user := createMiddlewareAuthUser(t, ctx)
	legacyKey := createMiddlewareAuthAPIKey(t, ctx, user, "old", legacyKeyFixture, nil)
	moxiaKey := createMiddlewareAuthAPIKey(t, ctx, user, "new", moxiaKeyFixture, nil)

	// Make the bounded lookup itself fail: drop the table it reads. No cache restore here —
	// the table is gone, so op.InitCache would fail too.
	dropSettingFromCache(t, legacyCompatKey)
	if err := db.GetDB().Exec("DROP TABLE settings").Error; err != nil {
		t.Fatalf("drop settings table: %v", err)
	}

	if _, _, err := ValidateAPIKey(ctx, legacyKey.APIKey); err == nil {
		t.Fatal("an unreadable settings row must fail closed: legacy prefix must be rejected")
	}
	if _, _, err := ValidateAPIKey(ctx, moxiaKey.APIKey); err != nil {
		t.Fatalf("an unreadable settings row must not affect sk-moxia- keys: %v", err)
	}
}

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
	revoked := createMiddlewareAuthAPIKey(t, ctx, admin, "revoked", "sk-octopus-revoked-0123456789abcdefghijklmn", nil)
	if err := db.GetDB().Model(&model.APIKey{}).Where("id = ?", revoked.ID).
		Update("revoked_at", time.Now().Unix()).Error; err != nil {
		t.Fatalf("revoke key row: %v", err)
	}
	if err := op.InitCache(); err != nil {
		t.Fatalf("refresh cache: %v", err)
	}
	if _, _, err := ValidateAPIKey(ctx, revoked.APIKey); err == nil {
		t.Fatal("revoked key must be rejected regardless of its prefix (legacy prefix included)")
	}
}
