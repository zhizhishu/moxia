package op

import (
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

// 保存路径的品牌归一必须**只**收敛「新旧写法是同一个配置项」的那一项
// （upstream_error_body_mode）。email_smtp_from_name 这类“值本身是管理员内容”的设置
// 保存时必须原样落库：如果每次保存都把它改成 Moxia，管理员填的名字就永远存不住。
func TestSettingSaveNormalizesBodyModeButNotFromName(t *testing.T) {
	ctx := setupSettingTest(t)
	if err := settingRefreshCache(ctx); err != nil {
		t.Fatalf("initial refresh: %v", err)
	}

	// 旧写法写进来 -> 库里落成现行写法。
	if err := SettingSetString(model.SettingKeyUpstreamErrorBodyMode, model.LegacyUpstreamErrorBodyModeOctopusStandard); err != nil {
		t.Fatalf("save legacy body mode: %v", err)
	}
	var storedMode model.Setting
	if err := db.GetDB().Where(model.SettingKeyIs(model.SettingKeyUpstreamErrorBodyMode)).Limit(1).Find(&storedMode).Error; err != nil {
		t.Fatalf("read body mode: %v", err)
	}
	if storedMode.Value != model.UpstreamErrorBodyModeMoxiaStandard {
		t.Fatalf("stored body mode = %q, want %q", storedMode.Value, model.UpstreamErrorBodyModeMoxiaStandard)
	}
	if cached, err := SettingGetString(model.SettingKeyUpstreamErrorBodyMode); err != nil || cached != model.UpstreamErrorBodyModeMoxiaStandard {
		t.Fatalf("cached body mode = %q (err=%v), want %q", cached, err, model.UpstreamErrorBodyModeMoxiaStandard)
	}

	// 管理员故意把 FromName 填成旧名字 -> 保存路径一个字都不改（这是他的选择）。
	if err := SettingSetString(model.SettingKeyEmailSMTPFromName, model.LegacyBrandDisplayName); err != nil {
		t.Fatalf("save FromName: %v", err)
	}
	var storedName model.Setting
	if err := db.GetDB().Where(model.SettingKeyIs(model.SettingKeyEmailSMTPFromName)).Limit(1).Find(&storedName).Error; err != nil {
		t.Fatalf("read FromName: %v", err)
	}
	if storedName.Value != model.LegacyBrandDisplayName {
		t.Fatalf("save rewrote FromName: %q, want the administrator's own value %q", storedName.Value, model.LegacyBrandDisplayName)
	}

	// 启动/导入后的刷新同样不许碰它（那条路是启动档，不是导入档）。
	if err := settingRefreshCache(ctx); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if err := db.GetDB().Where(model.SettingKeyIs(model.SettingKeyEmailSMTPFromName)).Limit(1).Find(&storedName).Error; err != nil {
		t.Fatalf("read FromName after refresh: %v", err)
	}
	if storedName.Value != model.LegacyBrandDisplayName {
		t.Fatalf("startup refresh rewrote FromName: %q", storedName.Value)
	}
	// 而刷新会把旧写法的 body mode 收敛掉（历史库里可能还留着）。
	if err := db.GetDB().Model(&model.Setting{}).Where(model.SettingKeyIs(model.SettingKeyUpstreamErrorBodyMode)).
		Update("Value", model.LegacyUpstreamErrorBodyModeOctopusStandard).Error; err != nil {
		t.Fatalf("seed legacy body mode row: %v", err)
	}
	if err := settingRefreshCache(ctx); err != nil {
		t.Fatalf("refresh after legacy row: %v", err)
	}
	if err := db.GetDB().Where(model.SettingKeyIs(model.SettingKeyUpstreamErrorBodyMode)).Limit(1).Find(&storedMode).Error; err != nil {
		t.Fatalf("read body mode after refresh: %v", err)
	}
	if storedMode.Value != model.UpstreamErrorBodyModeMoxiaStandard {
		t.Fatalf("startup refresh did not normalize body mode: %q", storedMode.Value)
	}
}

// 改名兼容开关必须真的落进设置缓存并默认开：认证侧（A 车道）读的就是这里。
func TestLegacyOctopusKeyCompatSeededTrue(t *testing.T) {
	ctx := setupSettingTest(t)
	if err := settingRefreshCache(ctx); err != nil {
		t.Fatalf("initial refresh: %v", err)
	}
	enabled, err := SettingGetBool(model.SettingKeyLegacyOctopusKeyCompat)
	if err != nil {
		t.Fatalf("read %s: %v", model.SettingKeyLegacyOctopusKeyCompat, err)
	}
	if !enabled {
		t.Fatalf("%s must default to true so old sk-octopus-* keys keep working", model.SettingKeyLegacyOctopusKeyCompat)
	}
}
