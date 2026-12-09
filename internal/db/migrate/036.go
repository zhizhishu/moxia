package migrate

import (
	"fmt"

	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

func init() {
	RegisterAfterAutoMigration(Migration{
		Version: 36,
		Up:      migrateUserRequestLimitTPMColumn,
	})
}

// migrateUserRequestLimitTPMColumn 把「用户独立限速」的每分钟 Token 上限那一列
// （users.request_limit_tpm，Track 22）在存量行上收敛成确定的 0，与 032 同一套规矩：
//
// 列本身由 AutoMigrate 加（model.User.RequestLimitTPM：not null;default:0，SQLite 的
// INTEGER、MySQL/PG 的整数列都由方言自己映射，这条迁移不写 DDL）。加列时存量行吃不吃
// DEFAULT 取决于方言和版本，读进 int 只是**碰巧**等于零值——那不该是行为保证。语义上也
// 确实要求零值：0 = 这一项不限（与其他 request_limit_* 列同口径），非 0 才是「每分钟最多
// 多少 token」。
//
// 幂等：只动还是 NULL 的行，跑第二次什么都不改；也绝不覆盖运营商后来显式设置的值
// （与 032 convergeUserRequestLimitZero 同一套写法，那条 helper 就在隔壁文件）。
//
// 兼容方言：HasTable / HasColumn 在三种方言上都由 GORM 的 Migrator 实现，不存在方言
// 专用 SQL；空库或只跑了一半的库（表/列还没建）是空转，不报错。
func migrateUserRequestLimitTPMColumn(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	m := db.Migrator()
	if !m.HasTable(&model.User{}) {
		// 表还不存在（空库 / 只跑了一半的库）：AutoMigrate 负责建表，这里没东西可收敛。
		return nil
	}
	if !m.HasColumn(&model.User{}, "request_limit_tpm") {
		// 只跑到 032 的老库缺这一列：迁移自己把它补上（不能空转），列定义仍然取 model.User
		// 的 tag（not null;default:0）—— AddColumn 让 GORM 按方言生成 DDL，SQLite / MySQL / PG
		// 都得到「非空且默认为 0」的整数列，存量行随 DEFAULT 拿到确定的 0。
		if err := m.AddColumn(&model.User{}, "RequestLimitTPM"); err != nil {
			return fmt.Errorf("add column users.request_limit_tpm: %w", err)
		}
	}
	return convergeUserRequestLimitZero(db, "users", "request_limit_tpm")
}
