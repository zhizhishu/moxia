package op

import (
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

// 备份/导入是「迁移早就记账完成」之后仍会带进旧写法的地方：035 只在升级那一次跑，
// 之后再把一份旧备份导进来，靠的必须是导入路径自己过同一份纯函数。
//
// 这里同时钉住三件事：
//  1. 秘密类设置的值是保留哨兵（新/旧两种写法都算）时，整行丢弃——导入不许把
//     库里真正的秘密覆盖成占位符；
//  2. proxy_url 的显示掩码 *** 用库里已有密码合回去（与设置页同一份合并逻辑）；
//  3. 旧写法（octopus_standard / 旧默认 FromName / 生成型提示词块）在库里落成现行写法，
//     渠道正文同样只改我们标记过的块。
func TestImportNormalizesLegacyBrandValuesAfterMigration35(t *testing.T) {
	ctx := setupSettingTest(t)
	seedDefaultAdmin(t, ctx)
	// 先把设置缓存灌起来（缺省值就是在这个刷新里落库的），后面的写入才读得到键。
	if err := settingRefreshCache(ctx); err != nil {
		t.Fatalf("initial refresh: %v", err)
	}

	// 构造迁移后的导入场景。迁移注册表在进程第一次 InitDB 后清空，
	// 因而不能依赖本测试在包内的执行顺序来获得版本记录。
	if err := db.GetDB().Exec("INSERT INTO migration_records (version, status) VALUES (35, 1) ON CONFLICT(version) DO UPDATE SET status = 1").Error; err != nil {
		t.Fatalf("seed post-migration 035 fixture: %v", err)
	}
	// 前置：迁移 035 已经记成 success（这条测试测的是“迁移之后”的路径）。
	var status struct {
		Status int
	}
	if err := db.GetDB().Raw("SELECT status FROM migration_records WHERE version = ?", 35).Scan(&status).Error; err != nil {
		t.Fatalf("read migration record 035: %v", err)
	}
	if status.Status != 1 {
		t.Fatalf("precondition: migration 035 must already be recorded as success, got status=%d", status.Status)
	}

	// 库里已有的真秘密与真密码：导入绝不能让它们变成哨兵/星号。
	if err := SettingSetString(model.SettingKeyEmailSMTPPassword, "real-smtp-secret"); err != nil {
		t.Fatalf("seed smtp password: %v", err)
	}
	if err := SettingSetString(model.SettingKeyAdminToken, "real-admin-token"); err != nil {
		t.Fatalf("seed admin token: %v", err)
	}
	if err := SettingSetString(model.SettingKeyProxyURL, "socks5://user:realpass@10.0.0.1:1080"); err != nil {
		t.Fatalf("seed proxy url: %v", err)
	}

	// 旧版前端写入的生成块：边界是 Octopus 版，段内正文是管理员自己的内容（里面本来就写着
	// Octopus），迁移只换边界，正文逐字节保留。
	const blockBody = "You are Octopus, the routing gateway.\n回答风格：简洁。"
	legacyBlock := model.LegacyMoxiaPromptBlockBegin + "\n" + blockBody + "\n" + model.LegacyMoxiaPromptBlockEnd
	moxiaBlock := model.MoxiaPromptBlockBegin + "\n" + blockBody + "\n" + model.MoxiaPromptBlockEnd
	dump := &model.DBDump{
		Version: 2,
		Settings: []model.Setting{
			{Key: model.SettingKeyEmailSMTPPassword, Value: model.SettingSecretMaskValue},
			{Key: model.SettingKeyAdminToken, Value: model.LegacySettingSecretMaskValue},
			{Key: model.SettingKeyProxyURL, Value: "socks5://user:" + model.ProxyURLPasswordMask + "@10.0.0.1:1080"},
			{Key: model.SettingKeyUpstreamErrorBodyMode, Value: model.LegacyUpstreamErrorBodyModeOctopusStandard},
			{Key: model.SettingKeyEmailSMTPFromName, Value: model.LegacyBrandDisplayName},
			{Key: model.SettingKeyPromptOverrideSystem, Value: legacyBlock},
			{Key: model.SettingKeyUpstreamErrorCustom, Value: "Octopus is busy"},
		},
		Channels: []model.Channel{
			{Name: "imported-brand", SystemPromptOverride: legacyBlock},
			{Name: "imported-plain", SystemPromptOverride: "Octopus without markers"},
		},
	}

	if _, err := ImportAndInitCache(ctx, dump); err != nil {
		t.Fatalf("import: %v", err)
	}

	read := func(key model.SettingKey) string {
		t.Helper()
		value, err := SettingGetString(key)
		if err != nil {
			t.Fatalf("read %s: %v", key, err)
		}
		return value
	}
	if got := read(model.SettingKeyEmailSMTPPassword); got != "real-smtp-secret" {
		t.Fatalf("import overwrote the stored SMTP password: %q", got)
	}
	if got := read(model.SettingKeyAdminToken); got != "real-admin-token" {
		t.Fatalf("import overwrote the stored admin token: %q", got)
	}
	if got, want := read(model.SettingKeyProxyURL), "socks5://user:realpass@10.0.0.1:1080"; got != want {
		t.Fatalf("import persisted the proxy mask instead of the stored password: %q", got)
	}
	if got := read(model.SettingKeyUpstreamErrorBodyMode); got != model.UpstreamErrorBodyModeMoxiaStandard {
		t.Fatalf("upstream_error_body_mode = %q, want %q", got, model.UpstreamErrorBodyModeMoxiaStandard)
	}
	if got := read(model.SettingKeyEmailSMTPFromName); got != model.BrandDisplayName {
		t.Fatalf("email_smtp_from_name = %q, want %q", got, model.BrandDisplayName)
	}
	// 自定义文案不是默认值：一个字都不许改。
	if got := read(model.SettingKeyUpstreamErrorCustom); got != "Octopus is busy" {
		t.Fatalf("custom error message was rewritten on import: %q", got)
	}

	var channels []model.Channel
	if err := db.GetDB().Where("name IN ?", []string{"imported-brand", "imported-plain"}).Order("name ASC").Find(&channels).Error; err != nil {
		t.Fatalf("read imported channels: %v", err)
	}
	if len(channels) != 2 {
		t.Fatalf("imported channels = %d, want 2", len(channels))
	}
	if want := moxiaBlock; channels[0].SystemPromptOverride != want {
		t.Fatalf("imported channel prompt not normalized: %q", channels[0].SystemPromptOverride)
	}
	if got := read(model.SettingKeyPromptOverrideSystem); got != moxiaBlock {
		t.Fatalf("imported global prompt = %q, want %q", got, moxiaBlock)
	}
	if channels[1].SystemPromptOverride != "Octopus without markers" {
		t.Fatalf("imported channel prompt without markers was rewritten: %q", channels[1].SystemPromptOverride)
	}
}

// 非秘密项里的哨兵字样不是“保持原值”，必须照常导入：哨兵只对秘密类设置生效。
func TestImportKeepsSentinelLookingValueOnNonSecretSetting(t *testing.T) {
	ctx := setupSettingTest(t)
	seedDefaultAdmin(t, ctx)
	if err := settingRefreshCache(ctx); err != nil {
		t.Fatalf("initial refresh: %v", err)
	}

	dump := &model.DBDump{
		Version: 2,
		Settings: []model.Setting{
			{Key: model.SettingKeyUpstreamErrorCustom, Value: model.SettingSecretMaskValue},
		},
	}
	if _, err := ImportAndInitCache(ctx, dump); err != nil {
		t.Fatalf("import: %v", err)
	}
	value, err := SettingGetString(model.SettingKeyUpstreamErrorCustom)
	if err != nil {
		t.Fatalf("read upstream_error_custom_message: %v", err)
	}
	if value != model.SettingSecretMaskValue {
		t.Fatalf("non-secret setting lost its literal value: %q", value)
	}
}

func TestIncrementalImportCannotSetFingerprintInstanceID(t *testing.T) {
	for _, existing := range []bool{false, true} {
		name := "absent"
		if existing {
			name = "existing"
		}
		t.Run(name, func(t *testing.T) {
			ctx := setupSettingTest(t)
			seedDefaultAdmin(t, ctx)
			key := model.SettingKeyFingerprintInstanceID
			if existing {
				if err := db.GetDB().Create(&model.Setting{Key: key, Value: "local-instance"}).Error; err != nil {
					t.Fatalf("seed instance ID: %v", err)
				}
			}
			dump := &model.DBDump{Version: 2, Settings: []model.Setting{
				{Key: key, Value: "foreign-instance"},
				{Key: model.SettingKeyUpstreamErrorCustom, Value: "imported message"},
			}}
			if _, err := DBImportIncremental(ctx, dump); err != nil {
				t.Fatalf("incremental import: %v", err)
			}
			var rows []model.Setting
			if err := db.GetDB().Where(model.SettingKeyIs(key)).Find(&rows).Error; err != nil {
				t.Fatalf("read instance ID: %v", err)
			}
			if existing {
				if len(rows) != 1 || rows[0].Value != "local-instance" {
					t.Fatalf("import changed local instance ID: %+v", rows)
				}
			} else if len(rows) != 0 {
				t.Fatalf("import planted instance ID: %+v", rows)
			}
			var custom model.Setting
			if err := db.GetDB().Where(model.SettingKeyIs(model.SettingKeyUpstreamErrorCustom)).First(&custom).Error; err != nil {
				t.Fatalf("read ordinary imported setting: %v", err)
			}
			if custom.Value != "imported message" {
				t.Fatalf("ordinary setting was not imported: %q", custom.Value)
			}
		})
	}
}
