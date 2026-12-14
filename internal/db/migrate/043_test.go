package migrate

import (
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
)

type legacyAudit043 struct {
	ID        uint      `gorm:"primaryKey"`
	CreatedAt time.Time `gorm:"index"`
	APIKeyID  int       `gorm:"index"`
	Verdict   string    `gorm:"index"`
}

func (legacyAudit043) TableName() string { return "request_audit_records" }

type legacyChannel043 struct {
	ID                    int    `gorm:"primaryKey"`
	Name                  string `gorm:"unique;not null"`
	Enabled               bool   `gorm:"default:true"`
	DisableCircuitBreaker bool   `gorm:"default:false"`
}

func (legacyChannel043) TableName() string { return "channels" }

func Test043AddsColumnsIdempotentlyAndPreservesRows(t *testing.T) {
	db := new026DB(t)
	auditRow := &legacyAudit043{APIKeyID: 29, Verdict: "block"}
	chRow := &legacyChannel043{Name: "muse-97", Enabled: true, DisableCircuitBreaker: true}
	if err := db.AutoMigrate(auditRow, chRow); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(auditRow).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(chRow).Error; err != nil {
		t.Fatal(err)
	}

	for range 2 {
		if err := migrateAuditLinkAndChannelProtection(db); err != nil {
			t.Fatalf("migration 043 failed: %v", err)
		}
	}

	var gotAudit model.RequestAuditRecord
	if err := db.First(&gotAudit).Error; err != nil || gotAudit.APIKeyID != 29 || gotAudit.Verdict != "block" || gotAudit.RelayLogID != 0 || !db.Migrator().HasColumn(&gotAudit, "RelayLogID") {
		t.Fatalf("audit row after 043: %+v; err=%v", gotAudit, err)
	}

	var gotCh model.Channel
	if err := db.First(&gotCh).Error; err != nil || gotCh.Name != "muse-97" || !gotCh.DisableCircuitBreaker || gotCh.CircuitMode != "" || gotCh.MaxRestSeconds != 0 || !db.Migrator().HasColumn(&gotCh, "CircuitMode") || !db.Migrator().HasColumn(&gotCh, "MaxRestSeconds") {
		t.Fatalf("channel row after 043: %+v; err=%v", gotCh, err)
	}
}
