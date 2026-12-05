package op

import (
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func TestSettingSaveRejectsLegacyBodyModeAndKeepsFromName(t *testing.T) {
	ctx := setupSettingTest(t)
	if err := settingRefreshCache(ctx); err != nil {
		t.Fatalf("initial refresh: %v", err)
	}
	before, err := SettingGetString(model.SettingKeyUpstreamErrorBodyMode)
	if err != nil {
		t.Fatalf("read initial body mode: %v", err)
	}
	if err := SettingSetString(model.SettingKeyUpstreamErrorBodyMode, model.LegacyUpstreamErrorBodyModeOctopusStandard); err == nil {
		t.Fatal("online save must reject legacy body mode")
	}
	var stored model.Setting
	if err := db.GetDB().Where(model.SettingKeyIs(model.SettingKeyUpstreamErrorBodyMode)).First(&stored).Error; err != nil {
		t.Fatalf("read body mode: %v", err)
	}
	if stored.Value != before {
		t.Fatalf("rejected save changed body mode: %q", stored.Value)
	}
	if cached, err := SettingGetString(model.SettingKeyUpstreamErrorBodyMode); err != nil || cached != before {
		t.Fatalf("rejected save changed cache: %q (err=%v)", cached, err)
	}
	if err := SettingSetString(model.SettingKeyUpstreamErrorBodyMode, model.UpstreamErrorBodyModeMoxiaStandard); err != nil {
		t.Fatalf("save current body mode: %v", err)
	}
	if err := SettingSetString(model.SettingKeyEmailSMTPFromName, model.LegacyBrandDisplayName); err != nil {
		t.Fatalf("save FromName: %v", err)
	}
	if err := settingRefreshCache(ctx); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	var storedName model.Setting
	if err := db.GetDB().Where(model.SettingKeyIs(model.SettingKeyEmailSMTPFromName)).First(&storedName).Error; err != nil {
		t.Fatalf("read FromName: %v", err)
	}
	if storedName.Value != model.LegacyBrandDisplayName {
		t.Fatalf("save/refresh rewrote administrator FromName: %q", storedName.Value)
	}
}

func TestSettingSaveCannotChangeFingerprintInstanceID(t *testing.T) {
	ctx := setupSettingTest(t)
	key := model.SettingKeyFingerprintInstanceID
	// A numeric seed also exercises the integer setter's guard, not its type check.
	if err := db.GetDB().Create(&model.Setting{Key: key, Value: "123"}).Error; err != nil {
		t.Fatalf("seed instance ID: %v", err)
	}
	if err := settingRefreshCache(ctx); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if err := SettingSetString(key, "replacement"); err == nil {
		t.Fatal("ordinary string save must reject instance ID")
	}
	if err := SettingSetInt(key, 456); err == nil {
		t.Fatal("ordinary integer save must reject instance ID")
	}
	var stored model.Setting
	if err := db.GetDB().Where(model.SettingKeyIs(key)).First(&stored).Error; err != nil {
		t.Fatalf("read instance ID: %v", err)
	}
	if stored.Value != "123" {
		t.Fatalf("ordinary save changed stored instance ID: %q", stored.Value)
	}
	if cached, err := SettingGetString(key); err != nil || cached != "123" {
		t.Fatalf("ordinary save changed cached instance ID: %q (err=%v)", cached, err)
	}
}

func TestLegacyKeyCompatNotSeededInCache(t *testing.T) {
	ctx := setupSettingTest(t)
	if err := settingRefreshCache(ctx); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if _, err := SettingGetString(model.SettingKey("legacy_octopus_key_compat")); err == nil {
		t.Fatal("removed compatibility setting must not be seeded")
	}
}
