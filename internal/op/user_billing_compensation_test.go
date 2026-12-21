package op

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// Use real ORM operations against setupUserTest's disposable file database.
// Only the selected callback returns SQLITE_BUSY; other queries/updates proceed.
func billingFault(t *testing.T, table string, query bool) *atomic.Bool {
	t.Helper()
	conn := db.GetDB()
	name := "test:billing:" + t.Name()
	active := new(atomic.Bool)
	active.Store(true)
	fail := func(tx *gorm.DB) {
		if active.Load() && tx.Statement.Table == table {
			tx.AddError(errors.New("SQLITE_BUSY: injected"))
		}
	}
	if query {
		if err := conn.Callback().Query().Before("gorm:query").Register(name, fail); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Callback().Query().Remove(name) })
	} else {
		if err := conn.Callback().Update().Before("gorm:update").Register(name, fail); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Callback().Update().Remove(name) })
	}
	t.Cleanup(func() {
		active.Store(false)
		if err := UserBillingFlushPending(context.Background()); err != nil {
			t.Errorf("cleanup billing: %v", err)
		}
	})
	return active
}

func billingCheckMoney(t *testing.T, id int, cache, balance, used float64) {
	t.Helper()
	u, err := UserGet(id)
	if err != nil || u.Balance != cache {
		t.Fatalf("cached balance %v, want %v, err=%v", u.Balance, cache, err)
	}
	var row model.User
	if err := db.GetDB().First(&row, id).Error; err != nil {
		t.Fatal(err)
	}
	if row.Balance != balance || row.MonthlyUsed != used {
		t.Fatalf("stored balance/used %v/%v, want %v/%v", row.Balance, row.MonthlyUsed, balance, used)
	}
}

