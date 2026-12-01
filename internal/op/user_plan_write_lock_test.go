package op

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
)

// 用户-方案写入的进程内串行化回归（userPlanWriteMu）。
//
// 覆盖三条会改变「用户-方案关系」的公开写路径：建档（UserCreate）、批量授权（UserBatch 的
// set_plans，逐个走 UserAccessPlanSet）、单人授权（UserAccessPlanSet），以及方案侧的「删档
// （AccessPlanDelete） / 停用档（AccessPlanUpdate）」这两种真实交错。
//
// 断言手法沿用 user_access_plan_conflict_test.go，全部是确定性的，不靠 sleep 猜时序：
//   - 写闸门把一方停在「语句已执行、事务未提交」处；
//   - userPlanWriteMu.TryLock 证明停在闸门上的那一方确实持有这把锁；
//   - waitBlockedOnMutex 证明另一方**已经**堵在这把锁上（而不是还没跑到）；
//   - 两种可能的先后顺序各一个子用例，每种终态都给出语义断言：先提交的写生效，后到的一方
//     要么被拒、要么在别人的成果上继续，任何顺序都不留悬空绑定 / 半截账号。
//
// 三库同一套断言：
//
//	go test ./internal/op -run 'TestUserAccessPlanSet|TestUserCreate|TestUserBatch|TestAccessPlan' -count=1
//
// 只使用本地夹具：不连任何服务地址、不用密钥、不发网络请求。

// createOutcome 是一次 UserCreate 的结果，用于从 goroutine 里回传。
type createOutcome struct {
	user model.User
	err  error
}

// createUserWithPlans 按请求的档建一个人（建档 + 绑定现在是同一条事务）。
// 返回 err 而不是直接 Fatal：有的用例就是要验失败回滚。
func createUserWithPlans(t *testing.T, ctx context.Context, name string, planIDs []int, master int) (model.User, error) {
	t.Helper()
	return UserCreate(model.UserCreateRequest{
		Username:            name,
		Password:            "tp-password-123",
		Role:                model.UserRoleUser,
		Status:              model.UserStatusActive,
		AccessPlanIDs:       planIDs,
		DefaultAccessPlanID: master,
	}, ctx)
}

// assertNoOrphanBindings 全局不变量：没有任何用户档位绑定指向已不存在的用户或已不存在的档。
func assertNoOrphanBindings(t *testing.T, when string) {
	t.Helper()
	if n := countSQL(t, "SELECT COUNT(*) FROM user_access_plans b LEFT JOIN users u ON u.id = b.user_id WHERE u.id IS NULL"); n != 0 {
		t.Fatalf("%s: %d binding(s) point at a deleted user", when, n)
	}
	if n := countSQL(t, "SELECT COUNT(*) FROM user_access_plans b LEFT JOIN access_plans p ON p.id = b.access_plan_id WHERE p.id IS NULL"); n != 0 {
		t.Fatalf("%s: %d binding(s) point at a deleted plan", when, n)
	}
}

