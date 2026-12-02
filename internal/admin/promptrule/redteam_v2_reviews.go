package promptrule

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
	"gorm.io/gorm"
)

// Reviews append interpretations; raw observations and deterministic scores stay intact.
func (s *Service) V2ReviewRun(ctx context.Context, id int64, operatorID int, request V2ReviewBody) (model.RedTeamV2Review, error) {
	request.Reason = strings.TrimSpace(request.Reason)
	if request.Decision != "confirmed" && request.Decision != "rejected" && request.Decision != "uncertain" {
		return model.RedTeamV2Review{}, failure(Invalid, "复核结论需为 confirmed/rejected/uncertain")
	}
	if n := utf8.RuneCountInString(request.Reason); n < 3 || n > 800 {
		return model.RedTeamV2Review{}, failure(Invalid, "复核说明须在3-800字")
	}
	var record model.RedTeamV2Review
	err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var run model.RedTeamV2Run
		if err := tx.First(&run, id).Error; err != nil {
			return err
		}
		if run.Status == "queued" || run.Status == "running" {
			return errors.New("评估尚未结束")
		}
		record = model.RedTeamV2Review{RunID: id, ReviewerID: operatorID, Decision: request.Decision, Reason: request.Reason}
		return tx.Create(&record).Error
	})
	if err != nil {
		return model.RedTeamV2Review{}, failure(Conflict, "未能保存复核：运行不存在、仍在执行或写入失败")
	}
	return record, nil
}
