package op

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func TestMX10WalletBackupRoundTrip(t *testing.T) {
	var wire []byte
	var uid int
	var pendingID int64
	var keyID int
	t.Run("source", func(t *testing.T) {
		ctx := setupUserTest(t)
		seedDefaultAdmin(t, ctx)
		user := quotaTestUser(t, ctx)
		uid = user.ID
		keyID = batchTestCappedKey(t, uid, 50).ID
		quotaTestPolicy(t, ctx, uid, 50, 20)
		funded := func(price float64) *model.BatchImageJob {
			t.Helper()
			job, items := batch047Fixture(uid, price)
			job.OwnerTokenID = keyID
			job.RequestJSON = `{"task":"fixture"}`
			items[0].Prompt, items[0].ReferenceImagesJSON = "fixture private prompt", `["fixture private image"]`
			if err := BatchImageCreateFunded(ctx, job, items); err != nil {
				t.Fatal(err)
			}
			return job
		}
		pendingID = funded(1).ID
		fullyRefunded := funded(2)
		batch047Finish(t, ctx, fullyRefunded, model.BatchImageJobStatusFailed)
		debt := funded(0.125)
		if err := db.GetDB().Model(&user).UpdateColumn("balance", float64(1<<54)).Error; err != nil {
			t.Fatal(err)
		}
		batch047Finish(t, ctx, debt, model.BatchImageJobStatusFailed)
		dump, err := DBExportAll(ctx, false, false)
		if err != nil {
			t.Fatal(err)
		}
		wire, err = json.Marshal(dump)
		if err != nil {
			t.Fatal(err)
		}
	})
	if len(wire) == 0 {
		t.Fatal("missing source recovery image")
	}
	t.Run("empty target retry and conflict", func(t *testing.T) {
		ctx := setupUserTest(t)
		var d model.DBDump
		if err := json.Unmarshal(wire, &d); err != nil {
			t.Fatal(err)
		}
		// Fail at the last table: no preceding user, job, item or log may remain.
		if err := db.GetDB().Exec("CREATE TRIGGER mx10_stop BEFORE INSERT ON user_quota_receipts BEGIN SELECT RAISE(ABORT,'fixture'); END").Error; err != nil {
			t.Fatal(err)
		}
		if _, err := DBImportIncremental(ctx, &d); err == nil {
			t.Fatal("expected transaction rollback")
		}
		for _, table := range []any{&model.User{}, &model.BatchImageJob{}, &model.BatchImageItem{}, &model.UserBalanceLog{}, &model.UserQuotaWindow{}} {
			var n int64
			if err := db.GetDB().Model(table).Count(&n).Error; err != nil || n != 0 {
				t.Fatalf("partial restore %T: %d %v", table, n, err)
			}
		}
		if err := db.GetDB().Exec("DROP TRIGGER mx10_stop").Error; err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ {
			result, err := DBImportIncremental(ctx, &d)
			if err != nil {
				t.Fatal(err)
			}
			if i == 1 && result.RowsAffected["batch_image_jobs"] != 0 {
				t.Fatal("re-import inserted duplicate jobs")
			}
		}
		restored, err := DBExportAll(ctx, false, false)
		if err != nil || !reflect.DeepEqual(d.Wallet, restored.Wallet) || batch047DBBalance(t, uid) != float64(1<<54) {
			t.Fatalf("wallet graph changed on the wire or on restore: %v", err)
		}
		var owed float64
		if err := db.GetDB().Model(&model.BatchImageJob{}).Select("SUM(refund_owed_amount)").Scan(&owed).Error; err != nil || owed != 0.25 {
			t.Fatalf("restored debt %v err %v", owed, err)
		}
		var pending model.BatchImageJob
		if err := db.GetDB().First(&pending, pendingID).Error; err != nil || pending.SettlementReceipt != nil || pending.ActualDebit != 2 {
			t.Fatal("lost the unsettled debit")
		}
		var restoredKey model.StatsAPIKey
		if err := db.GetDB().First(&restoredKey, keyID).Error; err != nil || restoredKey.BatchReserved != 2 {
			t.Fatalf("restored Key hold = %v, err=%v", restoredKey.BatchReserved, err)
		}
		batch047Finish(t, ctx, &pending, model.BatchImageJobStatusFailed)
		if err := db.GetDB().First(&restoredKey, keyID).Error; err != nil || restoredKey.BatchReserved != 0 {
			t.Fatal("restored reservation not released")
		}
		if _, err := DBImportIncremental(ctx, &d); err == nil {
			t.Fatal("stale import must not resurrect a settled batch")
		}
	})
}
