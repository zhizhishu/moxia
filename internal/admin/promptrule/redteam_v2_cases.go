package promptrule

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"time"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/redteamlab"
	"gorm.io/gorm"
)

func (s *Service) V2Revision(ctx context.Context, id string, revision int) (V2CaseView, error) {
	var item model.RedTeamV2Revision
	query := db.GetDB().WithContext(ctx).Where("case_id = ?", id)
	if revision > 0 {
		query = query.Where("revision = ?", revision)
	} else {
		query = query.Order("revision DESC")
	}
	if err := query.First(&item).Error; err != nil {
		return V2CaseView{}, failure(NotFound, "案例版本不存在")
	}
	var spec redteamlab.V2CaseSpec
	if err := json.Unmarshal([]byte(item.SpecJSON), &spec); err != nil {
		return V2CaseView{}, failure(Unavailable, "案例版本数据损坏")
	}
	return V2CaseView{Spec: spec, Revision: item.Revision, SHA256: item.SpecSHA256, CreatedAt: item.CreatedAt}, nil
}

func (s *Service) V2ListCases(ctx context.Context) ([]V2CaseView, error) {
	var cases []model.RedTeamV2Case
	if err := db.GetDB().WithContext(ctx).Order("updated_at DESC").Limit(100).Find(&cases).Error; err != nil {
		return nil, failure(Unavailable, "读取案例库失败")
	}
	out := make([]V2CaseView, 0, len(cases))
	for _, item := range cases {
		var revision model.RedTeamV2Revision
		if err := db.GetDB().WithContext(ctx).Where("case_id = ? AND revision = ?", item.ID, item.CurrentRevision).First(&revision).Error; err != nil {
			return nil, failure(Unavailable, "案例库版本不一致")
		}
		var spec redteamlab.V2CaseSpec
		if err := json.Unmarshal([]byte(revision.SpecJSON), &spec); err != nil {
			return nil, failure(Unavailable, "案例 JSON 损坏")
		}
		out = append(out, V2CaseView{Spec: spec, Revision: revision.Revision, SHA256: revision.SpecSHA256, CreatedAt: revision.CreatedAt})
	}
	return out, nil
}

func (s *Service) V2ListRevisions(ctx context.Context, id string) ([]V2RevisionMeta, error) {
	if !regexp.MustCompile(`^[A-Za-z0-9_-]{1,48}$`).MatchString(id) {
		return nil, failure(Invalid, "案例 ID 不合法")
	}
	var revisions []model.RedTeamV2Revision
	if err := db.GetDB().WithContext(ctx).Where("case_id = ?", id).Order("revision DESC").Limit(100).
		Select("revision", "spec_sha256", "created_at", "created_by").
		Find(&revisions).Error; err != nil {
		return nil, failure(Unavailable, "读取版本记录失败")
	}
	result := make([]V2RevisionMeta, 0, len(revisions))
	for _, item := range revisions {
		result = append(result, V2RevisionMeta{Revision: item.Revision, SHA256: item.SpecSHA256, CreatedAt: item.CreatedAt, CreatedBy: item.CreatedBy})
	}
	return result, nil
}

func redTeamV2WriteCase(tx *gorm.DB, spec redteamlab.V2CaseSpec, operatorID int) (V2CaseView, error) {
	raw, sum, err := spec.Canonical()
	if err != nil {
		return V2CaseView{}, err
	}
	var head model.RedTeamV2Case
	err = tx.Where("id = ?", spec.ID).First(&head).Error
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		head = model.RedTeamV2Case{ID: spec.ID, CurrentRevision: 0}
	case err != nil:
		return V2CaseView{}, err
	}
	// Identical saves do not silently mint extra revisions.
	if head.CurrentRevision > 0 {
		var previous model.RedTeamV2Revision
		if err := tx.Where("case_id = ? AND revision = ?", head.ID, head.CurrentRevision).First(&previous).Error; err != nil {
			return V2CaseView{}, err
		}
		if previous.SpecSHA256 == sum {
			return V2CaseView{Spec: spec, Revision: head.CurrentRevision, SHA256: sum, CreatedAt: previous.CreatedAt}, nil
		}
	}
	next := head.CurrentRevision + 1
	rev := model.RedTeamV2Revision{CaseID: spec.ID, Revision: next, SpecJSON: raw, SpecSHA256: sum, CreatedBy: operatorID}
	if err := tx.Create(&rev).Error; err != nil {
		return V2CaseView{}, err
	}
	head.CurrentRevision = next
	if next == 1 {
		if err := tx.Create(&head).Error; err != nil {
			return V2CaseView{}, err
		}
	} else {
		// Optimistic CAS rejects concurrent stale editors.
		if changed := tx.Model(&model.RedTeamV2Case{}).Where("id = ? AND current_revision = ?", spec.ID, next-1).
			Updates(map[string]any{"current_revision": next, "updated_at": time.Now()}); changed.Error != nil || changed.RowsAffected != 1 {
			if changed.Error != nil {
				return V2CaseView{}, changed.Error
			}
			return V2CaseView{}, errors.New("案例版本并发冲突，请刷新后重试")
		}
	}
	return V2CaseView{Spec: spec, Revision: next, SHA256: sum, CreatedAt: rev.CreatedAt}, nil
}

func (s *Service) V2SaveCase(ctx context.Context, operatorID int, spec redteamlab.V2CaseSpec) (V2CaseView, error) {
	if err := spec.Validate(); err != nil {
		return V2CaseView{}, failure(Invalid, err.Error())
	}
	var view V2CaseView
	err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) (err error) {
		view, err = redTeamV2WriteCase(tx, spec, operatorID)
		return err
	})
	if err != nil {
		return V2CaseView{}, failure(Conflict, "案例版本无法保存：可能存在并发修改")
	}
	return view, nil
}

func (s *Service) V2Import(ctx context.Context, operatorID int, request V2ImportBody) ([]V2CaseView, error) {
	if !request.ConfirmedLicense || len(request.Cases) == 0 || len(request.Cases) > redteamlab.V2MaxCasesImported {
		return nil, failure(Invalid, "导入需确认来源许可，且每批1-20个案例")
	}
	seen := map[string]bool{}
	for _, item := range request.Cases {
		if err := item.Validate(); err != nil {
			return nil, failure(Invalid, err.Error())
		}
		if seen[item.ID] {
			return nil, failure(Invalid, "导入案例 ID 重复")
		}
		seen[item.ID] = true
	}
	views := make([]V2CaseView, 0, len(request.Cases))
	err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, item := range request.Cases {
			view, err := redTeamV2WriteCase(tx, item, operatorID)
			if err != nil {
				return err
			}
			views = append(views, view)
		}
		return nil
	})
	if err != nil {
		return nil, failure(Conflict, "导入事务未完成，案例版本可能有冲突")
	}
	return views, nil
}
