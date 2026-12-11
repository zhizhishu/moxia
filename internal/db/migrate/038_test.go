package migrate

import (
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
)

// 空库（或只跑过一半的库）→ 038 建表 + 两条索引；再跑一次幂等，什么都不重复建。
func TestMigration038CreatesRollupTableAndIndexes(t *testing.T) {
	db := new026DB(t)
	entity := &model.StatsUsageRollup{}
	for run := 1; run <= 2; run++ {
		if err := migrateStatsUsageRollups(db); err != nil {
			t.Fatalf("migration 038 run %d: %v", run, err)
		}
	}
	m := db.Migrator()
	if !m.HasTable(entity) {
		t.Fatal("migration 038 did not create stats_usage_rollups")
	}
	for _, name := range []string{"idx_stats_usage_rollups_key", "idx_stats_usage_rollups_user_hour"} {
		if !m.HasIndex(entity, name) {
			t.Fatalf("migration 038 did not create %s", name)
		}
	}
}

// 表在但缺一条索引（只跑了一半 / 索引被手工删过）：038 补回索引，不动表里的数据。
func TestMigration038RestoresMissingIndex(t *testing.T) {
	db := new026DB(t)
	entity := &model.StatsUsageRollup{}
	if err := db.AutoMigrate(entity); err != nil {
		t.Fatalf("create rollup table: %v", err)
	}
	if err := db.Create(&model.StatsUsageRollup{BucketHour: 3600, UserID: 7, ModelName: "m1", Requests: 1}).Error; err != nil {
		t.Fatalf("seed rollup row: %v", err)
	}
	if err := db.Migrator().DropIndex(entity, "idx_stats_usage_rollups_user_hour"); err != nil {
		t.Fatalf("drop user_hour index: %v", err)
	}
	if db.Migrator().HasIndex(entity, "idx_stats_usage_rollups_user_hour") {
		t.Fatal("fixture: user_hour index should be gone")
	}
	if err := migrateStatsUsageRollups(db); err != nil {
		t.Fatalf("migration 038 must restore the missing index, got %v", err)
	}
	if !db.Migrator().HasIndex(entity, "idx_stats_usage_rollups_user_hour") {
		t.Fatal("migration 038 did not restore idx_stats_usage_rollups_user_hour")
	}
	var rows int64
	if err := db.Model(entity).Count(&rows).Error; err != nil || rows != 1 {
		t.Fatalf("migration 038 must not touch rows: rows=%d err=%v", rows, err)
	}
}

// 版本 38 必须登记在 afterAutoMigrations 里，而且是幂等的普通迁移（不是 AlwaysRun）。
func TestMigration038Registered(t *testing.T) {
	var found *Migration
	for i := range afterAutoMigrations {
		if afterAutoMigrations[i].Version == 38 {
			found = &afterAutoMigrations[i]
			break
		}
	}
	if found == nil || found.Up == nil {
		t.Fatal("migration 038 is not registered")
	}
	if found.AlwaysRun {
		t.Fatal("migration 038 is idempotent and must not be AlwaysRun")
	}
}
