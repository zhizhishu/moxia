package migrate

import (
	"fmt"

	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

func init() {
	RegisterAfterAutoMigration(Migration{
		Version: 38,
		Up:      migrateStatsUsageRollups,
	})
}

// migrateStatsUsageRollups 兜底建出“删日志前折叠用量”的 stats_usage_rollups 表与两条索引。
//
// 这张表同时登记在 db.autoMigrateModels 名单里，每次启动都会由 AutoMigrate 对齐结构；
// 038 只兜底「迁移只跑过一半 / 建库时绕过了名单」这两种库：表不在就建表，索引不在就补索引。
// 全程只做存在性检查，幂等：表与索引都在时什么都不改。
func migrateStatsUsageRollups(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	m := db.Migrator()
	entity := &model.StatsUsageRollup{}
	if !m.HasTable(entity) {
		if err := m.CreateTable(entity); err != nil {
			return fmt.Errorf("create stats_usage_rollups: %w", err)
		}
	}
	for _, name := range []string{"idx_stats_usage_rollups_key", "idx_stats_usage_rollups_user_hour"} {
		if m.HasIndex(entity, name) {
			continue
		}
		if err := m.CreateIndex(entity, name); err != nil {
			return fmt.Errorf("create index %s: %w", name, err)
		}
	}
	return nil
}
