package migrate

import (
	"errors"

	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

func init() {
	RegisterAfterAutoMigration(Migration{Version: 45, Up: migrateModelMappingAliasOnly})
}

// AutoMigrate usually adds this nullable column. Leave historical rows untouched.
func migrateModelMappingAliasOnly(db *gorm.DB) error {
	m := db.Migrator()
	row := &model.Channel{}
	if !m.HasTable(row) {
		return errors.New("migration 045: channels table missing")
	}
	if m.HasColumn(row, "ModelMappingAliasOnly") {
		return nil
	}
	return m.AddColumn(row, "ModelMappingAliasOnly")
}
