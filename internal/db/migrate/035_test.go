package migrate

import (
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// legacyBrandBlock / moxiaBrandBlock 是前端「品牌模板一键套用」写入的那一段的两代
// 边界。迁移只换**边界字符串**，段内正文（含正文里出现的 Octopus 字样）逐字节保留。
func legacyBrandBlock(body string) string {
	return model.LegacyMoxiaPromptBlockBegin + "\n" + body + "\n" + model.LegacyMoxiaPromptBlockEnd
}

func moxiaBrandBlock(body string) string {
	return model.MoxiaPromptBlockBegin + "\n" + body + "\n" + model.MoxiaPromptBlockEnd
}

func migrate035AutoMigrate(t *testing.T) *gorm.DB {
	t.Helper()
	db := new026DB(t)
	if err := db.AutoMigrate(
		&model.Setting{},
		&model.PromptRule{},
		&model.Channel{},
		&model.AccessPlan{},
		&model.AccessRouteRule{},
	); err != nil {
		t.Fatalf("auto migrate: %v", err)
	}
	return db
}

// 035 只收敛出厂默认值级别的写法：精确等于旧的 FromName、旧的错误体模式，以及我们
// 自己标记过的提示词块。管理员自己填的名字、块外正文、其它设置项都不许动。
func TestMigration035NormalizesOnlyProductDefaults(t *testing.T) {
	db := migrate035AutoMigrate(t)

	settings := []model.Setting{
		{Key: model.SettingKeyEmailSMTPFromName, Value: "Octopus"},
		{Key: model.SettingKeyUpstreamErrorBodyMode, Value: "octopus_standard"},
		{Key: model.SettingKeyPromptOverrideSystem, Value: legacyBrandBlock("你是 Octopus 助手，对外名称沿用 Octopus 品牌。") + "\n\nkeep Octopus outside"},
		{Key: model.SettingKeyUpstreamErrorCustom, Value: "Octopus is busy"}, // 自定义文案：不是默认值
		{Key: model.SettingKeyStatsTimezone, Value: "Octopus/Zone"},          // 其它设置项：不碰
	}
	if err := db.Create(&settings).Error; err != nil {
		t.Fatalf("seed settings: %v", err)
	}

	rules := []model.PromptRule{
		{Name: "r1", Text: legacyBrandBlock("I am Octopus."), Position: model.PromptRulePositionAfter},
		{Name: "r2", Text: "plain Octopus text without markers", Position: model.PromptRulePositionAfter},
	}
	if err := db.Create(&rules).Error; err != nil {
		t.Fatalf("seed prompt rules: %v", err)
	}

	channels := []model.Channel{
		{Name: "c1", SystemPromptOverride: legacyBrandBlock("Octopus routes.")},
		{Name: "c2", SystemPromptOverride: "Octopus without markers"},
	}
	if err := db.Create(&channels).Error; err != nil {
		t.Fatalf("seed channels: %v", err)
	}

	plan := model.AccessPlan{Slug: "p1", DisplayName: "p1", SystemPromptOverride: legacyBrandBlock("Octopus plans.")}
	if err := db.Create(&plan).Error; err != nil {
		t.Fatalf("seed access plan: %v", err)
	}

	routeRule := model.AccessRouteRule{RouteProfileID: 1, RequestModel: "m1", SystemPromptOverride: legacyBrandBlock("Octopus routes a model.")}
	if err := db.Create(&routeRule).Error; err != nil {
		t.Fatalf("seed access route rule: %v", err)
	}

	if err := migrateMoxiaBrandDefaults(db); err != nil {
		t.Fatalf("migration 035: %v", err)
	}

	readSetting := func(key model.SettingKey) string {
		t.Helper()
		var row model.Setting
		if err := db.Where(model.SettingKeyIs(key)).Limit(1).Find(&row).Error; err != nil {
			t.Fatalf("read %s: %v", key, err)
		}
		return row.Value
	}
	if got := readSetting(model.SettingKeyEmailSMTPFromName); got != "Moxia" {
		t.Fatalf("email_smtp_from_name = %q, want Moxia", got)
	}
	if got := readSetting(model.SettingKeyUpstreamErrorBodyMode); got != "moxia_standard" {
		t.Fatalf("upstream_error_body_mode = %q, want moxia_standard", got)
	}
	if got := readSetting(model.SettingKeyUpstreamErrorCustom); got != "Octopus is busy" {
		t.Fatalf("custom error message was rewritten: %q", got)
	}
	if got := readSetting(model.SettingKeyStatsTimezone); got != "Octopus/Zone" {
		t.Fatalf("unrelated setting was rewritten: %q", got)
	}
	if got, want := readSetting(model.SettingKeyPromptOverrideSystem), moxiaBrandBlock("你是 Octopus 助手，对外名称沿用 Octopus 品牌。")+"\n\nkeep Octopus outside"; got != want {
		t.Fatalf("global prompt = %q, want %q", got, want)
	}

	var storedRules []model.PromptRule
	if err := db.Order("id ASC").Find(&storedRules).Error; err != nil {
		t.Fatalf("read prompt rules: %v", err)
	}
	if len(storedRules) != 2 {
		t.Fatalf("prompt rules count changed: %d", len(storedRules))
	}
	if storedRules[0].Text != moxiaBrandBlock("I am Octopus.") {
		t.Fatalf("prompt rule text not normalized: %q", storedRules[0].Text)
	}
	if storedRules[1].Text != "plain Octopus text without markers" {
		t.Fatalf("prompt rule without markers was rewritten: %q", storedRules[1].Text)
	}
	// 只改正文，不改位置这类语义字段。
	if storedRules[0].Position != model.PromptRulePositionAfter || storedRules[1].Position != model.PromptRulePositionAfter {
		t.Fatalf("migration 035 changed prompt rule positions: %+v", storedRules)
	}

	var storedChannels []model.Channel
	if err := db.Order("id ASC").Find(&storedChannels).Error; err != nil {
		t.Fatalf("read channels: %v", err)
	}
	if len(storedChannels) != 2 {
		t.Fatalf("channel count changed: %d", len(storedChannels))
	}
	if storedChannels[0].SystemPromptOverride != moxiaBrandBlock("Octopus routes.") {
		t.Fatalf("channel prompt not normalized: %q", storedChannels[0].SystemPromptOverride)
	}
	if storedChannels[1].SystemPromptOverride != "Octopus without markers" {
		t.Fatalf("channel prompt without markers was rewritten: %q", storedChannels[1].SystemPromptOverride)
	}

	var storedPlans []model.AccessPlan
	if err := db.Order("id ASC").Find(&storedPlans).Error; err != nil {
		t.Fatalf("read access plans: %v", err)
	}
	if len(storedPlans) != 1 || storedPlans[0].SystemPromptOverride != moxiaBrandBlock("Octopus plans.") {
		t.Fatalf("access plan prompt not normalized: %+v", storedPlans)
	}

	var storedRouteRules []model.AccessRouteRule
	if err := db.Order("id ASC").Find(&storedRouteRules).Error; err != nil {
		t.Fatalf("read access route rules: %v", err)
	}
	if len(storedRouteRules) != 1 || storedRouteRules[0].SystemPromptOverride != moxiaBrandBlock("Octopus routes a model.") {
		t.Fatalf("access route rule prompt not normalized: %+v", storedRouteRules)
	}
}

// 失败必须整段回滚（settings 不许被改一半），修好原因后同一条 Up 重跑要能完成；
// 已经有 success 记录时重跑是空操作。
func TestMigration035RollsBackThenRetriesAndIsIdempotent(t *testing.T) {
	db := new026DB(t)
	if err := db.AutoMigrate(&model.Setting{}, &MigrationRecord{}); err != nil {
		t.Fatalf("auto migrate settings: %v", err)
	}
	// prompt_rules 表存在但缺列：Find 会失败，而它排在 settings 之后——
	// 正好用来证明前面已经写下去的改动会被事务回滚。
	if err := db.Exec(`CREATE TABLE prompt_rules (id integer PRIMARY KEY)`).Error; err != nil {
		t.Fatalf("create broken prompt_rules: %v", err)
	}
	settings := []model.Setting{
		{Key: model.SettingKeyEmailSMTPFromName, Value: "Octopus"},
		{Key: model.SettingKeyUpstreamErrorBodyMode, Value: "octopus_standard"},
	}
	if err := db.Create(&settings).Error; err != nil {
		t.Fatalf("seed settings: %v", err)
	}

	if err := migrateMoxiaBrandDefaults(db); err == nil {
		t.Fatal("expected migration 035 to fail while prompt_rules is missing columns")
	}
	var afterFailure model.Setting
	if err := db.Where(model.SettingKeyIs(model.SettingKeyEmailSMTPFromName)).Limit(1).Find(&afterFailure).Error; err != nil {
		t.Fatalf("read after failure: %v", err)
	}
	if afterFailure.Value != "Octopus" {
		t.Fatalf("failed migration did not roll back: FromName = %q", afterFailure.Value)
	}
	var rec MigrationRecord
	if err := db.Where("version = ?", 35).Limit(1).Find(&rec).Error; err != nil {
		t.Fatalf("read migration record: %v", err)
	}
	if rec.Version == 35 && rec.Status == MigrationRecordStatusSuccess {
		t.Fatal("failed migration must not be recorded as success")
	}

	// 修好原因后重跑：这条 Up 自己完成剩下的全部工作。
	if err := db.AutoMigrate(&model.PromptRule{}); err != nil {
		t.Fatalf("repair prompt_rules: %v", err)
	}
	if err := migrateMoxiaBrandDefaults(db); err != nil {
		t.Fatalf("retry migration 035: %v", err)
	}
	readSetting := func(key model.SettingKey) string {
		t.Helper()
		var row model.Setting
		if err := db.Where(model.SettingKeyIs(key)).Limit(1).Find(&row).Error; err != nil {
			t.Fatalf("read %s: %v", key, err)
		}
		return row.Value
	}
	if got := readSetting(model.SettingKeyEmailSMTPFromName); got != "Moxia" {
		t.Fatalf("email_smtp_from_name = %q, want Moxia", got)
	}
	if got := readSetting(model.SettingKeyUpstreamErrorBodyMode); got != "moxia_standard" {
		t.Fatalf("upstream_error_body_mode = %q, want moxia_standard", got)
	}
	if err := db.Where("version = ?", 35).Limit(1).Find(&rec).Error; err != nil {
		t.Fatalf("read migration record: %v", err)
	}
	if rec.Version != 35 || rec.Status != MigrationRecordStatusSuccess {
		t.Fatalf("migration 035 not recorded as success: %+v", rec)
	}

	// 幂等：再跑一次什么都不改。
	if err := migrateMoxiaBrandDefaults(db); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if got := readSetting(model.SettingKeyEmailSMTPFromName); got != "Moxia" {
		t.Fatalf("second run changed email_smtp_from_name: %q", got)
	}

	// 记录被手工清掉后重跑：已收敛的值原样保留，不会二次改写。
	if err := db.Exec("DELETE FROM migration_records WHERE version = ?", 35).Error; err != nil {
		t.Fatalf("drop migration record: %v", err)
	}
	if err := migrateMoxiaBrandDefaults(db); err != nil {
		t.Fatalf("rerun without record: %v", err)
	}
	if got := readSetting(model.SettingKeyUpstreamErrorBodyMode); got != "moxia_standard" {
		t.Fatalf("rerun without record changed upstream_error_body_mode: %q", got)
	}
	if got := readSetting(model.SettingKeyEmailSMTPFromName); got != "Moxia" {
		t.Fatalf("rerun without record changed email_smtp_from_name: %q", got)
	}
}

// 表不存在时（全新库/裁剪库）跳过而不是报错：035 不替 AutoMigrate 建表。
func TestMigration035ToleratesMissingTables(t *testing.T) {
	db := new026DB(t)
	for range 2 {
		if err := migrateMoxiaBrandDefaults(db); err != nil {
			t.Fatalf("migration 035 on a database without the tables: %v", err)
		}
	}
}
