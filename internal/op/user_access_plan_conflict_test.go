package op

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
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

// 5) 确定性：UserPatch 必须等在 userPlanWriteMu 上（校验与写入都在锁内）。
func TestUserPatchPlanBlocksOnPlanWriteLock(t *testing.T) {
	ctx := setupPlanConflictTest(t)
	user := planConflictUser(t, ctx, "lock-blocks")
	vip := planConflictSeeded(t, ctx, "vip")
	if err := UserAccessPlanSet(user.ID, []int{vip.ID}, vip.ID, ctx); err != nil {
		t.Fatalf("seed: %v", err)
	}
	userPlanWriteMu.Lock()
	done := make(chan error, 1)
	go func() {
		_, err := UserPatch(model.UserPatchRequest{
			ID: user.ID, Note: testStrPtr("n"),
			AccessPlanIDs:               testIntsPtr(vip.ID),
			DefaultAccessPlanID:         testIntPtr(vip.ID),
			ExpectedAccessPlanIDs:       testIntsPtr(vip.ID),
			ExpectedDefaultAccessPlanID: testIntPtr(vip.ID),
		}, 1, ctx)
		done <- err
	}()
	select {
	case err := <-done:
		userPlanWriteMu.Unlock()
		t.Fatalf("UserPatch must wait for userPlanWriteMu, returned early: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	userPlanWriteMu.Unlock()
	if err := <-done; err != nil {
		t.Fatalf("after unlock want success, got %v", err)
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

// 7) 同步屏障并发：删档 vs 保存。每轮自建唯一 slug 方案；错误不吞；
// 终态断言「两个操作都结束后不存在指向已删档的绑定」。
func TestUserPatchPlanNoDanglingGrantUnderConcurrentDelete(t *testing.T) {
	ctx := setupPlanConflictTest(t)
	for i := 0; i < 20; i++ {
		plan := planConflictNewPlan(t, ctx, fmt.Sprintf("tp-race-del-%d", i))
		user := planConflictUser(t, ctx, "race-delete-"+strconv.Itoa(i))
		if err := UserAccessPlanSet(user.ID, []int{plan.ID}, plan.ID, ctx); err != nil {
			t.Fatalf("round %d seed: %v", i, err)
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		var patchErr, deleteErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, patchErr = UserPatch(model.UserPatchRequest{
				ID: user.ID,
				AccessPlanIDs:               testIntsPtr(plan.ID),
				DefaultAccessPlanID:         testIntPtr(plan.ID),
				ExpectedAccessPlanIDs:       testIntsPtr(plan.ID),
				ExpectedDefaultAccessPlanID: testIntPtr(plan.ID),
			}, 1, ctx)
		}()
		go func() { defer wg.Done(); <-start; deleteErr = AccessPlanDelete(plan.ID, ctx) }()
		close(start)
		wg.Wait()

		if deleteErr != nil {
			t.Fatalf("round %d: AccessPlanDelete failed: %v", i, deleteErr)
		}
		if patchErr != nil {
			if !errors.Is(patchErr, ErrAccessPlanConflict) && !strings.Contains(patchErr.Error(), "not found or disabled") {
				t.Fatalf("round %d: unexpected patch error %v", i, patchErr)
			}
			assertNoDBKeywordError(t, i, patchErr)
		}
		if err := accessPlanRefreshCache(ctx); err != nil {
			t.Fatalf("round %d refresh: %v", i, err)
		}
		for _, row := range userBindings(t, user.ID) {
			var cnt int64
			if err := db.GetDB().Model(&model.AccessPlan{}).Where("id = ?", row.AccessPlanID).Count(&cnt).Error; err != nil {
				t.Fatalf("round %d count: %v", i, err)
			}
			if cnt == 0 {
				t.Fatalf("round %d: dangling binding to deleted plan %d", i, row.AccessPlanID)
			}
		}
	}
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

// 9) 确定性：外部事务持写锁 200ms，期间保存必须「等」而不是以 BUSY_SNAPSHOT 失败，并验终态。
func TestUserPatchPlanWaitsForForeignWriter(t *testing.T) {
	ctx := setupPlanConflictTest(t)
	user := planConflictUser(t, ctx, "foreign-writer")
	vip := planConflictSeeded(t, ctx, "vip")
	if err := UserAccessPlanSet(user.ID, []int{vip.ID}, vip.ID, ctx); err != nil {
		t.Fatalf("seed: %v", err)
	}
	seedRaceTable(t)

	holding, committed := make(chan struct{}), make(chan struct{})
	go func() {
		tx := db.GetDB().Begin()
		if err := tx.Exec("UPDATE test_plan_race SET v = v + 1 WHERE id = 1").Error; err != nil {
			_ = tx.Rollback()
			close(holding)
			close(committed)
			return
		}
		close(holding) // 写锁已在手
		time.Sleep(200 * time.Millisecond)
		_ = tx.Commit()
		close(committed)
	}()
	<-holding

	start := time.Now()
	_, err := UserPatch(model.UserPatchRequest{
		ID: user.ID, Note: testStrPtr("n"),
		AccessPlanIDs:               testIntsPtr(vip.ID),
		DefaultAccessPlanID:         testIntPtr(vip.ID),
		ExpectedAccessPlanIDs:       testIntsPtr(vip.ID),
		ExpectedDefaultAccessPlanID: testIntPtr(vip.ID),
	}, 1, ctx)
	elapsed := time.Since(start)
	<-committed

	if err != nil {
		t.Fatalf("save must survive a foreign writer, got %v", err)
	}
	if db.GetDB().Dialector.Name() == "sqlite" && elapsed < 100*time.Millisecond {
		t.Fatalf("sqlite: returned in %v, must wait for the foreign write lock", elapsed)
	}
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