// 1) 单人授权（公开入口）必须整段在 userPlanWriteMu 内：闸门停在「绑定已写入、事务未提交」处时，
// 从非持锁方 TryLock 必须失败；松闸后绑定与主档照常落库，缓存也同步到新绑定。
func TestUserAccessPlanSetHoldsPlanWriteLock(t *testing.T) {
	ctx := setupPlanConflictTest(t)
	plan := planConflictNewPlan(t, ctx, "tp-setter-lock")
	user := planConflictUser(t, ctx, "setter-lock")

	gate := newSyncGate()
	uninstallGate := installWriteGate(t, gate, "create", "user_access_plans")
	var wg sync.WaitGroup
	defer func() {
		gate.open()
		wg.Wait()
		uninstallGate()
	}()

	done := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		done <- UserAccessPlanSet(user.ID, []int{plan.ID}, plan.ID, withSyncGate(ctx, gate))
	}()
	gate.waitParked(t) // 绑定行已写入，事务未提交
	if userPlanWriteMu.TryLock() {
		userPlanWriteMu.Unlock()
		t.Fatal("parked UserAccessPlanSet must own userPlanWriteMu")
	}
	// 未提交：另一个连接看出去还是零绑定。
	if n := countSQL(t, "SELECT COUNT(*) FROM user_access_plans WHERE user_id = ?", user.ID); n != 0 {
		t.Fatalf("uncommitted setter must be invisible, want 0 bindings, got %d", n)
	}

	gate.open()
	if err := <-done; err != nil {
		t.Fatalf("setter: %v", err)
	}
	if rows := userBindings(t, user.ID); len(rows) != 1 || rows[0].AccessPlanID != plan.ID || !rows[0].IsDefault {
		t.Fatalf("want a single default binding on %d, got %+v", plan.ID, rows)
	}
	if got := userDefaultAccessPlanID(t, user.ID); got != int64(plan.ID) {
		t.Fatalf("want users.default_access_plan_id=%d, got %d", plan.ID, got)
	}
	// 缓存重建在 lock 内、返回之前完成：返回后读端必须立刻看到这一档。
	if master, ok := userMasterPlanID(user.ID); !ok || master != plan.ID {
		t.Fatalf("plan cache must already carry the new binding after the setter returns, master=%d ok=%v", master, ok)
	}
	assertNoOrphanBindings(t, "after setter")
}

// 2) 单人授权 × 删档：两种真实顺序各一个子用例。
func TestAccessPlanDeleteVsUserAccessPlanSetOrders(t *testing.T) {
	t.Run("setter-first-then-delete", func(t *testing.T) {
		ctx := setupPlanConflictTest(t)
		plan := planConflictNewPlan(t, ctx, "tp-setter-first")
		user := planConflictUser(t, ctx, "setter-first")

		gate := newSyncGate()
		uninstallGate := installWriteGate(t, gate, "create", "user_access_plans")
		var wg sync.WaitGroup
		defer func() {
			gate.open()
			wg.Wait()
			uninstallGate()
		}()

		setterDone := make(chan error, 1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			setterDone <- UserAccessPlanSet(user.ID, []int{plan.ID}, plan.ID, withSyncGate(ctx, gate))
		}()
		gate.waitParked(t) // 绑定已写、事务未提交
		if userPlanWriteMu.TryLock() {
			userPlanWriteMu.Unlock()
			t.Fatal("parked UserAccessPlanSet must own userPlanWriteMu")
		}

		deleteDone := make(chan error, 1)
		started := make(chan int64, 1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			started <- goroutineID()
			deleteDone <- AccessPlanDelete(plan.ID, ctx)
		}()
		deleteID := <-started
		// 确定性证据：删档这个 goroutine 已停在 op.AccessPlanDelete → sync.Mutex.Lock 上，
		// 也就是它一行都还没写（所以它一定看得见 setter 提交后的绑定，并把它们清掉）。
		waitBlockedOnMutex(t, deleteID, "op.AccessPlanDelete")

		gate.open()
		if err := <-setterDone; err != nil {
			t.Fatalf("setter: %v", err)
		}
		if err := <-deleteDone; err != nil {
			assertNoDBKeywordError(t, 0, err)
			t.Fatalf("delete after setter: %v", err)
		}
		if err := accessPlanRefreshCache(ctx); err != nil {
			t.Fatalf("refresh: %v", err)
		}
		// 终态：setter 先提交的绑定被删档按「先删绑定 → 清主档列 → 删档」清干净。
		if n := countSQL(t, "SELECT COUNT(*) FROM user_access_plans WHERE user_id = ?", user.ID); n != 0 {
			t.Fatalf("delete must clear the setter's bindings, got %d", n)
		}
		if got := userDefaultAccessPlanID(t, user.ID); got != 0 {
			t.Fatalf("delete must clear users.default_access_plan_id, got %d", got)
		}
		if n := countSQL(t, "SELECT COUNT(*) FROM access_plans WHERE id = ?", plan.ID); n != 0 {
			t.Fatalf("plan %d must be gone, got %d rows", plan.ID, n)
		}
		assertNoOrphanBindings(t, "setter-first")
	})

	t.Run("delete-first-then-setter-rejected", func(t *testing.T) {
		ctx := setupPlanConflictTest(t)
		plan := planConflictNewPlan(t, ctx, "tp-setter-late")
		user := planConflictUser(t, ctx, "setter-late")

		deleteGate := newSyncGate()
		uninstallDeleteGate := installWriteGate(t, deleteGate, "update", "users")
		tr, uninstallTrace := installOrderTrace(t)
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
			deleteDone <- AccessPlanDelete(plan.ID, withSyncGate(ctx, deleteGate))
		}()
		deleteGate.waitParked(t) // 绑定已删、主档列已清，事务未提交
		if userPlanWriteMu.TryLock() {
			userPlanWriteMu.Unlock()
			t.Fatal("parked AccessPlanDelete must own userPlanWriteMu")
		}

		setterDone := make(chan error, 1)
		started := make(chan int64, 1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			started <- goroutineID()
			setterDone <- UserAccessPlanSet(user.ID, []int{plan.ID}, plan.ID, withOrderTrace(ctx, tr))
		}()
		setterID := <-started
		waitBlockedOnMutex(t, setterID, "op.UserAccessPlanSet")
		if events := tr.allEvents(); len(events) != 0 {
			t.Fatalf("a setter blocked on userPlanWriteMu must not have touched the DB, got %v", events)
		}

		deleteGate.open()
		if err := <-deleteDone; err != nil {
			assertNoDBKeywordError(t, 0, err)
			t.Fatalf("delete: %v", err)
		}
		err := <-setterDone
		if err == nil || !strings.Contains(err.Error(), "not found or disabled") {
			t.Fatalf("setter must be rejected once the plan is gone, got %v", err)
		}
		assertNoDBKeywordError(t, 0, err)
		// 一行都没写：绑定 0 条、主档保持 0。
		if n := countSQL(t, "SELECT COUNT(*) FROM user_access_plans WHERE user_id = ?", user.ID); n != 0 {
			t.Fatalf("rejected setter must not write bindings, got %d", n)
		}
		if got := userDefaultAccessPlanID(t, user.ID); got != 0 {
			t.Fatalf("rejected setter must leave users.default_access_plan_id=0, got %d", got)
		}
		assertNoOrphanBindings(t, "delete-first")
	})
}

