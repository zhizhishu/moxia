package op

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// Commit a real disposable transaction and lose only its acknowledgement.
// Counting entries here also detects an implementation that resends the write.
func loseBatchAck(t *testing.T) batchWalletWrite {
	t.Helper()
	calls := 0
	return func(ctx context.Context, fn func(*gorm.DB) error) error {
		calls++
		if calls != 1 {
			t.Fatal("wallet transaction was replayed")
		}
		if err := db.WriteTx(ctx, fn); err != nil {
			t.Fatal(err)
		}
		return errors.New("fixture: COMMIT acknowledgement lost")
	}
}

func TestMX10LostBatchAckAndStaleSecondWriter(t *testing.T) {
	for _, monthly := range []bool{false, true} {
		t.Run(map[bool]string{false: "balance", true: "monthly"}[monthly], func(t *testing.T) {
			ctx := setupUserTest(t)
			u := quotaTestUser(t, ctx)
			quotaTestPolicy(t, ctx, u.ID, 100, 20)
			if monthly {
				now := time.Now()
				u.MonthlyLimit, u.MonthlyResetAt, u.MonthlyExpireAt = 100, nextMonthlyReset(now).Unix(), now.Add(48*time.Hour).Unix()
				if err := db.GetDB().Model(&u).Select("monthly_limit", "monthly_reset_at", "monthly_expire_at").Updates(&u).Error; err != nil {
					t.Fatal(err)
				}
			}
			job, items := batch047Fixture(u.ID, 5)
			if err := batchImageCreateFunded(ctx, job, items, loseBatchAck(t)); err != nil || job.ID == 0 || job.ChargeReceipt == nil {
				t.Fatalf("committed admission not recognized: %v", err)
			}
			assertMoney := func(balance, used float64) {
				t.Helper()
				var row model.User
				if err := db.GetDB().First(&row, u.ID).Error; err != nil || row.Balance != balance || row.MonthlyUsed != used {
					t.Fatalf("balance/used=%v/%v want %v/%v (%v)", row.Balance, row.MonthlyUsed, balance, used, err)
				}
			}
			ordinary := func(key string) {
				t.Helper()
				userCache.Set(u.ID, u) // explicitly stale peer, independent of reconciliation
				r, err := UserQuotaAdmit(ctx, UserQuotaAdmission{SourceKind: "relay", SourceKey: key, RequestModel: "m", UserID: u.ID, Units: 1}, nil)
				if err != nil || r == nil {
					t.Fatalf("ordinary admission: %v", err)
				}
				if _, err := UserQuotaSettle(ctx, key, u.ID, 1, 0, "completed", nil); err != nil {
					t.Fatal(err)
				}
			}
			ordinary("relay:before-refund")
			if monthly {
				assertMoney(100, 11)
			} else {
				assertMoney(89, 0)
			}
			if err := db.GetDB().Model(job).Update("status", model.BatchImageJobStatusFailed).Error; err != nil {
				t.Fatal(err)
			}
			if won, err := batchImageSettleBilling(ctx, job.ID, u.ID, loseBatchAck(t)); err != nil || !won {
				t.Fatalf("refund acknowledgement: %v %v", won, err)
			}
			if won, err := BatchImageSettleBilling(ctx, job.ID, u.ID); err != nil || won {
				t.Fatalf("duplicate settlement: %v %v", won, err)
			}
			ordinary("relay:after-refund")
			if monthly {
				assertMoney(100, 2)
			} else {
				assertMoney(98, 0)
			}
			if len(batch047Logs(t, job)) != 2 {
				t.Fatal("stable charge/refund identities did not fence replay")
			}
		})
	}
}

func TestMX10IndexedUnitsSurviveEarlyTerminal(t *testing.T) {
	for _, terminal := range []string{model.BatchImageJobStatusCancelled, model.BatchImageJobStatusFailed, model.BatchImageJobStatusCompleted} {
		t.Run(terminal, func(t *testing.T) {
			ctx := setupUserTest(t)
			u := quotaTestUser(t, ctx)
			job, items := batch047Fixture(u.ID, 1)
			job.HoldAmount, job.ItemCount = 8, 3
			items = append(items, model.BatchImageItem{BatchID: job.BatchID, CustomID: "c"})
			for i := range items {
				items[i].Status = model.BatchImageItemStatusPending
			}
			if err := BatchImageCreateFunded(ctx, job, items); err != nil {
				t.Fatal(err)
			}
			if err := db.GetDB().Model(job).Update("status", model.BatchImageJobStatusIndexing).Error; err != nil {
				t.Fatal(err)
			}
			rows, err := BatchImageItemsByBatchID(ctx, job.BatchID)
			if err != nil || len(rows) != 3 {
				t.Fatalf("children: %v", err)
			}
			index := func(i, units, images int, want bool) {
				t.Helper()
				ok, err := BatchImageItemIndexResult(ctx, rows[i].ID, map[string]any{"status": model.BatchImageItemStatusSuccess,
					"billable_units": units, "image_count": images})
				if err != nil || ok != want {
					t.Fatalf("index %d: %v, %v", i, ok, err)
				}
			}
			index(0, 3, 4, true)
			index(1, 0, 1, true) // successful, downloadable, free preview only
			index(0, 1, 1, false)
			if ok, err := BatchImageStatusCAS(ctx, job.ID, model.BatchImageJobStatusIndexing, terminal, nil); err != nil || !ok {
				t.Fatalf("terminal: %v %v", ok, err)
			}
			index(2, 1, 1, false) // parent closed, child is still pending
			if _, err := BatchImageSettleBilling(ctx, job.ID, u.ID); err != nil {
				t.Fatal(err)
			}
			got, err := BatchImageGetByBatchID(ctx, job.BatchID)
			if err != nil || got.ChargedAmount != 3 || got.RefundedAmount != 5 || got.SuccessCount != 2 || batch047DBBalance(t, u.ID) != 97 {
				t.Fatalf("partial delivery misbilled: %+v %v", got, err)
			}
		})
	}
}
