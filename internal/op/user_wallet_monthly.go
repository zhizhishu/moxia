package op

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
	"gorm.io/gorm"
)

func UserApplyBalance(userID int, amount float64, ctx context.Context) (model.User, error) {
	if amount <= 0 {
		return model.User{}, fmt.Errorf("balance amount must be positive")
	}
	mu := lockUser(userID)
	mu.Lock()
	defer mu.Unlock()
	user, err := UserGet(userID)
	if err != nil {
		return model.User{}, err
	}
	conn := db.GetDB().WithContext(ctx).Model(&model.User{}).Where("id = ?", user.ID)
	if err := conn.Update("balance", gorm.Expr("balance + ?", amount)).Error; err != nil {
		return model.User{}, fmt.Errorf("failed to apply balance: %w", err)
	}
	if err := db.GetDB().WithContext(ctx).Model(&model.User{}).Where("id = ?", user.ID).Pluck("balance", &user.Balance).Error; err != nil {
		return model.User{}, fmt.Errorf("failed to apply balance: %w", err)
	}
	userCache.Set(user.ID, user)
	return user, nil
}

func UserApplyMonthly(userID int, monthlyLimit float64, days int, ctx context.Context) (model.User, error) {
	if days <= 0 {
		return model.User{}, fmt.Errorf("monthly days must be positive")
	}
	if monthlyLimit <= 0 {
		return model.User{}, fmt.Errorf("monthly limit must be positive")
	}
	mu := lockUser(userID)
	mu.Lock()
	defer mu.Unlock()
	user, err := UserGet(userID)
	if err != nil {
		return model.User{}, err
	}
	now := time.Now()
	expireAt := now.Add(time.Duration(days) * 24 * time.Hour).Unix()
	if user.MonthlyExpireAt > now.Unix() {
		expireAt = time.Unix(user.MonthlyExpireAt, 0).Add(time.Duration(days) * 24 * time.Hour).Unix()
	}
	user.MonthlyLimit = maxFloat(monthlyLimit, 0)
	user.MonthlyUsed = 0
	user.MonthlyExpireAt = expireAt
	user.MonthlyResetAt = nextMonthlyReset(now).Unix()
	if err := db.GetDB().WithContext(ctx).Model(&model.User{}).Where("id = ?", user.ID).Updates(map[string]any{
		"monthly_limit":     user.MonthlyLimit,
		"monthly_used":      user.MonthlyUsed,
		"monthly_expire_at": user.MonthlyExpireAt,
		"monthly_reset_at":  user.MonthlyResetAt,
	}).Error; err != nil {
		return model.User{}, fmt.Errorf("failed to apply monthly card: %w", err)
	}
	userCache.Set(user.ID, user)
	return user, nil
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
	user.MonthlyUsed = 0
	user.MonthlyResetAt = nextResetAt
	if err := db.GetDB().WithContext(ctx).Model(&model.User{}).Where("id = ?", user.ID).Updates(map[string]any{
		"monthly_used":     user.MonthlyUsed,
		"monthly_reset_at": user.MonthlyResetAt,
	}).Error; err != nil {
		return model.User{}, err
	}
	userCache.Set(user.ID, user)
	return user, nil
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
