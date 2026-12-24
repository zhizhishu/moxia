package op

import (
	"encoding/json"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/db/migrate"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// Run the 17397e36 writer's actual predicates, not the new Go delete/scan.
func oldBatchWriterCannotClaim(t *testing.T, job model.BatchImageJob) {
	t.Helper()
	conn := db.GetDB()
	var n int64
	if err := conn.Model(&model.BatchImageJob{}).Where("id = ? AND status IN ? AND charged_amount = 0 AND hold_amount > 0",
		job.ID, []string{"completed", "failed", "cancelled"}).Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("legacy scanner found protected job: %d %v", n, err)
	}
	for _, predicate := range []string{"settled_at = 0", "charged_amount = 0 AND hold_amount > 0"} {
		res := conn.Exec("UPDATE batch_image_jobs SET settled_at = 170 WHERE id = ? AND "+predicate, job.ID)
		if res.Error != nil || res.RowsAffected != 0 {
			t.Fatalf("legacy claim %s: affected=%d err=%v", predicate, res.RowsAffected, res.Error)
		}
	}
}

func oldBatchDeleteBlocked(t *testing.T, job model.BatchImageJob) {
	t.Helper()
	conn := db.GetDB()
	var children int64
	count := func() int64 {
		t.Helper()
		if err := conn.Model(&model.BatchImageItem{}).Where("batch_id = ?", job.BatchID).Count(&children).Error; err != nil {
			t.Fatal(err)
		}
		return children
	}
	before := count()
	if before == 0 {
		t.Fatal("fixture must contain an item")
	}
	err := conn.Transaction(func(tx *gorm.DB) error {
		if res := tx.Exec("DELETE FROM batch_image_items WHERE batch_id = ?", job.BatchID); res.Error != nil || res.RowsAffected != before {
			t.Fatalf("legacy child delete: %+v", res)
		}
		return tx.Exec("DELETE FROM batch_image_jobs WHERE id = ?", job.ID).Error
	})
	var parents int64
	if err == nil || count() != before || conn.Model(&model.BatchImageJob{}).Where("id = ?", job.ID).Count(&parents).Error != nil || parents != 1 {
		t.Fatalf("old delete did not preserve parent AND items: err=%v parent=%d", err, parents)
	}
}

func TestMX13LegacyClaimNeedsIndependentDebitAndPriorRefund(t *testing.T) {
	for _, tc := range []struct {
		name       string
		claim      int64
		debit      float64
		paid       float64
		wantCredit float64
	}{
		{"claimed_unpaid", 42, 3, 0, 3},
		{"same_shape_already_refunded", 42, 3, 3, 0},
		{"partial_prior_payment", 42, 3, 1, 2},
		{"clamped_before_claim", 0, 1, 0, 1},
		{"historically_exempt", 0, 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := setupQuotaTest(t)
			u := newQuotaTestUser(t, ctx, 10)
			conn := db.GetDB()
			job := model.BatchImageJob{BatchID: BatchImageNewID(), OwnerUserID: u.ID, ItemCount: 1,
				Status: "failed", OldHold: 99, OldClaim: tc.claim, Metadata: map[string]string{
					BatchImageBillingActualKey: "88", BatchImageBillingBucketKey: UserBillingBucketMonthly,
					BatchImageBillingWindowKey: "7777777777",
				}}
			if err := conn.Create(&job).Error; err != nil {
				t.Fatal(err)
			}
			if err := conn.Create(&model.BatchImageItem{BatchID: job.BatchID, CustomID: "x", Status: "failed"}).Error; err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := migrate.EnsureBatchWalletFence(conn); err != nil {
					t.Fatal(err)
				}
			}
			stored, err := BatchImageGetByBatchID(ctx, job.BatchID)
			if err != nil || stored == nil || stored.HoldAmount != 99 || stored.SettledAt != tc.claim || stored.OldHold != 0 || stored.OldClaim != -1 {
				t.Fatalf("adoption did not preserve historical shape: %+v %v", stored, err)
			}
			oldBatchWriterCannotClaim(t, job)
			oldBatchDeleteBlocked(t, job)
			if ok, err := BatchImageSettleBilling(ctx, job.ID, u.ID); err != nil || ok {
				t.Fatalf("ambiguous wallet was settled: %v %v", ok, err)
			}
			if deleted, err := BatchImageDeleteRecord(ctx, job.ID, job.BatchID); err != nil || deleted {
				t.Fatalf("new delete erased ambiguous wallet: %v %v", deleted, err)
			}
			stored, err = BatchImageGetByBatchID(ctx, job.BatchID)
			if err != nil || stored.RefundOwedAmount != 0 || stored.SettlementReceipt != nil || len(batch047Logs(t, &job)) != 0 || batch047DBBalance(t, u.ID) != 10 {
				t.Fatalf("untrusted data became money or debt: %+v %v", stored, err)
			}
			attest := map[string]any{"legacy_evidence": "audit:" + job.BatchID, "legacy_debit": tc.debit, "billing_bucket": UserBillingBucketBalance}
			if err := conn.Model(&job).Updates(attest).Error; err != nil {
				t.Fatal(err)
			}
			if ok, err := BatchImageSettleBilling(ctx, job.ID, u.ID); err != nil || ok {
				t.Fatalf("unknown prior refund treated as zero: %v %v", ok, err)
			}
			if err := conn.Model(&job).UpdateColumn("legacy_paid", tc.paid).Error; err != nil {
				t.Fatal(err)
			}
			pending, err := BatchImageListUnsettledTerminal(ctx, 10)
			if err != nil || !settleTestContains(pending, job.BatchID) {
				t.Fatalf("verified legacy claim missing from worker queue: %v", err)
			}
			batch047Finish(t, ctx, &job, "failed")
			stored, err = BatchImageGetByBatchID(ctx, job.BatchID)
			if err != nil || stored.SettlementReceipt == nil || stored.ChargedAmount != 0 || stored.RefundOwedAmount != 0 ||
				stored.RefundedAmount != tc.paid+tc.wantCredit || batch047DBBalance(t, u.ID) != 10+tc.wantCredit {
				t.Fatalf("wrong audited delta: %+v %v", stored, err)
			}
			logs := batch047Logs(t, &job)
			if (tc.wantCredit == 0 && len(logs) != 0) || (tc.wantCredit > 0 && (len(logs) != 1 || logs[0].Delta != tc.wantCredit)) {
				t.Fatalf("recovery ledger recorded historical payments again: %+v", logs)
			}
			oldBatchWriterCannotClaim(t, job)
			if deleted, err := BatchImageDeleteRecord(ctx, job.ID, job.BatchID); err != nil || !deleted {
				t.Fatalf("paid and verified row cannot be deleted: %v %v", deleted, err)
			}
		})
	}
}

