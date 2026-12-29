package model

import "time"

// AuditSettingChange is a commit receipt, not another settings store. Native
// saves keep no configuration body. Only a narrowly scoped assistant edit
// retains its prior instruction, so it can be restored as a NEW checked edit.
type AuditSettingChange struct {
	ID                   uint64     `gorm:"primaryKey;autoIncrement" json:"id"`
	SettingKey           SettingKey `gorm:"size:64;not null;index" json:"key"`
	AdminID              int        `gorm:"not null" json:"admin_id"`
	Source               string     `gorm:"size:20;not null" json:"source"`
	RuleID               string     `gorm:"type:text" json:"rule_id,omitempty"`
	PreviousInstructions string     `gorm:"type:text" json:"-"`
	AfterDigest          string     `gorm:"size:64;not null" json:"-"`
	CreatedAt            time.Time  `json:"created_at"`
}
