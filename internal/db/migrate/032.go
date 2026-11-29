package migrate

import (
	"fmt"

	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/utils/log"
	"gorm.io/gorm"
)

func init() {
	RegisterAfterAutoMigration(Migration{
		Version: 32,
		Up:      migrateUserRequestLimitColumns,
	})
}

// migrateUserRequestLimitColumns 把「用户 × 方案 请求次数限制」的新列在存量行上
// 收敛成确定的零值（next-1129b 第 2 件，口径见 model/request_limit.go）。
//
// 列本身由 AutoMigrate 加（model.User.RequestLimit* / model.AccessPlan.RequestLimit*），
// 这条迁移只负责把老行写成确定值：加列时存量行吃不吃 DEFAULT 取决于方言和版本，
// 读进 int 只是 *碰巧* 等于零值——那不该是行为保证。语义上也确实要求零值：
//  1. users.request_limit_enabled = false → 这个用户没有「单用户例外」，按方案/全站默认；
//  2. users.request_limit_window_minutes / requests / success = 0 → 不限（0 = 不限）；
//  3. access_plans.request_limit_requests / success = 0 → 这一项跟随全站默认。
//
// 幂等：只动还是 NULL 的行，跑第二次什么都不改；也绝不覆盖运营商后来显式设置的值
// （与 030 migrateChannelProbeOverrides 同一套写法）。
//
// 032 是「下游请求次数限制」的迁移号：前一版（key 级 RPM 两层）已按用户 2026-11-29 的
// 决定整层作废，且从未上线，所以这里直接改写成新口径，不新增 033 去撤旧列。
func migrateUserRequestLimitColumns(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	targets := []struct {
		table   string
		entity  any
		columns []string
	}{
		{"users", &model.User{}, []string{"request_limit_enabled", "request_limit_window_minutes", "request_limit_requests", "request_limit_success"}},
		{"access_plans", &model.AccessPlan{}, []string{"request_limit_requests", "request_limit_success"}},
	}
	m := db.Migrator()
	for _, target := range targets {
		// 表还不存在（例如只跑了一半的库）：AutoMigrate 负责建表加列，这里没东西可收敛。
		if !m.HasTable(target.entity) {
			continue
		}
		for _, column := range target.columns {
			if !m.HasColumn(target.entity, column) {
				continue
			}
			if err := convergeUserRequestLimitZero(db, target.table, column); err != nil {
				return err
			}
		}
	}
	return nil
}

// convergeUserRequestLimitZero 把一张表上某一列还是 NULL 的行写成确定的 0。
// 只动 NULL 行：反过来会覆盖运营商后来显式设置的值。
//
// 用 Table + UpdateColumn 而不是 Model + Update：users 表带 autoUpdateTime 的 updated_at，
// 用 Model 写会顺带把存量用户的 updated_at 推到现在（迁移不是用户动作）；
// UpdateColumn 不碰钩子与时间戳列，就只写这一列。
func convergeUserRequestLimitZero(db *gorm.DB, table, column string) error {
	res := db.Table(table).Where(column+" IS NULL").UpdateColumn(column, 0)
	if res.Error != nil {
		return fmt.Errorf("migrate %s.%s: %w", table, column, res.Error)
	}
	if res.RowsAffected > 0 {
		log.Infof("migration 032: %d %s row(s) converged to %s=0", res.RowsAffected, table, column)
	}
	return nil
}
