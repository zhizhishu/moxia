package op

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func batch047Fixture(uid int, price float64) (*model.BatchImageJob, []model.BatchImageItem) {
	id := BatchImageNewID()
	return &model.BatchImageJob{
			BatchID: id, Status: model.BatchImageJobStatusQueued, Provider: model.BatchImageProviderGeminiAPI,
			RequestModel: "m", ItemCount: 2, OwnerUserID: uid, UnitPriceSnapshot: price, HoldAmount: 2 * price,
		}, []model.BatchImageItem{
			{BatchID: id, CustomID: "a", Status: model.BatchImageItemStatusFailed},
			{BatchID: id, CustomID: "b", Status: model.BatchImageItemStatusFailed},
		}
}

func batch047Logs(t *testing.T, job *model.BatchImageJob) []model.UserBalanceLog {
	t.Helper()
	var logs []model.UserBalanceLog
	if err := db.GetDB().Where("task_id = ?", job.BatchID).Order("id").Find(&logs).Error; err != nil {
		t.Fatal(err)
	}
	return logs
}

func batch047Finish(t *testing.T, ctx context.Context, job *model.BatchImageJob, status string) {
	t.Helper()
	if err := db.GetDB().Model(job).Update("status", status).Error; err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		won, err := BatchImageSettleBilling(ctx, job.ID, job.OwnerUserID)
		if err != nil || won != (i == 0) {
			t.Fatalf("settle pass=%d won=%v err=%v", i, won, err)
		}
	}
}

func Test047ChildWriteFailureRollsBackJobWalletAndBothReceipts(t *testing.T) {
	ctx := setupUserTest(t)
	user := quotaTestUser(t, ctx)
	quotaTestPolicy(t, ctx, user.ID, 10, 10)
	job, items := batch047Fixture(user.ID, 2)
	if err := db.GetDB().Exec("CREATE TRIGGER mx6_item_abort BEFORE INSERT ON batch_image_items BEGIN SELECT RAISE(ABORT,'fixture'); END").Error; err != nil {
		t.Fatal(err)
	}
	if err := BatchImageCreateFunded(ctx, job, items); err == nil {
		t.Fatal("child failure was swallowed")
	}
	for _, row := range []any{&model.BatchImageJob{}, &model.BatchImageItem{}, &model.UserQuotaReceipt{}, &model.UserQuotaWindow{}, &model.UserBalanceLog{}} {
		var n int64
		if err := db.GetDB().Model(row).Count(&n).Error; err != nil || n != 0 {
			t.Fatalf("partial %T count=%d err=%v", row, n, err)
		}
	}
	if got := batch047DBBalance(t, user.ID); got != 100 {
		t.Fatalf("rollback balance=%v", got)
	}
	if job.ID != 0 || job.ChargeReceipt != nil || userBillingPendingFor(user.ID) != (userBillingDelta{}) {
		t.Fatal("failed submit published an identity or queued a debit")
	}
}

