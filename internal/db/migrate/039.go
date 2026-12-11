package migrate

import (
	"fmt"

	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

func init() {
	RegisterAfterAutoMigration(Migration{
		Version: 39,
		Up:      migrateRedactEvents,
	})
}

// migrateRedactEvents 兜底建出凭据脱敏实证遥测表 redact_events 与两条索引。
//
// 这张表同时登记在 db.autoMigrateModels 名单里，每次启动都会由 AutoMigrate 对齐结构；
// 039 只兜底「迁移只跑过一半 / 建库时绕过了名单」这两种库：表不在就建表，索引不在就补索引。
// 全程只做存在性检查，幂等：表与索引都在时什么都不改。
//
// 这张表不进备份（op.DBExportAll 逐表显式导出，见 op/redact_audit.go 顶部注释）。
func migrateRedactEvents(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	m := db.Migrator()
	entity := &model.RedactEvent{}
	if !m.HasTable(entity) {
		if err := m.CreateTable(entity); err != nil {
			return fmt.Errorf("create redact_events: %w", err)
		}
	}
	for _, name := range []string{"idx_redact_events_created_at", "idx_redact_events_channel_id"} {
		if m.HasIndex(entity, name) {
			continue
		}
		if err := m.CreateIndex(entity, name); err != nil {
			return fmt.Errorf("create index %s: %w", name, err)
		}
	}
	return nil
}
