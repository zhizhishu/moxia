package migrate

import (
	"path/filepath"
	"testing"

	"github.com/glebarez/sqlite"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

func TestCreative046RepairsPartialSchemaWithoutReplacingHistory(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "046.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Exec("CREATE TABLE model_audit_creatives (id integer primary key, raw text, generation integer)").Error; err != nil {
		t.Fatal(err)
	}
	if err = db.Exec("INSERT INTO model_audit_creatives (id,raw,generation) VALUES (1,'original',0)").Error; err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err = migrateCreativeControl(db); err != nil {
			t.Fatal(err)
		}
	}
	if !db.Migrator().HasTable(&model.ModelAuditCreativeRound{}) {
		t.Fatal("missing round table")
	}
	for _, key := range []string{"AttemptDeadline", "StopRequested", "DispatchPhase", "PausedFrom", "MaxRetries"} {
		if !db.Migrator().HasColumn(&model.ModelAuditCreative{}, key) {
			t.Fatalf("missing %s", key)
		}
	}
	var row model.ModelAuditCreative
	if err = db.Select("id,raw,generation").Take(&row).Error; err != nil || row.Raw != "original" || row.Generation != 0 || row.EffectiveGeneration() != 1 {
		t.Fatalf("changed row %+v: %v", row, err)
	}
}
