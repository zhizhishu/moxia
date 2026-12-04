package migrate

import (
	"fmt"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/utils/log"
	"gorm.io/gorm"
)

func init() {
	RegisterAfterAutoMigration(Migration{
		Version: 35,
		Up:      migrateMoxiaBrandDefaults,
	})
}

// migrateMoxiaBrandDefaults 把改名前的「产品默认值」收敛到现行写法（方案 B）。
//
// 改什么：只有出厂默认值级别的三条 ——
//   - settings: email_smtp_from_name 精确等于 Octopus、upstream_error_body_mode 的
//     octopus_standard、以及 prompt_override_system 里我们自己生成并标记的提示词块；
//   - 提示词正文（prompt_rules.text / channels / access_plans / access_route_rules 的
//     system_prompt_override）里**同样的**生成块。
//
// 列名全部 VERIFY 自 model 定义：全局提示词是 settings 的 prompt_override_system
// （不是 global_prompt_override），规则正文是 prompt_rules.text（不是 content），
// 方案/路由/渠道上的列都是 system_prompt_override（不是 prompt_override）。
//
// 不改什么：管理员自己填的名字（"Octopus Support" 之类）、其它任何设置项、审计/日志
// 正文、用户数据、redteam 规格与 hash。谓词是精确匹配 + 成对分隔符，不做全局 REPLACE。
//
// 幂等与防重跑：与 031 同规矩——不依赖外层 runMigrationsWithRecord 的「Up 结束才记账」，
// 自己在**同一事务**里先确保记录表、再查 version 35 是否 success；已有 success 直接
// return。改动与记录同事务提交，所以中途失败整段回滚（settings 不会被改一半），
// 修好原因后重跑一遍即可。
func migrateMoxiaBrandDefaults(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	return db.Transaction(func(tx *gorm.DB) error {
		if err := ensureMigrationRecordTable(tx); err != nil {
			return fmt.Errorf("ensure migration record table: %w", err)
		}
		var rec MigrationRecord
		if err := tx.Where("version = ?", 35).Limit(1).Find(&rec).Error; err != nil {
			return fmt.Errorf("read migration record 035: %w", err)
		}
		if rec.Version == 35 && rec.Status == MigrationRecordStatusSuccess {
			return nil
		}

		changed := 0
		n, err := normalizeMoxiaBrandSettings(tx)
		if err != nil {
			return err
		}
		changed += n
		n, err = normalizeMoxiaBrandPromptRules(tx)
		if err != nil {
			return err
		}
		changed += n
		n, err = normalizeMoxiaBrandChannels(tx)
		if err != nil {
			return err
		}
		changed += n
		n, err = normalizeMoxiaBrandAccessPlans(tx)
		if err != nil {
			return err
		}
		changed += n
		n, err = normalizeMoxiaBrandAccessRouteRules(tx)
		if err != nil {
			return err
		}
		changed += n

		if err := upsertMigrationRecord(tx, 35, MigrationRecordStatusSuccess); err != nil {
			return fmt.Errorf("record migration 035 success: %w", err)
		}
		if changed > 0 {
			log.Infof("migration 035: normalized Moxia brand defaults in %d row(s)", changed)
		}
		return nil
	})
}

// normalizeMoxiaBrandSettings 逐行跑 model.NormalizeBrandSettingValueOnImport（一次性边界，
// 保存/导入/启动修复用的是同一份），值没变就不写库。
func normalizeMoxiaBrandSettings(tx *gorm.DB) (int, error) {
	if !tx.Migrator().HasTable(&model.Setting{}) {
		return 0, nil
	}
	rows := make([]model.Setting, 0)
	if err := tx.Order("key ASC").Find(&rows).Error; err != nil {
		return 0, fmt.Errorf("read settings: %w", err)
	}
	changed := 0
	for i := range rows {
		row := &rows[i]
		next := model.NormalizeBrandSettingValueOnImport(row.Key, row.Value)
		if next == row.Value {
			continue
		}
		if err := tx.Model(&model.Setting{Key: row.Key}).Update("Value", next).Error; err != nil {
			return changed, fmt.Errorf("normalize setting %s: %w", row.Key, err)
		}
		changed++
	}
	return changed, nil
}

