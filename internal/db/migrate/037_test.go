package migrate

import (
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// 存量库（三列已由 AutoMigrate 加出来、值还是 NULL）→ 037：NULL 收敛成确定的 0，运营商
// 已经配过的值一个字节都不动，跑两次结果一样，users.updated_at 不动。
//
// 为什么必须收敛：0 在三层限速里是确定语义（= 这一项不限 / 跟随全站默认），NULL 读进 int
// 也碰巧是 0，但库里留着两种「不限」会让备份 / 报表 / 迁移核对看到的形态不一致——加列时
// 吃不吃 DEFAULT 取决于方言和版本，那不该是行为保证（与 032 / 036 同一个理由）。
func TestMigration037ConvergesNewColumnsToZeroAndKeepsConfiguredValues(t *testing.T) {
	db := new026DB(t)
	if err := db.AutoMigrate(&userRequestLimitConcurrencyMigrateRow{}); err != nil {
		t.Fatalf("create legacy users table: %v", err)
	}
	if err := db.AutoMigrate(&accessPlanRequestLimitConcurrencyMigrateRow{}); err != nil {
		t.Fatalf("create legacy access_plans table: %v", err)
	}
	if err := db.Exec(`INSERT INTO users (id, username, request_limit_max_concurrent, updated_at)
		VALUES (1,'null-concurrency',NULL,111)`).Error; err != nil {
		t.Fatalf("insert null concurrency user: %v", err)
	}
	if err := db.Exec(`INSERT INTO users (id, username, request_limit_max_concurrent, updated_at)
		VALUES (2,'configured-concurrency',8,222)`).Error; err != nil {
		t.Fatalf("insert configured concurrency user: %v", err)
	}
	if err := db.Exec(`INSERT INTO access_plans (id, slug, request_limit_tpm, request_limit_max_concurrent)
		VALUES (1,'null-plan',NULL,NULL),(2,'configured-plan',90000,4)`).Error; err != nil {
		t.Fatalf("insert access plans: %v", err)
	}

	if err := migrateRequestLimitConcurrencyColumns(db); err != nil {
		t.Fatalf("migration 037: %v", err)
	}

	type userRow struct {
		ID            int
		MaxConcurrent int
		UpdatedAt     int64
	}
	readUsers := func() []userRow {
		t.Helper()
		var rows []userRow
		if err := db.Table("users").
			Select("id, request_limit_max_concurrent AS max_concurrent, updated_at AS updated_at").
			Order("id").Find(&rows).Error; err != nil {
			t.Fatalf("read users: %v", err)
		}
		return rows
	}
	want := []userRow{{1, 0, 111}, {2, 8, 222}}
	if got := readUsers(); len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("users after 037 = %#v, want %#v", got, want)
	}

	type planRow struct {
		ID            int
		TPM           int
		MaxConcurrent int
	}
	readPlans := func() []planRow {
		t.Helper()
		var rows []planRow
		if err := db.Table("access_plans").
			Select("id, request_limit_tpm AS tpm, request_limit_max_concurrent AS max_concurrent").
			Order("id").Find(&rows).Error; err != nil {
			t.Fatalf("read access plans: %v", err)
		}
		return rows
	}
	wantPlans := []planRow{{1, 0, 0}, {2, 90000, 4}}
	if got := readPlans(); len(got) != len(wantPlans) || got[0] != wantPlans[0] || got[1] != wantPlans[1] {
		t.Fatalf("access_plans after 037 = %#v, want %#v", got, wantPlans)
	}

	// 幂等：再跑一次，运营商配过的值照样在，NULL 也不会回来。
	if err := migrateRequestLimitConcurrencyColumns(db); err != nil {
		t.Fatalf("migration 037 rerun: %v", err)
	}
	var nulls int64
	if err := db.Table("users").Where("request_limit_max_concurrent IS NULL").Count(&nulls).Error; err != nil {
		t.Fatalf("count null users.request_limit_max_concurrent: %v", err)
	}
	if nulls != 0 {
		t.Fatalf("users still holds %d NULL request_limit_max_concurrent row(s) after migration 037", nulls)
	}
	if err := db.Table("access_plans").
		Where("request_limit_tpm IS NULL OR request_limit_max_concurrent IS NULL").Count(&nulls).Error; err != nil {
		t.Fatalf("count null access_plans request limit columns: %v", err)
	}
	if nulls != 0 {
		t.Fatalf("access_plans still holds %d NULL request limit row(s) after migration 037", nulls)
	}
	if got := readUsers(); got[0].MaxConcurrent != 0 || got[1].MaxConcurrent != 8 {
		t.Fatalf("migration 037 rerun changed user values: %#v", got)
	}
	if got := readPlans(); got[0] != wantPlans[0] || got[1] != wantPlans[1] {
		t.Fatalf("migration 037 rerun changed plan values: %#v", got)
	}
}

