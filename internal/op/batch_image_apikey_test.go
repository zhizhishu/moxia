package op

import (
	"errors"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func batchTestCappedKey(t *testing.T, uid int, limit float64) model.APIKey {
	t.Helper()
	key := model.APIKey{ID: 319047, UserID: uid, Name: "batch quota fixture", APIKey: "fixture", MaxCost: limit}
	if err := db.GetDB().Create(&key).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { statsAPIKeyCache.Del(key.ID) })
	return key
}

func TestBatchKeyDisabledBetweenAuthAndHold(t *testing.T) {
	ctx := setupUserTest(t)
	u := quotaTestUser(t, ctx)
	key := batchTestCappedKey(t, u.ID, 12)
	job, items := batch047Fixture(u.ID, 3)
	job.OwnerTokenID = key.ID
	if err := BatchImageCreateFunded(ctx, job, items); err != nil {
		t.Fatal(err)
	}
	if err := db.GetDB().Model(&key).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	later, extra := batch047Fixture(u.ID, 2)
	later.OwnerTokenID = key.ID
	if err := BatchImageCreateFunded(ctx, later, extra); !errors.Is(err, ErrBatchKeyUnavailable) || later.ID != 0 {
		t.Fatalf("disabled Key admitted another job: %v", err)
	}
	if APIKeyInflight(key.ID) != 6 || batch047DBBalance(t, u.ID) != 94 {
		t.Fatal("failed admission affected prior settlement")
	}
	batch047Finish(t, ctx, job, model.BatchImageJobStatusFailed)
	if APIKeyInflight(key.ID) != 0 || batch047DBBalance(t, u.ID) != 100 {
		t.Fatal("disabling a key stranded the existing reservation")
	}
}

