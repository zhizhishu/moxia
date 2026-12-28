package op

import (
	"context"
	"errors"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/utils/log"
	"gorm.io/gorm"
	"time"
)

// Only due items in open rounds have a queue position, plus a future retry_wait
// that keeps its place ahead of later rows while its backoff elapses; all
// currently running items occupy the lane before any due job, even after an
// older id was deferred.
func creativeQueuePositions(ctx context.Context) (map[int64]int, error) {
	type row struct {
		ID     int64
		Status string
	}
	var rows []row
	now := time.Now()
	err := creativeRows(db.GetDB().WithContext(ctx)).
		Select("id, status").
		Where("status = ? OR (status IN ? AND COALESCE(stop_requested, ?) = ? AND (next_retry_at IS NULL OR next_retry_at <= ?) AND "+creativeOpenSQL+") OR (status = ? AND COALESCE(stop_requested, ?) = ? AND "+creativeOpenSQL+")",
			model.CreativeRunning, creativeRunnable, false, false, now, model.CreativeRetryWait, false, false).
		Order("id ASC").
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	result := make(map[int64]int, len(rows))
	for i, r := range rows {
		if r.Status == model.CreativePending || r.Status == model.CreativeRetryWait {
			result[r.ID] = i + 1
		}
	}
	return result, nil
}

func creativeAttachQueuePositions(ctx context.Context, items []model.ModelAuditCreative) {
	waiting := false
	for _, item := range items {
		if item.Status == model.CreativePending || item.Status == model.CreativeRetryWait {
			waiting = true
			break
		}
	}
	if !waiting {
		return
	}
	positions, err := creativeQueuePositions(ctx)
	if err != nil {
		// 队位是附送的：查不到就退回「排队中…」（前端缺字段的回退），不影响看图本身。
		log.Debugf("creative queue positions unavailable for %d rows: %v", len(items), err)
		return
	}
	for i := range items {
		if items[i].Status != model.CreativePending && items[i].Status != model.CreativeRetryWait {
			continue
		}
		items[i].QueuePosition = positions[items[i].ID]
	}
}

// creativeListRound 读一轮的全部行（按发起顺序）并补上队列位置。
//
// 查询本身住在这里、而不是 ModelAuditCreativeList 里，是为了让 model_audit_creative.go
// 保持在 archguard 的历史行数上限内（那个文件已经顶到 602 行）；对外入口仍是
// ModelAuditCreativeList。
func creativeListRound(ctx context.Context, roundID string) ([]model.ModelAuditCreative, error) {
	var items []model.ModelAuditCreative
	err := db.GetDB().WithContext(ctx).Omit("png_data").
		Where("round_id = ?", roundID).Order("id ASC").Find(&items).Error
	if err != nil {
		return items, err
	}
	for i := range items {
		items[i].Generation = items[i].EffectiveGeneration()
	}
	creativeAttachQueuePositions(ctx, items)
	return items, nil
}

// The outer fields suppress JSON marshaling of the two embedded heavy strings;
// they are omitted from SQL as well. PNGData already has json:"-".
type CreativeProgressItem struct {
	model.ModelAuditCreative
	Content *struct{} `json:"content,omitempty"`
	Raw     *struct{} `json:"raw,omitempty"`
}
type CreativeProgress struct {
	RoundID          string                 `json:"round_id"`
	Mode             string                 `json:"mode"`
	Revision         int                    `json:"revision"`
	AutoRetryInvalid bool                   `json:"auto_retry_invalid"`
	ServerNow        time.Time              `json:"server_now"`
	Counts           map[string]int         `json:"counts"`
	AllowedActions   []string               `json:"allowed_actions"`
	Items            []CreativeProgressItem `json:"items"`
}

func ModelAuditCreativeProgress(ctx context.Context, id string) (*CreativeProgress, error) {
	p := &CreativeProgress{RoundID: id, Revision: 1, Mode: "open", Counts: map[string]int{}, AllowedActions: []string{}, ServerNow: time.Now()}
	tx := db.GetDB().WithContext(ctx)
	var ctrl model.ModelAuditCreativeRound
	err := tx.Where("round_id = ?", id).Take(&ctrl).Error
	if err == nil {
		p.Mode = ctrl.Mode
		p.Revision = ctrl.Revision
		p.AutoRetryInvalid = ctrl.AutoRetryInvalid
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	var items []model.ModelAuditCreative
	if err := tx.Omit("content", "raw", "png_data").Where("round_id = ?", id).Order("id ASC").Find(&items).Error; err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	creativeAttachQueuePositions(ctx, items)
	for _, status := range []string{model.CreativePending, model.CreativePaused, model.CreativeRunning, model.CreativeRetryWait, model.CreativeDone, model.CreativeInvalid, model.CreativeFailed, model.CreativeTimeout, model.CreativeCanceled} {
		p.Counts[status] = 0
	}
	for _, item := range items {
		item.Generation = item.EffectiveGeneration()
		p.Items = append(p.Items, CreativeProgressItem{ModelAuditCreative: item})
		p.Counts[item.Status]++
	}
	active := p.Counts[model.CreativePending]+p.Counts[model.CreativeRetryWait]+p.Counts[model.CreativeRunning]+p.Counts[model.CreativePaused] > 0
	if active && p.Mode == "open" {
		p.AllowedActions = append(p.AllowedActions, "pause")
	}
	if p.Mode == "paused" {
		p.AllowedActions = append(p.AllowedActions, "resume")
	}
	if active && p.Mode != "stopped" {
		p.AllowedActions = append(p.AllowedActions, "cancel")
	}
	if p.Mode != "paused" && p.Counts[model.CreativeFailed]+p.Counts[model.CreativeTimeout]+p.Counts[model.CreativeInvalid] > 0 {
		p.AllowedActions = append(p.AllowedActions, "retry-failed")
	}
	return p, nil
}
