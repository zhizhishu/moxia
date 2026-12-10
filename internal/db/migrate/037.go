package migrate

import (
	"fmt"

	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

func init() {
	RegisterAfterAutoMigration(Migration{
		Version: 37,
		Up:      migrateRequestLimitConcurrencyColumns,
	})
}

// migrateRequestLimitConcurrencyColumns 把「三层限速」这次新增的三列在存量行上收敛成确定的 0，
// 与 032 / 036 同一套规矩：
//
//   - users.request_limit_max_concurrent（model.User.RequestLimitMaxConcurrent）：用户例外层的
//     「同时最多几个并发」；
//   - access_plans.request_limit_tpm / access_plans.request_limit_max_concurrent
//     （model.AccessPlan.RequestLimitTPM / RequestLimitMaxConcurrent）：方案层也可以覆盖 TPM 与
//     最大并发（改前 TPM 只属于用户层，方案层只有请求数 / 成功数两项）。
//
// 这三列的语义都是 0 = 这一项不限 / 跟随全站默认（见 model/request_limit.go），列本身由
// AutoMigrate 加（三列都是 not null;default:0，整数列由方言自己映射）。加列时存量行吃不吃
// DEFAULT 取决于方言和版本，读进 int 只是**碰巧**等于零值——那不该是行为保证，所以这里显式收敛。
//
// 幂等：只动还是 NULL 的行，跑第二次什么都不改；也绝不覆盖运营商后来显式设置的值
// （复用 032 的 convergeUserRequestLimitZero）。空库 / 只跑了一半的库（表还没建）是空转；
// 表在但缺列时迁移自己补列（AddColumn 让 GORM 按方言生成 DDL），不能空转放过。
func migrateRequestLimitConcurrencyColumns(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	targets := []struct {
		table  string
		entity any
		// columns 是 (库里的列名, model 字段名) 成对出现：HasColumn 认列名，AddColumn 认字段名。
		columns [][2]string
	}{
		{
			table:  "users",
			entity: &model.User{},
			columns: [][2]string{
				{"request_limit_max_concurrent", "RequestLimitMaxConcurrent"},
			},
		},
		{
			table:  "access_plans",
			entity: &model.AccessPlan{},
			columns: [][2]string{
				{"request_limit_tpm", "RequestLimitTPM"},
				{"request_limit_max_concurrent", "RequestLimitMaxConcurrent"},
			},
		},
	}
	m := db.Migrator()
	for _, target := range targets {
		if !m.HasTable(target.entity) {
			// 表还不存在（空库 / 只跑了一半的库）：AutoMigrate 负责建表加列，这里没东西可收敛。
			continue
		}
		for _, column := range target.columns {
			name, field := column[0], column[1]
			if !m.HasColumn(target.entity, name) {
				if err := m.AddColumn(target.entity, field); err != nil {
					return fmt.Errorf("add column %s.%s: %w", target.table, name, err)
				}
			}
			if err := convergeUserRequestLimitZero(db, target.table, name); err != nil {
				return err
			}
		}
	}
	return nil
}
