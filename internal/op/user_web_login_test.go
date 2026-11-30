package op

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
)

// setupWebLoginTestDB 起一个空库并建好缓存，返回一个已存在的用户。
func setupWebLoginTestDB(t *testing.T) (context.Context, model.User) {
	t.Helper()
	if err := initTestDB(filepath.Join(t.TempDir(), "web_login.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Fatalf("close db: %v", err)
		}
	})
	if err := InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	ctx := context.Background()
	user, err := UserCreate(model.UserCreateRequest{
		Username: "web-login-fixture",
		Password: "password",
		Role:     model.UserRoleAdmin,
		Status:   model.UserStatusActive,
	}, ctx)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	return ctx, user
}

// 最近一次成功网页登录只认「更新」：一条更旧的登录不能把已经记下的新地址/时间盖掉，
// 两条并发登录（或一个慢请求晚落库）之后，库里留下的必须是时间更晚的那一条。
func TestUserRecordWebLoginKeepsTheLatestOne(t *testing.T) {
	ctx, user := setupWebLoginTestDB(t)

	if err := UserRecordWebLogin(user.ID, "198.51.100.9", 1_760_000_100, ctx); err != nil {
		t.Fatalf("record first login: %v", err)
	}
	if err := UserRecordWebLogin(user.ID, "198.51.100.77", 1_760_000_050, ctx); err != nil {
		t.Fatalf("record stale login: %v", err)
	}
	stored, err := UserGet(user.ID)
	if err != nil {
		t.Fatalf("get user: %v", err)
	}
	if stored.LastLoginIP != "198.51.100.9" || stored.LastLoginAt != 1_760_000_100 {
		t.Fatalf("a stale login overwrote the newest one: got (%q, %d)", stored.LastLoginIP, stored.LastLoginAt)
	}

	if err := UserRecordWebLogin(user.ID, "198.51.100.200", 1_760_000_900, ctx); err != nil {
		t.Fatalf("record newer login: %v", err)
	}
	var fromDB model.User
	if err := db.GetDB().WithContext(ctx).Where("id = ?", user.ID).First(&fromDB).Error; err != nil {
		t.Fatalf("read user row: %v", err)
	}
	if fromDB.LastLoginIP != "198.51.100.200" || fromDB.LastLoginAt != 1_760_000_900 {
		t.Fatalf("the newer login was not persisted: got (%q, %d)", fromDB.LastLoginIP, fromDB.LastLoginAt)
	}
}

// 没有可信 IP（解析不出来）时什么都不写，别把空地址/0 时间盖上已有记录。
func TestUserRecordWebLoginIgnoresEmptyAddress(t *testing.T) {
	ctx, user := setupWebLoginTestDB(t)

	if err := UserRecordWebLogin(user.ID, "198.51.100.9", 1_760_000_100, ctx); err != nil {
		t.Fatalf("record login: %v", err)
	}
	if err := UserRecordWebLogin(user.ID, "   ", 1_760_000_900, ctx); err != nil {
		t.Fatalf("record empty address: %v", err)
	}
	stored, err := UserGet(user.ID)
	if err != nil {
		t.Fatalf("get user: %v", err)
	}
	if stored.LastLoginIP != "198.51.100.9" || stored.LastLoginAt != 1_760_000_100 {
		t.Fatalf("an empty address overwrote the recorded login: got (%q, %d)", stored.LastLoginIP, stored.LastLoginAt)
	}
}
