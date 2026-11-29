package migrate

import (
	"sync"
	"testing"

	"github.com/zhizhishu/octopus/internal/model"
	"gorm.io/gorm/schema"
)

// 存量库（users / access_plans 两表在，新列是 NULL）→ 032：所有新列都收敛成确定的 0，
// 运营商已经配过的值一个字节都不动，跑两次结果一样。
//
// 为什么必须收敛：0 在每一层都是确定语义（users.request_limit_enabled=0 → 没有单用户例外；
// 其余 0 = 不限 / 跟随全站默认），NULL 读进 int 也碰巧是 0，但库里留着两种「不限」会让
// 备份 / 报表 / 迁移核对看到的形态不一致——加列时吃不吃 DEFAULT 取决于方言和版本，
// 那不该是行为保证（与 030 migrateChannelProbeOverrides 同一个理由）。
func TestMigration032UserRequestLimitColumnsConvergeToZero(t *testing.T) {
	db := new026DB(t)
	if err := db.AutoMigrate(&userRequestLimitMigrateRow{}, &accessPlanRequestLimitMigrateRow{}); err != nil {
		t.Fatalf("create legacy tables: %v", err)
	}
	if err := db.Exec(`INSERT INTO users (id, username, request_limit_enabled, request_limit_window_minutes, request_limit_requests, request_limit_success)
		VALUES (1,'null-limit',NULL,NULL,NULL,NULL)`).Error; err != nil {
		t.Fatalf("insert null user: %v", err)
	}
	if err := db.Exec(`INSERT INTO users (id, username, request_limit_enabled, request_limit_window_minutes, request_limit_requests, request_limit_success)
		VALUES (2,'configured-limit',1,5,600,500)`).Error; err != nil {
		t.Fatalf("insert configured user: %v", err)
	}
	if err := db.Exec(`INSERT INTO access_plans (id, slug, display_name, request_limit_requests, request_limit_success)
		VALUES (1,'null-plan','null plan',NULL,NULL)`).Error; err != nil {
		t.Fatalf("insert null plan: %v", err)
	}
	if err := db.Exec(`INSERT INTO access_plans (id, slug, display_name, request_limit_requests, request_limit_success)
		VALUES (2,'configured-plan','configured plan',60,50)`).Error; err != nil {
		t.Fatalf("insert configured plan: %v", err)
	}

	if err := migrateUserRequestLimitColumns(db); err != nil {
		t.Fatalf("migration 032: %v", err)
	}

	type userRow struct {
		ID       int
		Enabled  int
		Window   int
		Requests int
		Success  int
	}
	var users []userRow
	if err := db.Table("users").
		Select("id, request_limit_enabled AS enabled, request_limit_window_minutes AS window, request_limit_requests AS requests, request_limit_success AS success").
		Order("id").Find(&users).Error; err != nil {
		t.Fatalf("read users: %v", err)
	}
	if want := []userRow{{1, 0, 0, 0, 0}, {2, 1, 5, 600, 500}}; len(users) != len(want) || users[0] != want[0] || users[1] != want[1] {
		t.Fatalf("users after 032 = %#v, want %#v", users, want)
	}

	type planRow struct {
		ID       int
		Requests int
		Success  int
	}
	var plans []planRow
	if err := db.Table("access_plans").
		Select("id, request_limit_requests AS requests, request_limit_success AS success").
		Order("id").Find(&plans).Error; err != nil {
		t.Fatalf("read access_plans: %v", err)
	}
	if want := []planRow{{1, 0, 0}, {2, 60, 50}}; len(plans) != len(want) || plans[0] != want[0] || plans[1] != want[1] {
		t.Fatalf("access_plans after 032 = %#v, want %#v", plans, want)
	}

	// 幂等：再跑一次，运营商配过的值照样在。
	if err := migrateUserRequestLimitColumns(db); err != nil {
		t.Fatalf("migration 032 rerun: %v", err)
	}
	for _, column := range []string{"request_limit_enabled", "request_limit_window_minutes", "request_limit_requests", "request_limit_success"} {
		var nulls int64
		if err := db.Table("users").Where(column + " IS NULL").Count(&nulls).Error; err != nil {
			t.Fatalf("count null users.%s: %v", column, err)
		}
		if nulls != 0 {
			t.Fatalf("users still holds %d NULL %s row(s) after migration 032", nulls, column)
		}
	}
	for _, column := range []string{"request_limit_requests", "request_limit_success"} {
		var nulls int64
		if err := db.Table("access_plans").Where(column + " IS NULL").Count(&nulls).Error; err != nil {
			t.Fatalf("count null access_plans.%s: %v", column, err)
		}
		if nulls != 0 {
			t.Fatalf("access_plans still holds %d NULL %s row(s) after migration 032", nulls, column)
		}
	}
}

// 表/列根本不存在（空库、或者只跑了一半的库）时 032 必须是空转，不许报错——
// AutoMigrate 会建表加列，那时再收敛。
func TestMigration032SkipsMissingTables(t *testing.T) {
	db := new026DB(t)
	if err := migrateUserRequestLimitColumns(db); err != nil {
		t.Fatalf("migration 032 on an empty db must be a no-op, got %v", err)
	}
}

// userRequestLimitMigrateRow / accessPlanRequestLimitMigrateRow 只用于在本包里造出
// 「新列已加、值还是 NULL」的旧表形状，不参与生产代码（列名与 model.User /
// model.AccessPlan 对齐）。指针类型是为了让本包能真的写进 NULL。
type userRequestLimitMigrateRow struct {
	ID                        int    `gorm:"primaryKey"`
	Username                  string `gorm:"unique;not null"`
	RequestLimitEnabled       *int   `gorm:"column:request_limit_enabled"`
	RequestLimitWindowMinutes *int   `gorm:"column:request_limit_window_minutes"`
	RequestLimitRequests      *int   `gorm:"column:request_limit_requests"`
	RequestLimitSuccess       *int   `gorm:"column:request_limit_success"`
}

