package batchimage

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

// 批量生图的钱：扣款桶与实扣额在提交时冻结，结算在一个事务里退差额。
//
// 这一组盯的是 dot/r6 审计出的三类造钱/漏钱路径，全部都用**余额（或月卡用量）
// 的实际变化次数**当判据——不看 settle 的返回值，因为重复退款时返回值同样是 true：
//  1. charged = 0 的合法全退与"待补账"同形 → 补账每 10s 重退一次；
//  2. 扣与退各自判桶 → 退错桶（少退或凭空多退）；
//  3. hold 记应扣额而实扣被截零 → 退款多于实扣。

// 全失败批次：只退一次；多轮补账（worker.reconcile 的真实路径）后余额不再变。
func TestSettleFullyFailedBatchRefundsExactlyOnce(t *testing.T) {
	ctx := setupBatchImageServiceTest(t)
	ownerID := seedBatchImageUser(t, ctx, 100)
	job := seedFrozenBatchJob(t, ctx, ownerID, model.BatchImageJobStatusFailed, 1.0 /* 冻结单价 */, 2.0, /* 实扣 */
		map[string]string{
			op.BatchImageBillingBucketKey: op.UserBillingBucketBalance,
			op.BatchImageBillingActualKey: "2",
			op.BatchImageBillingHoldKey:   "2",
		})
	seedBatchImageItems(t, ctx, job.BatchID, 0 /* 成功 */, 2 /* 失败 */)

	service := &Service{Settings: func(context.Context) Settings { return Settings{Enabled: true, UnitPrice: 1} }}
	if ok, err := service.Settle(ctx, reloadBatchImageJob(t, ctx, job.BatchID)); err != nil || !ok {
		t.Fatalf("settle: ok=%v err=%v", ok, err)
	}
	if balance := userBalance(t, ctx, ownerID); math.Abs(balance-102) > 1e-12 {
		t.Fatalf("balance = %v, want 102 (the whole 2.0 hold refunded once)", balance)
	}
	settled := reloadBatchImageJob(t, ctx, job.BatchID)
	if settled.ChargedAmount != 0 || settled.SettledAt == 0 {
		t.Fatalf("charged=%v settled_at=%d, want 0 / non-zero", settled.ChargedAmount, settled.SettledAt)
	}

	// 旧缺陷就发生在这里：这一行 charged=0、hold=2，每轮补账都被重新当成"待结算"，
	// 于是每 10 秒再退一次。现在补账谓词只认 settled_at = 0，它必须一次都扫不到。
	for round := 0; round < 10; round++ {
		pending, err := op.BatchImageListUnsettledTerminal(ctx, 50)
		if err != nil {
			t.Fatalf("round %d: list unsettled: %v", round, err)
		}
		for index := range pending {
			if _, err := service.Settle(ctx, &pending[index]); err != nil {
				t.Fatalf("round %d: reconcile settle %s: %v", round, pending[index].BatchID, err)
			}
		}
	}
	if balance := userBalance(t, ctx, ownerID); math.Abs(balance-102) > 1e-12 {
		t.Fatalf("balance = %v after 10 reconcile rounds, want 102 (no repeat refunds)", balance)
	}
}

// 部分成功：按冻结单价收成功的钱，差额只退一次。
func TestSettlePartialSuccessRefundsDifferenceOnce(t *testing.T) {
	ctx := setupBatchImageServiceTest(t)
	ownerID := seedBatchImageUser(t, ctx, 100)
	job := seedFrozenBatchJob(t, ctx, ownerID, model.BatchImageJobStatusCompleted, 2.0 /* 冻结单价 */, 4.0, /* 2 条 × 2.0 实扣 */
		map[string]string{
			op.BatchImageBillingBucketKey: op.UserBillingBucketBalance,
			op.BatchImageBillingActualKey: "4",
			op.BatchImageBillingHoldKey:   "4",
		})
	seedBatchImageItems(t, ctx, job.BatchID, 1 /* 成功 */, 1 /* 失败 */)

	service := &Service{Settings: func(context.Context) Settings { return Settings{Enabled: true, UnitPrice: 99} }}
	if ok, err := service.Settle(ctx, reloadBatchImageJob(t, ctx, job.BatchID)); err != nil || !ok {
		t.Fatalf("settle: ok=%v err=%v", ok, err)
	}
	settled := reloadBatchImageJob(t, ctx, job.BatchID)
	if math.Abs(settled.ChargedAmount-2.0) > 1e-12 {
		t.Fatalf("charged = %v, want 2.0 (frozen price × 1 success)", settled.ChargedAmount)
	}
	if balance := userBalance(t, ctx, ownerID); math.Abs(balance-102) > 1e-12 {
		t.Fatalf("balance = %v, want 102 (4.0 hold − 2.0 charged refunded once)", balance)
	}
	for round := 0; round < 5; round++ {
		if ok, err := service.Settle(ctx, reloadBatchImageJob(t, ctx, job.BatchID)); err != nil || ok {
			t.Fatalf("round %d: ok=%v err=%v, want a settled job to be a no-op", round, ok, err)
		}
	}
	if balance := userBalance(t, ctx, ownerID); math.Abs(balance-102) > 1e-12 {
		t.Fatalf("balance = %v after repeated settles, want 102", balance)
	}
}

