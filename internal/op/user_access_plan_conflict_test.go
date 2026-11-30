package op

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
	"gorm.io/gorm"
)

// 用户方案保存的乐观并发回归。三库同一套断言：
//
//	OCT_TEST_DB_TYPE=mysql    OCT_TEST_DB_DSN='user:pass@tcp(127.0.0.1:3306)/octopus?charset=utf8mb4&parseTime=True&loc=Local' go test ./internal/op -run TestUserPatchPlan -count=1
//	OCT_TEST_DB_TYPE=postgres OCT_TEST_DB_DSN='host=127.0.0.1 user=pg password=pg dbname=octopus sslmode=disable' go test ./internal/op -run TestUserPatchPlan -count=1
//	go test ./internal/op -run TestUserPatchPlan -count=1   # 默认 sqlite(WAL)
//
// 种子档只有 vip/svip/ssvip（migrate/004.go:24–27），且删掉不会自动补种
// （access_plan.go:1915–1921 只在完全没有方案时才种），所以并发用例每轮自建唯一 slug。
func setupPlanConflictTest(t *testing.T) context.Context {
	t.Helper()
	if err := initTestDB(filepath.Join(t.TempDir(), "octopus.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	ctx := context.Background()
	if err := accessPlanRefreshCache(ctx); err != nil {
		t.Fatalf("refresh plan cache: %v", err)
	}
	return ctx
}

func testStrPtr(v string) *string { return &v }
func testIntPtr(v int) *int       { return &v }
func testIntsPtr(v ...int) *[]int { return &v }

func planConflictUser(t *testing.T, ctx context.Context, name string) model.User {
	t.Helper()
	user, err := UserCreate(model.UserCreateRequest{
		Username: name, Password: "p@ssw0rd",
		Role: model.UserRoleUser, Status: model.UserStatusActive,
	}, ctx)
	if err != nil {
		t.Fatalf("create user %s: %v", name, err)
	}
	return user
}

func planConflictSeeded(t *testing.T, ctx context.Context, slug string) model.AccessPlan {
	t.Helper()
	var plan model.AccessPlan
	if err := db.GetDB().WithContext(ctx).Where("slug = ?", slug).Take(&plan).Error; err != nil {
		t.Fatalf("load seeded plan %q: %v", slug, err)
	}
	return plan
}

// planConflictNewPlan 每轮新建一个唯一 slug 的方案（种子档删了不会自己回来）。
func planConflictNewPlan(t *testing.T, ctx context.Context, slug string) model.AccessPlan {
	t.Helper()
	plan := &model.AccessPlan{Slug: slug, DisplayName: slug, Enabled: true}
	if err := AccessPlanCreate(plan, ctx); err != nil {
		t.Fatalf("create plan %q: %v", slug, err)
	}
	if err := accessPlanRefreshCache(ctx); err != nil {
		t.Fatalf("refresh after create %q: %v", slug, err)
	}
	return *plan
}

func userBindings(t *testing.T, userID int) []model.UserAccessPlan {
	t.Helper()
	var rows []model.UserAccessPlan
	if err := db.GetDB().Where("user_id = ?", userID).Find(&rows).Error; err != nil {
		t.Fatalf("load bindings: %v", err)
	}
	return rows
}

// userRowFromDB 直查 users（UserGet 走缓存，不能验落库结果）。
func userRowFromDB(t *testing.T, userID int) (note string, master int) {
	t.Helper()
	var row struct {
		Note                string
		DefaultAccessPlanID int
	}
	if err := db.GetDB().Model(&model.User{}).Select("note", "default_access_plan_id").
		Where("id = ?", userID).Take(&row).Error; err != nil {
		t.Fatalf("load user row: %v", err)
	}
	return strings.TrimSpace(row.Note), row.DefaultAccessPlanID
}

func seedRaceTable(t *testing.T) {
	t.Helper()
	if err := db.GetDB().Exec("CREATE TABLE IF NOT EXISTS test_plan_race (id INTEGER PRIMARY KEY, v INTEGER)").Error; err != nil {
		t.Fatalf("create race table: %v", err)
	}
	var cnt int64
	_ = db.GetDB().Table("test_plan_race").Where("id = 1").Count(&cnt).Error
	if cnt == 0 {
		if err := db.GetDB().Exec("INSERT INTO test_plan_race (id, v) VALUES (1, 0)").Error; err != nil {
			t.Fatalf("seed race row: %v", err)
		}
	}
}

func assertNoDBKeywordError(t *testing.T, round int, err error) {
	t.Helper()
	if err == nil {
		return
	}
	msg := strings.ToLower(err.Error())
	for _, bad := range []string{"locked", "busy", "deadlock", "lock wait timeout"} {
		if strings.Contains(msg, bad) {
			t.Fatalf("round %d: db-level error leaked: %v", round, err)
		}
	}
}

// 1) 契约：只带 expected_*、不动方案 → 直接拒。
func TestUserPatchPlanRejectsExpectationWithoutPlans(t *testing.T) {
	ctx := setupPlanConflictTest(t)
	user := planConflictUser(t, ctx, "expect-only")
	_, err := UserPatch(model.UserPatchRequest{
		ID: user.ID, Note: testStrPtr("x"), ExpectedDefaultAccessPlanID: testIntPtr(0),
	}, 1, ctx)
	if err == nil || !strings.Contains(err.Error(), "expected access plan fields") {
		t.Fatalf("want contract error, got %v", err)
	}
}

// 2) 陈旧期望 → 409，整条回滚（落库结果直查 DB，不走 UserGet 缓存）。
func TestUserPatchPlanConflictRollsBackEverything(t *testing.T) {
	ctx := setupPlanConflictTest(t)
	user := planConflictUser(t, ctx, "conflict-rollback")
	vip, svip := planConflictSeeded(t, ctx, "vip"), planConflictSeeded(t, ctx, "svip")
	if err := UserAccessPlanSet(user.ID, []int{vip.ID}, vip.ID, ctx); err != nil {
		t.Fatalf("seed plans: %v", err)
	}
	if err := UserAccessPlanSet(user.ID, []int{vip.ID, svip.ID}, svip.ID, ctx); err != nil {
		t.Fatalf("other writer: %v", err)
	}
	_, err := UserPatch(model.UserPatchRequest{
		ID: user.ID, Note: testStrPtr("只改备注"),
		AccessPlanIDs:               testIntsPtr(vip.ID),
		DefaultAccessPlanID:         testIntPtr(vip.ID),
		ExpectedAccessPlanIDs:       testIntsPtr(vip.ID),
		ExpectedDefaultAccessPlanID: testIntPtr(vip.ID),
	}, 1, ctx)
	if !errors.Is(err, ErrAccessPlanConflict) {
		t.Fatalf("want ErrAccessPlanConflict, got %v", err)
	}
	note, master := userRowFromDB(t, user.ID)
	if note != "" {
		t.Fatalf("note must not be written on conflict, got %q", note)
	}
	if master != svip.ID {
		t.Fatalf("master column must stay %d, got %d", svip.ID, master)
	}
	if rows := userBindings(t, user.ID); len(rows) != 2 {
		t.Fatalf("bindings must be untouched (2), got %d", len(rows))
	}
}

// 3) 空绑定用户：主档按落库列算。两个方向各自重造旧态。
func TestUserPatchPlanEmptyBindingUsesStoredMaster(t *testing.T) {
	ctx := setupPlanConflictTest(t)
	vip := planConflictSeeded(t, ctx, "vip")
	seed := func(name string) model.User {
		user := planConflictUser(t, ctx, name)
		if err := db.GetDB().Where("user_id = ?", user.ID).Delete(&model.UserAccessPlan{}).Error; err != nil {
			t.Fatalf("clear bindings: %v", err)
		}
		if err := db.GetDB().Model(&model.User{}).Where("id = ?", user.ID).
			UpdateColumn("default_access_plan_id", vip.ID).Error; err != nil {
			t.Fatalf("seed master column: %v", err)
		}
		if err := accessPlanRefreshCache(ctx); err != nil {
			t.Fatalf("refresh: %v", err)
		}
		if rows := userBindings(t, user.ID); len(rows) != 0 {
			t.Fatalf("fixture: want zero bindings, got %d", len(rows))
		}
		return user
	}

	// 3a) 期望主档 = 落库列 → 通过。
	okUser := seed("empty-binding-ok")
	if _, err := UserPatch(model.UserPatchRequest{
		ID: okUser.ID,
		AccessPlanIDs:               testIntsPtr(vip.ID),
		DefaultAccessPlanID:         testIntPtr(vip.ID),
		ExpectedAccessPlanIDs:       testIntsPtr(),
		ExpectedDefaultAccessPlanID: testIntPtr(vip.ID),
	}, 1, ctx); err != nil {
		t.Fatalf("expected stored master %d must pass, got %v", vip.ID, err)
	}

	// 3b) 另一个用户重建同样的旧态，期望主档 = 0 → 409。
	badUser := seed("empty-binding-conflict")
	if _, err := UserPatch(model.UserPatchRequest{
		ID: badUser.ID,
		AccessPlanIDs:               testIntsPtr(vip.ID),
		DefaultAccessPlanID:         testIntPtr(vip.ID),
		ExpectedAccessPlanIDs:       testIntsPtr(),
		ExpectedDefaultAccessPlanID: testIntPtr(0),
	}, 1, ctx); !errors.Is(err, ErrAccessPlanConflict) {
		t.Fatalf("want conflict for expected master 0, got %v", err)
	}
}

// 4) 多条默认标记：读端取 ID 最大的那条。正反例各自重造旧态。
func TestUserPatchPlanMultipleDefaultsUseHighestID(t *testing.T) {
	ctx := setupPlanConflictTest(t)
	vip, svip := planConflictSeeded(t, ctx, "vip"), planConflictSeeded(t, ctx, "svip")
	low, high := vip, svip
	if low.ID > high.ID {
		low, high = high, low
	}
	ids := []int{low.ID, high.ID}
	seed := func(name string) model.User {
		user := planConflictUser(t, ctx, name)
		rows := []model.UserAccessPlan{
			{UserID: user.ID, AccessPlanID: low.ID, IsDefault: true},
			{UserID: user.ID, AccessPlanID: high.ID, IsDefault: true},
		}
		if err := db.GetDB().Create(&rows).Error; err != nil {
			t.Fatalf("seed double default: %v", err)
		}
		if err := accessPlanRefreshCache(ctx); err != nil {
			t.Fatalf("refresh: %v", err)
		}
		return user
	}

	okUser := seed("multi-default-ok")
	if _, err := UserPatch(model.UserPatchRequest{
		ID: okUser.ID, AccessPlanIDs: testIntsPtr(ids...),
		DefaultAccessPlanID:         testIntPtr(high.ID),
		ExpectedAccessPlanIDs:       testIntsPtr(ids...),
		ExpectedDefaultAccessPlanID: testIntPtr(high.ID),
	}, 1, ctx); err != nil {
		t.Fatalf("reader derives master=%d, same rule must pass: %v", high.ID, err)
	}

	badUser := seed("multi-default-conflict")
	if _, err := UserPatch(model.UserPatchRequest{
		ID: badUser.ID, AccessPlanIDs: testIntsPtr(ids...),
		DefaultAccessPlanID:         testIntPtr(high.ID),
		ExpectedAccessPlanIDs:       testIntsPtr(ids...),
		ExpectedDefaultAccessPlanID: testIntPtr(low.ID),
	}, 1, ctx); !errors.Is(err, ErrAccessPlanConflict) {
		t.Fatalf("want conflict for non-derived master %d, got %v", low.ID, err)
	}
}

// 6) 确定性：库里的档变了但缓存没刷（模拟别的实例删/停 + 本进程刷新失败）→ 必须查库拒绝。
func TestUserPatchPlanValidatesAgainstDBNotCache(t *testing.T) {
	ctx := setupPlanConflictTest(t)
	user := planConflictUser(t, ctx, "db-validate")
	ssvip := planConflictSeeded(t, ctx, "ssvip")
	if err := UserAccessPlanSet(user.ID, []int{ssvip.ID}, ssvip.ID, ctx); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := db.GetDB().Model(&model.AccessPlan{}).Where("id = ?", ssvip.ID).
		UpdateColumn("enabled", false).Error; err != nil {
		t.Fatalf("disable in db: %v", err)
	}
	_, err := UserPatch(model.UserPatchRequest{
		ID: user.ID,
		AccessPlanIDs:               testIntsPtr(ssvip.ID),
		DefaultAccessPlanID:         testIntPtr(ssvip.ID),
		ExpectedAccessPlanIDs:       testIntsPtr(ssvip.ID),
		ExpectedDefaultAccessPlanID: testIntPtr(ssvip.ID),
	}, 1, ctx)
	if err == nil || !strings.Contains(err.Error(), "not found or disabled") {
		t.Fatalf("db-backed validation must reject disabled plan, got %v", err)
	}
}

// 7) AccessPlanDelete × 方案 PATCH（同一对竞态的回归）。
// 两个子用例都用闸门把写方停在「已写入、未提交」处，再用 TryLock 证明 userPlanWriteMu
// 确实被写方持有，PATCH 因此插不进「扫绑定 → 清 users 主档列 → 删档」中间。
// 覆盖：跟随主档的 Key 必须在 PATCH 换主档后拿到新档绑定；删档后不残留指向旧档的行。
func TestAccessPlanDeleteVsPlanPatchOrders(t *testing.T) {
	type fixture struct {
		ctx     context.Context
		user    model.User
		oldPlan model.AccessPlan
		newPlan model.AccessPlan
		key     model.APIKey
	}
	// 用户先只有 newPlan（主档 newPlan）；PATCH 再把 oldPlan 加进授权并立为**主档**，
	// 也就是「PATCH 往正在被删的档里加绑定 + 把 users.default_access_plan_id 指过去」。
	seed := func(t *testing.T, suffix string) fixture {
		t.Helper()
		ctx := setupPlanConflictTest(t)
		oldPlan := planConflictNewPlan(t, ctx, "tp-order-old-"+suffix)
		newPlan := planConflictNewPlan(t, ctx, "tp-order-new-"+suffix)
		user := planConflictUser(t, ctx, "order-owner-"+suffix)
		if err := UserAccessPlanSet(user.ID, []int{newPlan.ID}, newPlan.ID, ctx); err != nil {
			t.Fatalf("seed plans: %v", err)
		}
		// 跟随主人主档的 Key：PATCH 换主档时 rebuildUserKeyBindingsTx 会重写它的绑定。
		key := model.APIKey{UserID: user.ID, Name: "tp-order-key-" + suffix, APIKey: "sk-tp-order-" + suffix, Enabled: true, AccessPlanFollowsUser: true}
		if err := db.GetDB().Create(&key).Error; err != nil {
			t.Fatalf("create follow-user key: %v", err)
		}
		// Key 是建在 UserAccessPlanSet 之后的，此时它一条绑定都没有；再跑一次同一套档，
		// 让 rebuildUserKeyBindingsTx 把「跟随主档」的 newPlan 绑定物化出来，
		// 否则「被拒的 PATCH 后 Key 仍指 newPlan」这条断言什么都没验到。
		if err := UserAccessPlanSet(user.ID, []int{newPlan.ID}, newPlan.ID, ctx); err != nil {
			t.Fatalf("materialize follow-user key binding: %v", err)
		}
		if n := countSQL(t, "SELECT COUNT(*) FROM api_key_access_plans WHERE api_key_id = ? AND access_plan_id = ?", key.ID, newPlan.ID); n != 1 {
			t.Fatalf("fixture: follow-user key must start bound to %d, got %d", newPlan.ID, n)
		}
		if err := accessPlanRefreshCache(ctx); err != nil {
			t.Fatalf("refresh: %v", err)
		}
		return fixture{ctx: ctx, user: user, oldPlan: oldPlan, newPlan: newPlan, key: key}
	}
	patchAddsOldPlan := func(ctx context.Context, f fixture) error {
		_, err := UserPatch(model.UserPatchRequest{
			ID:                  f.user.ID,
			AccessPlanIDs:       testIntsPtr(f.oldPlan.ID, f.newPlan.ID),
			DefaultAccessPlanID: testIntPtr(f.oldPlan.ID),
		}, 1, ctx)
		return err
	}

	t.Run("patch-first-then-delete", func(t *testing.T) {
		f := seed(t, "pf")
		patchGate := newSyncGate()
		deleteGate := newSyncGate()
		uninstallPatchGate := installWriteGate(t, patchGate, "create", "api_key_access_plans")
		// 停在删档自己的**扫描 UPDATE**（users.default_access_plan_id = 0）之后，而不是最后删表。
		uninstallDeleteGate := installWriteGate(t, deleteGate, "update", "users")
		var wg sync.WaitGroup
		defer func() {
			patchGate.open()
			deleteGate.open()
			wg.Wait()
			uninstallPatchGate()
			uninstallDeleteGate()
		}()

		patchDone := make(chan error, 1)
		wg.Add(1)
		go func() { defer wg.Done(); patchDone <- patchAddsOldPlan(withSyncGate(f.ctx, patchGate), f) }()
		patchGate.waitParked(t) // 含 oldPlan 的绑定与 Key 绑定均已写入，事务未提交
		if userPlanWriteMu.TryLock() {
			userPlanWriteMu.Unlock()
			t.Fatal("parked UserPatch must own userPlanWriteMu")
		}
		// 未提交状态从另一个连接看出去是旧态（一条 newPlan、主档 newPlan）。
		if n := countSQL(t, "SELECT COUNT(*) FROM user_access_plans WHERE user_id = ?", f.user.ID); n != 1 {
			t.Fatalf("uncommitted patch must be invisible: want 1 binding, got %d", n)
		}
		if got := userDefaultAccessPlanID(t, f.user.ID); got != int64(f.newPlan.ID) {
			t.Fatalf("uncommitted patch must be invisible: want users.default_access_plan_id=%d, got %d", f.newPlan.ID, got)
		}

		deleteDone := make(chan error, 1)
		started := make(chan int64, 1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			started <- goroutineID()
			deleteDone <- AccessPlanDelete(f.oldPlan.ID, withSyncGate(f.ctx, deleteGate))
		}()
		deleteID := <-started
		// 确定性证据：删档这个 goroutine 确实已停在 op.AccessPlanDelete → sync.Mutex.Lock 上。
		waitBlockedOnMutex(t, deleteID, "op.AccessPlanDelete")

		patchGate.open()
		if err := <-patchDone; err != nil {
			t.Fatalf("patch: %v", err)
		}
		deleteGate.waitParked(t) // 删档已执行完「清 users.default_access_plan_id」那条扫描 UPDATE
		// 扫描（含它随后的提交）仍在共享锁里：此刻从非持锁方 TryLock 必须失败。
		if userPlanWriteMu.TryLock() {
			userPlanWriteMu.Unlock()
			t.Fatal("the delete scan UPDATE must still run under userPlanWriteMu")
		}
		// 此刻删档事务未提交，另一个连接仍看到 PATCH 刚提交的中间态：
		// 这正好证明 PATCH 确实把手上的 Key 绑定改到了正在被删的 oldPlan，并把主档列指过去。
		if n := countSQL(t, "SELECT COUNT(*) FROM api_key_access_plans WHERE api_key_id = ? AND access_plan_id = ?", f.key.ID, f.oldPlan.ID); n != 1 {
			t.Fatalf("patch must have moved the follow-user key to %d before delete, got %d", f.oldPlan.ID, n)
		}
		if got := userDefaultAccessPlanID(t, f.user.ID); got != int64(f.oldPlan.ID) {
			t.Fatalf("patch must have set users.default_access_plan_id=%d before delete, got %d", f.oldPlan.ID, got)
		}
		deleteGate.open()
		if err := <-deleteDone; err != nil {
			assertNoDBKeywordError(t, 0, err)
			t.Fatalf("delete after patch: %v", err)
		}
		if err := accessPlanRefreshCache(f.ctx); err != nil {
			t.Fatalf("refresh: %v", err)
		}
		// 终态：PATCH 写进去的 oldPlan 绑定被删档清掉；删档扫描要清的那一列归 0；
		// 跟随主档的 Key 原先被 PATCH 重写到 oldPlan，也随删档一起清掉。
		if n := countSQL(t, "SELECT COUNT(*) FROM user_access_plans WHERE user_id = ?", f.user.ID); n != 1 {
			t.Fatalf("want 1 surviving binding, got %d", n)
		}
		if n := countSQL(t, "SELECT COUNT(*) FROM user_access_plans WHERE user_id = ? AND access_plan_id = ?", f.user.ID, f.newPlan.ID); n != 1 {
			t.Fatalf("want surviving binding to %d, got %d", f.newPlan.ID, n)
		}
		if got := userDefaultAccessPlanID(t, f.user.ID); got != 0 {
			t.Fatalf("delete must clear users.default_access_plan_id, got %d", got)
		}
		if n := countSQL(t, "SELECT COUNT(*) FROM api_key_access_plans WHERE api_key_id = ? AND access_plan_id = ?", f.key.ID, f.oldPlan.ID); n != 0 {
			t.Fatalf("follow-user key binding to the deleted plan must be gone, got %d", n)
		}
		if n := countSQL(t, "SELECT COUNT(*) FROM user_access_plans WHERE access_plan_id = ?", f.oldPlan.ID); n != 0 {
			t.Fatalf("no binding may reference deleted plan %d, got %d", f.oldPlan.ID, n)
		}
	})

	t.Run("delete-first-then-patch-rejected", func(t *testing.T) {
		f := seed(t, "df")
		deleteGate := newSyncGate()
		// 停在删档自己的**扫描 UPDATE**（users.default_access_plan_id = 0）之后：这正是本用例要验的时序点。
		uninstallDeleteGate := installWriteGate(t, deleteGate, "update", "users")
		trPatch, uninstallTrace := installOrderTrace(t)
		var wg sync.WaitGroup
		defer func() {
			deleteGate.open()
			wg.Wait()
			uninstallDeleteGate()
			uninstallTrace()
		}()

		deleteDone := make(chan error, 1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			deleteDone <- AccessPlanDelete(f.oldPlan.ID, withSyncGate(f.ctx, deleteGate))
		}()
		deleteGate.waitParked(t) // 已删绑定、已清主档列，事务未提交
		if userPlanWriteMu.TryLock() {
			userPlanWriteMu.Unlock()
			t.Fatal("parked AccessPlanDelete must own userPlanWriteMu")
		}
		if n := countSQL(t, "SELECT COUNT(*) FROM access_plans WHERE id = ?", f.oldPlan.ID); n != 1 {
			t.Fatalf("uncommitted delete must be invisible: plan must stay readable, got %d", n)
		}

		patchDone := make(chan error, 1)
		started := make(chan int64, 1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			started <- goroutineID()
			patchDone <- patchAddsOldPlan(withOrderTrace(f.ctx, trPatch), f)
		}()
		patchID := <-started
		// 确定性证据：PATCH 这个 goroutine 确实已停在 op.UserPatch → sync.Mutex.Lock 上。
		waitBlockedOnMutex(t, patchID, "op.UserPatch")
		if events := trPatch.allEvents(); len(events) != 0 {
			t.Fatalf("blocked UserPatch must not have touched the DB, got %v", events)
		}

		deleteGate.open()
		if err := <-deleteDone; err != nil {
			assertNoDBKeywordError(t, 0, err)
			t.Fatalf("delete: %v", err)
		}
		// 这个顺序里 PATCH 在选档校验阶段就被缓存里的「档已删」挡下，根本没进事务、没碰数据库，
		// 所以不再等它的 trace；上面的栈证据已证明它当时确实被锁挡在 op.UserPatch 里。
		err := <-patchDone
		if err == nil || !strings.Contains(err.Error(), "not found or disabled") {
			t.Fatalf("patch must be rejected once the plan is gone, got %v", err)
		}
		if n := countSQL(t, "SELECT COUNT(*) FROM user_access_plans WHERE user_id = ?", f.user.ID); n != 1 {
			t.Fatalf("want 1 binding after rollback, got %d", n)
		}
		if got := userDefaultAccessPlanID(t, f.user.ID); got != int64(f.newPlan.ID) {
			t.Fatalf("want users.default_access_plan_id=%d after rollback, got %d", f.newPlan.ID, got)
		}
		if n := countSQL(t, "SELECT COUNT(*) FROM api_key_access_plans WHERE api_key_id = ? AND access_plan_id = ?", f.key.ID, f.newPlan.ID); n != 1 {
			t.Fatalf("follow-user key must stay on %d, got %d", f.newPlan.ID, n)
		}
		if n := countSQL(t, "SELECT COUNT(*) FROM access_plans WHERE id = ?", f.oldPlan.ID); n != 0 {
			t.Fatalf("plan %d must be deleted, got %d", f.oldPlan.ID, n)
		}
	})
}

// 8) 同步屏障并发：停档 vs 保存。错误不吞，且断言最终写入状态：
// 保存成功 → 绑定/主档/备注必须等于请求值；保存失败 → 旧态原样（整条回滚）。
func TestUserPatchPlanDisabledPlanNotWrittenUnderRace(t *testing.T) {
	ctx := setupPlanConflictTest(t)
	for i := 0; i < 20; i++ {
		plan := planConflictNewPlan(t, ctx, fmt.Sprintf("tp-race-dis-%d", i))
		user := planConflictUser(t, ctx, "race-disable-"+strconv.Itoa(i))
		if err := UserAccessPlanSet(user.ID, []int{plan.ID}, plan.ID, ctx); err != nil {
			t.Fatalf("round %d seed: %v", i, err)
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		var patchErr, updateErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, patchErr = UserPatch(model.UserPatchRequest{
				ID: user.ID, Note: testStrPtr("n"),
				AccessPlanIDs:               testIntsPtr(plan.ID),
				DefaultAccessPlanID:         testIntPtr(plan.ID),
				ExpectedAccessPlanIDs:       testIntsPtr(plan.ID),
				ExpectedDefaultAccessPlanID: testIntPtr(plan.ID),
			}, 1, ctx)
		}()
		go func() {
			defer wg.Done()
			<-start
			full := plan
			full.Enabled = false
			updateErr = AccessPlanUpdate(&full, ctx)
		}()
		close(start)
		wg.Wait()

		if updateErr != nil {
			t.Fatalf("round %d: disable failed: %v", i, updateErr)
		}
		if err := accessPlanRefreshCache(ctx); err != nil {
			t.Fatalf("round %d refresh: %v", i, err)
		}
		var stored model.AccessPlan
		if err := db.GetDB().Where("id = ?", plan.ID).Take(&stored).Error; err != nil {
			t.Fatalf("round %d load plan: %v", i, err)
		}
		if stored.Enabled {
			t.Fatalf("round %d: plan must end disabled", i)
		}
		note, master := userRowFromDB(t, user.ID)
		rows := userBindings(t, user.ID)
		if patchErr == nil {
			if len(rows) != 1 || rows[0].AccessPlanID != plan.ID || !rows[0].IsDefault {
				t.Fatalf("round %d: success must write requested binding, got %+v", i, rows)
			}
			if master != plan.ID || note != "n" {
				t.Fatalf("round %d: success must write master/note, got %d %q", i, master, note)
			}
		} else {
			if !errors.Is(patchErr, ErrAccessPlanConflict) && !strings.Contains(patchErr.Error(), "not found or disabled") {
				t.Fatalf("round %d: unexpected patch error %v", i, patchErr)
			}
			assertNoDBKeywordError(t, i, patchErr)
			if len(rows) != 1 || rows[0].AccessPlanID != plan.ID || !rows[0].IsDefault {
				t.Fatalf("round %d: failure must leave old bindings, got %+v", i, rows)
			}
			if master != plan.ID || note != "" {
				t.Fatalf("round %d: failure must leave master/note untouched, got %d %q", i, master, note)
			}
		}
	}
}

// 9) SQLite 写锁竞争：外部事务写入后停在未提交处，保存必须等到它提交（而不是 BUSY_SNAPSHOT 失败），
// 且 PATCH 在 SQLite 上的首条事务语句必须是写（no-op users UPDATE）；其它方言不强制该顺序。
func TestUserPatchPlanWaitsForForeignWriter(t *testing.T) {
	ctx := setupPlanConflictTest(t)
	user := planConflictUser(t, ctx, "foreign-writer")
	vip := planConflictSeeded(t, ctx, "vip")
	if err := UserAccessPlanSet(user.ID, []int{vip.ID}, vip.ID, ctx); err != nil {
		t.Fatalf("seed: %v", err)
	}
	seedRaceTable(t)

	tr, uninstallTrace := installOrderTrace(t)
	tctx := withOrderTrace(ctx, tr)

	writer := db.GetDB().Begin()
	if err := writer.Exec("UPDATE test_plan_race SET v = v + 1 WHERE id = 1").Error; err != nil {
		_ = writer.Rollback()
		uninstallTrace()
		t.Fatalf("foreign write: %v", err)
	}
	// 到这里：外部事务已成功写入、仍未提交（SQLite 上写锁在手）。
	patchDone := make(chan error, 1)
	joined := false
	// 清理次序：先回滚/释放外部事务，再 join PATCH worker，最后才卸载回调。
	defer func() {
		_ = writer.Rollback() // 已提交时是空操作
		if !joined {
			<-patchDone
		}
		uninstallTrace()
	}()

	go func() {
		// 本用例考察「首条语句是写 + 外部写者不把它打成 BUSY_SNAPSHOT」，不涉及期望值语义
		// （期望值/409 由 TestUserPatchPlan* 其它用例覆盖），故不带 expected_*，避免夹具差异干扰。
		_, err := UserPatch(model.UserPatchRequest{
			ID: user.ID, Note: testStrPtr("n"),
			AccessPlanIDs:       testIntsPtr(vip.ID),
			DefaultAccessPlanID: testIntPtr(vip.ID),
		}, 1, tctx)
		patchDone <- err
	}()

	// trace 在语句执行前触发：此刻 PATCH 已进它的事务、首条语句已确定，而外部写者被我们
	// 故意留着未提交。用它只断言「首条语句是写」（这才是 SQLite 上避免 BUSY_SNAPSHOT 的依据），
	// 不把时序当成「已在写锁上竞争」的证明。
	waitTrace(t, tr, "UserPatch")
	if testDialectName() == "sqlite" {
		if got := tr.firstEvent(); got != "update:users" {
			t.Fatalf("sqlite: first in-transaction statement must be the write-first probe, got %q (all=%v)", got, tr.allEvents())
		}
		// 写者仍持写锁：此刻 PATCH 已持计划锁，等它写完才能继续。
		if userPlanWriteMu.TryLock() {
			userPlanWriteMu.Unlock()
			t.Fatal("sqlite: patch must own userPlanWriteMu once it is inside its transaction")
		}
	} else {
		// MySQL/PG：选档那条查询必须是 SELECT ... FOR UPDATE（而不是普通查询）。
		// 它前面还有存在性检查的查询，所以要等 access_plans 的 SQL 被记录后再断言。
		waitTraceSQL(t, tr, "access_plans:")
		waitTraceSQL(t, tr, "for update")
	}

	if err := writer.Commit().Error; err != nil {
		t.Fatalf("commit foreign write: %v", err)
	}
	if err := <-patchDone; err != nil {
		joined = true
		assertNoDBKeywordError(t, 0, err)
		t.Fatalf("save must survive a foreign writer, got %v", err)
	}
	joined = true
	note, master := userRowFromDB(t, user.ID)
	if note != "n" || master != vip.ID {
		t.Fatalf("want note=n master=%d, got %q %d", vip.ID, note, master)
	}
	if rows := userBindings(t, user.ID); len(rows) != 1 || rows[0].AccessPlanID != vip.ID || !rows[0].IsDefault {
		t.Fatalf("want single default binding %d, got %+v", vip.ID, rows)
	}
}

// 10) 高频无关写（压力）：本用例只有一个写方案的人，任何错误（含 409）都是 bug。
func TestUserPatchPlanSurvivesUnrelatedWriteHammer(t *testing.T) {
	ctx := setupPlanConflictTest(t)
	user := planConflictUser(t, ctx, "hammer")
	vip := planConflictSeeded(t, ctx, "vip")
	if err := UserAccessPlanSet(user.ID, []int{vip.ID}, vip.ID, ctx); err != nil {
		t.Fatalf("seed: %v", err)
	}
	seedRaceTable(t)

	var writes, writerErrs int64
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				if err := db.GetDB().Exec("UPDATE test_plan_race SET v = v + 1 WHERE id = 1").Error; err != nil {
					atomic.AddInt64(&writerErrs, 1)
					continue
				}
				atomic.AddInt64(&writes, 1)
			}
		}
	}()

	for i := 0; i < 20; i++ {
		_, err := UserPatch(model.UserPatchRequest{
			ID: user.ID, Note: testStrPtr("n"),
			AccessPlanIDs:               testIntsPtr(vip.ID),
			DefaultAccessPlanID:         testIntPtr(vip.ID),
			ExpectedAccessPlanIDs:       testIntsPtr(vip.ID),
			ExpectedDefaultAccessPlanID: testIntPtr(vip.ID),
		}, 1, ctx)
		if err != nil {
			close(stop)
			<-done
			t.Fatalf("round %d: want success (no plan competition), got %v", i, err)
		}
	}
	close(stop)
	<-done

	if n := atomic.LoadInt64(&writerErrs); n != 0 {
		t.Fatalf("background writer failed %d times", n)
	}
	if atomic.LoadInt64(&writes) == 0 {
		t.Fatal("background writer never wrote; the test proves nothing")
	}
	if rows := userBindings(t, user.ID); len(rows) != 1 || rows[0].AccessPlanID != vip.ID || !rows[0].IsDefault {
		t.Fatalf("final bindings wrong: %+v", rows)
	}
}

