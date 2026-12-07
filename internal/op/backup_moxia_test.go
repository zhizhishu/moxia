package op

import (
	"encoding/json"
	"slices"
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

// 备份往返走真实链路：DBExportAll → JSON（前端下载 / 上传的就是它）→ ImportAndInitCache。
// EndpointFamilies 的语义一个字都不许变宽：空 / 不限仍是「不限」，三项白名单仍是三项
// （变成不限等于「只许聊天」的 Key 悄悄拿到按次计费的视频），脏值仍是「全拒」。
func TestBackupRoundTripKeepsAPIKeyEndpointFamilies(t *testing.T) {
	ctx := setupSettingTest(t)
	seedDefaultAdmin(t, ctx)
	if err := userRefreshCache(ctx); err != nil {
		t.Fatalf("refresh users: %v", err)
	}
	if err := apiKeyRefreshCache(ctx); err != nil {
		t.Fatalf("refresh keys: %v", err)
	}
	user, err := UserDefaultAdmin(ctx)
	if err != nil {
		t.Fatalf("default admin: %v", err)
	}
	three := []model.APIKeyEndpointFamily{
		model.APIKeyEndpointFamilyOpenAICompatible,
		model.APIKeyEndpointFamilyAnthropic,
		model.APIKeyEndpointFamilyGemini,
	}
	newKey := func(name string, families []model.APIKeyEndpointFamily) model.APIKey {
		key := model.APIKey{UserID: user.ID, Name: name, APIKey: "sk-moxia-backup-" + name, Enabled: true, EndpointFamilies: families}
		if err := APIKeyCreate(&key, ctx); err != nil {
			t.Fatalf("create key %q: %v", name, err)
		}
		return key
	}
	keys := map[string]model.APIKey{
		"nil":   newKey("nil", nil),
		"empty": newKey("empty", []model.APIKeyEndpointFamily{}),
		"three": newKey("three", three),
		"four":  newKey("four", model.AllAPIKeyEndpointFamilies()),
		"junk":  newKey("junk", []model.APIKeyEndpointFamily{model.APIKeyEndpointFamilyOpenAICompatible}),
	}
	// 脏值只能在库里造：APIKeyCreate 会先把未知值拒掉。
	if err := db.GetDB().Exec("UPDATE api_keys SET endpoint_families = ? WHERE id = ?",
		`["openai-compatible","telegram"]`, keys["junk"].ID).Error; err != nil {
		t.Fatalf("seed junk families: %v", err)
	}
	if err := apiKeyRefreshCache(ctx); err != nil {
		t.Fatalf("refresh keys: %v", err)
	}

	dump, err := DBExportAll(ctx, false, false)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if len(dump.APIKeys) != len(keys) {
		t.Fatalf("exported api keys = %d, want %d", len(dump.APIKeys), len(keys))
	}
	raw, err := json.Marshal(dump)
	if err != nil {
		t.Fatalf("marshal dump: %v", err)
	}
	// 空 / 不限这一态在线上格式里逐把 Key 整段消失（omitempty），三项 / 四项 / 脏值必须在。
	var wire struct {
		APIKeys []map[string]json.RawMessage `json:"api_keys"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatalf("decode wire dump: %v", err)
	}
	wireHasFamilies := map[string]bool{}
	for _, row := range wire.APIKeys {
		var name string
		if err := json.Unmarshal(row["name"], &name); err != nil {
			t.Fatalf("decode wire api key name: %v", err)
		}
		_, wireHasFamilies[name] = row["endpoint_families"]
	}
	var decoded model.DBDump
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal dump: %v", err)
	}

	// 先删再导：导入对 api_keys 是 DoNothing，只有真的没了才走插入路径。
	if err := db.GetDB().Exec("DELETE FROM api_keys").Error; err != nil {
		t.Fatalf("wipe api keys: %v", err)
	}
	res, err := ImportAndInitCache(ctx, &decoded)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if got := res.RowsAffected["api_keys"]; got != int64(len(keys)) {
		t.Fatalf("imported api keys = %d, want %d", got, len(keys))
	}

	want := map[string]struct {
		stored []model.APIKeyEndpointFamily
		chat   bool
		video  bool
		onWire bool
	}{
		"nil":   {nil, true, true, false},
		"empty": {nil, true, true, false},
		"three": {three, true, false, true},
		"four":  {model.AllAPIKeyEndpointFamilies(), true, true, true},
		"junk":  {[]model.APIKeyEndpointFamily{model.APIKeyEndpointFamilyOpenAICompatible, "telegram"}, false, false, true},
	}
	for name, key := range keys {
		expect := want[name]
		var row model.APIKey
		if err := db.GetDB().WithContext(ctx).First(&row, key.ID).Error; err != nil {
			t.Fatalf("%s: read imported row: %v", name, err)
		}
		cached, err := APIKeyGet(key.ID, ctx)
		if err != nil {
			t.Fatalf("%s: read imported cache: %v", name, err)
		}
		if cached.APIKey != key.APIKey {
			t.Fatalf("%s: import lost the key secret: %q", name, cached.APIKey)
		}
		if wireHasFamilies[name] != expect.onWire {
			t.Fatalf("%s: endpoint_families on the wire = %v, want %v (omitempty hides the unrestricted state)", name, wireHasFamilies[name], expect.onWire)
		}
		if !slices.Equal(row.EndpointFamilies, expect.stored) || !slices.Equal(cached.EndpointFamilies, expect.stored) {
			t.Fatalf("%s: families after import db=%#v cache=%#v, want %#v", name, row.EndpointFamilies, cached.EndpointFamilies, expect.stored)
		}
		if got := cached.AllowsEndpointFamily(model.APIKeyEndpointFamilyOpenAICompatible); got != expect.chat {
			t.Fatalf("%s: chat after import = %v, want %v", name, got, expect.chat)
		}
		if got := cached.AllowsEndpointFamily(model.APIKeyEndpointFamilyVideo); got != expect.video {
			t.Fatalf("%s: video after import = %v, want %v (round-trip must not widen)", name, got, expect.video)
		}
	}
}

// 导入对 api_keys 是 DoNothing（见 op/backup.go 的 createDoNothing）：库里已经存在的 Key
// 不许被备份里更宽的白名单覆盖 —— 「导进来一份旧备份」不该把本地收窄的 Key 放开。
func TestImportDoesNotWidenExistingAPIKeyEndpointFamilies(t *testing.T) {
	ctx := setupSettingTest(t)
	seedDefaultAdmin(t, ctx)
	if err := userRefreshCache(ctx); err != nil {
		t.Fatalf("refresh users: %v", err)
	}
	if err := apiKeyRefreshCache(ctx); err != nil {
		t.Fatalf("refresh keys: %v", err)
	}
	user, err := UserDefaultAdmin(ctx)
	if err != nil {
		t.Fatalf("default admin: %v", err)
	}
	key := model.APIKey{UserID: user.ID, Name: "local narrow", APIKey: "sk-moxia-import-local", Enabled: true,
		EndpointFamilies: []model.APIKeyEndpointFamily{model.APIKeyEndpointFamilyOpenAICompatible}}
	if err := APIKeyCreate(&key, ctx); err != nil {
		t.Fatalf("create key: %v", err)
	}
	dump, err := DBExportAll(ctx, false, false)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if len(dump.APIKeys) != 1 {
		t.Fatalf("exported api keys = %d, want 1", len(dump.APIKeys))
	}
	dump.APIKeys[0].EndpointFamilies = nil // 备份里这把 Key 是「不限」
	if _, err := ImportAndInitCache(ctx, dump); err != nil {
		t.Fatalf("import: %v", err)
	}
	cached, err := APIKeyGet(key.ID, ctx)
	if err != nil {
		t.Fatalf("read cached key: %v", err)
	}
	if len(cached.EndpointFamilies) != 1 || cached.EndpointFamilies[0] != model.APIKeyEndpointFamilyOpenAICompatible {
		t.Fatalf("import widened an existing key: %#v", cached.EndpointFamilies)
	}
	if cached.AllowsEndpointFamily(model.APIKeyEndpointFamilyVideo) {
		t.Fatal("import let an existing chat-only key reach video")
	}
	var row model.APIKey
	if err := db.GetDB().WithContext(ctx).First(&row, key.ID).Error; err != nil {
		t.Fatalf("read stored row: %v", err)
	}
	if len(row.EndpointFamilies) != 1 || row.EndpointFamilies[0] != model.APIKeyEndpointFamilyOpenAICompatible {
		t.Fatalf("import widened the stored row: %#v", row.EndpointFamilies)
	}
}

// 备份 v3 往返：VIP/SVIP 的默认倍率、模型倍率（含停用位）与用户 / Key 绑定都要被导入
// 还原；导入同时是增量的 —— 本地独有方案、本地改过的行一律留着，不是整表替换。
func TestBackupV3RoundTripKeepsAccessPlanBillingAndBindings(t *testing.T) {
	ctx := setupSettingTest(t)
	seedDefaultAdmin(t, ctx)
	if err := userRefreshCache(ctx); err != nil {
		t.Fatalf("refresh users: %v", err)
	}
	if err := apiKeyRefreshCache(ctx); err != nil {
		t.Fatalf("refresh keys: %v", err)
	}
	admin, err := UserDefaultAdmin(ctx)
	if err != nil {
		t.Fatalf("default admin: %v", err)
	}
	plansBySlug := func() map[string]model.AccessPlan {
		listed, listErr := AccessPlanList(ctx)
		if listErr != nil {
			t.Fatalf("list plans: %v", listErr)
		}
		out := make(map[string]model.AccessPlan, len(listed))
		for _, plan := range listed {
			out[plan.Slug] = plan
		}
		return out
	}
	seeded := plansBySlug()
	vip, svip := seeded["vip"], seeded["svip"]
	if _, err := AccessPlanUpdateBillingRules(vip.ID, 1.5, []model.AccessBillingModelRule{
		{ModelName: "gpt-backup", Multiplier: 2, Enabled: true},
		{ModelName: "claude-backup", Multiplier: 0.5, Enabled: false},
	}, ctx); err != nil {
		t.Fatalf("vip billing: %v", err)
	}
	if _, err := AccessPlanUpdateBillingRules(svip.ID, 3, []model.AccessBillingModelRule{
		{ModelName: "gpt-backup", Multiplier: 4, Enabled: true},
	}, ctx); err != nil {
		t.Fatalf("svip billing: %v", err)
	}
	if err := UserAccessPlanSet(admin.ID, []int{vip.ID, svip.ID}, vip.ID, ctx); err != nil {
		t.Fatalf("user plans: %v", err)
	}
	key := model.APIKey{UserID: admin.ID, Name: "plan-backup", APIKey: "sk-moxia-plan-backup", Enabled: true}
	if err := APIKeyCreate(&key, ctx); err != nil {
		t.Fatalf("create key: %v", err)
	}

	dump, err := DBExportAll(ctx, false, false)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if dump.Version != dbDumpVersion {
		t.Fatalf("dump version = %d, want %d", dump.Version, dbDumpVersion)
	}
	raw, err := json.Marshal(dump)
	if err != nil {
		t.Fatalf("marshal dump: %v", err)
	}
	var decoded model.DBDump
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode dump: %v", err)
	}
	// 本地改动 + 本地独有方案：增量 upsert 必须把它们留着。
	if _, err := AccessPlanUpdateBillingRules(vip.ID, 9, nil, ctx); err != nil {
		t.Fatalf("damage vip billing: %v", err)
	}
	if err := AccessPlanCreate(&model.AccessPlan{Slug: "local-only", DisplayName: "local only", Enabled: true}, ctx); err != nil {
		t.Fatalf("create local plan: %v", err)
	}
	if _, err := ImportAndInitCache(ctx, &decoded); err != nil {
		t.Fatalf("import: %v", err)
	}

	after := plansBySlug()
	if _, ok := after["local-only"]; !ok {
		t.Fatal("incremental import dropped a local-only plan")
	}
	modelRule := func(plan model.AccessPlan, name string) model.AccessBillingModelRule {
		for _, rule := range plan.BillingRules {
			if rule.ModelName == name {
				return rule
			}
		}
		return model.AccessBillingModelRule{}
	}
	if got := after["vip"]; got.DefaultMultiplier != 1.5 || len(got.BillingRules) != 2 {
		t.Fatalf("vip billing after import: default=%v rules=%+v", got.DefaultMultiplier, got.BillingRules)
	}
	if rule := modelRule(after["vip"], "gpt-backup"); rule.Multiplier != 2 || !rule.Enabled {
		t.Fatalf("vip gpt-backup rule after import: %+v", rule)
	}
	if rule := modelRule(after["vip"], "claude-backup"); rule.Multiplier != 0.5 || rule.Enabled {
		t.Fatalf("vip claude-backup rule after import: %+v", rule)
	}
	if got := after["svip"]; got.DefaultMultiplier != 3 || len(got.BillingRules) != 1 || got.BillingRules[0].Multiplier != 4 {
		t.Fatalf("svip billing after import: default=%v rules=%+v", got.DefaultMultiplier, got.BillingRules)
	}
	if master, ok := userMasterPlanID(admin.ID); !ok || master != vip.ID {
		t.Fatalf("user master plan after import = %d (ok=%v), want %d", master, ok, vip.ID)
	}
	if got := userDefaultAccessPlanID(t, admin.ID); got != int64(vip.ID) {
		t.Fatalf("users.default_access_plan_id after import = %d, want %d", got, vip.ID)
	}
	cached, err := APIKeyGet(key.ID, ctx)
	if err != nil {
		t.Fatalf("read imported key: %v", err)
	}
	if cached.DefaultAccessPlanID != vip.ID {
		t.Fatalf("key default plan after import = %d, want %d", cached.DefaultAccessPlanID, vip.ID)
	}

	// v2 备份（哪怕手写时意外带上新键）方案段一行都不能动，默认种子照旧在。
	v2 := &model.DBDump{Version: 2, AccessPlans: []model.AccessPlan{{ID: 4242, Slug: "must-not-import"}}}
	if _, err := ImportAndInitCache(ctx, v2); err != nil {
		t.Fatalf("v2 import: %v", err)
	}
	afterV2 := plansBySlug()
	if got, ok := afterV2["svip"]; !ok || got.ID != svip.ID || len(afterV2) != len(after) {
		t.Fatalf("v2 import disturbed the plans: %d -> %d", len(after), len(afterV2))
	}
	if _, ok := afterV2["must-not-import"]; ok {
		t.Fatal("a v2 dump must not import the access-plan section")
	}
}
