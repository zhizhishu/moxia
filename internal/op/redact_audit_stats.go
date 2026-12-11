package op

// 凭据脱敏实证遥测（redact_events）的读侧：统计口径与事件列表。
//
// 统计一律用可移植 SQL（COUNT / SUM(CASE …) / MAX / GROUP BY），不依赖任何方言
// 专有函数；检测器分布只在 Go 里聚合（同一行可能命中多个检测器，逐个字母去重）。
// 只读，不写库、不碰转发路径。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

const (
	// RedactStatsRange24h / 7d / 30d 是统计接口接受的三个时间窗。
	RedactStatsRange24h = "24h"
	RedactStatsRange7d  = "7d"
	RedactStatsRange30d = "30d"

	// RedactEventsLimitDefault / Max 是事件列表的 limit 缺省与上限。
	RedactEventsLimitDefault = 50
	RedactEventsLimitMax     = 200
)

// ErrRedactQueryInvalid marks a caller-fixable filter/range error: handlers map it
// to HTTP 400, everything else is a 500.
var ErrRedactQueryInvalid = errors.New("invalid redact audit query")

func redactQueryInvalidf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrRedactQueryInvalid, fmt.Sprintf(format, args...))
}

// RedactDetectorCount is one detector's hit-event count.
type RedactDetectorCount struct {
	Detector string `json:"detector"`
	Hits     int64  `json:"hits"`
}

// RedactChannelStats is the per-channel slice of the stats response.
type RedactChannelStats struct {
	ChannelID   int    `json:"channel_id"`
	ChannelName string `json:"channel_name"`
	Scans       int64  `json:"scans"`
	Hits        int64  `json:"hits"`
	Restored    int64  `json:"restored"`
	Failed      int64  `json:"failed"`
	LastHitAt   int64  `json:"last_hit_at"`
}

// RedactStats is the fixed JSON contract of GET /api/v1/redact/stats.
type RedactStats struct {
	Range          string                `json:"range"`
	Since          int64                 `json:"since"`
	KeepDays       int                   `json:"keep_days"`
	Scans          int64                 `json:"scans"`
	Hits           int64                 `json:"hits"`
	Restored       int64                 `json:"restored"`
	Failed         int64                 `json:"failed"`
	Clean          int64                 `json:"clean"`
	HitRate        float64               `json:"hit_rate"`
	HitValues      int64                 `json:"hit_values"`
	RestoredValues int64                 `json:"restored_values"`
	Detectors      []RedactDetectorCount `json:"detectors"`
	Channels       []RedactChannelStats  `json:"channels"`
}

// RedactEventFilter is the GET /api/v1/redact/events filter. Zero values mean
// "no filter" / defaults; Outcome accepts all|hit|failed|clean|redacted|restored.
type RedactEventFilter struct {
	Limit     int
	BeforeID  int64
	ChannelID int
	Outcome   string
	Detector  string
}

// RedactEventItem is one row of the events list.
type RedactEventItem struct {
	ID            int64                 `json:"id"`
	CreatedAt     int64                 `json:"created_at"`
	ChannelID     int                   `json:"channel_id"`
	ChannelName   string                `json:"channel_name"`
	UserID        int                   `json:"user_id"`
	APIKeyID      int                   `json:"api_key_id"`
	RequestModel  string                `json:"request_model"`
	Outcome       string                `json:"outcome"`
	HitCount      int                   `json:"hit_count"`
	RestoredCount int                   `json:"restored_count"`
	Detectors     []string              `json:"detectors"`
	Snippets      []model.RedactSnippet `json:"snippets"`
	ErrorMsg      string                `json:"error_msg"`
}

// RedactEventPage is the fixed JSON contract of GET /api/v1/redact/events.
type RedactEventPage struct {
	Items    []RedactEventItem `json:"items"`
	KeepDays int               `json:"keep_days"`
	HasMore  bool              `json:"has_more"`
}

// redactStatsSince validates the range key and returns the inclusive window start.
func redactStatsSince(rangeKey string) (string, int64, error) {
	now := time.Now()
	switch rangeKey {
	case RedactStatsRange24h:
		return rangeKey, now.Add(-24 * time.Hour).Unix(), nil
	case RedactStatsRange7d:
		return rangeKey, now.Add(-7 * 24 * time.Hour).Unix(), nil
	case RedactStatsRange30d:
		return rangeKey, now.Add(-30 * 24 * time.Hour).Unix(), nil
	default:
		return "", 0, redactQueryInvalidf("range must be one of %s, %s, %s", RedactStatsRange24h, RedactStatsRange7d, RedactStatsRange30d)
	}
}

// redactHitOutcomeSQL is the portable "hit" predicate: redacted or restored.
const redactHitOutcomeSQL = "(outcome IN ('" + model.RedactOutcomeRedacted + "','" + model.RedactOutcomeRestored + "'))"