// Two submissions fit the wallet separately and together, but not the Key.
// Neither the loser nor a synchronous request may borrow the winner's hold.
func TestBatchImageKeyConcurrentAdmission(t *testing.T) {
	ctx := setupUserTest(t)
	u := quotaTestUser(t, ctx)
	key := batchTestCappedKey(t, u.ID, 6)
	type result struct {
		job *model.BatchImageJob
		err error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for i := 0; i < 2; i++ {
		job, items := batch047Fixture(u.ID, 3)
		job.OwnerTokenID = key.ID
		go func() {
			<-start
			results <- result{job, BatchImageCreateFunded(ctx, job, items)}
		}()
	}
	close(start)
	a, b := <-results, <-results
	if a.err != nil {
		a, b = b, a
	}
	if a.err != nil || !errors.Is(b.err, ErrAPIKeyMaxCost) || b.job.ID != 0 || batch047DBBalance(t, u.ID) != 94 {
		t.Fatalf("wanted one funded job, one Key denial: %v, %v", a.err, b.err)
	}
	if r, err := APIKeyReserve(key, 0); !errors.Is(err, ErrAPIKeyMaxCost) {
		APIKeyReleaseReserve(key.ID, r)
		t.Fatalf("relay borrowed queued funds: %v", err)
	}
	batch047Finish(t, ctx, a.job, model.BatchImageJobStatusFailed)
	if APIKeySpent(key.ID) != 0 || APIKeyInflight(key.ID) != 0 || batch047DBBalance(t, u.ID) != 100 {
		t.Fatal("failed batch did not release both holds")
	}
}

func TestBatchImageKeySyncRestartAndSingleSettlement(t *testing.T) {
	ctx := setupUserTest(t)
	u := quotaTestUser(t, ctx)
	quotaTestPolicy(t, ctx, u.ID, 20, 10)
	key := batchTestCappedKey(t, u.ID, 10)
	if err := StatsAPIKeyUpdate(key.ID, model.StatsMetrics{InputCost: 1, OutputCost: 1}); err != nil {
		t.Fatal(err)
	}
	snapshot := StatsAPIKeyGet(key.ID)
	r, err := APIKeyReserve(key, 3)
	if err != nil {
		t.Fatal(err)
	}
	job, items := batch047Fixture(u.ID, 3)
	job.OwnerTokenID = key.ID
	items[0].Status, items[0].BillableUnits = model.BatchImageItemStatusSuccess, new(1)
	items[1].Status, items[1].BillableUnits = model.BatchImageItemStatusSuccess, new(0) // preview
	items[0].ImageCount, items[1].ImageCount = 1, 1
	err = BatchImageCreateFunded(ctx, job, items)
	APIKeyReleaseReserve(key.ID, r)
	if !errors.Is(err, ErrAPIKeyMaxCost) || job.ID != 0 || APIKeyInflight(key.ID) != 0 {
		t.Fatalf("batch ignored unsaved relay spend or reservation: %v", err)
	}
	if err := batchImageCreateFunded(ctx, job, items, loseBatchAck(t)); err != nil {
		t.Fatal(err)
	}
	if APIKeyInflight(key.ID) != 6 || APIKeySpent(key.ID) != 2 {
		t.Fatal("lost acknowledgement did not publish the committed reservation")
	}
	// A stale relay flush must not overwrite the newer receipt columns.
	if err := db.GetDB().Save(&snapshot).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.GetDB().Model(job).Update("status", model.BatchImageJobStatusCancelled).Error; err != nil {
		t.Fatal(err)
	}
	statsAPIKeyCache.Del(key.ID)
	if err := statsRefreshCache(ctx); err != nil {
		t.Fatal(err)
	}
	pending, err := BatchImageListUnsettledTerminal(ctx, 10)
	if err != nil || !settleTestContains(pending, job.BatchID) || APIKeyInflight(key.ID) != 6 || APIKeySpent(key.ID) != 2 {
		t.Fatalf("cold terminal scan lost the held job: %v", err)
	}
	if r, err := APIKeyReserve(key, 3); !errors.Is(err, ErrAPIKeyMaxCost) {
		APIKeyReleaseReserve(key.ID, r)
		t.Fatalf("restarted relay borrowed terminal hold: %v", err)
	}
	snapshot = StatsAPIKeyGet(key.ID)
	type result struct {
		won bool
		err error
	}
	results := make(chan result, 8)
	for i := 0; i < cap(results); i++ {
		go func() {
			won, err := BatchImageSettleBilling(ctx, job.ID, u.ID)
			results <- result{won, err}
		}()
	}
	winners := 0
	for i := 0; i < cap(results); i++ {
		out := <-results
		if out.err != nil {
			t.Error(out.err)
		}
		if out.won {
			winners++
		}
	}
	if winners != 1 || APIKeySpent(key.ID) != 5 || APIKeyInflight(key.ID) != 0 || batch047DBBalance(t, u.ID) != 97 || len(batch047Logs(t, job)) != 2 {
		t.Fatalf("winners=%d spent=%v held=%v", winners, APIKeySpent(key.ID), APIKeyInflight(key.ID))
	}
	var quota model.UserQuotaReceipt
	if err := db.GetDB().First(&quota, "source_key = ?", "batch:"+job.BatchID).Error; err != nil || quota.Cost != 3 || quota.SettledAt == 0 {
		t.Fatalf("quota cost=%v, err=%v", quota.Cost, err)
	}
	if deleted, err := BatchImageDeleteRecord(ctx, job.ID, job.BatchID); err != nil || !deleted {
		t.Fatalf("delete: %v %v", deleted, err)
	}
	if err := db.GetDB().Save(&snapshot).Error; err != nil {
		t.Fatal(err)
	}
	if err := statsRefreshCache(ctx); err != nil {
		t.Fatal(err)
	}
	usage := model.NewStatsAPIKeyUsage(StatsAPIKeyGet(key.ID))
	if usage.OutputCost != 4 || APIKeySpent(key.ID) != 5 || APIKeyInflight(key.ID) != 0 {
		t.Fatalf("stale flush or job deletion rewrote Key spend: %+v", usage)
	}
}

func TestBatchImageGuestKeyQuoteWithoutWallet(t *testing.T) {
	ctx := setupUserTest(t)
	u := quotaTestUser(t, ctx)
	if err := db.GetDB().Model(&u).Update("role", model.UserRoleAdmin).Error; err != nil {
		t.Fatal(err)
	}
	key := batchTestCappedKey(t, u.ID, 4)
	if err := db.GetDB().Model(&key).Update("guest", true).Error; err != nil {
		t.Fatal(err)
	}
	job, items := batch047Fixture(u.ID, 2)
	job.OwnerTokenID = key.ID
	items[0].Status, items[0].BillableUnits = model.BatchImageItemStatusSuccess, new(1)
	if err := BatchImageCreateFunded(ctx, job, items); err != nil || job.ActualDebit != 0 || APIKeyInflight(key.ID) != 4 {
		t.Fatalf("admin wallet %v, guest hold %v: %v", job.ActualDebit, APIKeyInflight(key.ID), err)
	}
	if err := db.GetDB().Model(job).Update("status", model.BatchImageJobStatusCancelled).Error; err != nil {
		t.Fatal(err)
	}
	if won, err := batchImageSettleBilling(ctx, job.ID, u.ID, loseBatchAck(t)); err != nil || !won {
		t.Fatalf("lost settlement acknowledgement: %v %v", won, err)
	}
	if won, err := BatchImageSettleBilling(ctx, job.ID, u.ID); err != nil || won {
		t.Fatalf("duplicate settlement: %v %v", won, err)
	}
	if APIKeySpent(key.ID) != 2 || APIKeyInflight(key.ID) != 0 || batch047DBBalance(t, u.ID) != 100 || len(batch047Logs(t, job)) != 0 {
		t.Fatal("guest spend must use delivered quote, without a wallet debit")
	}
}

func TestBatchImageKeyAdmissionRollbackAndUncapped(t *testing.T) {
	ctx := setupUserTest(t)
	u := quotaTestUser(t, ctx)
	key := batchTestCappedKey(t, u.ID, 120)
	job, items := batch047Fixture(u.ID, 60)
	job.OwnerTokenID = key.ID
	if err := BatchImageCreateFunded(ctx, job, items); !errors.Is(err, ErrBatchImageInsufficientFunds) {
		t.Fatalf("wallet rejection: %v", err)
	}
	var n int64
	if err := db.GetDB().Model(&model.StatsAPIKey{}).Where("api_key_id = ?", key.ID).Count(&n).Error; err != nil || n != 0 || APIKeyInflight(key.ID) != 0 {
		t.Fatalf("rolled-back Key hold survived: %v rows, %v", n, err)
	}
	if err := db.GetDB().Model(&key).Update("max_cost", 0).Error; err != nil {
		t.Fatal(err)
	}
	job, items = batch047Fixture(u.ID, 1)
	job.OwnerTokenID = key.ID
	items[0].Status, items[0].BillableUnits = model.BatchImageItemStatusSuccess, new(1)
	if err := BatchImageCreateFunded(ctx, job, items); err != nil || APIKeyInflight(key.ID) != 0 {
		t.Fatalf("uncapped Key reserved money: %v", err)
	}
	batch047Finish(t, ctx, job, model.BatchImageJobStatusCompleted)
	if APIKeySpent(key.ID) != 1 || batch047DBBalance(t, u.ID) != 99 {
		t.Fatal("uncapped usage or wallet charge missing")
	}
}

func TestBatchImageKeyLegacyAndSettlementRollback(t *testing.T) {
	ctx := setupUserTest(t)
	u := quotaTestUser(t, ctx)
	key := batchTestCappedKey(t, u.ID, 4)
	old, oldItems := batch047Fixture(u.ID, 1)
	oldItems[0].Status, oldItems[0].BillableUnits = model.BatchImageItemStatusSuccess, new(1)
	if err := BatchImageCreateFunded(ctx, old, oldItems); err != nil {
		t.Fatal(err)
	}
	// A funded pre-upgrade row has an owner token but no Key reservation.
	if err := db.GetDB().Model(old).Update("owner_token_id", key.ID).Error; err != nil {
		t.Fatal(err)
	}
	job, items := batch047Fixture(u.ID, 2)
	job.OwnerTokenID = key.ID
	items[0].Status, items[0].BillableUnits = model.BatchImageItemStatusSuccess, new(1)
	if err := BatchImageCreateFunded(ctx, job, items); err != nil {
		t.Fatal(err)
	}
	batch047Finish(t, ctx, old, model.BatchImageJobStatusCompleted)
	if APIKeySpent(key.ID) != 0 || APIKeyInflight(key.ID) != 4 {
		t.Fatal("legacy settlement charged or released another job's Key hold")
	}
	if err := db.GetDB().Exec(`CREATE TRIGGER reject_key_receipt BEFORE UPDATE OF settlement_receipt ON batch_image_jobs
		WHEN NEW.settlement_receipt LIKE 'batch:%:settle' BEGIN SELECT RAISE(ABORT,'fixture'); END`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.GetDB().Model(job).Update("status", model.BatchImageJobStatusCompleted).Error; err != nil {
		t.Fatal(err)
	}
	if won, err := BatchImageSettleBilling(ctx, job.ID, u.ID); won || err == nil {
		t.Fatalf("unexpected settlement: %v %v", won, err)
	}
	var stats model.StatsAPIKey
	if err := db.GetDB().First(&stats, key.ID).Error; err != nil || stats.BatchReserved != 4 || stats.BatchCost != 0 ||
		APIKeyInflight(key.ID) != 4 || APIKeySpent(key.ID) != 0 || batch047DBBalance(t, u.ID) != 95 {
		t.Fatalf("rolled-back receipt moved funds: %+v %v", stats, err)
	}
	if err := db.GetDB().Exec("DROP TRIGGER reject_key_receipt").Error; err != nil {
		t.Fatal(err)
	}
	batch047Finish(t, ctx, job, model.BatchImageJobStatusCompleted)
	if APIKeySpent(key.ID) != 2 || APIKeyInflight(key.ID) != 0 || batch047DBBalance(t, u.ID) != 97 {
		t.Fatal("retry did not settle the surviving hold exactly once")
	}
}
