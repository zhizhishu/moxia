package migrate

import (
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func init() {
	RegisterAfterAutoMigration(Migration{
		Version: 42,
		Up:      removeMCPToolSwitches,
	})
}

func removeMCPToolSwitches(db *gorm.DB) error {
	// Quote the reserved column name with the active dialect.
	return db.Where(clause.IN{
		Column: clause.Column{Name: "key"},
		Values: []any{"mcp_tool_generate_enabled", "mcp_tool_edit_enabled"},
	}).Delete(&model.Setting{}).Error
}