// 3) 建档绑定失败必须把 users 行一起回滚，且不发布缓存：不留「人建好了、档没写上」的半截账号。
// 这一条是确定性的负向用例：直连库停用档但**不**刷新方案缓存，模拟「别的实例刚停用、本进程
// 缓存还没刷」——缓存口径放行，事务内 verifyUserPlanSelectionTx 必须查库拒绝。
func TestUserCreateRollsBackOnPlanFailure(t *testing.T) {
	ctx := setupPlanConflictTest(t)
	plan := planConflictNewPlan(t, ctx, "tp-create-rollback")
	if err := db.GetDB().Model(&model.AccessPlan{}).Where("id = ?", plan.ID).
		UpdateColumn("enabled", false).Error; err != nil {
		t.Fatalf("disable plan in db: %v", err)
	}
	name := "create-rollback"
	// 用「总人数不变」做回滚证据：换库重跑时不会因为同名夹具历史而误判。
	usersBefore := countSQL(t, "SELECT COUNT(*) FROM users")
	if _, err := createUserWithPlans(t, ctx, name, []int{plan.ID}, plan.ID); err == nil || !strings.Contains(err.Error(), "not found or disabled") {
		t.Fatalf("create must be rejected by the in-transaction plan check, got %v", err)
	} else {
		assertNoDBKeywordError(t, 0, err)
	}
	if usersAfter := countSQL(t, "SELECT COUNT(*) FROM users"); usersAfter != usersBefore {
		t.Fatalf("a failed create must roll the users row back, got %d -> %d rows", usersBefore, usersAfter)
	}
	if _, err := UserGetByUsername(name); err == nil {
		t.Fatal("a failed create must not publish the user to the cache")
	}
	assertNoOrphanBindings(t, "create rollback")
}

