package op

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
	"gorm.io/gorm"
)

func UserCheckInStatus(userID int, ctx context.Context) (model.UserCheckInStatus, error) {
	return UserCheckInStatusAt(userID, time.Now(), ctx)
}

func UserCheckInStatusAt(userID int, now time.Time, ctx context.Context) (model.UserCheckInStatus, error) {
	user, err := UserGet(userID)
	if err != nil {
		return model.UserCheckInStatus{}, err
	}
	cfg := loadCheckInConfig()
	day := checkInDay(now)
	status := model.UserCheckInStatus{
		Enabled:       cfg.enabled,
		Today:         day,
		RewardMode:    cfg.rewardMode,
		RewardAmount:  cfg.rewardAmount,
		RewardMin:     cfg.rewardMin,
		RewardMax:     cfg.rewardMax,
		Balance:       user.Balance,
		NextCheckInAt: nextCheckInAt(now).Unix(),
	}

	var checkIn model.UserCheckIn
	err = db.GetDB().WithContext(ctx).
		Where("user_id = ? AND day = ?", user.ID, day).
		First(&checkIn).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return status, nil
	}
	if err != nil {
		return model.UserCheckInStatus{}, err
	}
	status.CheckedToday = true
	status.LastAmount = checkIn.Amount
	status.CheckedAt = checkIn.CreatedAt
	return status, nil
}

func UserCheckIn(userID int, ctx context.Context) (model.UserCheckInResponse, error) {
	return UserCheckInAt(userID, time.Now(), ctx)
}

func UserCheckInAt(userID int, now time.Time, ctx context.Context) (model.UserCheckInResponse, error) {
	cfg := loadCheckInConfig()
	if !cfg.enabled {
		return model.UserCheckInResponse{}, fmt.Errorf("daily check-in is disabled")
	}

	day := checkInDay(now)
	reward := checkInReward(cfg)
	if reward <= 0 {
		return model.UserCheckInResponse{}, fmt.Errorf("check-in reward must be positive")
	}

	// 与扣费同一把用户锁，余额用 balance = balance + ? 写入，不会盖掉同时发生的扣费。
	mu := lockUser(userID)
	mu.Lock()
	defer mu.Unlock()
	var checkedUser model.User
	var checkedAt int64
	err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var existing model.UserCheckIn
		err := tx.Where("user_id = ? AND day = ?", userID, day).First(&existing).Error
		if err == nil {
			return fmt.Errorf("already checked in today")
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}

		var user model.User
		if err := tx.First(&user, userID).Error; err != nil {
			return err
		}
		user.Normalize()
		if !user.IsActive() {
			return fmt.Errorf("user disabled")
		}

		checkIn := model.UserCheckIn{
			UserID: user.ID,
			Day:    day,
			Amount: reward,
		}
		if err := tx.Create(&checkIn).Error; err != nil {
			return fmt.Errorf("already checked in today")
		}
		checkedAt = checkIn.CreatedAt

		if err := tx.Model(&model.User{}).Where("id = ?", user.ID).Update("balance", gorm.Expr("balance + ?", reward)).Error; err != nil {
			return fmt.Errorf("failed to apply check-in reward: %w", err)
		}
		if err := tx.Model(&model.User{}).Where("id = ?", user.ID).Pluck("balance", &user.Balance).Error; err != nil {
			return fmt.Errorf("failed to apply check-in reward: %w", err)
		}
		checkedUser = user
		return nil
	})
	if err != nil {
		return model.UserCheckInResponse{}, err
	}
	checkedUser = userCacheMergeMoney(checkedUser)

	status := model.UserCheckInStatus{
		Enabled:       cfg.enabled,
		CheckedToday:  true,
		Today:         day,
		RewardMode:    cfg.rewardMode,
		RewardAmount:  cfg.rewardAmount,
		RewardMin:     cfg.rewardMin,
		RewardMax:     cfg.rewardMax,
		LastAmount:    reward,
		Balance:       checkedUser.Balance,
		CheckedAt:     checkedAt,
		NextCheckInAt: nextCheckInAt(now).Unix(),
	}
	return model.UserCheckInResponse{
		User:   model.NewUserResponseAt(checkedUser, now),
		Status: status,
		Reward: reward,
	}, nil
}

type checkInConfig struct {
	enabled      bool
	rewardMode   model.CheckInRewardMode
	rewardAmount float64
	rewardMin    float64
	rewardMax    float64
}

func loadCheckInConfig() checkInConfig {
	enabled, err := SettingGetBool(model.SettingKeyCheckInEnabled)
	if err != nil {
		enabled = false
	}
	modeValue, err := SettingGetString(model.SettingKeyCheckInRewardMode)
	if err != nil {
		modeValue = string(model.CheckInRewardModeFixed)
	}
	mode := model.CheckInRewardMode(strings.TrimSpace(modeValue))
	if mode != model.CheckInRewardModeRandom {
		mode = model.CheckInRewardModeFixed
	}
	cfg := checkInConfig{
		enabled:      enabled,
		rewardMode:   mode,
		rewardAmount: settingFloat(model.SettingKeyCheckInRewardAmount, 100),
		rewardMin:    settingFloat(model.SettingKeyCheckInRewardMin, 100),
		rewardMax:    settingFloat(model.SettingKeyCheckInRewardMax, 200),
	}
	if cfg.rewardAmount <= 0 {
		cfg.rewardAmount = 100
	}
	if cfg.rewardMin <= 0 {
		cfg.rewardMin = 100
	}
	if cfg.rewardMax <= 0 {
		cfg.rewardMax = cfg.rewardMin
	}
	if cfg.rewardMax < cfg.rewardMin {
		cfg.rewardMin, cfg.rewardMax = cfg.rewardMax, cfg.rewardMin
	}
	return cfg
}

func settingFloat(key model.SettingKey, fallback float64) float64 {
	value, err := SettingGetString(key)
	if err != nil {
		return fallback
	}
	parsed, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
	if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
		return fallback
	}
	return parsed
}

func checkInReward(cfg checkInConfig) float64 {
	if cfg.rewardMode != model.CheckInRewardModeRandom {
		return roundBalance(cfg.rewardAmount)
	}
	if cfg.rewardMax <= cfg.rewardMin {
		return roundBalance(cfg.rewardMin)
	}
	const precision = int64(1000000)
	n, err := rand.Int(rand.Reader, big.NewInt(precision+1))
	if err != nil {
		return roundBalance(cfg.rewardMin)
	}
	ratio := float64(n.Int64()) / float64(precision)
	return roundBalance(cfg.rewardMin + (cfg.rewardMax-cfg.rewardMin)*ratio)
}

func checkInDay(now time.Time) string {
	return now.Local().Format("2006-01-02")
}

func nextCheckInAt(now time.Time) time.Time {
	local := now.Local()
	return time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, local.Location())
}
