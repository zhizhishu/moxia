package op

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

func UserApplyBalance(userID int, amount float64, ctx context.Context) (model.User, error) {
	if amount <= 0 {
		return model.User{}, fmt.Errorf("balance amount must be positive")
	}
	mu := lockUser(userID)
	mu.Lock()
	defer mu.Unlock()
	var user model.User
	err := db.WriteTx(ctx, func(tx *gorm.DB) error {
		if err := tx.Model(&model.User{}).Where("id = ?", userID).Update("balance", gorm.Expr("balance + ?", amount)).Error; err != nil {
			return err
		}
		var err error
		user, err = batchWalletUser(tx, userID)
		return err
	})
	if err != nil {
		return model.User{}, fmt.Errorf("failed to apply balance: %w", err)
	}
	return userCacheMergeMoney(user), nil
}

// userCacheMergeMoney 把库里刚写好的余额 / 月卡字段合进缓存里的最新用户对象。
// 只覆盖这几列：缓存里还有没落库的审计字段（最近调用 IP / 时间），不能被库里的旧值盖掉。
// 调用方必须持有 lockUser。
func userCacheMergeMoney(src model.User) model.User {
	user, ok := userCache.Get(src.ID)
	if !ok {
		user = src
	}
	user.Balance = src.Balance
	user.MonthlyLimit = src.MonthlyLimit
	user.MonthlyUsed = src.MonthlyUsed
	user.MonthlyExpireAt = src.MonthlyExpireAt
	user.MonthlyResetAt = src.MonthlyResetAt
	user.Normalize()
	userCache.Set(user.ID, user)
	return user
}

func UserRefreshMonthlyWindow(userID int, ctx context.Context) (model.User, error) {
	user, err := UserGet(userID)
	if err != nil {
		return model.User{}, err
	}
	if !userMonthlyActive(user) {
		return user, nil
	}
	now := time.Now()
	nextResetAt := nextMonthlyReset(now).Unix()
	if user.MonthlyResetAt > now.Unix() && user.MonthlyResetAt <= nextResetAt {
		return user, nil
	}
	err = db.WriteTx(ctx, func(tx *gorm.DB) error {
		var err error
		user, err = batchWalletUser(tx, userID)
		if err != nil {
			return err
		}
		return rollWalletWindow(tx, &user, now)
	})
	if err != nil {
		return model.User{}, err
	}
	return userBillingLimitCached(userCacheMergeMoney(user)), nil
}

func rollWalletWindow(tx *gorm.DB, user *model.User, now time.Time) error {
	next := nextMonthlyReset(now).Unix()
	if user.MonthlyLimit <= 0 || user.MonthlyExpireAt <= now.Unix() || (user.MonthlyResetAt > now.Unix() && user.MonthlyResetAt <= next) {
		return nil
	}
	user.MonthlyResetAt, user.MonthlyUsed = next, 0
	return tx.Model(user).Updates(map[string]any{"monthly_reset_at": next, "monthly_used": 0}).Error
}

func userMonthlyActive(user model.User) bool {
	return user.MonthlyExpireAt > time.Now().Unix() && user.MonthlyLimit > 0
}

func nextMonthlyReset(now time.Time) time.Time {
	return time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, now.Location())
}

func resolveMonthlyLimit(monthlyLimit float64, dailyLimit, dailyQuota *float64) float64 {
	if dailyQuota != nil {
		return maxFloat(*dailyQuota, 0)
	}
	if dailyLimit != nil {
		return maxFloat(*dailyLimit, 0)
	}
	return maxFloat(monthlyLimit, 0)
}

func resolveMonthlyUsed(monthlyUsed float64, dailyUsed *float64) float64 {
	if dailyUsed != nil {
		return maxFloat(*dailyUsed, 0)
	}
	return maxFloat(monthlyUsed, 0)
}

func resolveUnixSeconds(raw int64, aliases ...string) (int64, error) {
	for _, alias := range aliases {
		alias = strings.TrimSpace(alias)
		if alias == "" {
			continue
		}
		parsed, err := parseUnixSecondsAlias(alias)
		if err != nil {
			return 0, err
		}
		return maxInt64(parsed, 0), nil
	}
	return maxInt64(raw, 0), nil
}

func parseUnixSecondsAlias(value string) (int64, error) {
	if unix, err := strconv.ParseInt(value, 10, 64); err == nil {
		return unix, nil
	}
	layouts := []string{
		time.RFC3339,
		"2006-01-02",
		"2006-01-02 15:04",
		"2006-01-02 15:04:05",
	}
	for _, layout := range layouts {
		if parsed, err := time.ParseInLocation(layout, value, time.Local); err == nil {
			return parsed.Unix(), nil
		}
	}
	return 0, fmt.Errorf("invalid time value %q, expected RFC3339 or YYYY-MM-DD", value)
}

func ensureMonthlyResetAt(monthlyLimit float64, monthlyExpireAt int64, monthlyResetAt int64, now time.Time) int64 {
	if monthlyLimit <= 0 || monthlyExpireAt <= now.Unix() {
		return monthlyResetAt
	}
	nextResetAt := nextMonthlyReset(now).Unix()
	if monthlyResetAt > now.Unix() && monthlyResetAt <= nextResetAt {
		return monthlyResetAt
	}
	return nextResetAt
}

func maxFloat(value float64, min float64) float64 {
	if value < min {
		return min
	}
	return value
}

func roundBalance(value float64) float64 {
	return math.Round(value*1000000) / 1000000
}

func maxInt64(value int64, min int64) int64 {
	if value < min {
		return min
	}
	return value
}