// 4) 建档 × 删档：两种真实顺序。
func TestAccessPlanDeleteVsUserCreateOrders(t *testing.T) {
	t.Run("create-first-then-delete", func(t *testing.T) {
		ctx := setupPlanConflictTest(t)
		plan := planConflictNewPlan(t, ctx, "tp-create-first")
		name := "create-first"

		gate := newSyncGate()
		uninstallGate := installWriteGate(t, gate, "create", "users")
		var wg sync.WaitGroup
		defer func() {
			gate.open()
			wg.Wait()
			uninstallGate()
		}()

		createDone := make(chan createOutcome, 1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			user, err := UserCreate(model.UserCreateRequest{
				Username: name, Password: "tp-password-123",
				Role: model.UserRoleUser, Status: model.UserStatusActive,
				AccessPlanIDs: []int{plan.ID}, DefaultAccessPlanID: plan.ID,
			}, withSyncGate(ctx, gate))
			createDone <- createOutcome{user: user, err: err}
		}()
		gate.waitParked(t) // users 行已插入，事务未提交
		if userPlanWriteMu.TryLock() {
			userPlanWriteMu.Unlock()
			t.Fatal("parked UserCreate must own userPlanWriteMu")
		}
		// 未提交：另一个连接看不到这个人（绑定更看不到）。
		if n := countSQL(t, "SELECT COUNT(*) FROM users WHERE username = ?", name); n != 0 {
			t.Fatalf("uncommitted create must be invisible, got %d rows", n)
		}

		deleteDone := make(chan error, 1)
		started := make(chan int64, 1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			started <- goroutineID()
			deleteDone <- AccessPlanDelete(plan.ID, ctx)
		}()
		deleteID := <-started
		waitBlockedOnMutex(t, deleteID, "op.AccessPlanDelete")

		gate.open()
		created := <-createDone
		if created.err != nil {
			t.Fatalf("create: %v", created.err)
		}
		if created.user.ID <= 0 || len(created.user.AccessPlanIDs) != 1 || created.user.AccessPlanIDs[0] != plan.ID {
			t.Fatalf("created user must carry the requested plan, got id=%d plans=%v", created.user.ID, created.user.AccessPlanIDs)
		}
		cached, err := UserGet(created.user.ID)
		if err != nil {
			t.Fatalf("a committed create must publish the user to the cache: %v", err)
		}
		// 缓存是读接口的口径（UserGet 不重算绑定），提交后就该带着请求里的主档，
		// 不能重算成 0 —— 否则读完立刻需要主档的调用方会以为这个人是未指派。
		if cached.DefaultAccessPlanID != plan.ID {
			t.Fatalf("cached user after a committed create must carry default plan %d, got %d", plan.ID, cached.DefaultAccessPlanID)
		}
		if err := <-deleteDone; err != nil {
			assertNoDBKeywordError(t, 0, err)
			t.Fatalf("delete after create: %v", err)
		}
		// 终态：人还在（建档先提交），删档只回收他的绑定与主档列。
		if n := countSQL(t, "SELECT COUNT(*) FROM users WHERE id = ?", created.user.ID); n != 1 {
			t.Fatalf("the created user must survive the plan delete, got %d rows", n)
		}
		if n := countSQL(t, "SELECT COUNT(*) FROM user_access_plans WHERE user_id = ?", created.user.ID); n != 0 {
			t.Fatalf("delete must clear the created bindings, got %d", n)
		}
		if got := userDefaultAccessPlanID(t, created.user.ID); got != 0 {
			t.Fatalf("delete must clear users.default_access_plan_id, got %d", got)
		}
		assertNoOrphanBindings(t, "create-first")
	})

	t.Run("delete-first-then-create-rolls-back", func(t *testing.T) {
		ctx := setupPlanConflictTest(t)
		plan := planConflictNewPlan(t, ctx, "tp-create-late")
		name := "create-late"

		deleteGate := newSyncGate()
		uninstallDeleteGate := installWriteGate(t, deleteGate, "update", "users")
		tr, uninstallTrace := installOrderTrace(t)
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
			deleteDone <- AccessPlanDelete(plan.ID, withSyncGate(ctx, deleteGate))
		}()
		deleteGate.waitParked(t) // 绑定已删、主档列已清，事务未提交
		if userPlanWriteMu.TryLock() {
			userPlanWriteMu.Unlock()
			t.Fatal("parked AccessPlanDelete must own userPlanWriteMu")
		}

		createDone := make(chan createOutcome, 1)
		started := make(chan int64, 1)
		usersBefore := countSQL(t, "SELECT COUNT(*) FROM users")
		wg.Add(1)
		go func() {
			defer wg.Done()
			started <- goroutineID()
			user, err := UserCreate(model.UserCreateRequest{
				Username: name, Password: "tp-password-123",
				Role: model.UserRoleUser, Status: model.UserStatusActive,
				AccessPlanIDs: []int{plan.ID}, DefaultAccessPlanID: plan.ID,
			}, withOrderTrace(ctx, tr))
			createDone <- createOutcome{user: user, err: err}
		}()
		createID := <-started
		waitBlockedOnMutex(t, createID, "op.UserCreate")
		if events := tr.allEvents(); len(events) != 0 {
			t.Fatalf("a create blocked on userPlanWriteMu must not have touched the DB, got %v", events)
		}

		deleteGate.open()
		if err := <-deleteDone; err != nil {
			assertNoDBKeywordError(t, 0, err)
			t.Fatalf("delete: %v", err)
		}
		created := <-createDone
		if created.err == nil || !strings.Contains(created.err.Error(), "not found or disabled") {
			t.Fatalf("create must be rejected once the plan is gone, got user=%d err=%v", created.user.ID, created.err)
		}
		assertNoDBKeywordError(t, 0, created.err)
		if usersAfter := countSQL(t, "SELECT COUNT(*) FROM users"); usersAfter != usersBefore {
			t.Fatalf("a rejected create must roll the users row back, got %d -> %d rows", usersBefore, usersAfter)
		}
		if _, err := UserGetByUsername(name); err == nil {
			t.Fatal("a rejected create must not publish the user to the cache")
		}
		assertNoOrphanBindings(t, "delete-first")
	})
}

