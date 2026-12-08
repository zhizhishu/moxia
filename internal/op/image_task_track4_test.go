package op

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

// Track4：异步图片终态与钱必须一起落地（P2-9），以及终态行的保留期清理。

func newTrack4ImageTask(t *testing.T, ctx context.Context, task model.ImageTask) model.ImageTask {
	t.Helper()
	if task.TaskID == "" {
		t.Fatalf("task id is required")
	}
	if task.CreatedAt == 0 {
		task.CreatedAt = time.Now().Unix()
	}
	if err := ImageTaskCreate(ctx, &task); err != nil {
		t.Fatalf("create image task %s: %v", task.TaskID, err)
	}
	return task
}

func loadTrack4ImageTask(t *testing.T, ctx context.Context, id int64) model.ImageTask {
	t.Helper()
	var task model.ImageTask
	if err := db.GetDB().WithContext(ctx).Where("id = ?", id).First(&task).Error; err != nil {
		t.Fatalf("reload image task %d: %v", id, err)
	}
	return task
}

// 完成结算：终态 + 差额在同一个事务里；只有第一次调用会动钱。
func TestImageTaskCompleteSettledChargesOnce(t *testing.T) {
	ctx := setupQuotaTest(t)
	user := newQuotaTestUser(t, ctx, 1.0)
	task := newTrack4ImageTask(t, ctx, model.ImageTask{
		TaskID: "imgtask_track4_complete", ExpiresAt: time.Now().Add(time.Hour).Unix(),
		Status: model.ImageTaskStatusProcessing, OwnerUserID: user.ID, OwnerTokenID: 11,
	})

	advanced, err := ImageTaskCompleteSettled(ctx, task, map[string]any{"result_json": `{"data":[{"url":"https://img.example/a.png"}]}`}, 0.25, 0.25)
	if err != nil || !advanced {
		t.Fatalf("complete = (%v, %v), want (true, nil)", advanced, err)
	}
	stored := loadTrack4ImageTask(t, ctx, task.ID)
	if stored.Status != model.ImageTaskStatusCompleted || stored.Cost != 0.25 {
		t.Fatalf("task = %s cost %v, want completed 0.25", stored.Status, stored.Cost)
	}
	if !strings.Contains(stored.ResultJSON, "img.example") {
		t.Fatalf("result_json = %q, want the completed result", stored.ResultJSON)
	}
	if got := mustUser(t, user.ID).Balance; math.Abs(got-0.75) > 1e-9 {
		t.Fatalf("balance = %v, want 0.75 (delta charged exactly once)", got)
	}

	// 重复调用（另一个写者/重启补扫）：CAS 输掉，一分钱都不许再动。
	advanced, err = ImageTaskCompleteSettled(ctx, task, map[string]any{"result_json": "{}"}, 0.25, 0.25)
	if err != nil {
		t.Fatalf("second complete: %v", err)
	}
	if advanced {
		t.Fatal("a terminal task must not be advanced twice")
	}
	if got := mustUser(t, user.ID).Balance; math.Abs(got-0.75) > 1e-9 {
		t.Fatalf("balance = %v after the duplicate completion, want 0.75", got)
	}
}

// 回滚证据：钱动不了的时候，终态也不许写进去（任务留在 processing 等下一轮）。
func TestImageTaskCompleteSettledRollsBackWithTheMoney(t *testing.T) {
	ctx := setupQuotaTest(t)
	task := newTrack4ImageTask(t, ctx, model.ImageTask{
		TaskID: "imgtask_track4_complete_rollback", ExpiresAt: time.Now().Add(time.Hour).Unix(),
		Status: model.ImageTaskStatusProcessing, OwnerUserID: 987654, OwnerTokenID: 11,
	})

	advanced, err := ImageTaskCompleteSettled(ctx, task, map[string]any{"result_json": "{}"}, 0.25, 0.25)
	if err == nil {
		t.Fatal("settling for a missing user must fail")
	}
	if advanced {
		t.Fatal("a failed settlement must not report an advanced task")
	}
	stored := loadTrack4ImageTask(t, ctx, task.ID)
	if stored.Status != model.ImageTaskStatusProcessing {
		t.Fatalf("status = %q, want processing（事务必须整体回滚）", stored.Status)
	}
	if stored.Cost != 0 {
		t.Fatalf("cost = %v, want 0（钱没动）", stored.Cost)
	}

	// 金额非法时同样一行都不写。
	invalid := newTrack4ImageTask(t, ctx, model.ImageTask{
		TaskID: "imgtask_track4_complete_nan", ExpiresAt: time.Now().Add(time.Hour).Unix(),
		Status: model.ImageTaskStatusProcessing, OwnerUserID: 987654, OwnerTokenID: 11,
	})
	if _, err := ImageTaskCompleteSettled(ctx, invalid, nil, math.NaN(), 0); err == nil {
		t.Fatal("NaN cost must be rejected")
	}
	if stored := loadTrack4ImageTask(t, ctx, invalid.ID); stored.Status != model.ImageTaskStatusProcessing {
		t.Fatalf("invalid settlement advanced the task to %q", stored.Status)
	}
}

