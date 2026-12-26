package setting

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

func TestSaveKeepsSecretsForBothMaskSpellings(t *testing.T) {
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "setting_values.db"), false); err != nil {
		t.Fatalf("init db: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Fatalf("close db: %v", err)
		}
	})
	if err := op.InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	ctx := context.Background()
	updateInterval := func(string, time.Duration) {
		t.Fatal("secret saves must not update task intervals")
	}
	for _, key := range []model.SettingKey{model.SettingKeyAdminToken, model.SettingKeyEmailSMTPPassword} {
		if err := op.SettingSetString(key, "stored-test-secret"); err != nil {
			t.Fatalf("seed %s: %v", key, err)
		}
		for _, mask := range []string{model.SettingSecretMaskValue, "__OCTOPUS_SECRET_KEPT__"} {
			if _, err := Save(ctx, model.Setting{Key: key, Value: mask}, updateInterval); err != nil {
				t.Fatalf("save masked %s: %v", key, err)
			}
			var stored model.Setting
			if err := db.GetDB().Where(model.SettingKeyIs(key)).First(&stored).Error; err != nil {
				t.Fatalf("read %s: %v", key, err)
			}
			if stored.Value != "stored-test-secret" {
				t.Fatalf("mask overwrote stored %s", key)
			}
			if cached, err := op.SettingGetString(key); err != nil || cached != stored.Value {
				t.Fatalf("mask changed cached %s (err=%v)", key, err)
			}
		}
	}
	if _, err := Save(ctx, model.Setting{
		Key: model.SettingKeyUpstreamErrorBodyMode, Value: "octopus_standard",
	}, updateInterval); !IsInvalid(err) {
		t.Fatalf("online save must reject legacy body mode, got %v", err)
	}
}

func TestOldErrorSettingsRoundTrip(t *testing.T) {
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "settings.db"), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := op.InitCache(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, tc := range []struct{ stored, effective string }{
		{"unified", "unified"}, {"redacted_upstream", "unified"},
		{"custom_message", "custom_message"}, {"moxia_standard", "unified"},
	} {
		key := model.SettingKeyUpstreamErrorBodyMode
		out, err := Save(ctx, model.Setting{Key: key, Value: tc.stored}, nil)
		if err != nil || out.Value != tc.effective {
			t.Fatalf("save %s: %q, %v", tc.stored, out.Value, err)
		}
		if value, err := op.SettingGetString(key); err != nil || value != tc.stored {
			t.Fatal("rollback value was lost")
		}
		values, err := List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, row := range values {
			if row.Key == key {
				found = row.Value == tc.effective
			}
		}
		if !found {
			t.Fatal("settings page cannot read back the effective mode")
		}
	}
	for _, row := range []model.Setting{
		{Key: model.SettingKeyUpstreamErrorStatusPass, Value: "true"},
		{Key: model.SettingKeyUpstreamErrorCustom, Value: "Try later."},
		{Key: model.SettingKeyUpstreamErrorPublicCode, Value: "service_busy"},
		{Key: model.SettingKeyUpstreamErrorRules, Value: "[]"},
	} {
		out, err := Save(ctx, row, nil)
		if err != nil || out.Value != row.Value {
			t.Fatalf("setting %s failed round trip", row.Key)
		}
	}
	key := model.SettingKeyUpstreamErrorRules
	if _, err := Save(ctx, model.Setting{Key: key, Value: "null"}, nil); !IsInvalid(err) {
		t.Fatal("invalid rule was accepted")
	}
	if stored, err := op.SettingGetString(key); err != nil || stored != "[]" {
		t.Fatal("invalid update replaced the last valid rules")
	}
}