func TestBillingPendingRefreshAndConcurrentTopUp(t *testing.T) {
	ctx := setupUserTest(t)
	u := quotaTestUser(t, ctx)
	fault := billingFault(t, "users", false)
	if err := UserRecordUsage(u.ID, 3.5, ctx); err != nil {
		t.Fatal(err)
	}
	billingCheckMoney(t, u.ID, 96.5, 100, 0)
	if ok, err := UserHasBalance(u.ID, 97, ctx); err != nil || ok {
		t.Fatalf("overspend ok=%v err=%v", ok, err)
	}
	if err := userRefreshCache(ctx); err != nil {
		t.Fatal(err)
	}
	billingCheckMoney(t, u.ID, 96.5, 100, 0)
	if UserBillingPendingCount() != 1 {
		t.Fatalf("pending=%d", UserBillingPendingCount())
	}
	fault.Store(false)
	var wg sync.WaitGroup
	errs := make(chan error, 3)
	wg.Add(3)
	go func() { defer wg.Done(); _, err := UserApplyBalance(u.ID, 2, ctx); errs <- err }()
	for i := 0; i < 2; i++ {
		go func() { defer wg.Done(); errs <- UserBillingFlushPending(ctx) }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := UserBillingFlushPending(ctx); err != nil || UserBillingPendingCount() != 0 {
		t.Fatalf("drain err=%v pending=%d", err, UserBillingPendingCount())
	}
	billingCheckMoney(t, u.ID, 98.5, 98.5, 0)
}

func TestBillingFailedRereadRollsBackBeforeRetry(t *testing.T) {
	ctx := setupUserTest(t)
	u := quotaTestUser(t, ctx)
	fault := billingFault(t, "users", true)
	if err := UserRecordUsage(u.ID, 3.5, ctx); err != nil {
		t.Fatal(err)
	}
	if UserBillingPendingCount() != 1 {
		t.Fatal("missing uncommitted debit after failed reread")
	}
	fault.Store(false)
	billingCheckMoney(t, u.ID, 96.5, 100, 0)
	if err := UserBillingFlushPending(ctx); err != nil {
		t.Fatal(err)
	}
	billingCheckMoney(t, u.ID, 96.5, 96.5, 0)
	fault.Store(true)
	if err := UserRefundUsage(u.ID, 1.5, ctx); err == nil {
		t.Fatal("expected refund reread to roll back")
	}
	fault.Store(false)
	billingCheckMoney(t, u.ID, 96.5, 96.5, 0)
	if err := UserRefundUsage(u.ID, 1.5, ctx); err != nil {
		t.Fatal(err)
	}
	billingCheckMoney(t, u.ID, 98, 98, 0)
}

func TestBillingResetSurvivesTwoFailedCharges(t *testing.T) {
	ctx := setupUserTest(t)
	u := quotaTestUser(t, ctx)
	now := time.Now()
	if err := db.GetDB().Model(&u).Updates(map[string]any{
		"monthly_used": 19, "monthly_limit": 20, "monthly_reset_at": now.Add(-time.Hour).Unix(),
		"monthly_expire_at": now.Add(72 * time.Hour).Unix(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := userRefreshCache(ctx); err != nil {
		t.Fatal(err)
	}
	fault := billingFault(t, "users", false)
	for _, cost := range []float64{3.5, 1.5} {
		if err := UserRecordUsage(u.ID, cost, ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := userRefreshCache(ctx); err != nil {
		t.Fatal(err)
	}
	v, err := UserGet(u.ID)
	if err != nil || v.MonthlyUsed != 5 || v.MonthlyResetAt <= now.Unix() {
		t.Fatalf("cached monthly used=%v reset=%d err=%v", v.MonthlyUsed, v.MonthlyResetAt, err)
	}
	fault.Store(false)
	for i := 0; i < 2; i++ {
		if err := UserBillingFlushPending(ctx); err != nil {
			t.Fatal(err)
		}
	}
	billingCheckMoney(t, u.ID, 100, 100, 5)
}

func TestBillingQuotaSettleBusyReplayedExactlyOnce(t *testing.T) {
	ctx := setupUserTest(t)
	u := quotaTestUser(t, ctx)
	quotaTestPolicy(t, ctx, u.ID, 30, 10)
	r, err := UserQuotaAdmit(ctx, UserQuotaAdmission{
		SourceKey: "relay:billing-replay", SourceKind: "relay", UserID: u.ID, RequestModel: "m", Units: 1,
	}, nil)
	if err != nil || r == nil {
		t.Fatalf("admit receipt=%v err=%v", r, err)
	}
	policy := model.UserQuotaPolicy{}
	stmt := &gorm.Statement{DB: db.GetDB()}
	if err := stmt.Parse(&policy); err != nil {
		t.Fatal(err)
	}
	fault := billingFault(t, stmt.Schema.Table, false)
	if handled, err := UserQuotaSettle(ctx, r.SourceKey, u.ID, 3.5, 0, "completed", nil); !handled || err == nil {
		t.Fatalf("settle handled=%v err=%v", handled, err)
	}
	if UserBillingPendingCount() != 1 {
		t.Fatalf("settlement retries=%d", UserBillingPendingCount())
	}
	fault.Store(false)
	for i := 0; i < 2; i++ {
		if err := UserBillingFlushPending(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.GetDB().First(r, "source_key = ?", r.SourceKey).Error; err != nil || r.SettledAt <= 0 || r.Cost != 3.5 {
		t.Fatalf("settled_at=%d cost=%v err=%v", r.SettledAt, r.Cost, err)
	}
	var windows []model.UserQuotaWindow
	if err := db.GetDB().Where("user_id = ?", u.ID).Find(&windows).Error; err != nil || len(windows) != 3 {
		t.Fatalf("windows=%d err=%v", len(windows), err)
	}
	for _, w := range windows {
		if w.CostUsed != 3.5 || w.CostReserved != 0 || w.Accepted != 1 {
			t.Fatalf("window=%+v", w)
		}
	}
	if UserBillingPendingCount() != 0 {
		t.Fatal("settled receipt retained in queue")
	}
	billingCheckMoney(t, u.ID, 96.5, 96.5, 0)
}

func TestBillingRefreshSnapshotCannotRevertDebit(t *testing.T) {
	ctx := setupUserTest(t)
	u := quotaTestUser(t, ctx)
	conn := db.GetDB()
	type refreshMarker struct{}
	read, resume := make(chan struct{}), make(chan struct{})
	var release sync.Once
	unblock := func() { release.Do(func() { close(resume) }) }
	defer unblock()
	name := "test:billing:pause-refresh"
	if err := conn.Callback().Query().After("gorm:query").Register(name, func(tx *gorm.DB) {
		if tx.Statement.Context.Value(refreshMarker{}) == true && tx.Statement.Table == "users" {
			close(read)
			<-resume
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Callback().Query().Remove(name) })
	refresh := make(chan error, 1)
	go func() { refresh <- userRefreshCache(context.WithValue(ctx, refreshMarker{}, true)) }()
	select {
	case <-read:
	case err := <-refresh:
		t.Fatalf("refresh skipped snapshot barrier: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("refresh did not reach snapshot barrier")
	}
	started, charged := make(chan struct{}), make(chan error, 1)
	go func() { close(started); charged <- UserRecordUsage(u.ID, 3.5, ctx) }()
	<-started
	select {
	case err := <-charged:
		unblock()
		<-refresh
		t.Fatalf("debit passed unpublished snapshot: %v", err)
	case <-time.After(25 * time.Millisecond):
	}
	unblock()
	if err := <-refresh; err != nil {
		t.Fatal(err)
	}
	if err := <-charged; err != nil {
		t.Fatal(err)
	}
	billingCheckMoney(t, u.ID, 96.5, 96.5, 0)
}

func TestBillingOldWindowDebtIsNotCarriedIntoNewWindow(t *testing.T) {
	ctx := setupUserTest(t)
	u := quotaTestUser(t, ctx)
	now := time.Now()
	next := nextMonthlyReset(now).Unix()
	if err := db.GetDB().Model(&u).Updates(map[string]any{
		"monthly_limit": 20, "monthly_used": 1, "monthly_reset_at": next,
		"monthly_expire_at": now.Add(72 * time.Hour).Unix(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := userRefreshCache(ctx); err != nil {
		t.Fatal(err)
	}
	// Emulate yesterday's unflushed increment and a completed midnight reset.
	userBillingSetPending(u.ID, userBillingDelta{monthly: 4, floor: 4, resetAt: now.Add(-time.Hour).Unix()})
	t.Cleanup(func() { userBillingSetPending(u.ID, userBillingDelta{}) })
	if err := UserRecordUsage(u.ID, 2.5, ctx); err != nil {
		t.Fatal(err)
	}
	billingCheckMoney(t, u.ID, 100, 100, 3.5)
}