// 失败退款：终态 + cost 清零 + 退款同一个事务；重复调用不会退第二次。
func TestImageTaskFailSettledRefundsOnce(t *testing.T) {
	ctx := setupQuotaTest(t)
	user := newQuotaTestUser(t, ctx, 1.0)
	if err := UserRecordUsage(user.ID, 0.5, ctx); err != nil {
		t.Fatalf("pre-charge: %v", err)
	}
	task := newTrack4ImageTask(t, ctx, model.ImageTask{
		TaskID: "imgtask_track4_fail", ExpiresAt: time.Now().Add(time.Hour).Unix(),
		Status: model.ImageTaskStatusProcessing, OwnerUserID: user.ID, OwnerTokenID: 11, Cost: 0.5,
	})

	advanced, err := ImageTaskFailSettled(ctx, task, map[string]any{"completed_at": time.Now().Unix(), "error_message": "upstream said no"}, 0.5)
	if err != nil || !advanced {
		t.Fatalf("fail = (%v, %v), want (true, nil)", advanced, err)
	}
	stored := loadTrack4ImageTask(t, ctx, task.ID)
	if stored.Status != model.ImageTaskStatusFailed || stored.Cost != 0 {
		t.Fatalf("task = %s cost %v, want failed 0", stored.Status, stored.Cost)
	}
	if stored.ErrorMessage != "upstream said no" {
		t.Fatalf("error_message = %q", stored.ErrorMessage)
	}
	if got := mustUser(t, user.ID).Balance; got != 1.0 {
		t.Fatalf("balance = %v, want 1.0 (refunded)", got)
	}

	advanced, err = ImageTaskFailSettled(ctx, task, map[string]any{"error_message": "again"}, 0.5)
	if err != nil {
		t.Fatalf("second fail: %v", err)
	}
	if advanced {
		t.Fatal("a terminal task must not be failed twice")
	}
	if got := mustUser(t, user.ID).Balance; got != 1.0 {
		t.Fatalf("balance = %v after the duplicate failure, want 1.0 (no double refund)", got)
	}
}

// 回滚证据：退款动不了时，cost 不许先被清零 —— 否则这一笔钱再也退不回去。
func TestImageTaskFailSettledRollsBackWithTheRefund(t *testing.T) {
	ctx := setupQuotaTest(t)
	task := newTrack4ImageTask(t, ctx, model.ImageTask{
		TaskID: "imgtask_track4_fail_rollback", ExpiresAt: time.Now().Add(time.Hour).Unix(),
		Status: model.ImageTaskStatusProcessing, OwnerUserID: 987654, OwnerTokenID: 11, Cost: 0.5,
	})

	advanced, err := ImageTaskFailSettled(ctx, task, map[string]any{"error_message": "boom"}, 0.5)
	if err == nil {
		t.Fatal("refunding a missing user must fail")
	}
	if advanced {
		t.Fatal("a failed refund must not report an advanced task")
	}
	stored := loadTrack4ImageTask(t, ctx, task.ID)
	if stored.Status != model.ImageTaskStatusProcessing {
		t.Fatalf("status = %q, want processing（事务必须整体回滚）", stored.Status)
	}
	if stored.Cost != 0.5 {
		t.Fatalf("cost = %v, want 0.5（退款权不能被提前抢掉）", stored.Cost)
	}
}