// 扣在月卡就退回月卡：窗口身份与余额都不许动。
func TestSettleRefundsIntoFrozenMonthlyBucket(t *testing.T) {
	ctx := setupBatchImageServiceTest(t)
	ownerID := seedBatchImageMonthlyUser(t, ctx, 10 /* 月卡额度 */)
	charge, err := op.UserRecordUsageDetailed(ownerID, 3, ctx)
	if err != nil {
		t.Fatalf("charge: %v", err)
	}
	if charge.Bucket != op.UserBillingBucketMonthly || math.Abs(charge.Amount-3) > 1e-12 || charge.WindowStart == 0 {
		t.Fatalf("charge = %+v, want 3.0 in the monthly bucket with a window", charge)
	}
	user, err := op.UserGet(ownerID)
	if err != nil {
		t.Fatalf("get user: %v", err)
	}
	if math.Abs(user.MonthlyUsed-3) > 1e-12 {
		t.Fatalf("monthly_used = %v, want 3", user.MonthlyUsed)
	}
	if math.Abs(user.Balance-50) > 1e-12 {
		t.Fatalf("balance = %v, want 50 (a monthly charge must not touch balance)", user.Balance)
	}

	job := seedFrozenBatchJob(t, ctx, ownerID, model.BatchImageJobStatusFailed, 1.0, charge.Amount,
		op.BatchImageBillingMetadata(charge, charge.Amount), charge.WindowStart)
	seedBatchImageItems(t, ctx, job.BatchID, 0, 1)

	service := &Service{Settings: func(context.Context) Settings { return Settings{Enabled: true} }}
	if ok, err := service.Settle(ctx, reloadBatchImageJob(t, ctx, job.BatchID)); err != nil || !ok {
		t.Fatalf("settle: ok=%v err=%v", ok, err)
	}
	user, err = op.UserGet(ownerID)
	if err != nil {
		t.Fatalf("get user: %v", err)
	}
	if math.Abs(user.MonthlyUsed) > 1e-12 {
		t.Fatalf("monthly_used = %v, want 0 (the refund must go back to the monthly bucket)", user.MonthlyUsed)
	}
	if math.Abs(user.Balance-50) > 1e-12 {
		t.Fatalf("balance = %v, want 50 (a monthly refund must not create balance)", user.Balance)
	}
}

// 月卡窗口已经滚过：退余额兜底，绝不丢这笔钱，也绝不写回旧窗口。
func TestSettleMonthlyRefundFallsBackToBalanceWhenWindowRolled(t *testing.T) {
	ctx := setupBatchImageServiceTest(t)
	ownerID := seedBatchImageMonthlyUser(t, ctx, 10)
	charge, err := op.UserRecordUsageDetailed(ownerID, 3, ctx)
	if err != nil {
		t.Fatalf("charge: %v", err)
	}
	// 冻结的窗口比当前窗口早：等价于扣款之后跨过了日切。
	frozen := op.UserBillingCharge{
		Amount: charge.Amount, Bucket: op.UserBillingBucketMonthly, WindowStart: charge.WindowStart - 3600,
	}
	job := seedFrozenBatchJob(t, ctx, ownerID, model.BatchImageJobStatusFailed, 1.0, frozen.Amount,
		op.BatchImageBillingMetadata(frozen, frozen.Amount), frozen.WindowStart)
	seedBatchImageItems(t, ctx, job.BatchID, 0, 1)

	service := &Service{Settings: func(context.Context) Settings { return Settings{Enabled: true} }}
	if ok, err := service.Settle(ctx, reloadBatchImageJob(t, ctx, job.BatchID)); err != nil || !ok {
		t.Fatalf("settle: ok=%v err=%v", ok, err)
	}
	user, err := op.UserGet(ownerID)
	if err != nil {
		t.Fatalf("get user: %v", err)
	}
	if math.Abs(user.Balance-53) > 1e-12 {
		t.Fatalf("balance = %v, want 53 (3.0 refunded to balance when the window is gone)", user.Balance)
	}
	if math.Abs(user.MonthlyUsed-3) > 1e-12 {
		t.Fatalf("monthly_used = %v, want 3 (an old window must not be rewritten)", user.MonthlyUsed)
	}
}

