package migrate

import (
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
)

// 空库（或只跑过一半的库）→ 039 建表 + 两条索引；再跑一次幂等，什么都不重复建。
func TestMigration039CreatesRedactEventTableAndIndexes(t *testing.T) {
	db := new026DB(t)
	entity := &model.RedactEvent{}
	for run := 1; run <= 2; run++ {
		if err := migrateRedactEvents(db); err != nil {
			t.Fatalf("migration 039 run %d: %v", run, err)
		}
	}
	m := db.Migrator()
	if !m.HasTable(entity) {
		t.Fatal("migration 039 did not create redact_events")
	}
	for _, name := range []string{"idx_redact_events_created_at", "idx_redact_events_channel_id"} {
		if !m.HasIndex(entity, name) {
			t.Fatalf("migration 039 did not create %s", name)
		}
	}
}

// 表在但缺一条索引（只跑了一半 / 索引被手工删过）：039 补回索引，不动表里的数据。
func TestMigration039RestoresMissingIndex(t *testing.T) {
	db := new026DB(t)
	entity := &model.RedactEvent{}
	if err := db.AutoMigrate(entity); err != nil {
		t.Fatalf("create redact_events: %v", err)
	}
	if err := db.Create(&model.RedactEvent{CreatedAt: 1700000000, ChannelID: 9, Outcome: model.RedactOutcomeClean, DetectorsJSON: "[]", SnippetsJSON: "[]"}).Error; err != nil {
		t.Fatalf("seed redact event row: %v", err)
	}
	if err := db.Migrator().DropIndex(entity, "idx_redact_events_channel_id"); err != nil {
		t.Fatalf("drop channel index: %v", err)
	}
	if db.Migrator().HasIndex(entity, "idx_redact_events_channel_id") {
		t.Fatal("fixture: channel index should be gone")
	}
	if err := migrateRedactEvents(db); err != nil {
		t.Fatalf("migration 039 must restore the missing index, got %v", err)
	}
	if !db.Migrator().HasIndex(entity, "idx_redact_events_channel_id") {
		t.Fatal("migration 039 did not restore idx_redact_events_channel_id")
	}
	var rows int64
	if err := db.Model(entity).Count(&rows).Error; err != nil || rows != 1 {
		t.Fatalf("migration 039 must not touch rows: rows=%d err=%v", rows, err)
	}
}

// 版本 39 必须登记在 afterAutoMigrations 里，而且是幂等的普通迁移（不是 AlwaysRun）。
func TestMigration039Registered(t *testing.T) {
	var found *Migration
	for i := range afterAutoMigrations {
		if afterAutoMigrations[i].Version == 39 {
			found = &afterAutoMigrations[i]
			break
		}
	}
	if found == nil || found.Up == nil {
		t.Fatal("migration 039 is not registered")
	}
	if found.AlwaysRun {
		t.Fatal("migration 039 is idempotent and must not be AlwaysRun")
	}
}
