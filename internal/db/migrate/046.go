package migrate

import (
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

func init() {
	RegisterAfterAutoMigration(Migration{Version: 46, Up: migrateCreativeControl})
}

// A partially completed migration is safe to run again: no row-level backfill or
// artifact rewrite, even for old rows whose generation is NULL/zero.
func migrateCreativeControl(db *gorm.DB) error {
	if err := db.AutoMigrate(&model.ModelAuditCreativeRound{}); err != nil {
		return err
	}
	m := db.Migrator()
	row := &model.ModelAuditCreative{}
	if !m.HasTable(row) {
		return m.CreateTable(row)
	}
	for _, col := range []string{"Generation", "PausedFrom", "RetryCount", "MaxRetries", "NextRetryAt", "WaitReason", "FinishReason", "ArtifactTruncated", "RawStorageTruncated", "StopRequested", "DispatchPhase", "AutoRetryInvalid", "AttemptDeadline"} {
		if !m.HasColumn(row, col) {
			if err := m.AddColumn(row, col); err != nil {
				return err
			}
		}
	}
	return nil
}