// ---- 单进程「方案 PATCH × 删用户」回归：闸门停在已写入未提交处 + TryLock 证明持锁 ----

func patchUserPlan(ctx context.Context, userID, planID int) error {
	_, err := UserPatch(model.UserPatchRequest{
		ID: userID, AccessPlanIDs: testIntsPtr(planID), DefaultAccessPlanID: testIntPtr(planID),
	}, 1, ctx)
	return err
}

// countSQL 直查计数（不经缓存、不用模型语义）。
func countSQL(t *testing.T, query string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := db.GetDB().Raw(query, args...).Scan(&n).Error; err != nil {
		t.Fatalf("count %q: %v", query, err)
	}
	return n
}

func containsEvent(events []string, want string) bool {
	for _, e := range events {
		if e == want {
			return true
		}
	}
	return false
}

type syncGateKey struct{}

// syncGate 把「已经写进事务、还没提交」的那条语句停住。
type syncGate struct {
	parked   chan struct{}
	release  chan struct{}
	parkOnce sync.Once
	openOnce sync.Once
}

func newSyncGate() *syncGate {
	return &syncGate{parked: make(chan struct{}), release: make(chan struct{})}
}

func (g *syncGate) open() { g.openOnce.Do(func() { close(g.release) }) }

// waitParked 等有语句停在闸门上；5s 只是看门狗，不作断言依据。
func (g *syncGate) waitParked(t *testing.T) {
	t.Helper()
	select {
	case <-g.parked:
	case <-time.After(5 * time.Second):
		g.open()
		t.Fatal("watchdog: gated write never parked")
	}
}