func Test047SettlementWinnerAndTwoWalletEntries(t *testing.T) {
	for _, partial := range []bool{false, true} {
		name := map[bool]string{false: "all_failed", true: "partial"}[partial]
		t.Run(name, func(t *testing.T) {
			ctx := setupUserTest(t)
			user := quotaTestUser(t, ctx)
			job, items := batch047Fixture(user.ID, 2)
			end, paid := model.BatchImageJobStatusFailed, 0.0
			if partial {
				items[0].BillableUnits = new(1)
				items[0].Status, end, paid = model.BatchImageItemStatusSuccess, model.BatchImageJobStatusCompleted, 2
			}
			if err := BatchImageCreateFunded(ctx, job, items); err != nil {
				t.Fatal(err)
			}
			if got := batch047DBBalance(t, user.ID); got != 96 || job.ActualDebit != 4 {
				t.Fatalf("wallet=%v debit=%v", got, job.ActualDebit)
			}
			if won, err := BatchImageSettleBilling(ctx, job.ID, user.ID); err != nil || won {
				t.Fatalf("settlement accepted a nonterminal persisted state: %v %v", won, err)
			}
			batch047Finish(t, ctx, job, end)
			got, err := BatchImageGetByBatchID(ctx, job.BatchID)
			if err != nil || got.ChargedAmount != paid || got.RefundedAmount != 4-paid || got.SettlementReceipt == nil {
				t.Fatalf("settlement %+v err=%v", got, err)
			}
			logs := batch047Logs(t, job)
			if len(logs) != 2 || logs[0].Mode != "charge" || logs[1].Mode != "refund" ||
				logs[0].ReceiptID == nil || logs[1].ReceiptID == nil || *logs[0].ReceiptID != *job.ChargeReceipt ||
				*logs[1].ReceiptID != batchActionID(job.BatchID, "refund") || logs[0].Delta != -4 ||
				logs[1].Delta != 4-paid || logs[0].BalanceBefore != 100 || logs[0].BalanceAfter != 96 ||
				logs[1].BalanceBefore != 96 || logs[1].BalanceAfter != 100-paid {
				t.Fatalf("wallet movements=%+v", logs)
			}
		})
	}
}

func Test047QuotaMonthCardUsesOriginalWindowAfterPromotion(t *testing.T) {
	for _, rolled := range []bool{false, true} {
		name := map[bool]string{false: "same_window", true: "lazy_rollover"}[rolled]
		t.Run(name, func(t *testing.T) {
			ctx := setupUserTest(t)
			user := quotaTestUser(t, ctx)
			quotaTestPolicy(t, ctx, user.ID, 20, 5)
			now := time.Now()
			clock := now
			if rolled {
				clock = now.AddDate(0, 0, -2)
			}
			quotaClock(t, clock)
			if err := db.GetDB().Model(&user).Updates(map[string]any{
				"monthly_limit": 20, "monthly_expire_at": now.Add(48 * time.Hour).Unix(), "monthly_reset_at": nextMonthlyReset(clock).Unix(),
			}).Error; err != nil {
				t.Fatal(err)
			}
			job, items := batch047Fixture(user.ID, 2)
			if err := BatchImageCreateFunded(ctx, job, items); err != nil {
				t.Fatal(err)
			}
			if job.BillingBucket != UserBillingBucketMonthly || job.BillingWindowEnd != nextMonthlyReset(clock).Unix() {
				t.Fatalf("wrong frozen wallet: %+v", job)
			}
			if err := db.GetDB().Model(&user).Update("role", model.UserRoleAdmin).Error; err != nil {
				t.Fatal(err)
			}
			batch047Finish(t, ctx, job, model.BatchImageJobStatusFailed)
			var got model.User
			if err := db.GetDB().First(&got, user.ID).Error; err != nil {
				t.Fatal(err)
			}
			wantBalance, wantUsed := 100.0, 0.0
			if rolled {
				wantBalance, wantUsed = 104, 4
			}
			logs := batch047Logs(t, job)
			if got.Balance != wantBalance || got.MonthlyUsed != wantUsed || len(logs) != 2 || logs[1].Delta != 4 {
				t.Fatalf("balance=%v used=%v ledger=%+v", got.Balance, got.MonthlyUsed, logs)
			}
		})
	}
}

func Test047InsufficientAdmissionAndLegacyClampedRefund(t *testing.T) {
	ctx := setupQuotaTest(t)
	user := newQuotaTestUser(t, ctx, 1)
	job, items := batch047Fixture(user.ID, 2)
	if err := BatchImageCreateFunded(ctx, job, items); !errors.Is(err, ErrBatchImageInsufficientFunds) {
		t.Fatalf("expected authoritative funds rejection: %v", err)
	}
	if len(batch047Logs(t, job)) != 0 || batch047DBBalance(t, user.ID) != 1 {
		t.Fatal("rejected admission moved money")
	}
	legacy := newBatchImageTestJob(t, ctx, model.BatchImageJobStatusFailed, 1, user.ID)
	seedBatchImageBillingFreeze(t, ctx, legacy, 4, "1")
	batch047Finish(t, ctx, &legacy, model.BatchImageJobStatusFailed)
	if got := batch047DBBalance(t, user.ID); got != 2 {
		t.Fatalf("refunded more than old actual debit: %v", got)
	}
}

