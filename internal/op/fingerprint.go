package op

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/snapshot"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// One upstream device identity per Moxia deployment, shared by every downstream
// user and API key unless a fingerprint profile explicitly selects another seed.
var (
	fingerprintInstanceMu        sync.Mutex
	fingerprintInstanceID        string
	fingerprintInstancePersisted bool
)

// EnsureFingerprintInstanceID creates the deployment seed once and publishes the
// database winner. Do not use SettingSetString: this internal key may not exist.
func EnsureFingerprintInstanceID() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), cacheOperationTimeout)
	defer cancel()
	return ensureFingerprintInstanceID(ctx)
}

func ensureFingerprintInstanceID(ctx context.Context) (string, error) {
	store := db.GetDB()
	if store == nil {
		return "", fmt.Errorf("fingerprint instance ID requires a database")
	}
	store = store.WithContext(ctx)
	// Serialize publication with settings refresh/import, as other settings writers do.
	settingWriteMu.Lock()
	defer settingWriteMu.Unlock()
	fingerprintInstanceMu.Lock()
	defer fingerprintInstanceMu.Unlock()

	publish := func(value string) (string, error) {
		settingCache.Set(model.SettingKeyFingerprintInstanceID, value)
		fingerprintInstanceID = value
		fingerprintInstancePersisted = true
		return value, nil
	}
	if value, ok := settingCache.Get(model.SettingKeyFingerprintInstanceID); ok && strings.TrimSpace(value) != "" {
		return publish(value)
	}

	var row model.Setting
	err := store.Where(model.SettingKeyIs(model.SettingKeyFingerprintInstanceID)).Take(&row).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return "", fmt.Errorf("read fingerprint instance ID: %w", err)
	}
	if err == nil && strings.TrimSpace(row.Value) != "" {
		return publish(row.Value)
	}
	// A blank historical row needs a conditional repair after the insert attempt.
	hadBlankRow := err == nil
	blankValue := row.Value
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate fingerprint instance ID: %w", err)
	}
	generated := hex.EncodeToString(buf)
	if err := store.Clauses(clause.OnConflict{DoNothing: true}).Create(&model.Setting{
		Key: model.SettingKeyFingerprintInstanceID, Value: generated,
	}).Error; err != nil {
		return "", fmt.Errorf("create fingerprint instance ID: %w", err)
	}
	if hadBlankRow {
		if err := store.Model(&model.Setting{}).
			Where(model.SettingKeyIs(model.SettingKeyFingerprintInstanceID)).
			Where(clause.Eq{Column: clause.Column{Name: "value"}, Value: blankValue}).
			Update("Value", generated).Error; err != nil {
			return "", fmt.Errorf("repair blank fingerprint instance ID: %w", err)
		}
	}
	// A different process may have inserted first. Never publish our losing seed.
	if err := store.Where(model.SettingKeyIs(model.SettingKeyFingerprintInstanceID)).Take(&row).Error; err != nil {
		return "", fmt.Errorf("reload fingerprint instance ID: %w", err)
	}
	if strings.TrimSpace(row.Value) == "" {
		return "", fmt.Errorf("persisted fingerprint instance ID is empty")
	}
	return publish(row.Value)
}

// FingerprintInstanceID returns the persisted process seed. Callers without an
// error return must fail visibly on database/random-source errors, never silently
// switch identity. Only database-free tests may use an ephemeral seed.
func FingerprintInstanceID() string {
	fingerprintInstanceMu.Lock()
	if fingerprintInstancePersisted {
		value := fingerprintInstanceID
		fingerprintInstanceMu.Unlock()
		return value
	}
	fingerprintInstanceMu.Unlock()
	if db.GetDB() != nil {
		value, err := EnsureFingerprintInstanceID()
		if err != nil {
			panic(fmt.Errorf("initialize fingerprint instance ID: %w", err))
		}
		return value
	}
	fingerprintInstanceMu.Lock()
	defer fingerprintInstanceMu.Unlock()
	if fingerprintInstanceID == "" {
		buf := make([]byte, 32)
		if _, err := rand.Read(buf); err != nil {
			sum := sha256.Sum256([]byte("moxia:fingerprint:instance:fallback-seed"))
			fingerprintInstanceID = hex.EncodeToString(sum[:])
		} else {
			fingerprintInstanceID = hex.EncodeToString(buf)
		}
	}
	return fingerprintInstanceID
}

func ClaudeFingerprintDeviceID() string { return snapshot.ClaudeFingerprintDeviceID() }

// ClaudeFingerprintDeviceIDForSeed delegates to the single derivation implementation.
func ClaudeFingerprintDeviceIDForSeed(seed string) string {
	return snapshot.ClaudeFingerprintDeviceIDForSeed(seed)
}

func CodexInstallationID() string { return snapshot.CodexInstallationID() }

// CodexInstallationIDForSeed delegates to the single derivation implementation.
func CodexInstallationIDForSeed(seed string) string {
	return snapshot.CodexInstallationIDForSeed(seed)
}
