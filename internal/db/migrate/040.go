package migrate

import (
	"fmt"

	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

func init() {
	RegisterAfterAutoMigration(Migration{
		Version: 40,
		Up:      migratePolicyScopeColumns,
	})
}

// migratePolicyScopeColumns 兜底「方案 × 渠道」范围这次新增的十列：
//   - prompt_rules：plan_channels / exclude_plan_ids / exclude_channel_ids / exclude_plan_channels；
//   - red_team_lab_runs、red_team_v2_runs：plan_id / plan_name / applied_prompt_sources。
//
// 这三张表都在 db.autoMigrateModels 名单里，每次启动由 AutoMigrate 对齐结构；040 只兜底
// 「迁移只跑过一半 / 建库时绕过了名单」这两种库：表不在就建表（同 039），缺列就 AddColumn
// （同 037），最后补 plan_id 索引。全程只做存在性检查 + GORM Migrator API（不写方言 SQL），
// 幂等：表、列、索引都在时什么都不改。
//
// 存量行不做任何收敛 SQL：plan_id 这类新列的语义零值就是「没有方案 / 空名 / 空来源」，
// 而 AddColumn 由 GORM 按模型 tag 生成 DDL（plan_id 带 not null;default:0），加列时
// 存量行读出来即 0；两个 JSON 列不加 default，存量行是 NULL，序列化器按零值读。
func migratePolicyScopeColumns(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	m := db.Migrator()
	targets := []struct {
		table  string
		entity any
		// columns 是 (库里的列名, model 字段名) 成对出现：HasColumn 认列名，AddColumn 认字段名。
		columns [][2]string
		// index 是 `index` tag 派生出的索引名（idx_<table>_<column>），空 = 这张表没有新索引。
		index string
	}{
		{
			table:  "prompt_rules",
			entity: &model.PromptRule{},
			columns: [][2]string{
				{"plan_channels", "PlanChannels"},
				{"exclude_plan_ids", "ExcludePlanIDs"},
				{"exclude_channel_ids", "ExcludeChannelIDs"},
				{"exclude_plan_channels", "ExcludePlanChannels"},
			},
		},
		{
			table:  "red_team_lab_runs",
			entity: &model.RedTeamLabRun{},
			columns: [][2]string{
				{"plan_id", "PlanID"},
				{"plan_name", "PlanName"},
				{"applied_prompt_sources", "AppliedPromptSources"},
			},
			index: "idx_red_team_lab_runs_plan_id",
		},
		{
			table:  "red_team_v2_runs",
			entity: &model.RedTeamV2Run{},
			columns: [][2]string{
				{"plan_id", "PlanID"},
				{"plan_name", "PlanName"},
				{"applied_prompt_sources", "AppliedPromptSources"},
			},
			index: "idx_red_team_v2_runs_plan_id",
		},
	}
	for _, target := range targets {
		if !m.HasTable(target.entity) {
			// 建表时 GORM 会连带建出模型上的索引，所以下面的索引检查照常幂等。
			if err := m.CreateTable(target.entity); err != nil {
				return fmt.Errorf("create %s: %w", target.table, err)
			}
		}
		for _, column := range target.columns {
			name, field := column[0], column[1]
			if m.HasColumn(target.entity, name) {
				continue
			}
			if err := m.AddColumn(target.entity, field); err != nil {
				return fmt.Errorf("add column %s.%s: %w", target.table, name, err)
			}
		}
		if target.index == "" || m.HasIndex(target.entity, target.index) {
			continue
		}
		if err := m.CreateIndex(target.entity, target.index); err != nil {
			return fmt.Errorf("create index %s: %w", target.index, err)
		}
	}
	return nil
}