func Test047ReconcilesZeroPriceQuotaAndFailedUnits(t *testing.T) {
	ctx := setupUserTest(t)
	user := quotaTestUser(t, ctx)
	quotaTestPolicy(t, ctx, user.ID, 0, 10)
	job, items := batch047Fixture(user.ID, 0)
	if err := BatchImageCreateFunded(ctx, job, items); err != nil {
		t.Fatal(err)
	}
	if err := db.GetDB().Model(job).Update("status", model.BatchImageJobStatusFailed).Error; err != nil {
		t.Fatal(err)
	}
	pending, err := BatchImageListUnsettledTerminal(ctx, 10)
	if err != nil || !settleTestContains(pending, job.BatchID) {
		t.Fatalf("zero hold absent from reconciliation: %v", err)
	}
	batch047Finish(t, ctx, job, model.BatchImageJobStatusFailed)
	var receipt model.UserQuotaReceipt
	if err := db.GetDB().First(&receipt, "source_key = ?", "batch:"+job.BatchID).Error; err != nil ||
		receipt.SettledAt == 0 || receipt.FailedUnits != 2 || receipt.Cost != 0 || len(batch047Logs(t, job)) != 0 {
		t.Fatalf("zero-price quota receipt=%+v err=%v", receipt, err)
	}
}

func Test047RefundReceiptFailureRollsBackWinnerAndRestarts(t *testing.T) {
	ctx := setupUserTest(t)
	user := quotaTestUser(t, ctx)
	quotaTestPolicy(t, ctx, user.ID, 10, 10)
	job, items := batch047Fixture(user.ID, 2)
	if err := BatchImageCreateFunded(ctx, job, items); err != nil {
		t.Fatal(err)
	}
	if err := db.GetDB().Model(job).Update("status", model.BatchImageJobStatusFailed).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.GetDB().Exec("CREATE TRIGGER mx6_refund_abort BEFORE INSERT ON user_balance_logs WHEN NEW.mode='refund' BEGIN SELECT RAISE(ABORT,'fixture'); END").Error; err != nil {
		t.Fatal(err)
	}
	if won, err := BatchImageSettleBilling(ctx, job.ID, user.ID); err == nil || won {
		t.Fatalf("failed refund ledger won: %v %v", won, err)
	}
	held, err := BatchImageGetByBatchID(ctx, job.BatchID)
	if err != nil || held.SettledAt != 0 || held.RefundedAmount != 0 || held.SettlementReceipt != nil ||
		batch047DBBalance(t, user.ID) != 96 || len(batch047Logs(t, job)) != 1 {
		t.Fatalf("partial settlement: %+v err=%v", held, err)
	}
	if err := db.GetDB().Exec("DROP TRIGGER mx6_refund_abort").Error; err != nil {
		t.Fatal(err)
	}
	batch047Finish(t, ctx, job, model.BatchImageJobStatusFailed)
	if batch047DBBalance(t, user.ID) != 100 || len(batch047Logs(t, job)) != 2 {
		t.Fatal("retry did not pay the single refund")
	}
}

func Test047AdmissionReadsDatabaseInsteadOfStaleCache(t *testing.T) {
	ctx := setupUserTest(t)
	user := quotaTestUser(t, ctx)
	// Deliberately leave the process cache at 100.
	if err := db.GetDB().Model(&user).UpdateColumn("balance", 1).Error; err != nil {
		t.Fatal(err)
	}
	job, items := batch047Fixture(user.ID, 2)
	if err := BatchImageCreateFunded(ctx, job, items); !errors.Is(err, ErrBatchImageInsufficientFunds) ||
		batch047DBBalance(t, user.ID) != 1 || len(batch047Logs(t, job)) != 0 {
		t.Fatalf("cached balance used for a new debit: %v", err)
	}
}

