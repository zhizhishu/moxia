package model

import (
	"context"

	"gorm.io/gorm"
)

// 异步归档侧通道的附件归属与状态。
//
// 附件依附正式分配的日志 ID + attempt + field + ordinal（见 op.RelayLogAdd /
// relay_entry 预分配的 requestLogID），而不是依附压缩后的日志正文：正文只保留
// 占位符，后台成功写盘后才把状态改为 saved，绝不反写已落库/已压缩正文冒充原文。
const (
	RelayLogAttachmentStatePending     = "pending"
	RelayLogAttachmentStateSaved       = "saved"
	RelayLogAttachmentStateOmitted     = "omitted"
	RelayLogAttachmentStateUnavailable = "unavailable"
)

// RelayLogAttachment 是一条日志某个字段里某个序号附件（图片）的侧通道记录。
// 状态机：pending -> saved / unavailable；未入队或被预算拒绝直接 omitted。
// saved 才在附件查询的可见区出现；pending / omitted / unavailable 单列。
type RelayLogAttachment struct {
	ID             int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	LogID          int64  `json:"log_id" gorm:"not null;uniqueIndex:idx_relay_log_attachment_key;index"`
	Attempt        int    `json:"attempt" gorm:"not null;default:0;uniqueIndex:idx_relay_log_attachment_key"`
	Field          string `json:"field" gorm:"size:32;not null;uniqueIndex:idx_relay_log_attachment_key"`
	Ordinal        int    `json:"ordinal" gorm:"not null;default:0;uniqueIndex:idx_relay_log_attachment_key"`
	OwnerUserID    int    `json:"owner_user_id" gorm:"not null;default:0"`
	OwnerAPIKeyID  int    `json:"owner_api_key_id" gorm:"not null;default:0"`
	AuthGeneration uint64 `json:"auth_generation" gorm:"not null;default:0"`
	State          string `json:"state" gorm:"size:16;not null;default:'pending';index"`
	Reason         string `json:"reason" gorm:"size:128;not null;default:''"`
	Kind           string `json:"kind" gorm:"size:16;not null;default:'image'"`
	Hash           string `json:"hash" gorm:"size:64;not null;default:''"`
	Mime           string `json:"mime" gorm:"size:64;not null;default:''"`
	Size           int64  `json:"size" gorm:"not null;default:0"`
	Time           int64  `json:"time" gorm:"not null;default:0"`
	UpdatedAt      int64  `json:"updated_at" gorm:"not null;default:0"`
}

// RelayLogAttachmentView 把四种状态分开返回；saved 才属于可见原图附件，
// 其它三种是诚实的缺口/在途状态，不混进 saved。
type RelayLogAttachmentView struct {
	Saved       []RelayLogAttachment `json:"saved"`
	Pending     []RelayLogAttachment `json:"pending"`
	Omitted     []RelayLogAttachment `json:"omitted"`
	Unavailable []RelayLogAttachment `json:"unavailable"`
}

// RelayLogDetailAttachmentsLoader is installed by internal/op (which owns the
// relay_log_attachments table) so the authorized full-row detail read can attach
// the four-state attachment view without model importing op/db (import cycle).
var RelayLogDetailAttachmentsLoader func(ctx context.Context, logID int64) (RelayLogAttachmentView, error)

func relayLogAfterFindWantsAttachments(tx *gorm.DB) bool {
	if tx == nil || tx.Statement == nil {
		return true
	}
	// List/export queries omit the bulky content columns; partial selects (cache/
	// parent/ownership probes) only need identity columns. Only the full-row detail
	// read wants the attachment sidecar.
	if len(tx.Statement.Omits) > 0 {
		return false
	}
	if len(tx.Statement.Selects) > 0 {
		for _, s := range tx.Statement.Selects {
			if s == "*" {
				return true
			}
		}
		return false
	}
	return true
}

func (l *RelayLog) loadDetailAttachments(tx *gorm.DB) {
	if l == nil || l.ID <= 0 || RelayLogDetailAttachmentsLoader == nil || !relayLogAfterFindWantsAttachments(tx) {
		return
	}
	ctx := context.Background()
	if tx != nil && tx.Statement != nil && tx.Statement.Context != nil {
		ctx = tx.Statement.Context
	}
	if view, err := RelayLogDetailAttachmentsLoader(ctx, l.ID); err == nil &&
		len(view.Saved)+len(view.Pending)+len(view.Omitted)+len(view.Unavailable) > 0 {
		v := view
		l.Attachments = &v
	}
}