// 余额被截零：退款上限是**实扣**额，不是应扣额。
func TestSettleRefundNeverExceedsActualCharge(t *testing.T) {
	ctx := setupBatchImageServiceTest(t)
	ownerID := seedBatchImageUser(t, ctx, 1 /* 只有 1.0 */)
	charge, err := op.UserRecordUsageDetailed(ownerID, 3 /* 想扣 3.0 */, ctx)
	if err != nil {
		t.Fatalf("charge: %v", err)
	}
	if math.Abs(charge.Amount-1) > 1e-12 || charge.Bucket != op.UserBillingBucketBalance {
		t.Fatalf("charge = %+v, want the clamped 1.0 on balance", charge)
	}
	if balance := userBalance(t, ctx, ownerID); math.Abs(balance) > 1e-12 {
		t.Fatalf("balance = %v, want 0 after the clamped charge", balance)
	}

	job := seedFrozenBatchJob(t, ctx, ownerID, model.BatchImageJobStatusFailed, 1.0, charge.Amount,
		op.BatchImageBillingMetadata(charge, 3 /* 应扣额只作审计 */))
	seedBatchImageItems(t, ctx, job.BatchID, 0, 1)

	service := &Service{Settings: func(context.Context) Settings { return Settings{Enabled: true} }}
	if ok, err := service.Settle(ctx, reloadBatchImageJob(t, ctx, job.BatchID)); err != nil || !ok {
		t.Fatalf("settle: ok=%v err=%v", ok, err)
	}
	if balance := userBalance(t, ctx, ownerID); math.Abs(balance-1) > 1e-12 {
		t.Fatalf("balance = %v, want 1.0 (refund capped at the actual 1.0 charge, never the requested 3.0)", balance)
	}
}

// 应收超过实扣（理论上不该发生）：按实扣封顶，不多扣用户的钱。
func TestSettleChargedAmountIsCappedByActualHold(t *testing.T) {
	ctx := setupBatchImageServiceTest(t)
	ownerID := seedBatchImageUser(t, ctx, 5)
	job := seedFrozenBatchJob(t, ctx, ownerID, model.BatchImageJobStatusCompleted, 9 /* 冻结单价 */, 2, /* 实扣 */
		map[string]string{
			op.BatchImageBillingBucketKey: op.UserBillingBucketBalance,
			op.BatchImageBillingActualKey: "2",
		})
	seedBatchImageItems(t, ctx, job.BatchID, 2 /* 成功 */, 0)

	service := &Service{Settings: func(context.Context) Settings { return Settings{Enabled: true} }}
	if ok, err := service.Settle(ctx, reloadBatchImageJob(t, ctx, job.BatchID)); err != nil || !ok {
		t.Fatalf("settle: ok=%v err=%v", ok, err)
	}
	settled := reloadBatchImageJob(t, ctx, job.BatchID)
	if math.Abs(settled.ChargedAmount-2) > 1e-12 {
		t.Fatalf("charged = %v, want 2.0 (capped by the actual hold)", settled.ChargedAmount)
	}
	if balance := userBalance(t, ctx, ownerID); math.Abs(balance-5) > 1e-12 {
		t.Fatalf("balance = %v, want 5 (nothing refunded when charged already equals the hold)", balance)
	}
}