var redactStatsTotalsSQL = "SELECT COUNT(*) AS scans" +
	", COALESCE(SUM(CASE WHEN " + redactHitOutcomeSQL + " THEN 1 ELSE 0 END),0) AS hits" +
	", COALESCE(SUM(CASE WHEN outcome = '" + model.RedactOutcomeRestored + "' THEN 1 ELSE 0 END),0) AS restored" +
	", COALESCE(SUM(CASE WHEN outcome = '" + model.RedactOutcomeFailed + "' THEN 1 ELSE 0 END),0) AS failed" +
	", COALESCE(SUM(CASE WHEN outcome = '" + model.RedactOutcomeClean + "' THEN 1 ELSE 0 END),0) AS clean" +
	", COALESCE(SUM(hit_count),0) AS hit_values" +
	", COALESCE(SUM(restored_count),0) AS restored_values" +
	" FROM redact_events WHERE created_at >= ?"

var redactStatsChannelsSQL = "SELECT channel_id" +
	", COALESCE(MAX(channel_name),'') AS channel_name" +
	", COUNT(*) AS scans" +
	", COALESCE(SUM(CASE WHEN " + redactHitOutcomeSQL + " THEN 1 ELSE 0 END),0) AS hits" +
	", COALESCE(SUM(CASE WHEN outcome = '" + model.RedactOutcomeRestored + "' THEN 1 ELSE 0 END),0) AS restored" +
	", COALESCE(SUM(CASE WHEN outcome = '" + model.RedactOutcomeFailed + "' THEN 1 ELSE 0 END),0) AS failed" +
	", COALESCE(MAX(CASE WHEN " + redactHitOutcomeSQL + " THEN created_at ELSE 0 END),0) AS last_hit_at" +
	" FROM redact_events WHERE created_at >= ? GROUP BY channel_id"

type redactStatsTotalsRow struct {
	Scans          int64 `gorm:"column:scans"`
	Hits           int64 `gorm:"column:hits"`
	Restored       int64 `gorm:"column:restored"`
	Failed         int64 `gorm:"column:failed"`
	Clean          int64 `gorm:"column:clean"`
	HitValues      int64 `gorm:"column:hit_values"`
	RestoredValues int64 `gorm:"column:restored_values"`
}

// RedactStatsQuery aggregates the audit table over one accepted time window.
// rangeKey must be exactly 24h / 7d / 30d; everything else is a caller error.
func RedactStatsQuery(ctx context.Context, rangeKey string) (RedactStats, error) {
	rangeKey, since, err := redactStatsSince(rangeKey)
	if err != nil {
		return RedactStats{}, err
	}
	out := RedactStats{
		Range:     rangeKey,
		Since:     since,
		KeepDays:  RedactAuditKeepDays(),
		Detectors: make([]RedactDetectorCount, 0, len(model.RedactFlagLetters)),
		Channels:  []RedactChannelStats{},
	}
	for _, letter := range model.RedactFlagLetters {
		out.Detectors = append(out.Detectors, RedactDetectorCount{Detector: string(letter)})
	}
	conn := db.GetDB()
	if !redactEventReady(conn) {
		return out, nil
	}
	var totals redactStatsTotalsRow
	if err := conn.WithContext(ctx).Raw(redactStatsTotalsSQL, since).Scan(&totals).Error; err != nil {
		return out, fmt.Errorf("redact audit: stats totals: %w", err)
	}
	out.Scans = totals.Scans
	out.Hits = totals.Hits
	out.Restored = totals.Restored
	out.Failed = totals.Failed
	out.Clean = totals.Clean
	out.HitValues = totals.HitValues
	out.RestoredValues = totals.RestoredValues
	if totals.Scans > 0 {
		out.HitRate = float64(totals.Hits) / float64(totals.Scans)
	}

	var channels []RedactChannelStats
	if err := conn.WithContext(ctx).Raw(redactStatsChannelsSQL, since).Scan(&channels).Error; err != nil {
		return out, fmt.Errorf("redact audit: stats channels: %w", err)
	}
	if channels == nil {
		channels = []RedactChannelStats{}
	}
	sort.Slice(channels, func(i, j int) bool {
		a, b := channels[i], channels[j]
		if a.Hits != b.Hits {
			return a.Hits > b.Hits
		}
		if a.Scans != b.Scans {
			return a.Scans > b.Scans
		}
		return a.ChannelID < b.ChannelID
	})
	out.Channels = channels

	// Detector distribution: only rows that actually hit, aggregated in Go because
	// one row can carry several letters.
	var detectorsJSON []string
	if err := conn.WithContext(ctx).Model(&model.RedactEvent{}).
		Where("created_at >= ? AND hit_count > 0", since).
		Pluck("detectors_json", &detectorsJSON).Error; err != nil {
		return out, fmt.Errorf("redact audit: detector distribution: %w", err)
	}
	counts := make(map[string]int64, len(model.RedactFlagLetters))
	for _, raw := range detectorsJSON {
		var values []string
		if err := json.Unmarshal([]byte(raw), &values); err != nil {
			continue
		}
		for _, letter := range redactAuditDetectorList(values) {
			counts[letter]++
		}
	}
	out.Detectors = out.Detectors[:0]
	for _, letter := range model.RedactFlagLetters {
		out.Detectors = append(out.Detectors, RedactDetectorCount{Detector: string(letter), Hits: counts[string(letter)]})
	}
	return out, nil
}

