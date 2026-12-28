package op

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/snapshot"
	"gorm.io/gorm"
)

const cacheOperationTimeout = 60 * time.Second

// Register without waiting for InitCache: tests and internal handlers may use
// audit persistence and fingerprint identity before the server boot path runs.
func init() {
	snapshot.RegisterInstanceSeed(FingerprintInstanceID)
	snapshot.RegisterAuditRecorder(requestAuditDBRecorder{})
}

type requestAuditDBRecorder struct{}

func (requestAuditDBRecorder) Begin() func(*model.RequestAuditRecord) error {
	store := db.GetDB()
	if store == nil {
		return nil
	}
	return func(rec *model.RequestAuditRecord) error {
		return db.WriteExec(context.Background(), func(conn *gorm.DB) error {
			if db.GetDB() != store {
				return errors.New("audit database changed before record was saved")
			}
			return conn.Create(rec).Error
		})
	}
}

func InitCache() error {
	ctx, cancel := context.WithTimeout(context.Background(), cacheOperationTimeout)
	defer cancel()
	return initCache(ctx)
}

// initCache publishes settings, ensures the deployment identity, then reloads the
// remaining caches. It must not be called while holding settingWriteMu.
func initCache(ctx context.Context) error {
	// Load before accepting traffic; a restart must not revoke a pause.
	if db.GetDB().Migrator().HasTable(&model.UserPause{}) {
		if err := UserPauseRefreshCache(ctx); err != nil {
			return fmt.Errorf("pause cache initialization: %w", err)
		}
	}
	if err := settingRefreshCache(ctx); err != nil {
		return fmt.Errorf("setting refresh cache error: %v", err)
	}
	if _, err := EnsureFingerprintInstanceID(); err != nil {
		return fmt.Errorf("fingerprint instance ID initialization error: %w", err)
	}
	return refreshRuntimeCaches(ctx)
}

// refreshRuntimeCaches reloads every cache except settings. Profile seeding may
// initialize the instance identity, so callers must not hold settingWriteMu.
func refreshRuntimeCaches(ctx context.Context) error {
	if err := userRefreshCache(ctx); err != nil {
		return fmt.Errorf("user refresh cache error: %v", err)
	}
	if err := channelRefreshCache(ctx); err != nil {
		return fmt.Errorf("channel refresh cache error: %v", err)
	}
	if err := fingerprintProfileRefreshCache(ctx); err != nil {
		return fmt.Errorf("fingerprint profile refresh cache error: %v", err)
	}
	if err := accessPlanRefreshCache(ctx); err != nil {
		return fmt.Errorf("access plan refresh cache error: %v", err)
	}
	if err := apiKeyRefreshCache(ctx); err != nil {
		return fmt.Errorf("api key refresh cache error: %v", err)
	}
	if err := llmRefreshCache(ctx); err != nil {
		return fmt.Errorf("llm refresh cache error: %v", err)
	}
	if err := statsRefreshCache(ctx); err != nil {
		return fmt.Errorf("stats refresh cache error: %v", err)
	}
	return nil
}

func SaveCache() error {
	ctx, cancel := context.WithTimeout(context.Background(), cacheOperationTimeout)
	defer cancel()
	billingErr := UserBillingFlushPending(ctx)
	return errors.Join(billingErr, StatsSaveDB(ctx), ChannelKeySaveDB(ctx), RelayLogSaveDBTask(ctx),
		UserRelayIPSaveDB(ctx), UserAccessSaveDB(ctx), UserClientSaveDB(ctx), APIKeyLastUsedSaveDB(ctx))
}