func TestMX13LegacyReviewBackupRoundTrip(t *testing.T) {
	var wire []byte
	var uid int
	t.Run("export", func(t *testing.T) {
		ctx := setupUserTest(t)
		seedDefaultAdmin(t, ctx)
		u := quotaTestUser(t, ctx)
		uid = u.ID
		for _, id := range []string{"unknown", "confirmed"} {
			row := model.BatchImageJob{BatchID: id, Status: "failed", OwnerUserID: uid, OldClaim: -1, SettledAt: 22, HoldAmount: 99}
			if id == "confirmed" {
				row.LegacyEvidence, row.LegacyDebit, row.LegacyPaid = new("audit:verified"), new(3.0), new(1.0)
				row.BillingBucket = UserBillingBucketBalance
			}
			if err := db.GetDB().Create(&row).Error; err != nil {
				t.Fatal(err)
			}
		}
		d, err := DBExportAll(ctx, false, false)
		if err != nil || d.Version != 5 {
			t.Fatalf("no rollback-safe backup: %v", err)
		}
		wire, err = json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
	})
	t.Run("restore", func(t *testing.T) {
		ctx := setupUserTest(t)
		var d model.DBDump
		if err := json.Unmarshal(wire, &d); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if _, err := DBImportIncremental(ctx, &d); err != nil {
				t.Fatal(err)
			}
		}
		for _, id := range []string{"unknown", "confirmed"} {
			row, err := BatchImageGetByBatchID(ctx, id)
			if err != nil || row == nil || row.OldClaim != -1 || row.OldHold != 0 || row.HoldAmount != 99 || row.SettledAt != 22 {
				t.Fatalf("lost old claim or fence: %+v %v", row, err)
			}
			won, err := BatchImageSettleBilling(ctx, row.ID, uid)
			if err != nil || won != (id == "confirmed") {
				t.Fatalf("wrong recovery classification for %s: %v %v", id, won, err)
			}
			oldBatchWriterCannotClaim(t, *row)
		}
		if got := batch047DBBalance(t, uid); got != 102 {
			t.Fatalf("restored verified payment: balance=%v, want 102", got)
		}
	})
}

func TestMX13NativeRollbackWriterCannotReclaimOrEraseDebt(t *testing.T) {
	for _, owed := range []bool{false, true} {
		t.Run(map[bool]string{false: "fully_refunded", true: "unpaid"}[owed], func(t *testing.T) {
			ctx := setupQuotaTest(t)
			u := newQuotaTestUser(t, ctx, 20)
			j, items := batch047Fixture(u.ID, 0.125)
			if err := BatchImageCreateFunded(ctx, j, items); err != nil {
				t.Fatal(err)
			}
			oldBatchWriterCannotClaim(t, *j)
			oldBatchDeleteBlocked(t, *j)
			if owed {
				if err := db.GetDB().Model(&u).UpdateColumn("balance", float64(1<<54)).Error; err != nil {
					t.Fatal(err)
				}
			}
			batch047Finish(t, ctx, j, "failed")
			oldBatchWriterCannotClaim(t, *j)
			if owed {
				oldBatchDeleteBlocked(t, *j)
			}
			stored, err := BatchImageGetByBatchID(ctx, j.BatchID)
			if err != nil || stored.SettlementReceipt == nil || stored.HoldAmount != 0.25 || (owed && stored.RefundOwedAmount != 0.25) ||
				(!owed && (stored.RefundOwedAmount != 0 || stored.RefundedAmount != 0.25 || batch047DBBalance(t, u.ID) != 20)) {
				t.Fatalf("old writer damaged native settlement: %+v %v", stored, err)
			}
		})
	}
}