// normalizeMoxiaBrandPromptRules 只动规则正文里的成对品牌块。
// 提示词是用户内容：没有完整分隔符的行一个字都不改（见 model.RewriteBrandPromptMarker）。
func normalizeMoxiaBrandPromptRules(tx *gorm.DB) (int, error) {
	if !tx.Migrator().HasTable(&model.PromptRule{}) {
		return 0, nil
	}
	rows := make([]model.PromptRule, 0)
	if err := tx.Select("id", "text").Order("id ASC").Find(&rows).Error; err != nil {
		return 0, fmt.Errorf("read prompt_rules: %w", err)
	}
	changed := 0
	for i := range rows {
		row := &rows[i]
		next := model.RewriteBrandPromptMarker(row.Text)
		if next == row.Text {
			continue
		}
		if err := tx.Model(&model.PromptRule{ID: row.ID}).Update("Text", next).Error; err != nil {
			return changed, fmt.Errorf("normalize prompt rule %d: %w", row.ID, err)
		}
		changed++
	}
	return changed, nil
}

// normalizeMoxiaBrandChannels 同 normalizeMoxiaBrandPromptRules，列名 VERIFY 过是
// channels.system_prompt_override（不是 prompt_override）。
func normalizeMoxiaBrandChannels(tx *gorm.DB) (int, error) {
	if !tx.Migrator().HasTable(&model.Channel{}) {
		return 0, nil
	}
	rows := make([]model.Channel, 0)
	if err := tx.Select("id", "system_prompt_override").Order("id ASC").Find(&rows).Error; err != nil {
		return 0, fmt.Errorf("read channels: %w", err)
	}
	changed := 0
	for i := range rows {
		row := &rows[i]
		next := model.RewriteBrandPromptMarker(row.SystemPromptOverride)
		if next == row.SystemPromptOverride {
			continue
		}
		if err := tx.Model(&model.Channel{ID: row.ID}).Update("SystemPromptOverride", next).Error; err != nil {
			return changed, fmt.Errorf("normalize channel %d prompt: %w", row.ID, err)
		}
		changed++
	}
	return changed, nil
}

// normalizeMoxiaBrandAccessPlans 同 normalizeMoxiaBrandChannels，列名 VERIFY 过是
// access_plans.system_prompt_override。
func normalizeMoxiaBrandAccessPlans(tx *gorm.DB) (int, error) {
	if !tx.Migrator().HasTable(&model.AccessPlan{}) {
		return 0, nil
	}
	rows := make([]model.AccessPlan, 0)
	if err := tx.Select("id", "system_prompt_override").Order("id ASC").Find(&rows).Error; err != nil {
		return 0, fmt.Errorf("read access_plans: %w", err)
	}
	changed := 0
	for i := range rows {
		row := &rows[i]
		next := model.RewriteBrandPromptMarker(row.SystemPromptOverride)
		if next == row.SystemPromptOverride {
			continue
		}
		if err := tx.Model(&model.AccessPlan{ID: row.ID}).Update("SystemPromptOverride", next).Error; err != nil {
			return changed, fmt.Errorf("normalize access plan %d prompt: %w", row.ID, err)
		}
		changed++
	}
	return changed, nil
}

// normalizeMoxiaBrandAccessRouteRules 同 normalizeMoxiaBrandChannels，列名 VERIFY 过是
// access_route_rules.system_prompt_override。
func normalizeMoxiaBrandAccessRouteRules(tx *gorm.DB) (int, error) {
	if !tx.Migrator().HasTable(&model.AccessRouteRule{}) {
		return 0, nil
	}
	rows := make([]model.AccessRouteRule, 0)
	if err := tx.Select("id", "system_prompt_override").Order("id ASC").Find(&rows).Error; err != nil {
		return 0, fmt.Errorf("read access_route_rules: %w", err)
	}
	changed := 0
	for i := range rows {
		row := &rows[i]
		next := model.RewriteBrandPromptMarker(row.SystemPromptOverride)
		if next == row.SystemPromptOverride {
			continue
		}
		if err := tx.Model(&model.AccessRouteRule{ID: row.ID}).Update("SystemPromptOverride", next).Error; err != nil {
			return changed, fmt.Errorf("normalize access route rule %d prompt: %w", row.ID, err)
		}
		changed++
	}
	return changed, nil
}
