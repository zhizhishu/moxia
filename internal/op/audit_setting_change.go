package op

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	ErrAuditRevisionMissing  = errors.New("请刷新审查设置后再保存")
	ErrAuditRevisionConflict = errors.New("配置已更新，未覆盖新版本。请重新读取并核对改动")
	ErrAuditIdentityChanged  = errors.New("管理员身份已更新，请重新登录")
)

// The version belongs to the complete setting, not just the edited rule.
// Include its content so a backup import or maintenance write also invalidates
// stale previews; a fresh change ID prevents replay after undo (A -> B -> A).
type AuditSettingSnapshot struct {
	model.Setting
	Revision string                   `json:"revision,omitempty"`
	Last     model.AuditSettingChange `json:"-"`
}

func VersionedAuditKey(key model.SettingKey) bool {
	return key == model.SettingKeyRequestAudit || key == model.SettingKeyDecisionBase
}

func auditValueDigest(value string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(value)))
}

func auditSnapshot(row model.Setting, change model.AuditSettingChange) AuditSettingSnapshot {
	digest := auditValueDigest(row.Value)
	result := AuditSettingSnapshot{Setting: row, Revision: fmt.Sprintf("%d:%s", change.ID, digest)}
	if change.AfterDigest == digest {
		result.Last = change
	}
	return result
}

func loadAuditSetting(conn *gorm.DB, key model.SettingKey, lock bool) (AuditSettingSnapshot, error) {
	if !VersionedAuditKey(key) {
		return AuditSettingSnapshot{}, errors.New("not an audit setting")
	}
	var row model.Setting
	var last model.AuditSettingChange
	read := conn
	if lock && !db.IsSQLite(conn) {
		read = conn.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	if err := read.Where(model.SettingKeyIs(key)).Take(&row).Error; err != nil {
		return AuditSettingSnapshot{}, err
	}
	if err := conn.Where("setting_key = ?", key).Order("id DESC").Limit(1).Find(&last).Error; err != nil {
		return AuditSettingSnapshot{}, err
	}
	return auditSnapshot(row, last), nil
}

func ReadAuditSetting(ctx context.Context, key model.SettingKey) (AuditSettingSnapshot, error) {
	return loadAuditSetting(db.GetDB().WithContext(ctx), key, false)
}

// CommitAuditSetting is the shared commit point. Editors submit their observed
// version; the db row lock / SQLite write transaction, not the UI queue, is the
// authority. Never publish the cache or a success receipt before commit.
func CommitAuditSetting(ctx context.Context, setting model.Setting, expected string, change model.AuditSettingChange, verifiedAdmin *model.User) (AuditSettingSnapshot, error) {
	var result AuditSettingSnapshot
	if !VersionedAuditKey(setting.Key) {
		return result, errors.New("not an audit setting")
	}
	if expected == "" {
		return result, ErrAuditRevisionMissing
	}
	if change.Source == "assistant" && (verifiedAdmin == nil || change.AdminID != verifiedAdmin.ID || change.RuleID == "" || setting.Key != model.SettingKeyRequestAudit) {
		return result, ErrAuditIdentityChanged
	}
	settingWriteMu.Lock()
	defer settingWriteMu.Unlock()
	if setting.Key == model.SettingKeyRequestAudit {
		if err := validateRequestAuditChannels(setting.Value); err != nil {
			return result, err
		}
	}
	err := db.WriteTx(ctx, func(tx *gorm.DB) error {
		current, err := loadAuditSetting(tx, setting.Key, true)
		if err != nil {
			return err
		}
		if current.Revision != expected {
			return ErrAuditRevisionConflict
		}
		if verifiedAdmin != nil {
			var live model.User
			q := tx.Select("id", "role", "status", "password")
			if !db.IsSQLite(tx) {
				q = q.Clauses(clause.Locking{Strength: "UPDATE"})
			}
			if err := q.Where("id = ?", verifiedAdmin.ID).Take(&live).Error; err != nil {
				return ErrAuditIdentityChanged
			}
			live.Normalize()
			if !live.IsActive() || !live.IsAdmin() || live.Password != verifiedAdmin.Password {
				return ErrAuditIdentityChanged
			}
		}
		if current.Value == setting.Value {
			result = current
			return nil
		}
		update := tx.Model(&model.Setting{}).Where(model.SettingKeyIs(setting.Key)).Update("Value", setting.Value)
		if update.Error != nil {
			return update.Error
		}
		if update.RowsAffected != 1 {
			return ErrAuditRevisionConflict
		}
		// Use a new struct on each SQLite retry. An aborted INSERT may already
		// have assigned an ID to the previous attempt's object.
		receipt := model.AuditSettingChange{AdminID: change.AdminID, SettingKey: setting.Key, Source: change.Source, RuleID: change.RuleID, PreviousInstructions: change.PreviousInstructions, AfterDigest: auditValueDigest(setting.Value)}
		if err := tx.Create(&receipt).Error; err != nil {
			return err
		}
		// Only the latest assistant edit is reversible. The small audit trail
		// stays available without retaining a history of prompts.
		if current.Last.PreviousInstructions != "" {
			if err := tx.Model(&model.AuditSettingChange{}).Where("id = ?", current.Last.ID).Update("previous_instructions", "").Error; err != nil {
				return err
			}
		}
		result = auditSnapshot(setting, receipt)
		return nil
	})
	if err != nil {
		return AuditSettingSnapshot{}, err
	}
	settingCache.Set(setting.Key, setting.Value)
	return result, nil
}

func RecentAuditChanges(ctx context.Context) ([]model.AuditSettingChange, error) {
	var rows []model.AuditSettingChange
	err := db.GetDB().WithContext(ctx).Select("id", "setting_key", "admin_id", "source", "rule_id", "created_at").Order("id DESC").Limit(20).Find(&rows).Error
	return rows, err
}
