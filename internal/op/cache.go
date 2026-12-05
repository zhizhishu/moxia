package op

import (
	"context"
	"fmt"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/snapshot"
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
		return store.Create(rec).Error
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
	if err := StatsSaveDB(ctx); err != nil {
		return err
	}
	if err := ChannelKeySaveDB(ctx); err != nil {
		return err
	}
	if err := RelayLogSaveDBTask(ctx); err != nil {
		return err
	}
	// relay IP 审计改成周期批量落库后(见 UserRecordRelayIP), 优雅退出时把待落库的
	// last_relay_ip/at 余量刷进 DB, 否则最多丢一个周期(1 分钟)的审计更新。
	if err := UserRelayIPSaveDB(ctx); err != nil {
		return err
	}
	// 用户 IP / 客户端来源记录同理：退出前把内存里攒的刷进 DB。
	if err := UserAccessSaveDB(ctx); err != nil {
		return err
	}
	if err := UserClientSaveDB(ctx); err != nil {
		return err
	}
	if err := APIKeyLastUsedSaveDB(ctx); err != nil {
		return err
	}
	return nil
}