// 保留期清理：只删「已过期 + **可证已结算**的终态」行；processing、退款未落地、配额收据
// 未结清、以及无法证明已结算的历史行（settledSince 之前、又没已结算收据）全部保留。
// 入参显式传边界，不依赖进程启动时刻：生产路径把它设为本次进程启动（见 image_task_poll.go）。
func TestImageTaskPurgeSettledTerminalKeepsUnsettled(t *testing.T) {
	ctx := setupQuotaTest(t)
	user := newQuotaTestUser(t, ctx, 10)
	now := time.Now()
	retention := 7 * 24 * time.Hour
	// 原子化起点：30 天前。更早写下的行属于"旧实现"，除 per_image/存量完成行外一律保留。
	settledSince := now.Add(-30 * 24 * time.Hour).Unix()
	newEra := now.Add(-8 * 24 * time.Hour).Unix()  // 过了保留期，且在 settledSince 之后
	legacy := now.Add(-40 * 24 * time.Hour).Unix() // 在 settledSince 之前
	expiredAt := now.Add(-time.Hour).Unix()

	mk := func(taskID, status, billingMode string, expiresAt, completedAt int64, cost float64) model.ImageTask {
		return newTrack4ImageTask(t, ctx, model.ImageTask{
			TaskID: taskID, CreatedAt: now.Add(-41 * 24 * time.Hour).Unix(), ExpiresAt: expiresAt,
			Status: status, CompletedAt: completedAt, OwnerUserID: user.ID, OwnerTokenID: 11,
			Cost: cost, BillingMode: billingMode,
		})
	}
	// 可删：启动边界之后的终态行 + 当年的 per_image 完成行（差额恒 0）+ 有已结算收据的旧行。
	newCompleted := mk("imgtask_purge_new_completed", model.ImageTaskStatusCompleted, "per_image", expiredAt, newEra, 0.5)
	newFailed := mk("imgtask_purge_new_failed", model.ImageTaskStatusFailed, "per_image", expiredAt, newEra, 0)
	legacyPerImage := mk("imgtask_purge_legacy_per_image", model.ImageTaskStatusCompleted, "per_image", expiredAt, legacy, 0.5)
	legacySettled := mk("imgtask_purge_legacy_settled_receipt", model.ImageTaskStatusCompleted, "token", expiredAt, legacy, 0.5)
	// 保留：旧实现下无法证明差额/退款已落地的行。
	legacyToken := mk("imgtask_purge_legacy_token", model.ImageTaskStatusCompleted, "token", expiredAt, legacy, 0.5)
	legacyFailed := mk("imgtask_purge_legacy_failed", model.ImageTaskStatusFailed, "per_image", expiredAt, legacy, 0)
	pendingRefund := mk("imgtask_purge_pending_refund", model.ImageTaskStatusFailed, "per_image", expiredAt, newEra, 0.5)
	processing := mk("imgtask_purge_processing", model.ImageTaskStatusProcessing, "per_image", expiredAt, 0, 0)
	fresh := mk("imgtask_purge_fresh", model.ImageTaskStatusCompleted, "per_image", now.Add(time.Hour).Unix(), now.Add(-time.Hour).Unix(), 0)
	unsettled := mk("imgtask_purge_unsettled_receipt", model.ImageTaskStatusCompleted, "per_image", expiredAt, newEra, 0)
	legacyUnsettled := mk("imgtask_purge_legacy_unsettled", model.ImageTaskStatusCompleted, "per_image", expiredAt, legacy, 0)
	// 三条收据：已结算的那条本身就是结算凭据（与边界无关），未结算的两条表示钱还没落账，即使
	// 行本身落在"可证"分支（旧 per_image）也必须保留。
	for taskID, settledAt := range map[string]int64{
		legacySettled.TaskID:   now.Unix(),
		legacyUnsettled.TaskID: 0,
		unsettled.TaskID:       0,
	} {
		if err := db.GetDB().WithContext(ctx).Create(&model.UserQuotaReceipt{
			SourceKey: "image:" + taskID, UserID: user.ID, SourceKind: "image",
			RequestModel: "image-test-model", Units: 1, Outcome: "accepted", SettledAt: settledAt,
		}).Error; err != nil {
			t.Fatalf("seed receipt %s: %v", taskID, err)
		}
	}

	deleted, err := ImageTaskPurgeSettledTerminal(ctx, now.Unix(), retention, settledSince, 50)
	if err != nil {
		t.Fatalf("purge: %v", err)
	}
	if deleted != 4 {
		t.Fatalf("deleted = %d, want 4（边界后 2 + 旧 per_image 1 + 旧已结算收据 1）", deleted)
	}
	for _, task := range []model.ImageTask{newCompleted, newFailed, legacyPerImage, legacySettled} {
		var count int64
		if err := db.GetDB().WithContext(ctx).Model(&model.ImageTask{}).Where("id = ?", task.ID).Count(&count).Error; err != nil {
			t.Fatalf("count %s: %v", task.TaskID, err)
		}
		if count != 0 {
			t.Fatalf("provably settled task %s was not purged", task.TaskID)
		}
	}
	for _, task := range []model.ImageTask{legacyToken, legacyFailed, pendingRefund, processing, fresh, unsettled, legacyUnsettled} {
		if got := loadTrack4ImageTask(t, ctx, task.ID); got.ID != task.ID {
			t.Fatalf("task %s must be preserved（无法证明已结算 / 还有欠账）", task.TaskID)
		}
	}

	// 分批：limit=2 时一轮只删两条，下一轮再追上。
	for i := 0; i < 3; i++ {
		mk("imgtask_purge_batch_"+string(rune('a'+i)), model.ImageTaskStatusCompleted, "per_image", expiredAt, newEra, 0)
	}
	if deleted, err := ImageTaskPurgeSettledTerminal(ctx, now.Unix(), retention, settledSince, 2); err != nil || deleted != 2 {
		t.Fatalf("bounded purge = (%d, %v), want (2, nil)", deleted, err)
	}
	if deleted, err := ImageTaskPurgeSettledTerminal(ctx, now.Unix(), retention, settledSince, 2); err != nil || deleted != 1 {
		t.Fatalf("second bounded purge = (%d, %v), want (1, nil)", deleted, err)
	}
	// 保留期非正（配置错误）时一行都不删。
	if deleted, err := ImageTaskPurgeSettledTerminal(ctx, now.Unix(), 0, settledSince, 2); err != nil || deleted != 0 {
		t.Fatalf("zero retention purge = (%d, %v), want (0, nil)", deleted, err)
	}
}

