package op

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

func userPatchLocked(tx *gorm.DB, req model.UserPatchRequest, actorID int, ctx context.Context) (model.User, string, error) {
	// userAdminAccessMu 由外层 UserPatch 在事务前就位（见那里的注）：这里不能再拿，
	// Go 的 sync.Mutex 不可重入，再拿就是死锁。
	user, err := batchWalletUser(tx, req.ID)
	if err != nil {
		return model.User{}, "", err
	}
	oldUsername := user.Username
	updates := map[string]any{}

	if req.Username != nil {
		username := strings.TrimSpace(*req.Username)
		if username == "" {
			return model.User{}, "", fmt.Errorf("username is required")
		}
		if username != user.Username {
			if otherID, ok := userNameIDMap.Get(normalizeUsername(username)); ok && otherID != user.ID {
				return model.User{}, "", fmt.Errorf("username already exists")
			}
		}
		user.Username = username
		updates["username"] = username
	}

	role, status := user.Role, user.Status
	if req.Role != nil {
		role = *req.Role
		if role == "" {
			role = model.UserRoleUser
		}
	}
	if req.Status != nil {
		status = *req.Status
		if status == "" {
			status = model.UserStatusActive
		}
	}
	if req.Role != nil || req.Status != nil {
		if err := validateUserRoleStatus(role, status); err != nil {
			return model.User{}, "", err
		}
		if err := ensureAdminKeepsAccess(user, role, status, actorID, ctx); err != nil {
			return model.User{}, "", err
		}
		user.Role, user.Status = role, status
		updates["role"] = role
		updates["status"] = status
	}

	if req.Note != nil {
		user.Note = *req.Note
		updates["note"] = user.Note
	}

	monthlyTouched := false
	if req.DailyQuota != nil || req.DailyLimit != nil || req.MonthlyLimit != nil {
		current := user.MonthlyLimit
		if req.MonthlyLimit != nil {
			current = *req.MonthlyLimit
		}
		user.MonthlyLimit = resolveMonthlyLimit(current, req.DailyLimit, req.DailyQuota)
		monthlyTouched = true
	}
	if req.DailyUsed != nil || req.MonthlyUsed != nil {
		current := user.MonthlyUsed
		if req.MonthlyUsed != nil {
			current = *req.MonthlyUsed
		}
		user.MonthlyUsed = resolveMonthlyUsed(current, req.DailyUsed)
		updates["monthly_used"] = user.MonthlyUsed
	}
	if expireAt, ok, err := patchUnix(req.MonthlyExpireAt, req.MonthlyExpireAtISO); err != nil {
		return model.User{}, "", err
	} else if ok {
		user.MonthlyExpireAt = expireAt
		monthlyTouched = true
	}
	if resetAt, ok, err := patchUnix(req.MonthlyResetAt, req.NextResetAtISO, req.MonthlyResetAtISO); err != nil {
		return model.User{}, "", err
	} else if ok {
		user.MonthlyResetAt = resetAt
		monthlyTouched = true
	}
	if monthlyTouched {
		user.MonthlyResetAt = ensureMonthlyResetAt(user.MonthlyLimit, user.MonthlyExpireAt, user.MonthlyResetAt, time.Now())
		updates["monthly_limit"] = user.MonthlyLimit
		updates["monthly_expire_at"] = user.MonthlyExpireAt
		updates["monthly_reset_at"] = user.MonthlyResetAt
	}

	var balanceLog *model.UserBalanceLog
	if req.Balance != nil {
		next := maxFloat(*req.Balance, 0)
		if next != user.Balance {
			reason := "保存资料时直接改"
			if req.BalanceReason != nil && strings.TrimSpace(*req.BalanceReason) != "" {
				reason = trimBalanceReason(*req.BalanceReason)
			}
			balanceLog = &model.UserBalanceLog{
				UserID:        user.ID,
				ActorID:       actorID,
				ActorName:     userActorName(actorID),
				Mode:          model.UserBalanceModeSet,
				Delta:         roundBalance(next - user.Balance),
				BalanceBefore: user.Balance,
				BalanceAfter:  next,
				Reason:        reason,
			}
			user.Balance = next
			updates["balance"] = next
		}
	}

	// 用户独立限速（最高优先级层）：nil = 不改。每一项都先校验收到的值，
	// 再按「改完之后」的组合校验一次；负数直接报错，不收敛成 0 —— 那会把「填错了」
	// 静默变成「不限」。TPM（每分钟 token 上限）与 RPM/成功数同一套口径：0 = 不限。
	requestLimitTouched := false
	if req.RequestLimitEnabled != nil {
		user.RequestLimitEnabled = *req.RequestLimitEnabled
		updates["request_limit_enabled"] = user.RequestLimitEnabled
		requestLimitTouched = true
	}
	if req.RequestLimitWindowMinutes != nil {
		if err := model.ValidateRequestLimitWindow(*req.RequestLimitWindowMinutes, false); err != nil {
			return model.User{}, "", err
		}
		user.RequestLimitWindowMinutes = *req.RequestLimitWindowMinutes
		updates["request_limit_window_minutes"] = user.RequestLimitWindowMinutes
		requestLimitTouched = true
	}
	if req.RequestLimitTPM != nil {
		if err := model.ValidateRequestLimitTokens(*req.RequestLimitTPM); err != nil {
			return model.User{}, "", err
		}
		user.RequestLimitTPM = *req.RequestLimitTPM
		updates["request_limit_tpm"] = user.RequestLimitTPM
		requestLimitTouched = true
	}
	if req.RequestLimitMaxConcurrent != nil {
		if err := model.ValidateRequestLimitMaxConcurrent(*req.RequestLimitMaxConcurrent); err != nil {
			return model.User{}, "", err
		}
		user.RequestLimitMaxConcurrent = *req.RequestLimitMaxConcurrent
		updates["request_limit_max_concurrent"] = user.RequestLimitMaxConcurrent
		requestLimitTouched = true
	}
	if req.RequestLimitRequests != nil || req.RequestLimitSuccess != nil {
		nextRequests, nextSuccess := user.RequestLimitRequests, user.RequestLimitSuccess
		if req.RequestLimitRequests != nil {
			nextRequests = *req.RequestLimitRequests
		}
		if req.RequestLimitSuccess != nil {
			nextSuccess = *req.RequestLimitSuccess
		}
		if err := model.ValidateRequestLimitCounts(nextRequests, nextSuccess); err != nil {
			return model.User{}, "", err
		}
		user.RequestLimitRequests = nextRequests
		user.RequestLimitSuccess = nextSuccess
		updates["request_limit_requests"] = nextRequests
		updates["request_limit_success"] = nextSuccess
		requestLimitTouched = true
	}
	if requestLimitTouched {
		// 窗口 0 只在「改完之后的用户配了 RPM / TPM / 最大并发」时合法（运行时按 1 分钟）；旧形态
		// （只配成功数 / 什么都没配）保持既有校验：开着就必须 ≥ 1 分钟。负数与非整数仍由上面拒。
		requireWindow := user.RequestLimitEnabled && user.RequestLimitRequests <= 0 &&
			user.RequestLimitTPM <= 0 && user.RequestLimitMaxConcurrent <= 0
		if err := model.ValidateRequestLimitWindow(user.RequestLimitWindowMinutes, requireWindow); err != nil {
			return model.User{}, "", err
		}
	}

	if len(updates) > 0 {
		if err := tx.Model(&model.User{}).Where("id = ?", user.ID).Updates(updates).Error; err != nil {
			return model.User{}, "", fmt.Errorf("failed to update user: %w", err)
		}
		if balanceLog != nil {
			if err := tx.Create(balanceLog).Error; err != nil {
				return model.User{}, "", fmt.Errorf("failed to record balance change: %w", err)
			}
		}
	}
	return user, oldUsername, nil
}

// patchUnix 解析一个可选的时间字段：任一 ISO 别名非空就用它，否则用原始秒数；都没带返回 ok=false。
func patchUnix(raw *int64, aliases ...*string) (int64, bool, error) {
	for _, alias := range aliases {
		if alias == nil || strings.TrimSpace(*alias) == "" {
			continue
		}
		parsed, err := parseUnixSecondsAlias(strings.TrimSpace(*alias))
		if err != nil {
			return 0, false, err
		}
		return maxInt64(parsed, 0), true, nil
	}
	if raw != nil {
		return maxInt64(*raw, 0), true, nil
	}
	return 0, false, nil
}
