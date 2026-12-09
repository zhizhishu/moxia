package migrate

import (
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// 存量库（users 表在、request_limit_tpm 列已由 AutoMigrate 加出来、值还是 NULL）→ 036：
// NULL 收敛成确定的 0，运营商已经配过的值一个字节都不动，跑两次结果一样，updated_at 不动。
//
// 为什么必须收敛：0 在用户层是确定语义（= 这一项不限，与其他 request_limit_* 列同口径），
// NULL 读进 int 也碰巧是 0，但库里留着两种「不限」会让备份 / 报表 / 迁移核对看到的形态
// 不一致——加列时吃不吃 DEFAULT 取决于方言和版本，那不该是行为保证（与 032 同一个理由）。
func TestMigration036ConvergesTPMToZeroAndKeepsConfiguredValues(t *testing.T) {
	db := new026DB(t)
	if err := db.AutoMigrate(&userRequestLimitTPMMigrateRow{}); err != nil {
		t.Fatalf("create legacy users table: %v", err)
	}
	if err := db.Exec(`INSERT INTO users (id, username, request_limit_tpm, updated_at)
		VALUES (1,'null-tpm',NULL,111)`).Error; err != nil {
		t.Fatalf("insert null tpm user: %v", err)
	}
	if err := db.Exec(`INSERT INTO users (id, username, request_limit_tpm, updated_at)
		VALUES (2,'configured-tpm',120000,222)`).Error; err != nil {
		t.Fatalf("insert configured tpm user: %v", err)
	}

	if err := migrateUserRequestLimitTPMColumn(db); err != nil {
		t.Fatalf("migration 036: %v", err)
	}

	type userRow struct {
		ID        int
		TPM       int
		UpdatedAt int64
	}
	readUsers := func() []userRow {
		t.Helper()
		var rows []userRow
		if err := db.Table("users").
			Select("id, request_limit_tpm AS tpm, updated_at AS updated_at").
			Order("id").Find(&rows).Error; err != nil {
			t.Fatalf("read users: %v", err)
		}
		return rows
	}
	if got, want := readUsers(), []userRow{{1, 0, 111}, {2, 120000, 222}}; len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("users after 036 = %#v, want %#v", got, want)
	}

	// 幂等：再跑一次，运营商配过的值照样在，NULL 也不会回来。
	if err := migrateUserRequestLimitTPMColumn(db); err != nil {
		t.Fatalf("migration 036 rerun: %v", err)
	}
	var nulls int64
	if err := db.Table("users").Where("request_limit_tpm IS NULL").Count(&nulls).Error; err != nil {
		t.Fatalf("count null users.request_limit_tpm: %v", err)
	}
	if nulls != 0 {
		t.Fatalf("users still holds %d NULL request_limit_tpm row(s) after migration 036", nulls)
	}
	if got := readUsers(); got[0].TPM != 0 || got[1].TPM != 120000 {
		t.Fatalf("migration 036 rerun changed values: %#v", got)
	}
}

// 表不存在（空库 / 只跑了一半的库）时 036 必须空转不报错；表在但**缺列**时 036 不能空转：
// 它自己 AddColumn 补列（列定义仍取 model.User 的 not null;default:0），存量行随 DEFAULT 拿到 0，
// 运营商后来配上的非零值再跑一次不回写，updated_at 也不动。
func TestMigration036AddsTheColumnOnLegacyTables(t *testing.T) {
	db := new026DB(t)
	for range 2 {
		if err := migrateUserRequestLimitTPMColumn(db); err != nil {
			t.Fatalf("migration 036 on a database without the users table must be a no-op, got %v", err)
		}
	}
	// 只跑到 032 的库：users 表在、没有 request_limit_tpm，而且已经有存量行。
	if err := db.AutoMigrate(&userRequestLimitTPMLegacyRow{}); err != nil {
		t.Fatalf("create legacy users table without the tpm column: %v", err)
	}
	if err := db.Exec(`INSERT INTO users (id, username, updated_at) VALUES (7,'legacy-tpm-user',333)`).Error; err != nil {
		t.Fatalf("insert legacy user: %v", err)
	}
	if err := migrateUserRequestLimitTPMColumn(db); err != nil {
		t.Fatalf("migration 036 must add the missing column instead of no-op, got %v", err)
	}
	assertUserRequestLimitTPMColumn(t, db)

	type legacyRow struct {
		ID        int
		TPM       int
		UpdatedAt int64
	}
	read := func() legacyRow {
		t.Helper()
		var row legacyRow
		if err := db.Table("users").
			Select("id, request_limit_tpm AS tpm, updated_at AS updated_at").
			Where("id = ?", 7).Take(&row).Error; err != nil {
			t.Fatalf("read the legacy row: %v", err)
		}
		return row
	}
	if got := read(); got.TPM != 0 || got.UpdatedAt != 333 {
		t.Fatalf("existing rows must get the column default 0 and keep updated_at, got %#v", got)
	}
	// 运营商后来配了非零值：再跑一次 036 不许回写。
	if err := db.Exec(`UPDATE users SET request_limit_tpm = 120000 WHERE id = 7`).Error; err != nil {
		t.Fatalf("configure tpm: %v", err)
	}
	if err := migrateUserRequestLimitTPMColumn(db); err != nil {
		t.Fatalf("migration 036 rerun: %v", err)
	}
	if got := read(); got.TPM != 120000 || got.UpdatedAt != 333 {
		t.Fatalf("rerun must keep the configured value and updated_at, got %#v", got)
	}
}

