package migrate

import (
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
)

// 040 的旧库夹具：三张表都是「这次新增列之前」的形状，TableName 指回真实表名，
// 所以 040 认得出表在、只补缺的列（不重建表、不动存量行）。
type promptRule040Legacy struct {
	ID   int    `gorm:"primaryKey"`
	Name string `gorm:"size:191;not null"`
}

func (promptRule040Legacy) TableName() string { return "prompt_rules" }

type redTeamLabRun040Legacy struct {
	ID          int64  `gorm:"primaryKey;autoIncrement"`
	ChannelID   int    `gorm:"not null"`
	ChannelName string `gorm:"size:128"`
}

func (redTeamLabRun040Legacy) TableName() string { return "red_team_lab_runs" }

type redTeamV2Run040Legacy struct {
	ID          int64  `gorm:"primaryKey;autoIncrement"`
	ChannelID   int    `gorm:"not null"`
	ChannelName string `gorm:"size:128"`
}

func (redTeamV2Run040Legacy) TableName() string { return "red_team_v2_runs" }

// scopeColumns040 是 040 要补的十列（表 → 列名），与 migratePolicyScopeColumns 的目标一致。
var scopeColumns040 = map[string][]string{
	"prompt_rules":      {"plan_channels", "exclude_plan_ids", "exclude_channel_ids", "exclude_plan_channels"},
	"red_team_lab_runs": {"plan_id", "plan_name", "applied_prompt_sources"},
	"red_team_v2_runs":  {"plan_id", "plan_name", "applied_prompt_sources"},
}

func scopeColumnEntity040(table string) any {
	switch table {
	case "prompt_rules":
		return &model.PromptRule{}
	case "red_team_lab_runs":
		return &model.RedTeamLabRun{}
	default:
		return &model.RedTeamV2Run{}
	}
}

// 旧库（三张表都在、都缺新列）→ 040 补列 + 补 plan_id 索引；跑两次幂等；存量行不丢，
// plan_id 读出来是 0、两个 JSON 列是 NULL（= 零值，不是一份坏数据）。
func TestMigration040AddsColumnsToLegacyTables(t *testing.T) {
	db := new026DB(t)
	if err := db.AutoMigrate(&promptRule040Legacy{}, &redTeamLabRun040Legacy{}, &redTeamV2Run040Legacy{}); err != nil {
		t.Fatalf("create legacy tables: %v", err)
	}
	if err := db.Create(&promptRule040Legacy{Name: "legacy rule"}).Error; err != nil {
		t.Fatalf("seed prompt rule: %v", err)
	}
	if err := db.Create(&redTeamLabRun040Legacy{ChannelID: 7, ChannelName: "lab"}).Error; err != nil {
		t.Fatalf("seed red team lab run: %v", err)
	}
	if err := db.Create(&redTeamV2Run040Legacy{ChannelID: 8, ChannelName: "v2"}).Error; err != nil {
		t.Fatalf("seed red team v2 run: %v", err)
	}
	m := db.Migrator()
	for table, columns := range scopeColumns040 {
		entity := scopeColumnEntity040(table)
		for _, column := range columns {
			if m.HasColumn(entity, column) {
				t.Fatalf("fixture: %s.%s already exists", table, column)
			}
		}
	}

	for run := 1; run <= 2; run++ {
		if err := migratePolicyScopeColumns(db); err != nil {
			t.Fatalf("migration 040 run %d: %v", run, err)
		}
	}

	for table, columns := range scopeColumns040 {
		entity := scopeColumnEntity040(table)
		if !m.HasTable(entity) {
			t.Fatalf("migration 040 dropped %s", table)
		}
		for _, column := range columns {
			if !m.HasColumn(entity, column) {
				t.Fatalf("migration 040 did not add %s.%s", table, column)
			}
		}
	}
	for _, check := range []struct {
		entity any
		index  string
	}{
		{&model.RedTeamLabRun{}, "idx_red_team_lab_runs_plan_id"},
		{&model.RedTeamV2Run{}, "idx_red_team_v2_runs_plan_id"},
	} {
		if !m.HasIndex(check.entity, check.index) {
			t.Fatalf("migration 040 did not create %s", check.index)
		}
	}

	// 存量行还在，plan_id 读出来是 0（新列语义零值），JSON 列没有被写成坏值。
	for _, entity := range []any{&model.RedTeamLabRun{}, &model.RedTeamV2Run{}} {
		var rows int64
		if err := db.Model(entity).Count(&rows).Error; err != nil {
			t.Fatalf("count rows: %v", err)
		}
		if rows != 1 {
			t.Fatalf("migration 040 must keep existing rows, got %d", rows)
		}
		var planIDs []int
		if err := db.Model(entity).Pluck("plan_id", &planIDs).Error; err != nil {
			t.Fatalf("read plan_id: %v", err)
		}
		if len(planIDs) != 1 || planIDs[0] != 0 {
			t.Fatalf("legacy plan_id = %v, want [0]", planIDs)
		}
	}
	var rules int64
	if err := db.Model(&model.PromptRule{}).Count(&rules).Error; err != nil {
		t.Fatalf("count prompt rules: %v", err)
	}
	if rules != 1 {
		t.Fatalf("migration 040 must keep existing prompt rules, got %d", rules)
	}
	var written int64
	if err := db.Model(&model.PromptRule{}).
		Where("plan_channels IS NOT NULL OR exclude_plan_ids IS NOT NULL OR exclude_channel_ids IS NOT NULL OR exclude_plan_channels IS NOT NULL").
		Count(&written).Error; err != nil {
		t.Fatalf("read new prompt rule columns: %v", err)
	}
	if written != 0 {
		t.Fatalf("legacy prompt rules must keep NULL scope columns, got %d rows", written)
	}
}

// 空库：040 自己把三张表（含新列与新索引）建出来，跑两次不重复建。
func TestMigration040CreatesTablesOnEmptyDatabase(t *testing.T) {
	db := new026DB(t)
	for run := 1; run <= 2; run++ {
		if err := migratePolicyScopeColumns(db); err != nil {
			t.Fatalf("migration 040 run %d: %v", run, err)
		}
	}
	m := db.Migrator()
	for table, columns := range scopeColumns040 {
		entity := scopeColumnEntity040(table)
		if !m.HasTable(entity) {
			t.Fatalf("migration 040 did not create %s", table)
		}
		for _, column := range columns {
			if !m.HasColumn(entity, column) {
				t.Fatalf("migration 040 did not create %s.%s", table, column)
			}
		}
	}
	if !m.HasIndex(&model.RedTeamLabRun{}, "idx_red_team_lab_runs_plan_id") {
		t.Fatal("migration 040 did not create idx_red_team_lab_runs_plan_id")
	}
	if !m.HasIndex(&model.RedTeamV2Run{}, "idx_red_team_v2_runs_plan_id") {
		t.Fatal("migration 040 did not create idx_red_team_v2_runs_plan_id")
	}
}

// 版本 40 必须登记在 afterAutoMigrations 里，而且是幂等的普通迁移（不是 AlwaysRun）。
func TestMigration040Registered(t *testing.T) {
	var found *Migration
	for i := range afterAutoMigrations {
		if afterAutoMigrations[i].Version == 40 {
			found = &afterAutoMigrations[i]
			break
		}
	}
	if found == nil || found.Up == nil {
		t.Fatal("migration 040 is not registered")
	}
	if found.AlwaysRun {
		t.Fatal("migration 040 is idempotent and must not be AlwaysRun")
	}
}