// 队头饿死回归（ROUND1 HIGH）：未结算收据的行必须**在 LIMIT 之前**被 SQL 条件排掉。
// 不这么做时，最早的 limit 条全是有未结算收据的老行，它们占满预算，后面的已结算行
// 永远删不掉（deleted 恒为 0）。
func TestImageTaskPurgeDoesNotStarveBehindUnsettled(t *testing.T) {
	ctx := setupQuotaTest(t)
	user := newQuotaTestUser(t, ctx, 10)
	now := time.Now()
	retention := 7 * 24 * time.Hour
	settledSince := now.Add(-30 * 24 * time.Hour).Unix()
	newEra := now.Add(-8 * 24 * time.Hour).Unix()
	expiredAt := now.Add(-time.Hour).Unix()

	mk := func(taskID string) model.ImageTask {
		return newTrack4ImageTask(t, ctx, model.ImageTask{
			TaskID: taskID, CreatedAt: now.Add(-9 * 24 * time.Hour).Unix(), ExpiresAt: expiredAt,
			Status: model.ImageTaskStatusCompleted, CompletedAt: newEra,
			OwnerUserID: user.ID, OwnerTokenID: 11, BillingMode: "per_image",
		})
	}
	// 前 5 条（id 更小）都挂着未结算收据：旧实现里它们就是那批把预算吃光的队头。
	for i := 0; i < 5; i++ {
		blocked := mk("imgtask_starve_blocked_" + string(rune('a'+i)))
		if err := db.GetDB().WithContext(ctx).Create(&model.UserQuotaReceipt{
			SourceKey: "image:" + blocked.TaskID, UserID: user.ID, SourceKind: "image",
			RequestModel: "image-test-model", Units: 1, Outcome: "accepted",
		}).Error; err != nil {
			t.Fatalf("seed receipt: %v", err)
		}
	}
	first := mk("imgtask_starve_settled_a")
	second := mk("imgtask_starve_settled_b")

	deleted, err := ImageTaskPurgeSettledTerminal(ctx, now.Unix(), retention, settledSince, 3)
	if err != nil {
		t.Fatalf("purge: %v", err)
	}
	if deleted != 2 {
		t.Fatalf("deleted = %d, want 2（已结算的两条必须能删，不能被未结算队头烫死）", deleted)
	}
	for _, task := range []model.ImageTask{first, second} {
		var count int64
		if err := db.GetDB().WithContext(ctx).Model(&model.ImageTask{}).Where("id = ?", task.ID).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("%s count = %d (err %v), want 0", task.TaskID, count, err)
		}
	}
	for i := 0; i < 5; i++ {
		taskID := "imgtask_starve_blocked_" + string(rune('a'+i))
		var count int64
		if err := db.GetDB().WithContext(ctx).Model(&model.ImageTask{}).Where("task_id = ?", taskID).Count(&count).Error; err != nil || count != 1 {
			t.Fatalf("blocked task %s count = %d (err %v), want 1（有未结算收据的行必须保留）", taskID, count, err)
		}
	}
}
