package op

import (
	"context"
	"errors"
	"fmt"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

var errUserQuotaTaskAdvanced = errors.New("quota task was already advanced")

// UserQuotaReceiptExists distinguishes historical jobs from configured jobs.
// Current policy disablement never changes a job's original accounting path.
func UserQuotaReceiptExists(ctx context.Context, sourceKey string, userID int) (bool, error) {
	if userID <= 0 || db.GetDB() == nil {
		return false, nil
	}
	var receipt model.UserQuotaReceipt
	err := db.GetDB().WithContext(ctx).Select("source_key").First(&receipt, "source_key = ? AND user_id = ?", sourceKey, userID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	return err == nil, err
}

func UserQuotaImageTaskCreate(ctx context.Context, task *model.ImageTask) (bool, error) {
	if task == nil || task.TaskID == "" || task.ExpiresAt <= 0 {
		return false, fmt.Errorf("invalid image task")
	}
	receipt, err := UserQuotaAdmit(ctx, UserQuotaAdmission{
		SourceKey: "image:" + task.TaskID, SourceKind: "image",
		UserID: task.OwnerUserID, RequestModel: task.RequestModel, Units: 1,
		InitialCost: task.Cost, KnownCost: task.BillingMode != "token",
	}, func(tx *gorm.DB) error {
		task.Status = model.NormalizeImageTaskStatus(task.Status)
		return tx.Create(task).Error
	})
	return receipt != nil, err
}

// Terminal task state, original-window quota accounting and the legacy debit
// or refund arithmetic commit together. No terminal CAS/charge crash gap is
// introduced for configured tasks.
func UserQuotaImageTaskFinish(ctx context.Context, task model.ImageTask, status string, updates map[string]any, targetCost float64) (handled, changed bool, err error) {
	failed, outcome := int64(0), "completed"
	if status != model.ImageTaskStatusCompleted {
		failed, outcome = 1, "failed"
	}
	handled, err = UserQuotaSettle(ctx, "image:"+task.TaskID, task.OwnerUserID, targetCost, failed, outcome, func(tx *gorm.DB) error {
		fields := make(map[string]any, len(updates)+2)
		for key, value := range updates {
			fields[key] = value
		}
		fields["status"], fields["cost"] = status, targetCost
		result := tx.Model(&model.ImageTask{}).Where("id = ? AND status = ?", task.ID, model.ImageTaskStatusProcessing).Updates(fields)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return errUserQuotaTaskAdvanced
		}
		changed = true
		return nil
	})
	if errors.Is(err, errUserQuotaTaskAdvanced) {
		return true, false, nil
	}
	if err != nil {
		changed = false
	}
	return
}
