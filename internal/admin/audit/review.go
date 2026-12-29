package audit

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrReviewInput = errors.New("请选择有效的复核结论，备注最多 240 字")

// The foreign record may expire while the details panel is open. Verify it
// in the same transaction as the annotation; do not load or copy its body.
func Review(ctx context.Context, adminID int, recordID uint) (model.AuditReview, error) {
	out := model.AuditReview{AdminID: adminID, RecordID: recordID}
	if recordID == 0 || adminID <= 0 {
		return out, ErrReviewInput
	}
	conn := db.GetDB().WithContext(ctx)
	var rec model.RequestAuditRecord
	if err := conn.Select("id").Where("id = ?", recordID).Take(&rec).Error; err != nil {
		return out, err
	}
	err := conn.Where("admin_id = ? AND record_id = ?", adminID, recordID).Limit(1).Find(&out).Error
	return out, err
}

func SaveReview(ctx context.Context, adminID int, recordID uint, label, note string) (model.AuditReview, error) {
	out := model.AuditReview{AdminID: adminID, RecordID: recordID, Label: label, Note: strings.TrimSpace(note)}
	if adminID <= 0 || recordID == 0 || !utf8.ValidString(out.Note) || utf8.RuneCountInString(out.Note) > 240 || strings.ContainsRune(out.Note, '\x00') {
		return out, ErrReviewInput
	}
	switch label {
	case "correct", "false_positive", "false_negative", "uncertain":
	case "":
		out.Note = ""
	default:
		return out, ErrReviewInput
	}
	err := db.WriteTx(ctx, func(tx *gorm.DB) error {
		var rec model.RequestAuditRecord
		read := tx.Select("id", "verdict")
		if !db.IsSQLite(tx) {
			read = read.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		if err := read.Where("id = ?", recordID).Take(&rec).Error; err != nil {
			return err
		}
		if label == "" {
			return tx.Where("record_id = ? AND admin_id = ?", recordID, adminID).Delete(&model.AuditReview{}).Error
		}
		return tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "record_id"}, {Name: "admin_id"}}, DoUpdates: clause.AssignmentColumns([]string{"label", "note", "updated_at"})}).Create(&out).Error
	})
	return out, err
}
