package model

import "time"

type ModelAuditCreativeRound struct {
	RoundID          string    `json:"round_id" gorm:"primaryKey;size:40"`
	Mode             string    `json:"mode" gorm:"size:16;default:'open'"`
	Revision         int       `json:"revision" gorm:"default:1"`
	AutoRetryInvalid bool      `json:"auto_retry_invalid" gorm:"default:false"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

func (ModelAuditCreativeRound) TableName() string { return "model_audit_creative_rounds" }

func (r ModelAuditCreative) EffectiveGeneration() int {
	if r.Generation < 1 {
		return 1
	}
	return r.Generation
}
func IsCreativeActiveStatus(status string) bool {
	switch status {
	case CreativePending, CreativePaused, CreativeRunning, CreativeRetryWait:
		return true
	}
	return false
}
func IsCreativeTerminalStatus(status string) bool {
	switch status {
	case CreativeDone, CreativeInvalid, CreativeFailed, CreativeTimeout, CreativeCanceled:
		return true
	}
	return false
}