// 5) 建档 × 停用档：启动屏障让两条写真正同时起跑，不断言谁先谁后，只断言**两种合法终态**之一：
//
//	a) 建档先拿到锁 → 成功：人、绑定（默认标记）与主档列按请求写入，缓存已发布；档随后被停用，
//	   已落库的绑定按现有政策保留（这里不改这条政策，只钉住它）；
//	b) 停用先拿到锁 → 建档被拒（事务内查库验档），users 行回滚、缓存不发布、不留绑定。
func TestUserCreateVsPlanDisableOrders(t *testing.T) {
	ctx := setupPlanConflictTest(t)
	for i := 0; i < 8; i++ {
		suffix := fmt.Sprintf("tp-cd-%d", i)
		plan := planConflictNewPlan(t, ctx, suffix)
		name := "create-disable-" + suffix

		start := make(chan struct{})
		var wg sync.WaitGroup
		var createErr, updateErr error
		var created model.User
		usersBefore := countSQL(t, "SELECT COUNT(*) FROM users")
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			created, createErr = createUserWithPlans(t, ctx, name, []int{plan.ID}, plan.ID)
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
			t.Fatalf("round %d: refresh: %v", i, err)
		}
		var stored model.AccessPlan
		if err := db.GetDB().Where("id = ?", plan.ID).Take(&stored).Error; err != nil {
			t.Fatalf("round %d: load plan: %v", i, err)
		}
		if stored.Enabled {
			t.Fatalf("round %d: the plan must end disabled", i)
		}

		userRows := countSQL(t, "SELECT COUNT(*) FROM users")
		if createErr == nil {
			if userRows != usersBefore+1 {
				t.Fatalf("round %d: a successful create must persist exactly one user row, got %d -> %d", i, usersBefore, userRows)
			}
			if created.ID <= 0 {
				t.Fatalf("round %d: a successful create must return the new user", i)
			}
			if n := countSQL(t, "SELECT COUNT(*) FROM users WHERE id = ?", created.ID); n != 1 {
				t.Fatalf("round %d: the created user row must exist, got %d", i, n)
			}
			// 「停用发生在有效写入之后」：已落库的绑定保留，主档列不动（现有语义）。
			if n := countSQL(t, "SELECT COUNT(*) FROM user_access_plans WHERE user_id = ? AND access_plan_id = ? AND is_default = ?", created.ID, plan.ID, true); n != 1 {
				t.Fatalf("round %d: the binding written before the disable must survive, got %d", i, n)
			}
			if got := userDefaultAccessPlanID(t, created.ID); got != int64(plan.ID) {
				t.Fatalf("round %d: users.default_access_plan_id must stay %d, got %d", i, plan.ID, got)
			}
			if _, err := UserGet(created.ID); err != nil {
				t.Fatalf("round %d: a successful create must publish the user cache: %v", i, err)
			}
			continue
		}
		if !strings.Contains(createErr.Error(), "not found or disabled") {
			t.Fatalf("round %d: unexpected create error: %v", i, createErr)
		}
		assertNoDBKeywordError(t, i, createErr)
		if userRows != usersBefore {
			t.Fatalf("round %d: a rejected create must roll the users row back, got %d -> %d rows", i, usersBefore, userRows)
		}
		if _, err := UserGetByUsername(name); err == nil {
			t.Fatalf("round %d: a rejected create must not publish the user cache", i)
		}
		assertNoOrphanBindings(t, fmt.Sprintf("round %d", i))
	}
}

