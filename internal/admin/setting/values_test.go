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
