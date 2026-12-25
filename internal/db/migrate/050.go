package migrate

import (
	"fmt"

	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

func init() {
	RegisterAfterAutoMigration(Migration{Version: 50, Up: migrateChannelRevisionAndCredentialGeneration})
}

// migrateChannelRevisionAndCredentialGeneration adds the optimistic channel revision
// and credential-generation columns on all supported dialects. It is idempotent and
// deliberately leaves legacy rows at 0 (unknown): new channels start at 1, while old
// owners with unknown generation remain distinguishable from an explicit generation.
func migrateChannelRevisionAndCredentialGeneration(db *gorm.DB) error {
	m := db.Migrator()
	tables := []struct {
		row     any
		columns []string
	}{
		{&model.Channel{}, []string{"ConfigRevision", "CredentialGeneration"}},
		{&model.ChannelKey{}, []string{"CredentialGeneration"}},
		{&model.ResponseSession{}, []string{"CredentialGeneration"}},
	}
	for _, table := range tables {
		if !m.HasTable(table.row) {
			// A channel-only/partial database may not have every optional table yet;
			// create it through the model so the columns exist, matching AutoMigrate.
			if err := m.CreateTable(table.row); err != nil {
				return fmt.Errorf("migration 050 create table: %w", err)
			}
		}
		for _, column := range table.columns {
			if m.HasColumn(table.row, column) {
				continue
			}
			if err := m.AddColumn(table.row, column); err != nil {
				return fmt.Errorf("migration 050 add column %s: %w", column, err)
			}
		}
	}
	return nil
}