func (userRequestLimitMigrateRow) TableName() string { return "users" }

type accessPlanRequestLimitMigrateRow struct {
	ID                   int    `gorm:"primaryKey"`
	Slug                 string `gorm:"unique;not null"`
	DisplayName          string `gorm:"not null"`
	RequestLimitRequests *int   `gorm:"column:request_limit_requests"`
	RequestLimitSuccess  *int   `gorm:"column:request_limit_success"`
}

func (accessPlanRequestLimitMigrateRow) TableName() string { return "access_plans" }

// 升级路径（报告 R25）：已记 032 的库（旧分支那版 032 已经在别的库里落过成功记录）不会重跑
// 这条迁移，新列由 AutoMigrate 加出来、NULL 读进 int 就是零值 —— 行为仍然是「单用户例外关 +
// 0 = 不限 / 跟随全站默认」。未记 032 的库（全新库或没跑过旧分支的库）照样收敛，
// 重复启动不重复生效。这条用例把两种分支都钉住，顺便证明它不会把运营商配过的值清零。
func TestMigration032HonoursTheMigrationRecord(t *testing.T) {
	db := new026DB(t)
	if err := db.AutoMigrate(&MigrationRecord{}, &userRequestLimitMigrateRow{}, &accessPlanRequestLimitMigrateRow{}); err != nil {
		t.Fatalf("create tables: %v", err)
	}
	if err := db.Exec(`INSERT INTO users (id, username, request_limit_enabled, request_limit_window_minutes, request_limit_requests, request_limit_success)
		VALUES (1,'null-limit',NULL,NULL,NULL,NULL)`).Error; err != nil {
		t.Fatalf("insert null user: %v", err)
	}
	if err := db.Exec(`INSERT INTO users (id, username, request_limit_enabled, request_limit_window_minutes, request_limit_requests, request_limit_success)
		VALUES (2,'configured-limit',1,5,600,500)`).Error; err != nil {
		t.Fatalf("insert configured user: %v", err)
	}

	// 已记 032：runner 直接跳过，NULL 保持原样（零值语义）。
	if err := upsertMigrationRecord(db, 32, MigrationRecordStatusSuccess); err != nil {
		t.Fatalf("record 032: %v", err)
	}
	if err := runMigrationsWithRecord(db, []Migration{{Version: 32, Up: migrateUserRequestLimitColumns}}); err != nil {
		t.Fatalf("runner with a recorded 032: %v", err)
	}
	var nulls int64
	if err := db.Table("users").Where("request_limit_requests IS NULL").Count(&nulls).Error; err != nil {
		t.Fatalf("count null rows: %v", err)
	}
	if nulls != 1 {
		t.Fatalf("a recorded 032 must be skipped (1 NULL row expected), got %d", nulls)
	}

	// 未记 032（全新库/没跑过旧分支）：runner 真的执行，NULL 收敛成 0，配过的值不动。
	if err := db.Where("version = ?", 32).Delete(&MigrationRecord{}).Error; err != nil {
		t.Fatalf("drop the 032 record: %v", err)
	}
	if err := runMigrationsWithRecord(db, []Migration{{Version: 32, Up: migrateUserRequestLimitColumns}}); err != nil {
		t.Fatalf("runner without a recorded 032: %v", err)
	}
	if err := db.Table("users").Where("request_limit_requests IS NULL").Count(&nulls).Error; err != nil {
		t.Fatalf("count null rows after converge: %v", err)
	}
	if nulls != 0 {
		t.Fatalf("032 without a record must converge the NULLs, %d left", nulls)
	}
	var configured struct {
		Enabled  int
		Window   int
		Requests int
		Success  int
	}
	if err := db.Table("users").
		Select("request_limit_enabled AS enabled, request_limit_window_minutes AS window, request_limit_requests AS requests, request_limit_success AS success").
		Where("id = 2").Scan(&configured).Error; err != nil {
		t.Fatalf("read the configured user: %v", err)
	}
	if configured.Enabled != 1 || configured.Window != 5 || configured.Requests != 600 || configured.Success != 500 {
		t.Fatalf("032 must never overwrite configured values, got %#v", configured)
	}

	// 重复启动：再跑一次不报错、不改数。
	if err := runMigrationsWithRecord(db, []Migration{{Version: 32, Up: migrateUserRequestLimitColumns}}); err != nil {
		t.Fatalf("second startup: %v", err)
	}
}

// 报告 R19/R25：旧按 Key 的 RPM 闸整层退场 —— 运行时不再有 api_keys.max_rpm / users.max_rpm
// 这两个字段（列留在库里供回退/核对，不做线上 drop；但没有任何读写路径）。
// 这条用例防的是「有人把旧口径加回来」：加回来就会红。
func TestLegacyKeyRPMColumnsStayRetired(t *testing.T) {
	cache := &sync.Map{}
	for _, entity := range []any{&model.User{}, &model.APIKey{}} {
		parsed, err := schema.Parse(entity, cache, schema.NamingStrategy{})
		if err != nil {
			t.Fatalf("parse %T: %v", entity, err)
		}
		if field, ok := parsed.FieldsByDBName["max_rpm"]; ok {
			t.Fatalf("%T still declares the retired per-key/per-user RPM column %q (field %s): 旧 key 级闸必须保持退场", entity, field.DBName, field.Name)
		}
	}
}