func withSyncGate(ctx context.Context, g *syncGate) context.Context {
	return context.WithValue(ctx, syncGateKey{}, g)
}

var callbackSeq int64

func nextCallbackName(prefix string) string {
	return fmt.Sprintf("%s_%d", prefix, atomic.AddInt64(&callbackSeq, 1))
}

func testDialectName() string {
	if handle := db.GetDB(); handle != nil && handle.Dialector != nil {
		return handle.Dialector.Name()
	}
	return ""
}

// installWriteGate 在指定表的写语句执行成功之后（事务仍开着）停住；
// 只拦 context 里带同一个 gate 的调用，不影响其它测试与后台写。
func installWriteGate(t *testing.T, g *syncGate, op, table string) func() {
	t.Helper()
	return installNthWriteGate(t, g, op, table, 0)
}

// installNthWriteGate 同 installWriteGate，但跳过前 skip 条命中该表该操作的语句：
// 用于「SQLite 首写探测也写在 users 上」那种情况，精确定位到绑定写完后的那条写。
func installNthWriteGate(t *testing.T, g *syncGate, op, table string, skip int) func() {
	t.Helper()
	cb := db.GetDB().Callback()
	name := nextCallbackName("test:write_gate")
	var seen int64
	park := func(tx *gorm.DB) {
		if tx.Error != nil {
			return // 只在写语句成功后停靠
		}
		if tx.Statement.Context == nil || tx.Statement.Context.Value(syncGateKey{}) != g || tx.Statement.Table != table {
			return
		}
		if n := atomic.AddInt64(&seen, 1); n <= int64(skip) {
			return // 跳过前面的同表同操作写入
		}
		g.parkOnce.Do(func() { close(g.parked) })
		<-g.release
	}
	switch op {
	case "create":
		_ = cb.Create().After("gorm:create").Register(name, park)
	case "update":
		_ = cb.Update().After("gorm:update").Register(name, park)
	case "delete":
		_ = cb.Delete().After("gorm:delete").Register(name, park)
	default:
		t.Fatalf("installWriteGate: unknown op %q", op)
	}
	return func() {
		_ = cb.Create().Remove(name)
		_ = cb.Update().Remove(name)
		_ = cb.Delete().Remove(name)
	}
}