func batch047DBBalance(t *testing.T, uid int) float64 {
	t.Helper()
	var user model.User
	if err := db.GetDB().Select("id", "balance").First(&user, uid).Error; err != nil {
		t.Fatal(err)
	}
	return user.Balance
}

func Test047SubTickRefundIsAnOutstandingDebtNotACharge(t *testing.T) {
	ctx := setupUserTest(t)
	user := quotaTestUser(t, ctx)
	job, items := batch047Fixture(user.ID, 0.1)
	if err := BatchImageCreateFunded(ctx, job, items); err != nil {
		t.Fatal(err)
	}
	// SQLite REAL is binary64. Moving to this binade deliberately makes a
	// 0.2 refund smaller than one representable increment in the new wallet.
	const large = 1 << 54
	if err := db.GetDB().Model(&user).UpdateColumn("balance", large).Error; err != nil {
		t.Fatal(err)
	}
	batch047Finish(t, ctx, job, model.BatchImageJobStatusFailed)
	got, err := BatchImageGetByBatchID(ctx, job.BatchID)
	if err != nil || got.SettlementReceipt == nil || got.RefundOwedAmount != got.ActualDebit ||
		got.RefundedAmount != 0 || got.ChargedAmount != 0 || batch047DBBalance(t, user.ID) != large ||
		len(batch047Logs(t, job)) != 1 {
		t.Fatalf("missing durable refund debt: %+v err=%v", got, err)
	}
	if deleted, err := BatchImageDeleteRecord(ctx, got.ID, got.BatchID); err != nil || deleted {
		t.Fatalf("unpaid liability deleted: %v %v", deleted, err)
	}
}

func TestMX11DetailedDebitMatchesPrimaryWalletMovement(t *testing.T) {
	ctx := setupQuotaTest(t)
	user := newQuotaTestUser(t, ctx, 100)
	// Leave the cache at 100. Rounding this actual debit to six decimals
	// would let a legacy frozen receipt refund more than the wallet paid.
	const remainder = 0.00000075
	if err := db.GetDB().Model(&model.User{}).Where("id = ?", user.ID).UpdateColumn("balance", remainder).Error; err != nil {
		t.Fatal(err)
	}
	before := batch047DBBalance(t, user.ID)
	paid, err := UserRecordUsageDetailed(user.ID, 3, ctx)
	after := batch047DBBalance(t, user.ID)
	if err != nil || before != remainder || after != 0 || paid.Bucket != UserBillingBucketBalance || paid.Amount != before-after {
		t.Fatalf("balance: before=%v after=%v paid=%+v err=%v", before, after, paid, err)
	}

	// A charge that itself rolls yesterday's window must report only today's
	// new usage, not subtract the seven units in the expired window.
	now := time.Now()
	if err := db.GetDB().Model(&model.User{}).Where("id = ?", user.ID).Updates(map[string]any{
		"monthly_limit": 10, "monthly_used": 7, "monthly_expire_at": now.Add(48 * time.Hour).Unix(),
		"monthly_reset_at": now.Add(-time.Hour).Unix(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	paid, err = UserRecordUsageDetailed(user.ID, 3, ctx)
	var stored model.User
	if readErr := db.GetDB().Select("monthly_used", "monthly_reset_at", "balance").First(&stored, user.ID).Error; readErr != nil {
		t.Fatal(readErr)
	}
	if err != nil || stored.MonthlyUsed != 3 || stored.Balance != after || paid.Bucket != UserBillingBucketMonthly ||
		paid.Amount != stored.MonthlyUsed || paid.WindowStart != stored.MonthlyResetAt || paid.WindowStart <= now.Unix() {
		t.Fatalf("rolled window: used=%v window=%d balance=%v paid=%+v err=%v", stored.MonthlyUsed, stored.MonthlyResetAt, stored.Balance, paid, err)
	}
}