// 6) 批量 set_plans：逐个走带锁的公开入口，每个人仍单独提交、单独报结果。
// 失败的人（已被删除的用户）既不拖累别人，也不能凭空多出绑定。
func TestUserBatchSetPlansKeepsPerUserResults(t *testing.T) {
	ctx := setupPlanConflictTest(t)
	first := planConflictNewPlan(t, ctx, "tp-batch-a")
	second := planConflictNewPlan(t, ctx, "tp-batch-b")
	one := planConflictUser(t, ctx, "batch-one")
	two := planConflictUser(t, ctx, "batch-two")
	// 真删掉一个用户来拿「确定不存在的 id」，不猜编号。
	gone := planConflictUser(t, ctx, "batch-gone")
	if err := UserDelete(gone.ID, 1, ctx); err != nil {
		t.Fatalf("delete fixture user: %v", err)
	}

	result, err := UserBatch(model.UserBatchRequest{
		IDs:                 []int{one.ID, gone.ID, two.ID},
		Action:              model.UserBatchSetPlans,
		AccessPlanIDs:       []int{first.ID, second.ID},
		DefaultAccessPlanID: first.ID,
	}, 1, ctx)
	if err != nil {
		t.Fatalf("batch: %v", err)
	}
	if len(result.Done) != 2 || result.Done[0] != one.ID || result.Done[1] != two.ID {
		t.Fatalf("per-user results must keep request order, done=%v failed=%+v", result.Done, result.Failed)
	}
	if len(result.Failed) != 1 || result.Failed[0].ID != gone.ID || !strings.Contains(result.Failed[0].Error, "user not found") {
		t.Fatalf("the missing user must be reported as its own failure, failed=%+v", result.Failed)
	}
	for _, id := range []int{one.ID, two.ID} {
		rows := userBindings(t, id)
		if len(rows) != 2 {
			t.Fatalf("user %d: want 2 bindings, got %+v", id, rows)
		}
		if got := userDefaultAccessPlanID(t, id); got != int64(first.ID) {
			t.Fatalf("user %d: want master %d, got %d", id, first.ID, got)
		}
	}
	if n := countSQL(t, "SELECT COUNT(*) FROM user_access_plans WHERE user_id = ?", gone.ID); n != 0 {
		t.Fatalf("a deleted user must not gain bindings, got %d", n)
	}
	assertNoOrphanBindings(t, "batch per-user results")
}

