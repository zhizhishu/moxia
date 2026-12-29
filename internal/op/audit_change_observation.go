package op

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

// A descriptive sample, never a claim that a change caused an improvement.
// Keep only decision-stage aggregates. No prompts, bodies or user IDs.
type AuditObservation struct {
	Reviewed  int  `json:"reviewed"`
	Hits      int  `json:"hits"`
	Unaudited int  `json:"unaudited"`
	Truncated bool `json:"truncated"`
}

type AuditChangeTrend struct {
	Seconds int              `json:"seconds"`
	Before  AuditObservation `json:"before"`
	After   AuditObservation `json:"after"`
}

var ErrAuditChangeNotFound = errors.New("audit setting change not found")

// ObserveAuditChange compares equal windows either side of an instruction edit,
// bounded by adjacent configuration writes and by retained records. A hit is a
// matching decision record, NOT a unique request, a false positive or a block.
func ObserveAuditChange(ctx context.Context, id uint64, now time.Time) (AuditChangeTrend, error) {
	var out AuditChangeTrend
	var event model.AuditSettingChange
	conn := db.GetReadDB().WithContext(ctx)
	q := conn.Select("id", "created_at", "rule_id").Where("id = ? AND setting_key = ? AND source = ?", id, model.SettingKeyRequestAudit, "assistant").Limit(1).Find(&event)
	if q.Error != nil {
		return out, q.Error
	}
	if q.RowsAffected != 1 || event.RuleID == "" || strings.Contains(event.RuleID, ",") {
		return out, ErrAuditChangeNotFound
	}
	delta := min(now.Sub(event.CreatedAt), 24*time.Hour)
	for _, after := range []bool{false, true} {
		var near model.AuditSettingChange
		q := conn.Select("id", "created_at")
		if after {
			q = q.Where("id > ?", id).Order("id ASC")
		} else {
			q = q.Where("id < ?", id).Order("id DESC")
		}
		q = q.Limit(1).Find(&near)
		if q.Error != nil {
			return out, q.Error
		}
		if q.RowsAffected == 1 {
			delta = min(delta, event.CreatedAt.Sub(near.CreatedAt).Abs())
		}
	}
	if delta < time.Second {
		return out, nil
	}
	delta = delta.Truncate(time.Second)
	out.Seconds = int(delta / time.Second)
	for _, after := range []bool{false, true} {
		start, end, order, target := event.CreatedAt.Add(-delta), event.CreatedAt, "created_at DESC, id DESC", &out.Before
		if after {
			start, end, order, target = event.CreatedAt, event.CreatedAt.Add(delta), "created_at ASC, id ASC", &out.After
		}
		var sample []model.RequestAuditRecord
		const limit = 500
		if err := conn.Select("rules_hit", "verdict").Where("created_at >= ? AND created_at < ? AND method = ? AND (policy_event IS NULL OR policy_event = '')", start, end, "decisions").Order(order).Limit(limit + 1).Find(&sample).Error; err != nil {
			return AuditChangeTrend{}, err
		}
		if len(sample) > limit {
			target.Truncated = true
			sample = sample[:limit]
		}
		for _, record := range sample {
			if record.Verdict == "unaudited" {
				target.Unaudited++
				continue
			}
			target.Reviewed++
			for _, rule := range strings.Split(record.RulesHit, ",") {
				if strings.TrimSpace(rule) == event.RuleID {
					target.Hits++
					break
				}
			}
		}
	}
	return out, nil
}