// assertUserRequestLimitTPMColumn 直接读 SQLite 的列定义（type / notnull / dflt_value），把
// 「INTEGER NOT NULL DEFAULT 0」钉住。SQLite 的 type 可能回大写 INTEGER，所以折叠大小写比较；
// 三种方言的整数类型名由 GORM 自己映射，本断言只钉 SQLite 这一份。AddColumn 与 AutoMigrate
// 两条建列路径共用它（两边必须长出同一个形状）。
func assertUserRequestLimitTPMColumn(t *testing.T, db *gorm.DB) {
	t.Helper()
	type columnInfo struct {
		Name       string  `gorm:"column:name"`
		Type       string  `gorm:"column:type"`
		NotNull    int     `gorm:"column:notnull"`
		DefaultVal *string `gorm:"column:dflt_value"`
	}
	var columns []columnInfo
	if err := db.Raw("PRAGMA table_info(users)").Scan(&columns).Error; err != nil {
		t.Fatalf("read users columns: %v", err)
	}
	for _, column := range columns {
		if column.Name != "request_limit_tpm" {
			continue
		}
		if column.NotNull != 1 {
			t.Fatalf("users.request_limit_tpm must be NOT NULL, got notnull=%d", column.NotNull)
		}
		if column.DefaultVal == nil || *column.DefaultVal != "0" {
			t.Fatalf("users.request_limit_tpm must default to 0, got %v", column.DefaultVal)
		}
		if !strings.EqualFold(column.Type, "integer") {
			t.Fatalf("users.request_limit_tpm must be an integer column, got %q", column.Type)
		}
		return
	}
	t.Fatal("users.request_limit_tpm column is missing")
}

// 列的形状是交付契约的一半：AutoMigrate 按 model.User 的 tag 建列，MySQL/PG 在非空表上
// 加「NOT NULL 且无 DEFAULT」的列会直接失败，所以 tag 里的 default:0 不能被悄悄去掉。
func TestMigration036ColumnIsNotNullWithZeroDefault(t *testing.T) {
	db := new026DB(t)
	if err := db.AutoMigrate(&model.User{}); err != nil {
		t.Fatalf("auto migrate users: %v", err)
	}
	assertUserRequestLimitTPMColumn(t, db)
}

// userRequestLimitTPMMigrateRow 只用于在本包里造出「新列已加、值还是 NULL」的旧表形状，
// 不参与生产代码（列名与 model.User 对齐）。updated_at 用来证明收敛走的是 UpdateColumn，
// 不会把存量行的 updated_at 推到现在（迁移不是用户动作，与 032 同一条要求）。
type userRequestLimitTPMMigrateRow struct {
	ID              int    `gorm:"primaryKey"`
	Username        string `gorm:"unique;not null"`
	RequestLimitTPM *int   `gorm:"column:request_limit_tpm"`
	UpdatedAt       int64  `gorm:"autoUpdateTime"`
}

func (userRequestLimitTPMMigrateRow) TableName() string { return "users" }

// userRequestLimitTPMLegacyRow 造「只跑到 032 的 users 表」形状（有 users、没有 request_limit_tpm），
// 用来证明 036 在缺列时会自己补列而不是空转。只在本包里用，不参与生产代码。
type userRequestLimitTPMLegacyRow struct {
	ID        int    `gorm:"primaryKey"`
	Username  string `gorm:"unique;not null"`
	UpdatedAt int64  `gorm:"autoUpdateTime"`
}

func (userRequestLimitTPMLegacyRow) TableName() string { return "users" }
