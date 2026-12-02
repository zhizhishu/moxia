package op

import (
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
	"gorm.io/gorm"
)

// UserBalanceAdjust 加 / 减 / 直接改成余额，并记一条流水。
//
// 加和减是一条 `UPDATE users SET balance = balance + ? WHERE id = ? [AND balance + ? >= 0]`：
// 数据库在一条语句里读写，哪怕同一时刻有请求在扣费，也不会把扣费盖掉；减到负数直接报错、
// 一分不动。锁内执行是为了让进程内的缓存（扣费判断读的就是它）和库里的值保持一致。
func UserBalanceAdjust(req model.UserBalanceAdjustRequest, actorID int, ctx context.Context) (model.User, model.UserBalanceLog, error) {
	if req.ID <= 0 {
		return model.User{}, model.UserBalanceLog{}, fmt.Errorf("invalid user id")
	}
	amount := req.Amount
	if math.IsNaN(amount) || math.IsInf(amount, 0) {
		return model.User{}, model.UserBalanceLog{}, fmt.Errorf("invalid amount")
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	switch mode {
	case model.UserBalanceModeAdd, model.UserBalanceModeSubtract:
		if amount <= 0 {
			return model.User{}, model.UserBalanceLog{}, fmt.Errorf("amount must be positive")
		}
	case model.UserBalanceModeSet:
		if amount < 0 {
			return model.User{}, model.UserBalanceLog{}, fmt.Errorf("balance cannot be negative")
		}
	default:
		return model.User{}, model.UserBalanceLog{}, fmt.Errorf("invalid mode, expected add, subtract or set")
	}
	amount = roundBalance(amount)

	mu := lockUser(req.ID)
	mu.Lock()
	defer mu.Unlock()
	user, err := UserGet(req.ID)
	if err != nil {
		return model.User{}, model.UserBalanceLog{}, err
	}

	entry := model.UserBalanceLog{
		UserID:    user.ID,
		ActorID:   actorID,
		ActorName: userActorName(actorID),
		Mode:      mode,
		Reason:    trimBalanceReason(req.Reason),
	}
	err = db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var before float64
		if err := tx.Model(&model.User{}).Where("id = ?", user.ID).Pluck("balance", &before).Error; err != nil {
			return err
		}
		switch mode {
		case model.UserBalanceModeSet:
			if err := tx.Model(&model.User{}).Where("id = ?", user.ID).Update("balance", amount).Error; err != nil {
				return fmt.Errorf("failed to set balance: %w", err)
			}
		default:
			delta := amount
			query := tx.Model(&model.User{}).Where("id = ?", user.ID)
			if mode == model.UserBalanceModeSubtract {
				delta = -amount
				query = query.Where("balance + ? >= 0", delta)
			}
			res := query.Update("balance", gorm.Expr("balance + ?", delta))
			if res.Error != nil {
				return fmt.Errorf("failed to adjust balance: %w", res.Error)
			}
			if res.RowsAffected == 0 {
				return errUserBalanceNotEnough
			}
		}
		var after float64
		if err := tx.Model(&model.User{}).Where("id = ?", user.ID).Pluck("balance", &after).Error; err != nil {
			return err
		}
		entry.BalanceBefore = before
		entry.BalanceAfter = after
		entry.Delta = roundBalance(after - before)
		return tx.Create(&entry).Error
	})
	if err != nil {
		return model.User{}, model.UserBalanceLog{}, err
	}
	user.Balance = entry.BalanceAfter
	userCache.Set(user.ID, user)
	attachUserAccessPlans(&user)
	return user, entry, nil
}

// UserBalanceLogList 返回某个用户最近的余额流水（新的在前）。
func UserBalanceLogList(userID int, limit int, ctx context.Context) ([]model.UserBalanceLog, error) {
	if userID <= 0 {
		return nil, fmt.Errorf("invalid user id")
	}
	if limit <= 0 || limit > 200 {
		limit = 20
	}
	logs := make([]model.UserBalanceLog, 0)
	err := db.GetDB().WithContext(ctx).
		Where("user_id = ?", userID).
		Order("id DESC").
		Limit(limit).
		Find(&logs).Error
	return logs, err
}

// UserBatch 对一批用户做同一件事，逐个执行、逐个报结果。
// 逐个走单人的同一条路径，所以单人的所有规矩（最后一个管理员、不能停用自己、有 Key 不能删）照样生效。
func UserBatch(req model.UserBatchRequest, actorID int, ctx context.Context) (model.UserBatchResult, error) {
	ids := make([]int, 0, len(req.IDs))
	seen := make(map[int]struct{}, len(req.IDs))
	for _, id := range req.IDs {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return model.UserBatchResult{}, fmt.Errorf("no user selected")
	}
	if len(ids) > userBatchMaxIDs {
		return model.UserBatchResult{}, fmt.Errorf("too many users in one batch (max %d)", userBatchMaxIDs)
	}

	var apply func(id int) error
	switch req.Action {
	case model.UserBatchEnable, model.UserBatchDisable:
		status := model.UserStatusActive
		if req.Action == model.UserBatchDisable {
			status = model.UserStatusDisabled
		}
		apply = func(id int) error {
			_, err := UserPatch(model.UserPatchRequest{ID: id, Status: &status}, actorID, ctx)
			return err
		}
	case model.UserBatchAddBalance:
		if !(req.Amount > 0) || math.IsInf(req.Amount, 0) {
			return model.UserBatchResult{}, fmt.Errorf("amount must be positive")
		}
		apply = func(id int) error {
			_, _, err := UserBalanceAdjust(model.UserBalanceAdjustRequest{
				ID:     id,
				Mode:   model.UserBalanceModeAdd,
				Amount: req.Amount,
				Reason: req.Reason,
			}, actorID, ctx)
			return err
		}
	case model.UserBatchSetPlans:
		if len(req.AccessPlanIDs) == 0 {
			return model.UserBatchResult{}, fmt.Errorf("access_plan_ids is required")
		}
		apply = func(id int) error {
			// 逐个走带 userPlanWriteMu 的公开入口：批量因此与建档、方案 PATCH、删档/停用档串行化，
			// 但每个人仍单独提交、单独报结果（一个人失败不拖累其他人，也不合并成一次大事务）。
			return UserAccessPlanSet(id, req.AccessPlanIDs, req.DefaultAccessPlanID, ctx)
		}
	case model.UserBatchDelete:
		apply = func(id int) error {
			return UserDelete(id, actorID, ctx)
		}
	default:
		return model.UserBatchResult{}, fmt.Errorf("invalid action")
	}

	result := model.UserBatchResult{Done: make([]int, 0, len(ids)), Failed: make([]model.UserBatchFailure, 0)}
	for _, id := range ids {
		if err := apply(id); err != nil {
			result.Failed = append(result.Failed, model.UserBatchFailure{ID: id, Error: err.Error()})
			continue
		}
		result.Done = append(result.Done, id)
	}
	return result, nil
}