// RedactEventsList returns one page of audit rows, newest first (created_at DESC,
// id DESC), paged by before_id. Snippets are returned verbatim: only the admin
// API ever calls this.
func RedactEventsList(ctx context.Context, filter RedactEventFilter) (RedactEventPage, error) {
	limit := filter.Limit
	switch {
	case limit == 0:
		limit = RedactEventsLimitDefault
	case limit < 0:
		limit = 1
	case limit > RedactEventsLimitMax:
		limit = RedactEventsLimitMax
	}
	outcome := strings.ToLower(strings.TrimSpace(filter.Outcome))
	switch outcome {
	case "", "all", "hit", model.RedactOutcomeClean, model.RedactOutcomeFailed, model.RedactOutcomeRedacted, model.RedactOutcomeRestored:
	default:
		return RedactEventPage{}, redactQueryInvalidf("outcome must be one of all, hit, clean, failed, redacted, restored")
	}
	detector := ""
	if raw := strings.TrimSpace(filter.Detector); raw != "" {
		detector = redactAuditDetectorLetter(raw)
		if detector == "" {
			return RedactEventPage{}, redactQueryInvalidf("detector must be one of the letters %s", model.RedactFlagLetters)
		}
	}
	if filter.ChannelID < 0 {
		return RedactEventPage{}, redactQueryInvalidf("channel_id must be a non-negative integer")
	}
	if filter.BeforeID < 0 {
		return RedactEventPage{}, redactQueryInvalidf("before_id must be a non-negative integer")
	}
	page := RedactEventPage{Items: []RedactEventItem{}, KeepDays: RedactAuditKeepDays()}
	conn := db.GetDB()
	if !redactEventReady(conn) {
		return page, nil
	}
	query := conn.WithContext(ctx).Model(&model.RedactEvent{})
	switch outcome {
	case "", "all":
	case "hit":
		query = query.Where("outcome IN ?", []string{model.RedactOutcomeRedacted, model.RedactOutcomeRestored})
	default:
		query = query.Where("outcome = ?", outcome)
	}
	if filter.ChannelID > 0 {
		query = query.Where("channel_id = ?", filter.ChannelID)
	}
	if detector != "" {
		query = query.Where("detectors_json LIKE ?", "%\""+detector+"\"%")
	}
	if filter.BeforeID > 0 {
		var anchors []struct {
			CreatedAt int64
		}
		if err := conn.WithContext(ctx).Model(&model.RedactEvent{}).
			Select("created_at").
			Where("id = ?", filter.BeforeID).
			Limit(1).
			Find(&anchors).Error; err != nil {
			return page, fmt.Errorf("redact audit: lookup cursor %d: %w", filter.BeforeID, err)
		}
		if len(anchors) > 0 {
			query = query.Where("(created_at < ? OR (created_at = ? AND id < ?))", anchors[0].CreatedAt, anchors[0].CreatedAt, filter.BeforeID)
		} else {
			query = query.Where("id < ?", filter.BeforeID)
		}
	}
	var rows []model.RedactEvent
	if err := query.Order("created_at DESC, id DESC").Limit(limit + 1).Find(&rows).Error; err != nil {
		return page, fmt.Errorf("redact audit: list events: %w", err)
	}
	if len(rows) > limit {
		page.HasMore = true
		rows = rows[:limit]
	}
	for _, row := range rows {
		page.Items = append(page.Items, redactEventItem(row))
	}
	return page, nil
}

func redactEventItem(row model.RedactEvent) RedactEventItem {
	item := RedactEventItem{
		ID:            row.ID,
		CreatedAt:     row.CreatedAt,
		ChannelID:     row.ChannelID,
		ChannelName:   row.ChannelName,
		UserID:        row.UserID,
		APIKeyID:      row.APIKeyID,
		RequestModel:  row.RequestModel,
		Outcome:       row.Outcome,
		HitCount:      row.HitCount,
		RestoredCount: row.RestoredCount,
		Detectors:     []string{},
		Snippets:      []model.RedactSnippet{},
		ErrorMsg:      row.ErrorMsg,
	}
	var detectors []string
	if err := json.Unmarshal([]byte(row.DetectorsJSON), &detectors); err == nil {
		if normalized := redactAuditDetectorList(detectors); len(normalized) > 0 {
			item.Detectors = normalized
		}
	}
	var snippets []model.RedactSnippet
	if err := json.Unmarshal([]byte(row.SnippetsJSON), &snippets); err == nil && len(snippets) > 0 {
		item.Snippets = snippets
	}
	return item
}
