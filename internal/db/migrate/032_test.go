package migrate

import (
	"testing"
)

// 存量库（users / api_keys 两表在，但 max_rpm 是 NULL）→ 032：两列都收敛成确定的 0，
// 运营商已经配过的非 0 上限一个字节都不动，跑两次结果一样。
//
// 为什么必须收敛：0 的语义是「不限」，NULL 读进 int 也碰巧是 0，但库里留着两种「不限」
// 会让备份 / 报表 / 智能选路看到的形态不一致——加列时吃不吃 DEFAULT 取决于方言和版本，
// 那不该是行为保证（与 030 migrateChannelProbeOverrides 同一个理由）。
func TestMigration032DownstreamRPMLimitsConvergeToZero(t *testing.T) {
	db := new026DB(t)
	if err := db.AutoMigrate(&apiKeyMigrateRow{}, &userMigrateRow{}); err != nil {
		t.Fatalf("create legacy tables: %v", err)
	}
	if err := db.Exec(`INSERT INTO api_keys (id, name, max_rpm) VALUES (1,'null-rpm',NULL)`).Error; err != nil {
		t.Fatalf("insert null api key: %v", err)
	}
	if err := db.Exec(`INSERT INTO api_keys (id, name, max_rpm) VALUES (2,'configured-rpm',45)`).Error; err != nil {
		t.Fatalf("insert configured api key: %v", err)
	}
	if err := db.Exec(`INSERT INTO users (id, username, max_rpm) VALUES (1,'null-rpm',NULL)`).Error; err != nil {
		t.Fatalf("insert null user: %v", err)
	}
	if err := db.Exec(`INSERT INTO users (id, username, max_rpm) VALUES (2,'configured-rpm',120)`).Error; err != nil {
		t.Fatalf("insert configured user: %v", err)
	}

	if err := migrateDownstreamRPMLimits(db); err != nil {
		t.Fatalf("migration 032: %v", err)
	}

	type rpmRow struct {
		ID     int
		MaxRPM int
	}
	read := func(table string) []rpmRow {
		t.Helper()
		var rows []rpmRow
		if err := db.Table(table).Select("id, max_rpm").Order("id").Find(&rows).Error; err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		return rows
	}
	for _, table := range []string{"api_keys", "users"} {
		var nulls int64
		if err := db.Table(table).Where("max_rpm IS NULL").Count(&nulls).Error; err != nil {
			t.Fatalf("count null %s.max_rpm: %v", table, err)
		}
		if nulls != 0 {
			t.Fatalf("%s still holds %d NULL max_rpm row(s) after migration 032", table, nulls)
		}
	}

	// 幂等：再跑一次，运营商配的非 0 上限照样在。
	if err := migrateDownstreamRPMLimits(db); err != nil {
		t.Fatalf("migration 032 rerun: %v", err)
	}
	if got, want := read("api_keys"), []rpmRow{{1, 0}, {2, 45}}; len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("api_keys after 032 = %#v, want %#v", got, want)
	}
	if got, want := read("users"), []rpmRow{{1, 0}, {2, 120}}; len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("users after 032 = %#v, want %#v", got, want)
	}
}

// 表/列根本不存在（空库、或者只跑了一半的库）时 032 必须是空转，不许报错——
// AutoMigrate 会加列，那时再收敛。
func TestMigration032SkipsMissingTables(t *testing.T) {
	db := new026DB(t)
	if err := migrateDownstreamRPMLimits(db); err != nil {
		t.Fatalf("migration 032 on an empty db must be a no-op, got %v", err)
	}
}

// apiKeyMigrateRow / userMigrateRow 只用于在本包里造出带 max_rpm 的旧表形状，
// 不参与生产代码（列名与 model.APIKey / model.User 对齐）。
type apiKeyMigrateRow struct {
	ID     int    `gorm:"primaryKey"`
	Name   string `gorm:"not null"`
	MaxRPM int    `gorm:"column:max_rpm;default:0"`
}

func (apiKeyMigrateRow) TableName() string { return "api_keys" }

type userMigrateRow struct {
	ID       int    `gorm:"primaryKey"`
	Username string `gorm:"unique;not null"`
	MaxRPM   int    `gorm:"column:max_rpm;default:0"`
}

func (userMigrateRow) TableName() string { return "users" }
