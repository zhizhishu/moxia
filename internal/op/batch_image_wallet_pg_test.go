package op

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Run the real submit/settle entry points on an empty, explicitly provided,
// loopback PostgreSQL fixture. No application DSN, deployment or live wallet.
func Test047PostgresRealPartialRefundMatchesWalletAndReceipts(t *testing.T) {
	raw := os.Getenv("MOXIA_MX6_TEST_PG_WALLET_PORT")
	if raw == "" {
		t.Skip("requires an empty mx6_047_wallet_test on a disposable PostgreSQL service")
	}
	port, err := strconv.ParseUint(raw, 10, 16)
	if err != nil || port == 0 {
		t.Fatal("invalid test port")
	}
	dsn := fmt.Sprintf("host=127.0.0.1 port=%d user=mx6fixture password=mx6fixture dbname=mx6_047_wallet_test sslmode=disable", port)
	probe, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := probe.DB()
	if err != nil {
		t.Fatal(err)
	}
	tables, err := probe.Migrator().GetTables()
	_ = sqlDB.Close()
	if err != nil || len(tables) != 0 {
		t.Fatalf("fixture must be empty, tables=%d err=%v", len(tables), err)
	}
	if err := db.InitDB("postgres", dsn, false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	if err := settingRefreshCache(ctx); err != nil {
		t.Fatal(err)
	}
	if err := userRefreshCache(ctx); err != nil {
		t.Fatal(err)
	}
	user := quotaTestUser(t, ctx)
	quotaTestPolicy(t, ctx, user.ID, 10, 10)
	var typ string
	if err := db.GetDB().Raw("SELECT pg_typeof(balance)::text FROM users WHERE id = ?", user.ID).Scan(&typ).Error; err != nil || typ != "real" {
		t.Fatalf("fixture must use the production binary32 wallet, got %q: %v", typ, err)
	}

	job, items := batch047Fixture(user.ID, 0.1)
	items[0].Status, items[0].BillableUnits = model.BatchImageItemStatusSuccess, new(1)
	if err := BatchImageCreateFunded(ctx, job, items); err != nil {
		t.Fatal(err)
	}
	afterDebit := batch047DBBalance(t, user.ID)
	if afterDebit != float64(float32(99.8)) || job.ActualDebit != 100-afterDebit {
		t.Fatalf("authoritative debit=%v, wallet=%.17g", job.ActualDebit, afterDebit)
	}
	batch047Finish(t, ctx, job, model.BatchImageJobStatusCompleted)
	final := batch047DBBalance(t, user.ID)
	got, err := BatchImageGetByBatchID(ctx, job.BatchID)
	if err != nil {
		t.Fatal(err)
	}
	logs := batch047Logs(t, job)
	refund := final - afterDebit
	if final != float64(float32(99.9)) || refund != job.ActualDebit/2 || len(logs) != 2 ||
		logs[0].Delta != -got.ActualDebit || logs[1].Delta != refund ||
		logs[1].BalanceBefore != afterDebit || logs[1].BalanceAfter != final ||
		logs[1].SystemDelta == nil || *logs[1].SystemDelta != refund ||
		got.RefundedAmount != refund || got.RefundOwedAmount != 0 || got.ChargedAmount != 100-final ||
		got.ActualDebit != got.ChargedAmount+got.RefundedAmount {
		t.Fatalf("wallet %.17g -> %.17g -> %.17g, job=%+v logs=%+v", 100.0, afterDebit, final, got, logs)
	}
	var receipt model.UserQuotaReceipt
	if err := db.GetDB().First(&receipt, "source_key = ?", "batch:"+job.BatchID).Error; err != nil ||
		receipt.Cost != got.ChargedAmount || receipt.FailedUnits != 1 || receipt.SettledAt == 0 {
		t.Fatalf("quota=%+v err=%v", receipt, err)
	}

	// A large independent top-up can make a tiny full refund smaller than
	// one current wallet tick. The difference is a real liability, not money
	// credited, not an earned fee and not an invitation to retry the full hold.
	second, allFailed := batch047Fixture(user.ID, 0.1)
	if err := BatchImageCreateFunded(ctx, second, allFailed); err != nil {
		t.Fatal(err)
	}
	if err := db.GetDB().Model(&user).UpdateColumn("balance", 1<<25).Error; err != nil {
		t.Fatal(err)
	}
	batch047Finish(t, ctx, second, model.BatchImageJobStatusFailed)
	second, err = BatchImageGetByBatchID(ctx, second.BatchID)
	if err != nil {
		t.Fatal(err)
	}
	if second.RefundedAmount != 0 || second.ChargedAmount != 0 || second.RefundOwedAmount != second.ActualDebit ||
		second.RefundOwedAmount <= 0 || second.SettlementReceipt == nil ||
		len(batch047Logs(t, second)) != 1 || batch047DBBalance(t, user.ID) != 1<<25 {
		t.Fatalf("unpaid amount hidden: %+v", second)
	}
	if deleted, err := BatchImageDeleteRecord(ctx, second.ID, second.BatchID); err != nil || deleted {
		t.Fatalf("an outstanding refund obligation was deletable: deleted=%v err=%v", deleted, err)
	}
}