// 表不存在（空库 / 只跑了一半的库）时 037 必须空转不报错；表在但**缺列**时 037 不能空转：
// 它自己 AddColumn 补列（列定义仍取 model 的 not null;default:0），存量行随 DEFAULT 拿到 0，
// 运营商后来配上的非零值再跑一次不回写。
func TestMigration037AddsTheColumnsOnLegacyTables(t *testing.T) {
	db := new026DB(t)
	for range 2 {
		if err := migrateRequestLimitConcurrencyColumns(db); err != nil {
			t.Fatalf("migration 037 on a database without the users / access_plans tables must be a no-op, got %v", err)
		}
	}
	// 只跑到 032 的库：users / access_plans 都在、三列都缺，而且已经有存量行。
	if err := db.AutoMigrate(&userRequestLimitConcurrencyLegacyRow{}); err != nil {
		t.Fatalf("create legacy users table without the concurrency column: %v", err)
	}
	if err := db.AutoMigrate(&accessPlanRequestLimitLegacyRow{}); err != nil {
		t.Fatalf("create legacy access_plans table without the tpm columns: %v", err)
	}
	if err := db.Exec(`INSERT INTO users (id, username, updated_at) VALUES (7,'legacy-concurrency-user',333)`).Error; err != nil {
		t.Fatalf("insert legacy user: %v", err)
	}
	if err := db.Exec(`INSERT INTO access_plans (id, slug) VALUES (7,'legacy-limits-plan')`).Error; err != nil {
		t.Fatalf("insert legacy access plan: %v", err)
	}
	if err := migrateRequestLimitConcurrencyColumns(db); err != nil {
		t.Fatalf("migration 037 must add the missing columns instead of no-op, got %v", err)
	}
	assertRequestLimitColumn(t, db, "users", "request_limit_max_concurrent")
	assertRequestLimitColumn(t, db, "access_plans", "request_limit_tpm")
	assertRequestLimitColumn(t, db, "access_plans", "request_limit_max_concurrent")

	type legacyUserRow struct {
		ID            int
		MaxConcurrent int
		UpdatedAt     int64
	}
	readUser := func() legacyUserRow {
		t.Helper()
		var row legacyUserRow
		if err := db.Table("users").
			Select("id, request_limit_max_concurrent AS max_concurrent, updated_at AS updated_at").
			Where("id = ?", 7).Take(&row).Error; err != nil {
			t.Fatalf("read the legacy user row: %v", err)
		}
		return row
	}
	type legacyPlanRow struct {
		ID            int
		TPM           int
		MaxConcurrent int
	}
	readPlan := func() legacyPlanRow {
		t.Helper()
		var row legacyPlanRow
		if err := db.Table("access_plans").
			Select("id, request_limit_tpm AS tpm, request_limit_max_concurrent AS max_concurrent").
			Where("id = ?", 7).Take(&row).Error; err != nil {
			t.Fatalf("read the legacy plan row: %v", err)
		}
		return row
	}
	if got := readUser(); got.MaxConcurrent != 0 || got.UpdatedAt != 333 {
		t.Fatalf("existing users must get the column default 0 and keep updated_at, got %#v", got)
	}
	if got := readPlan(); got.TPM != 0 || got.MaxConcurrent != 0 {
		t.Fatalf("existing access_plans must get the column default 0, got %#v", got)
	}

	// 运营商后来配了非零值：再跑一次 037 不许回写。
	if err := db.Exec(`UPDATE users SET request_limit_max_concurrent = 8 WHERE id = 7`).Error; err != nil {
		t.Fatalf("configure max concurrent: %v", err)
	}
	if err := db.Exec(`UPDATE access_plans SET request_limit_tpm = 90000, request_limit_max_concurrent = 4 WHERE id = 7`).Error; err != nil {
		t.Fatalf("configure plan limits: %v", err)
	}
	if err := migrateRequestLimitConcurrencyColumns(db); err != nil {
		t.Fatalf("migration 037 rerun: %v", err)
	}
	if got := readUser(); got.MaxConcurrent != 8 || got.UpdatedAt != 333 {
		t.Fatalf("rerun must keep the configured value and updated_at, got %#v", got)
	}
	if got := readPlan(); got.TPM != 90000 || got.MaxConcurrent != 4 {
		t.Fatalf("rerun must keep the configured plan limits, got %#v", got)
	}
}

