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
		Up:      migrateDownstreamRPMLimits,
	})
}

// migrateDownstreamRPMLimits 把下游限速两层的新列（api_keys.max_rpm / users.max_rpm）
// 在存量行上收敛成确定的零值（0 = 不限，next-1129b 第 1 件）。
//
// 列本身由 AutoMigrate 加（model.APIKey.MaxRPM / model.User.MaxRPM），这条迁移只负责
// 把老行写成确定值：加列时存量行吃不吃 DEFAULT 取决于方言和版本，读进 int 只是
// *碰巧* 等于零值——那不该是行为保证。语义上也确实要求零值：NULL 读进程序会被当成
// 0 照样「不限」，但库里的形态必须是确定的，报表和备份才不会看到两种「不限」。
//
// 幂等：只动还是 NULL 的行，跑第二次什么都不改；也绝不覆盖运营商后来显式设置的
// 非零上限（与 030 migrateChannelProbeOverrides 同一套写法）。
func migrateDownstreamRPMLimits(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	targets := []struct {
		table  string
		entity any
	}{
		{"api_keys", &model.APIKey{}},
		{"users", &model.User{}},
	}
	m := db.Migrator()
	for _, target := range targets {
		// 表或列还不存在（例如只跑了一半的库）：AutoMigrate 负责加列，这里没东西可收敛。
		if !m.HasTable(target.entity) || !m.HasColumn(target.entity, "max_rpm") {
			continue
		}
		if err := convergeDownstreamRPMZero(db, target.table); err != nil {
			return err
		}
	}
	return nil
}

// convergeDownstreamRPMZero 把一张表上 max_rpm 还是 NULL 的行写成确定的 0。
// 只动 NULL 行：反过来会覆盖运营商后来显式设置的上限。
//
// 用 Table + UpdateColumn 而不是 Model + Update：users 表带 autoUpdateTime 的 updated_at，
// 用 Model 写会顺带把存量用户的 updated_at 推到现在（迁移不是用户动作）；
// UpdateColumn 不碰钩子与时间戳列，就只写 max_rpm 这一个。
func convergeDownstreamRPMZero(db *gorm.DB, table string) error {
	res := db.Table(table).Where("max_rpm IS NULL").UpdateColumn("max_rpm", 0)
	if res.Error != nil {
		return fmt.Errorf("migrate %s.max_rpm: %w", table, res.Error)
	}
	if res.RowsAffected > 0 {
		log.Infof("migration 032: %d %s row(s) converged to max_rpm=0", res.RowsAffected, table)
	}
	return nil
}
