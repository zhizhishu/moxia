package migrate

import (
	"slices"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
)

func TestMigration045Idempotent(t *testing.T) {
	db := new026DB(t)
	if err := migrateModelMappingAliasOnly(db); err == nil {
		t.Fatal("missing channels table should be reported")
	}
	for _, statement := range []string{
		"CREATE TABLE channels (id INTEGER PRIMARY KEY, name TEXT NOT NULL)",
		"INSERT INTO channels (id, name) VALUES (1, 'legacy')",
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := runMigrationsWithRecord(db, []Migration{{Version: 45, Up: migrateModelMappingAliasOnly}}); err != nil {
			t.Fatal(err)
		}
		if err := migrateModelMappingAliasOnly(db); err != nil {
			t.Fatal(err)
		}
	}
	cols, err := db.Migrator().ColumnTypes(&model.Channel{})
	if err != nil || len(cols) != 3 || !db.Migrator().HasColumn(&model.Channel{}, "ModelMappingAliasOnly") {
		t.Fatalf("columns=%d error=%v", len(cols), err)
	}
	var count int64
	if err := db.Table("channels").Where("name = ? AND model_mapping_alias_only IS NULL", "legacy").Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("historical row was rewritten: %d, %v", count, err)
	}
	if err := db.Model(&MigrationRecord{}).Where("version = ? AND status = ?", 45, MigrationRecordStatusSuccess).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("migration records=%d, %v", count, err)
	}

	fresh := new026DB(t)
	if err := fresh.AutoMigrate(&model.Channel{}); err != nil {
		t.Fatal(err)
	}
	if err := migrateModelMappingAliasOnly(fresh); err != nil {
		t.Fatal(err)
	}
	ch := model.Channel{Name: "roundtrip"}
	if err := fresh.Create(&ch).Error; err != nil {
		t.Fatal(err)
	}
	for _, want := range [][]string{{"A", "a"}, {}} {
		ch.ModelMappingAliasOnly = want
		if err := fresh.Model(&ch).Select("model_mapping_alias_only").Updates(&ch).Error; err != nil {
			t.Fatal(err)
		}
		var got model.Channel
		if err := fresh.First(&got, ch.ID).Error; err != nil || got.ModelMappingAliasOnly == nil || !slices.Equal(got.ModelMappingAliasOnly, want) {
			t.Fatalf("round trip %v got %v, %v", want, got.ModelMappingAliasOnly, err)
		}
	}
}