// 7) 批量 set_plans × 停用档：停用方先持锁时，被挡住的批量一行都写不进库；等它跑完，
// 每个人各自拿到一条「档不存在/停用」的失败结果（不是整批一个错），旧授权原样保留。
// 换成仍启用的档重跑，两个人全部成功 —— 证明上一批确实什么都没落下。
func TestAccessPlanUpdateVsUserBatchSetPlansOrders(t *testing.T) {
	ctx := setupPlanConflictTest(t)
	keep := planConflictNewPlan(t, ctx, "tp-batch-keep")
	drop := planConflictNewPlan(t, ctx, "tp-batch-drop")
	one := planConflictUser(t, ctx, "batch-lock-one")
	two := planConflictUser(t, ctx, "batch-lock-two")
	// 两个人先各自持有一条 keep 授权（keep 为主档）：后面的批量被停用档挡住时，
	// 验的就是「旧授权原样保留」，而不是拿一个本来就没授权的空号蒙混过关。
	for _, u := range []model.User{one, two} {
		if err := UserAccessPlanSet(u.ID, []int{keep.ID}, keep.ID, ctx); err != nil {
			t.Fatalf("seed grant for user %d: %v", u.ID, err)
		}
	}

	updateGate := newSyncGate()
	uninstallUpdateGate := installWriteGate(t, updateGate, "update", "access_plans")
	tr, uninstallTrace := installOrderTrace(t)
	var wg sync.WaitGroup
	defer func() {
		updateGate.open()
		wg.Wait()
		uninstallUpdateGate()
		uninstallTrace()
	}()

	updateDone := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		full := drop
		full.Enabled = false
		updateDone <- AccessPlanUpdate(&full, withSyncGate(ctx, updateGate))
	}()
	updateGate.waitParked(t) // 停用已写进事务、未提交，锁在手
	if userPlanWriteMu.TryLock() {
		userPlanWriteMu.Unlock()
		t.Fatal("parked AccessPlanUpdate must own userPlanWriteMu")
	}

	batchDone := make(chan model.UserBatchResult, 1)
	batchErr := make(chan error, 1)
	started := make(chan int64, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		started <- goroutineID()
		result, err := UserBatch(model.UserBatchRequest{
			IDs:                 []int{one.ID, two.ID},
			Action:              model.UserBatchSetPlans,
			AccessPlanIDs:       []int{keep.ID, drop.ID},
			DefaultAccessPlanID: keep.ID,
		}, 1, withOrderTrace(ctx, tr))
		batchDone <- result
		batchErr <- err
	}()
	batchID := <-started
	// 批量是逐个走 UserAccessPlanSet：它必然堵在这把锁上，且一行都还没写。
	waitBlockedOnMutex(t, batchID, "op.UserAccessPlanSet")
	if events := tr.allEvents(); len(events) != 0 {
		t.Fatalf("a batch blocked on userPlanWriteMu must not have touched the DB, got %v", events)
	}

	updateGate.open()
	if err := <-updateDone; err != nil {
		assertNoDBKeywordError(t, 0, err)
		t.Fatalf("disable: %v", err)
	}
	result := <-batchDone
	if err := <-batchErr; err != nil {
		t.Fatalf("batch: %v", err)
	}
	if len(result.Done) != 0 || len(result.Failed) != 2 {
		t.Fatalf("a disabled plan must fail per user, done=%v failed=%+v", result.Done, result.Failed)
	}
	for _, failure := range result.Failed {
		if !strings.Contains(failure.Error, "not found or disabled") {
			t.Fatalf("user %d: unexpected batch error %q", failure.ID, failure.Error)
		}
	}
	for _, id := range []int{one.ID, two.ID} {
		// 旧授权与主档原样保留：还是那一条 keep 默认绑定，主档列仍是 keep。
		if rows := userBindings(t, id); len(rows) != 1 || rows[0].AccessPlanID != keep.ID || !rows[0].IsDefault {
			t.Fatalf("user %d: the rejected batch must leave the seeded grant on %d, got %+v", id, keep.ID, rows)
		}
		if got := userDefaultAccessPlanID(t, id); got != int64(keep.ID) {
			t.Fatalf("user %d: master must stay %d after the rejected batch, got %d", id, keep.ID, got)
		}
	}
	assertNoOrphanBindings(t, "batch vs disable")

	// 同一批人，换成仍启用的档重跑：两个人各自成功（上一批确实没留下任何东西）。
	rerun, err := UserBatch(model.UserBatchRequest{
		IDs:                 []int{one.ID, two.ID},
		Action:              model.UserBatchSetPlans,
		AccessPlanIDs:       []int{keep.ID},
		DefaultAccessPlanID: keep.ID,
	}, 1, ctx)
	if err != nil {
		t.Fatalf("batch rerun: %v", err)
	}
	if len(rerun.Done) != 2 || len(rerun.Failed) != 0 {
		t.Fatalf("rerun with an enabled plan must succeed for both, done=%v failed=%+v", rerun.Done, rerun.Failed)
	}
	for _, id := range []int{one.ID, two.ID} {
		if rows := userBindings(t, id); len(rows) != 1 || rows[0].AccessPlanID != keep.ID || !rows[0].IsDefault {
			t.Fatalf("user %d: want a single default binding on %d, got %+v", id, keep.ID, rows)
		}
	}
}

