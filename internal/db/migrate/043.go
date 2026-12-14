package migrate

import (
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

func init() {
	RegisterAfterAutoMigration(Migration{Version: 43, Up: migrateAuditLinkAndChannelProtection})
}

// migrateAuditLinkAndChannelProtection 幂等新增 3 列：
//   - request_audit_records.relay_log_id（与主请求日志双向关联）
//   - channels.circuit_mode（标准 / 半关温和恢复 / 全关硬直连；空值读时按旧布尔推导）
//   - channels.max_rest_seconds（普通 5xx 最长休息上限；0 = 沿用全局）
//
// 不写方言 SQL、不回填旧行，SQLite / MySQL / PostgreSQL 均可重复执行。
func migrateAuditLinkAndChannelProtection(db *gorm.DB) error {
	m := db.Migrator()

	auditRow := &model.RequestAuditRecord{}
	if !m.HasTable(auditRow) {
		if err := m.CreateTable(auditRow); err != nil {
			return err
		}
	} else if !m.HasColumn(auditRow, "RelayLogID") {
		if err := m.AddColumn(auditRow, "RelayLogID"); err != nil {
			return err
		}
	}

	chRow := &model.Channel{}
	if !m.HasTable(chRow) {
		return m.CreateTable(chRow)
	}
	for _, field := range []string{"CircuitMode", "MaxRestSeconds"} {
		if !m.HasColumn(chRow, field) {
			if err := m.AddColumn(chRow, field); err != nil {
				return err
			}
		}
	}
	return nil
}
