package migrate

import (
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

func init() {
	RegisterAfterAutoMigration(Migration{Version: 41, Up: migrateContextRates})
}

// AutoMigrate normally creates the column. No backfill: old prices stay flat.
func migrateContextRates(db *gorm.DB) error {
	m := db.Migrator()
	row := &model.LLMInfo{}
	if !m.HasTable(row) {
		return m.CreateTable(row)
	}
	if m.HasColumn(row, "ContextRates") {
		return nil
	}
	return m.AddColumn(row, "ContextRates")
}
