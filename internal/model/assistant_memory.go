package model

import "time"

// AssistantMemory stores only a short preference explicitly saved by its owner.
// It is neither chat history nor an authorization grant.
type AssistantMemory struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	AdminID   int       `gorm:"not null;index:idx_assistant_owner_scope,priority:1" json:"-"`
	Scope     string    `gorm:"size:24;not null;index:idx_assistant_owner_scope,priority:2" json:"scope"`
	Text      string    `gorm:"type:text;not null" json:"text"`
	UpdatedAt time.Time `json:"updated_at"`
}