type orderTraceKey struct{}

// orderTrace 记录带 trace 的 context 里每一条语句（表名:操作）。
type orderTrace struct {
	mu      sync.Mutex
	events  []string
	queries []string
	first   chan struct{}
	once    sync.Once
}

func (o *orderTrace) record(e string) {
	o.mu.Lock()
	o.events = append(o.events, e)
	o.mu.Unlock()
	o.once.Do(func() { close(o.first) })
}

func (o *orderTrace) firstEvent() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.events) == 0 {
		return ""
	}
	return o.events[0]
}

func (o *orderTrace) allEvents() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := make([]string, len(o.events))
	copy(out, o.events)
	return out
}

func withOrderTrace(ctx context.Context, tr *orderTrace) context.Context {
	return context.WithValue(ctx, orderTraceKey{}, tr)
}

func (o *orderTrace) recordSQL(q string) {
	o.mu.Lock()
	o.queries = append(o.queries, q)
	o.mu.Unlock()
}

func (o *orderTrace) sqlJoined() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return strings.Join(o.queries, " | ")
}

// installOrderTrace 只记录带 trace 的 context 的语句顺序，用于「首条语句必须是写」断言。
func installOrderTrace(t *testing.T) (*orderTrace, func()) {
	t.Helper()
	tr := &orderTrace{first: make(chan struct{})}
	cb := db.GetDB().Callback()
	rec := func(op string) func(*gorm.DB) {
		return func(tx *gorm.DB) {
			if tx.Statement.Context == nil || tx.Statement.Context.Value(orderTraceKey{}) != tr {
				return
			}
			tr.record(op + ":" + tx.Statement.Table)
		}
	}
	// 每个回调必须用**不同名字**：同名注册在 gorm 内部会互相干扰（实测：装在 Query 链上时
	// Model(&User{}).Where(...).Count 会扫出 0），并且 Remove 只能按名移除，同名清不干净。
	names := make([]struct {
		proc string
		name string
	}, 0, 6)
	reg := func(proc, phase, hook string, fn func(*gorm.DB)) {
		name := nextCallbackName("test:order_trace_" + proc + "_" + phase)
		var err error
		switch proc {
		case "query":
			if phase == "before" { err = cb.Query().Before(hook).Register(name, fn) } else { err = cb.Query().After(hook).Register(name, fn) }
		case "create":
			if phase == "before" { err = cb.Create().Before(hook).Register(name, fn) } else { err = cb.Create().After(hook).Register(name, fn) }
		case "update":
			if phase == "before" { err = cb.Update().Before(hook).Register(name, fn) } else { err = cb.Update().After(hook).Register(name, fn) }
		case "delete":
			if phase == "before" { err = cb.Delete().Before(hook).Register(name, fn) } else { err = cb.Delete().After(hook).Register(name, fn) }
		}
		if err != nil {
			t.Fatalf("register trace hook %s: %v", name, err)
		}
		names = append(names, struct {
			proc string
			name string
		}{proc: proc, name: name})
	}
	for _, op := range []string{"query", "create", "update", "delete"} {
		op := op
		reg(op, "before", "gorm:"+op, rec(op))
	}
	// 记录真正执行的查询语句（After 才有 SQL 文本），用来区分 SELECT ... FOR UPDATE 与普通查询。
	reg("query", "after", "gorm:query", func(tx *gorm.DB) {
		if tx.Statement.Context == nil || tx.Statement.Context.Value(orderTraceKey{}) != tr {
			return
		}
		if tx.Statement.Table != "access_plans" {
			return
		}
		tr.recordSQL(tx.Statement.Table + ":" + tx.Statement.SQL.String())
	})
	return tr, func() {
		for _, h := range names {
			var err error
			switch h.proc {
			case "query":
				err = cb.Query().Remove(h.name)
			case "create":
				err = cb.Create().Remove(h.name)
			case "update":
				err = cb.Update().Remove(h.name)
			case "delete":
				err = cb.Delete().Remove(h.name)
			}
			if err != nil {
				t.Logf("remove trace hook %s: %v", h.name, err)
			}
		}
	}
}