// 新单用正式列冻结；客户端提供的旧账本键不得落入 metadata。
func TestSubmitFreezesBillingBucketAndActualHold(t *testing.T) {
	ctx := setupBatchImageServiceTest(t)
	ownerID := seedBatchImageMonthlyUser(t, ctx, 10)
	service := &Service{
		Settings: func(context.Context) Settings {
			return Settings{Enabled: true, UnitPrice: 1, MaxItems: 10, MaxConcurrentJobsPerOwner: 4}
		},
		Resolver: staticTestResolver(t, ctx),
	}
	job, err := service.Submit(ctx, SubmitInput{
		OwnerUserID:  ownerID,
		OwnerTokenID: seedBatchBillingKey(t, ownerID, 0),
		Model:        "batch-image-test-model",
		Items: []SubmitItem{
			{CustomID: "a", Prompt: "a red bicycle leaning on a wall", OutputCount: 1},
			{CustomID: "b", Prompt: "a blue bicycle leaning on a wall", OutputCount: 1},
		},
		// 客户端伪造退款桶：必须被服务端的冻结值覆盖。
		Metadata: map[string]string{
			op.BatchImageBillingBucketKey: op.UserBillingBucketBalance,
			op.BatchImageBillingActualKey: "999",
			"client":                      "kept",
		},
	})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if math.Abs(job.HoldAmount-2) > 1e-12 {
		t.Fatalf("hold = %v, want 2.0 (unit price × 2 items)", job.HoldAmount)
	}
	if job.BillingBucket != op.UserBillingBucketMonthly || job.ActualDebit != 2 || job.BillingWindowEnd <= 0 || job.ChargeReceipt == nil {
		t.Fatalf("invalid durable wallet snapshot: %+v", job)
	}
	for _, key := range []string{op.BatchImageBillingBucketKey, op.BatchImageBillingActualKey, op.BatchImageBillingWindowKey, op.BatchImageBillingHoldKey} {
		if _, exists := job.Metadata[key]; exists {
			t.Fatalf("reserved metadata key %q persisted", key)
		}
	}
	if job.Metadata["client"] != "kept" {
		t.Fatal("client metadata unrelated to billing must be preserved")
	}
	user, err := op.UserGet(ownerID)
	if err != nil {
		t.Fatalf("get user: %v", err)
	}
	if math.Abs(user.MonthlyUsed-2) > 1e-12 {
		t.Fatalf("monthly_used = %v, want 2", user.MonthlyUsed)
	}
	if math.Abs(user.Balance-50) > 1e-12 {
		t.Fatalf("balance = %v, want 50 (the hold comes from the monthly bucket)", user.Balance)
	}
}

// seedBatchImageMonthlyUser 造一个带生效中月卡的用户（余额固定 50）。
func seedBatchImageMonthlyUser(t *testing.T, ctx context.Context, limit float64) int {
	t.Helper()
	now := time.Now()
	nextReset := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, now.Location())
	user, err := op.UserCreate(model.UserCreateRequest{
		Username:        "batch-image-monthly-" + t.Name(),
		Password:        "test-password-123",
		Role:            model.UserRoleUser,
		Status:          model.UserStatusActive,
		Balance:         50,
		MonthlyLimit:    limit,
		MonthlyExpireAt: now.Add(24 * time.Hour).Unix(),
		MonthlyResetAt:  nextReset.Unix(),
	}, ctx)
	if err != nil {
		t.Fatalf("create monthly user: %v", err)
	}
	return user.ID
}

// seedFrozenBatchJob 造一条「提交时已按冻结桶扣过钱」的终态任务。
//
// 用结构体 Updates（而非 map）：metadata 走 gorm 的 json serializer，map 形式会绕过
// serializer 把 Go map 直接交给驱动。
func seedFrozenBatchJob(t *testing.T, ctx context.Context, ownerID int, status string, unitPrice, hold float64, metadata map[string]string, verifiedWindow ...int64) *model.BatchImageJob {
	t.Helper()
	job := seedBatchImageJob(t, ctx, unitPrice, hold, ownerID)
	fields := model.BatchImageJob{Status: status, Metadata: metadata}
	if len(verifiedWindow) != 0 {
		fields.BillingBucket, fields.BillingWindowEnd = op.UserBillingBucketMonthly, verifiedWindow[0]
	}
	if err := db.GetDB().WithContext(ctx).Model(&model.BatchImageJob{}).Where("id = ?", job.ID).
		Updates(&fields).Error; err != nil {
		t.Fatalf("freeze billing metadata: %v", err)
	}
	job.Status = status
	job.Metadata = metadata
	return job
}