// 8) 单人授权 × 停用档（确定性的「停用在前」）：档经真实的 AccessPlanUpdate 停用、缓存已刷新，
// 保存必须当场拒绝，且一行都不写（选档校验在事务之前完成），旧授权与主档原样保留。
func TestUserAccessPlanSetRejectsDisabledPlanWithoutWrites(t *testing.T) {
	ctx := setupPlanConflictTest(t)
	plan := planConflictNewPlan(t, ctx, "tp-setter-disabled")
	keep := planConflictNewPlan(t, ctx, "tp-setter-disabled-keep")
	user := planConflictUser(t, ctx, "setter-disabled")
	if err := UserAccessPlanSet(user.ID, []int{keep.ID}, keep.ID, ctx); err != nil {
		t.Fatalf("seed authorization: %v", err)
	}
	full := plan
	full.Enabled = false
	if err := AccessPlanUpdate(&full, ctx); err != nil {
		t.Fatalf("disable plan: %v", err)
	}

	tr, uninstallTrace := installOrderTrace(t)
	defer uninstallTrace()
	err := UserAccessPlanSet(user.ID, []int{plan.ID, keep.ID}, plan.ID, withOrderTrace(ctx, tr))
	if err == nil || !strings.Contains(err.Error(), "not found or disabled") {
		t.Fatalf("setter must reject a disabled plan, got %v", err)
	}
	if events := tr.allEvents(); len(events) != 0 {
		t.Fatalf("a rejected setter must not touch the DB, got %v", events)
	}
	if rows := userBindings(t, user.ID); len(rows) != 1 || rows[0].AccessPlanID != keep.ID || !rows[0].IsDefault {
		t.Fatalf("a rejected setter must leave the old authorization untouched, got %+v", rows)
	}
	if got := userDefaultAccessPlanID(t, user.ID); got != int64(keep.ID) {
		t.Fatalf("a rejected setter must keep master %d, got %d", keep.ID, got)
	}
}