// 11) 方案 PATCH × 删用户（同一对竞态的回归）。两个子用例都用闸门把写方停在
// 「已写入、未提交」处，再用 TryLock 证明 userPlanWriteMu 被写方持有。
// 删在先：PATCH 必须报「用户不存在」并且一行绑定也不能留下；
// PATCH 在先：删除必须把绑定全清干净，不留孤儿行。
func TestUserDeleteVsPlanPatchOrders(t *testing.T) {
	t.Run("delete-first", func(t *testing.T) {
		ctx := setupPlanConflictTest(t)
		plan := planConflictNewPlan(t, ctx, "tp-del-first")
		user := planConflictUser(t, ctx, "del-first")
		if err := UserAccessPlanSet(user.ID, []int{plan.ID}, plan.ID, ctx); err != nil {
			t.Fatalf("seed: %v", err)
		}
		// 停在 UserDelete 提交前的最后一条写（DELETE users）。
		deleteGate := newSyncGate()
		uninstallDeleteGate := installWriteGate(t, deleteGate, "delete", "users")
		trPatch, uninstallTrace := installOrderTrace(t)
		var wg sync.WaitGroup
		defer func() {
			deleteGate.open()
			wg.Wait()
			uninstallDeleteGate()
			uninstallTrace()
		}()

		deleteDone := make(chan error, 1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			deleteDone <- UserDelete(user.ID, 1, withSyncGate(ctx, deleteGate))
		}()
		deleteGate.waitParked(t) // 绑定已删、users 即将删除，事务未提交
		if userPlanWriteMu.TryLock() {
			userPlanWriteMu.Unlock()
			t.Fatal("parked UserDelete must own userPlanWriteMu")
		}
		// 未提交：另一个连接仍能看到这个用户。
		if n := countSQL(t, "SELECT COUNT(*) FROM users WHERE id = ?", user.ID); n != 1 {
			t.Fatalf("uncommitted delete must be invisible, got %d rows", n)
		}

		patchDone := make(chan error, 1)
		started := make(chan int64, 1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			started <- goroutineID()
			patchDone <- patchUserPlan(withOrderTrace(ctx, trPatch), user.ID, plan.ID)
		}()
		patchID := <-started
		waitBlockedOnMutex(t, patchID, "op.UserPatch")
		if events := trPatch.allEvents(); len(events) != 0 {
			t.Fatalf("blocked UserPatch must not have touched the DB, got %v", events)
		}

		deleteGate.open()
		if err := <-deleteDone; err != nil {
			assertNoDBKeywordError(t, 0, err)
			t.Fatalf("delete: %v", err)
		}
		waitTrace(t, trPatch, "UserPatch")
		err := <-patchDone
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("user %d not found", user.ID)) {
			t.Fatalf("patch after delete must fail with the missing-user error, got %v", err)
		}
		assertNoDBKeywordError(t, 0, err)
		if n := countSQL(t, "SELECT COUNT(*) FROM users WHERE id = ?", user.ID); n != 0 {
			t.Fatalf("user must stay deleted, got %d rows", n)
		}
		if n := countSQL(t, "SELECT COUNT(*) FROM user_access_plans WHERE user_id = ?", user.ID); n != 0 {
			t.Fatalf("no binding may survive for a deleted user, got %d", n)
		}
	})

	t.Run("patch-first", func(t *testing.T) {
		ctx := setupPlanConflictTest(t)
		plan := planConflictNewPlan(t, ctx, "tp-patch-first")
		user := planConflictUser(t, ctx, "patch-first")
		// 只带计划字段的 PATCH 在 SQLite 上会先执行一次写探测（update:users），之后才写绑定；
		// 所以要跳过探测，停在「绑定写完后的那条 users 写入」（MySQL/PG 无探测，skip=0）。
		patchGate := newSyncGate()
		skipUsersWrites := 0
		if testDialectName() == "sqlite" {
			skipUsersWrites = 1
		}
		uninstallPatchGate := installNthWriteGate(t, patchGate, "update", "users", skipUsersWrites)
		trPatch, uninstallPatchTrace := installOrderTrace(t)
		trDelete, uninstallDeleteTrace := installOrderTrace(t)
		var wg sync.WaitGroup
		defer func() {
			patchGate.open()
			wg.Wait()
			uninstallPatchGate()
			uninstallPatchTrace()
			uninstallDeleteTrace()
		}()

		patchDone := make(chan error, 1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			patchDone <- patchUserPlan(withOrderTrace(withSyncGate(ctx, patchGate), trPatch), user.ID, plan.ID)
		}()
		patchGate.waitParked(t) // 绑定已写入、主档列刚更新，事务未提交
		if userPlanWriteMu.TryLock() {
			userPlanWriteMu.Unlock()
			t.Fatal("parked UserPatch must own userPlanWriteMu")
		}
		// 固定在「绑定写完之后的 users 写入」：事件里必须先有 create:user_access_plans，最后一条是 update:users。
		if events := trPatch.allEvents(); len(events) == 0 || events[len(events)-1] != "update:users" || !containsEvent(events, "create:user_access_plans") {
			t.Fatalf("patch gate must park on the post-binding users write, events=%v", events)
		}
		if n := countSQL(t, "SELECT COUNT(*) FROM user_access_plans WHERE user_id = ?", user.ID); n != 0 {
			t.Fatalf("uncommitted patch must be invisible, got %d rows", n)
		}

		deleteDone := make(chan error, 1)
		started := make(chan int64, 1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			started <- goroutineID()
			deleteDone <- UserDelete(user.ID, 1, withOrderTrace(ctx, trDelete))
		}()
		deleteID := <-started
		waitBlockedOnMutex(t, deleteID, "op.UserDelete")
		if events := trDelete.allEvents(); len(events) != 0 {
			t.Fatalf("blocked UserDelete must not have touched the DB, got %v", events)
		}

		patchGate.open()
		if err := <-patchDone; err != nil {
			t.Fatalf("patch: %v", err)
		}
		waitTrace(t, trDelete, "UserDelete")
		if err := <-deleteDone; err != nil {
			assertNoDBKeywordError(t, 0, err)
			t.Fatalf("delete after patch: %v", err)
		}
		if n := countSQL(t, "SELECT COUNT(*) FROM users WHERE id = ?", user.ID); n != 0 {
			t.Fatalf("user must be deleted, got %d rows", n)
		}
		if n := countSQL(t, "SELECT COUNT(*) FROM user_access_plans WHERE user_id = ?", user.ID); n != 0 {
			t.Fatalf("delete must clean bindings, got %d", n)
		}
		if n := countSQL(t, "SELECT COUNT(*) FROM user_access_plans b LEFT JOIN users u ON u.id = b.user_id WHERE u.id IS NULL"); n != 0 {
			t.Fatalf("no orphan binding may remain, got %d", n)
		}
	})
}