// 列的形状是交付契约的一半：AutoMigrate 按 model 的 tag 建列，MySQL/PG 在非空表上加
// 「NOT NULL 且无 DEFAULT」的列会直接失败，所以 tag 里的 default:0 不能被悄悄去掉。
func TestMigration037ColumnsAreNotNullWithZeroDefault(t *testing.T) {
	db := new026DB(t)
	if err := db.AutoMigrate(&model.User{}); err != nil {
		t.Fatalf("auto migrate users: %v", err)
	}
	if err := db.AutoMigrate(&model.AccessPlan{}); err != nil {
		t.Fatalf("auto migrate access_plans: %v", err)
	}
	assertRequestLimitColumn(t, db, "users", "request_limit_max_concurrent")
	assertRequestLimitColumn(t, db, "access_plans", "request_limit_tpm")
	assertRequestLimitColumn(t, db, "access_plans", "request_limit_max_concurrent")
}

// assertRequestLimitColumn 直接读 SQLite 的列定义（type / notnull / dflt_value），把
// 「INTEGER NOT NULL DEFAULT 0」钉住。SQLite 的 type 可能回大写 INTEGER，所以折叠大小写比较；
// 三种方言的整数类型名由 GORM 自己映射，本断言只钉 SQLite 这一份。AddColumn 与 AutoMigrate
// 两条建列路径共用它（两边必须长出同一个形状）。
func assertRequestLimitColumn(t *testing.T, db *gorm.DB, table, column string) {
	t.Helper()
	type columnInfo struct {
		Name       string  `gorm:"column:name"`
		Type       string  `gorm:"column:type"`
		NotNull    int     `gorm:"column:notnull"`
		DefaultVal *string `gorm:"column:dflt_value"`
	}
	var columns []columnInfo
	if err := db.Raw("PRAGMA table_info(" + table + ")").Scan(&columns).Error; err != nil {
		t.Fatalf("read %s columns: %v", table, err)
	}
	for _, info := range columns {
		if info.Name != column {
			continue
		}
		if info.NotNull != 1 {
			t.Fatalf("%s.%s must be NOT NULL, got notnull=%d", table, column, info.NotNull)
		}
		if info.DefaultVal == nil || *info.DefaultVal != "0" {
			t.Fatalf("%s.%s must default to 0, got %v", table, column, info.DefaultVal)
		}
		if !strings.EqualFold(info.Type, "integer") {
			t.Fatalf("%s.%s must be an integer column, got %q", table, column, info.Type)
		}
		return
	}
	t.Fatalf("%s.%s column is missing", table, column)
}

// userRequestLimitConcurrencyMigrateRow 只用于在本包里造出「新列已加、值还是 NULL」的旧表形状，
// 不参与生产代码（列名与 model.User 对齐）。updated_at 用来证明收敛走的是 UpdateColumn，
// 不会把存量行的 updated_at 推到现在（迁移不是用户动作，与 032 同一条要求）。
type userRequestLimitConcurrencyMigrateRow struct {
	ID                        int    `gorm:"primaryKey"`
	Username                  string `gorm:"unique;not null"`
	RequestLimitMaxConcurrent *int   `gorm:"column:request_limit_max_concurrent"`
	UpdatedAt                 int64  `gorm:"autoUpdateTime"`
}

func (userRequestLimitConcurrencyMigrateRow) TableName() string { return "users" }

// accessPlanRequestLimitConcurrencyMigrateRow 造「两列已加、值还是 NULL」的 access_plans 形状。
type accessPlanRequestLimitConcurrencyMigrateRow struct {
	ID                        int    `gorm:"primaryKey"`
	Slug                      string `gorm:"unique;not null"`
	RequestLimitTPM           *int   `gorm:"column:request_limit_tpm"`
	RequestLimitMaxConcurrent *int   `gorm:"column:request_limit_max_concurrent"`
}

func (accessPlanRequestLimitConcurrencyMigrateRow) TableName() string { return "access_plans" }

// userRequestLimitConcurrencyLegacyRow 造「只跑到 032 的 users 表」形状（有 users、没有
// request_limit_max_concurrent），用来证明 037 在缺列时会自己补列而不是空转。
type userRequestLimitConcurrencyLegacyRow struct {
	ID        int    `gorm:"primaryKey"`
	Username  string `gorm:"unique;not null"`
	UpdatedAt int64  `gorm:"autoUpdateTime"`
}

func (userRequestLimitConcurrencyLegacyRow) TableName() string { return "users" }

// accessPlanRequestLimitLegacyRow 造「只跑到 032 的 access_plans 表」形状（没有 TPM / 并发两列）。
type accessPlanRequestLimitLegacyRow struct {
	ID   int    `gorm:"primaryKey"`
	Slug string `gorm:"unique;not null"`
}

func (accessPlanRequestLimitLegacyRow) TableName() string { return "access_plans" }
