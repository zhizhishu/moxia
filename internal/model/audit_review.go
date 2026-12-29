package model

import "time"

// AuditReview is the administrator's assessment of a specific audit stage.
// It never replaces the enforcement verdict or carries a copy of the sample.
type AuditReview struct {
	RecordID  uint      `gorm:"primaryKey;autoIncrement:false" json:"record_id"`
	AdminID   int       `gorm:"primaryKey;autoIncrement:false;index" json:"-"`
	Label     string    `gorm:"size:24;not null" json:"label"`
	Note      string    `gorm:"type:text" json:"note"`
	UpdatedAt time.Time `json:"updated_at"`
}