// userDefaultAccessPlanID 直查 users.default_access_plan_id（删档扫描要清的就是这一列）。
func userDefaultAccessPlanID(t *testing.T, userID int) int64 {
	t.Helper()
	var v int64
	if err := db.GetDB().Raw("SELECT default_access_plan_id FROM users WHERE id = ?", userID).Scan(&v).Error; err != nil {
		t.Fatalf("load users.default_access_plan_id: %v", err)
	}
	return v
}

// goroutineID 取当前 goroutine 的 ID（只用于在测试里定位那个被锁挡住的 worker）。
func goroutineID() int64 {
	buf := make([]byte, 64)
	n := runtime.Stack(buf, false)
	fields := strings.Fields(string(buf[:n]))
	if len(fields) >= 2 {
		if id, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
			return id
		}
	}
	return 0
}

// waitBlockedOnMutex 轮询全部 goroutine 栈，直到 id 对应的 goroutine 确实停在
// sync.Mutex.Lock / runtime_SemacquireMutex 上，且栈里出现 wantFunc（证明它是在
// 那个操作里等 userPlanWriteMu）。这就是「第二个操作在放锁前已到锁上」的确定性证据；
// 5s 只是看门狗，不是判定依据。
func waitBlockedOnMutex(t *testing.T, id int64, wantFunc string) {
	t.Helper()
	marker := fmt.Sprintf("goroutine %d [", id)
	deadline := time.Now().Add(5 * time.Second)
	for {
		buf := make([]byte, 1<<20)
		n := runtime.Stack(buf, true)
		for _, block := range strings.Split(string(buf[:n]), "\n\n") {
			if !strings.HasPrefix(block, marker) {
				continue
			}
			blocked := strings.Contains(block, "sync.(*Mutex).Lock") ||
				strings.Contains(block, "runtime_SemacquireMutex") ||
				strings.Contains(block, "sync.(*Mutex).lockSlow")
			if blocked && strings.Contains(block, wantFunc) {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("watchdog: goroutine %d never blocked on userPlanWriteMu inside %s; dump:\n%s", id, wantFunc, string(buf[:n]))
		}
		time.Sleep(time.Millisecond)
	}
}

// waitTrace 等第二个操作真正进事务；5s 只是看门狗。
func waitTrace(t *testing.T, tr *orderTrace, what string) {
	t.Helper()
	select {
	case <-tr.first:
	case <-time.After(5 * time.Second):
		t.Fatalf("watchdog: %s never reached the database after the gate opened", what)
	}
}

// waitTraceSQL 等某条具体 SQL 文本出现（比如选档那条 FOR UPDATE），再断言它的内容。
// 不能只等第一条语句：MySQL/PG 上它前面还有存在性检查的查询。
func waitTraceSQL(t *testing.T, tr *orderTrace, substr string) {
	t.Helper()
	needle := strings.ToLower(substr)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if strings.Contains(strings.ToLower(tr.sqlJoined()), needle) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("watchdog: no traced SQL contains %q, got %s", substr, tr.sqlJoined())
		}
		time.Sleep(time.Millisecond)
	}
}
