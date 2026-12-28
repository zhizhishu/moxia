package op

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

const (
	ChannelAttemptsDefaultHours   = 24
	ChannelAttemptsMaxWindow      = 30 * 24 * time.Hour
	ChannelAttemptsDefaultLimit   = 20
	ChannelAttemptsMaxLimit       = 100
	channelAttemptsQueryTimeout   = 10 * time.Second
	channelAttemptsScanBatch      = 200
	channelAttemptsMaxScannedRows = 2000
)

// channelAttemptsSelectCols deliberately excludes request/response bodies,
// debug info, audit reports and other wide columns. Attempt attribution lives
// in the attempts JSON column; the rest is only enough context to identify the
// request without loading its payload.
const channelAttemptsSelectCols = "id, time, request_endpoint, request_source, request_model_name, actual_model_name, total_attempts, attempts"

type ChannelAttemptsOptions struct {
	ChannelID    int
	ChannelKeyID int
	Model        string
	StartTime    int64
	EndTime      int64
	Limit        int
}

// ChannelAttemptRecord is one real attempt extracted from a relay log's
// attempts chain. Success belongs to this attempt only; it never inherits the
// request-level verdict of a fallback channel.
type ChannelAttemptRecord struct {
	LogID                  int64               `json:"log_id"`
	Time                   int64               `json:"time"`
	AttemptNum             int                 `json:"attempt_num"`
	ChannelID              int                 `json:"channel_id"`
	ChannelKeyID           int                 `json:"channel_key_id,omitempty"`
	ChannelName            string              `json:"channel_name,omitempty"`
	ModelName              string              `json:"model_name,omitempty"`
	RequestModelName       string              `json:"request_model_name,omitempty"`
	ActualModelName        string              `json:"actual_model_name,omitempty"`
	RequestEndpoint        string              `json:"request_endpoint,omitempty"`
	Endpoint               string              `json:"endpoint,omitempty"`
	Capability             string              `json:"capability,omitempty"`
	UpstreamPath           string              `json:"upstream_path,omitempty"`
	Status                 model.AttemptStatus `json:"status"`
	Success                bool                `json:"success"`
	HTTPStatus             int                 `json:"http_status,omitempty"`
	DurationMs             int                 `json:"duration_ms"`
	Msg                    string              `json:"msg,omitempty"`
	OutputIncompleteReason string              `json:"output_incomplete_reason,omitempty"`
	Sticky                 bool                `json:"sticky,omitempty"`
	ProxyUsed              bool                `json:"proxy_used,omitempty"`
	RequestTotalAttempts   int                 `json:"request_total_attempts,omitempty"`
}

type ChannelAttemptsWindow struct {
	StartTime int64 `json:"start_time"`
	EndTime   int64 `json:"end_time"`
	Seconds   int64 `json:"seconds"`
}

type ChannelAttemptsResult struct {
	ChannelID    int                    `json:"channel_id"`
	ChannelKeyID int                    `json:"channel_key_id,omitempty"`
	Model        string                 `json:"model,omitempty"`
	Window       ChannelAttemptsWindow  `json:"window"`
	Attempts     []ChannelAttemptRecord `json:"attempts"`
	HasMore      bool                   `json:"has_more"`
	ScannedRows  int                    `json:"scanned_rows"`
	Truncated    bool                   `json:"truncated,omitempty"`
}

func normalizeChannelAttemptsOptions(o ChannelAttemptsOptions, now time.Time) (ChannelAttemptsOptions, error) {
	if o.ChannelID <= 0 {
		return o, errors.New("channel_id must be a positive integer")
	}
	if o.ChannelKeyID < 0 {
		return o, errors.New("channel_key_id must be a positive integer")
	}
	o.Model = strings.TrimSpace(o.Model)
	if o.StartTime == 0 && o.EndTime == 0 {
		o.EndTime = now.Unix()
		o.StartTime = o.EndTime - ChannelAttemptsDefaultHours*3600
	}
	if o.StartTime <= 0 || o.EndTime <= 0 || o.EndTime < o.StartTime || o.EndTime-o.StartTime > int64(ChannelAttemptsMaxWindow/time.Second) {
		return o, errors.New("invalid attempts time window")
	}
	if o.Limit <= 0 {
		o.Limit = ChannelAttemptsDefaultLimit
	}
	if o.Limit > ChannelAttemptsMaxLimit {
		o.Limit = ChannelAttemptsMaxLimit
	}
	return o, nil
}

// channelAttemptIsActiveTest reports whether the row was produced by an
// operator/background probe rather than business traffic. SQL narrows the scan
// with the same rules; this Go check also covers rows loaded from any dialect
// whose LIKE/escape behavior differs.
func channelAttemptIsActiveTest(row model.RelayLog) bool {
	endpoint := strings.ToLower(strings.TrimSpace(row.RequestEndpoint))
	if strings.HasPrefix(endpoint, "model_test") {
		return true
	}
	if row.RequestSource != nil && strings.EqualFold(strings.TrimSpace(*row.RequestSource), "model_test") {
		return true
	}
	switch endpoint {
	case "circuit_probe", "hlwy_sampling":
		return true
	default:
		return false
	}
}

func channelAttemptModelMatches(row model.RelayLog, a model.ChannelAttempt, modelName string) bool {
	target := strings.ToLower(strings.TrimSpace(modelName))
	if target == "" {
		return true
	}
	// row.ActualModelName belongs to the final selected attempt (possibly a
	// fallback channel), so it must not make another channel's attempt match.
	for _, name := range []string{a.ModelName, row.RequestModelName} {
		if strings.ToLower(strings.TrimSpace(name)) == target {
			return true
		}
	}
	return false
}

func channelAttemptMatches(row model.RelayLog, a model.ChannelAttempt, o ChannelAttemptsOptions) bool {
	if a.ChannelID != o.ChannelID {
		return false
	}
	if o.ChannelKeyID > 0 && a.ChannelKeyID != o.ChannelKeyID {
		return false
	}
	// Race losers were sent concurrently but canceled by a sibling winner; they
	// are not a business success or failure and must not be reported as one.
	if a.Msg == model.AttemptMsgRacedOut {
		return false
	}
	return channelAttemptModelMatches(row, a, o.Model)
}

func channelAttemptSucceeded(a model.ChannelAttempt) bool {
	return a.Status == model.AttemptSuccess && a.Msg != model.AttemptMsgRacedOut && strings.TrimSpace(a.OutputIncompleteReason) == ""
}

func channelAttemptRecord(row model.RelayLog, a model.ChannelAttempt) ChannelAttemptRecord {
	return ChannelAttemptRecord{
		LogID:                  row.ID,
		Time:                   row.Time,
		AttemptNum:             a.AttemptNum,
		ChannelID:              a.ChannelID,
		ChannelKeyID:           a.ChannelKeyID,
		ChannelName:            a.ChannelName,
		ModelName:              a.ModelName,
		RequestModelName:       row.RequestModelName,
		ActualModelName:        row.ActualModelName,
		RequestEndpoint:        row.RequestEndpoint,
		Endpoint:               a.Endpoint,
		Capability:             a.Capability,
		UpstreamPath:           a.UpstreamPath,
		Status:                 a.Status,
		Success:                channelAttemptSucceeded(a),
		HTTPStatus:             a.HTTPStatus,
		DurationMs:             a.Duration,
		Msg:                    a.Msg,
		OutputIncompleteReason: a.OutputIncompleteReason,
		Sticky:                 a.Sticky,
		ProxyUsed:              a.ProxyUsed,
		RequestTotalAttempts:   row.TotalAttempts,
	}
}

// ChannelRecentAttempts returns recent persisted business attempts for one real
// channel, optionally narrowed to one real channel_key_id and/or model name.
// It reads relay_logs directly (no side table), selects narrow columns only,
// scans at most channelAttemptsMaxScannedRows rows inside a bounded time window,
// and never turns a fallback channel's success into success for this channel.
func ChannelRecentAttempts(ctx context.Context, o ChannelAttemptsOptions) (ChannelAttemptsResult, error) {
	var result ChannelAttemptsResult
	o, err := normalizeChannelAttemptsOptions(o, time.Now())
	if err != nil {
		return result, err
	}
	result.ChannelID = o.ChannelID
	result.ChannelKeyID = o.ChannelKeyID
	result.Model = o.Model
	result.Window = ChannelAttemptsWindow{
		StartTime: o.StartTime,
		EndTime:   o.EndTime,
		Seconds:   o.EndTime - o.StartTime,
	}
	result.Attempts = make([]ChannelAttemptRecord, 0, o.Limit)

	qctx, cancel := context.WithTimeout(ctx, channelAttemptsQueryTimeout)
	defer cancel()
	conn := db.GetReadDB()
	if conn == nil {
		return result, errors.New("database unavailable")
	}

	scanned := 0
	hasCursor := false
	var cursorTime, cursorID int64
	for scanned < channelAttemptsMaxScannedRows {
		if err := qctx.Err(); err != nil {
			return result, err
		}
		query := conn.WithContext(qctx).Model(&model.RelayLog{}).Select(channelAttemptsSelectCols).Where("time >= ? AND time <= ?", o.StartTime, o.EndTime)
		// Reuse the shared log scope predicate for model_test endpoint/source rows,
		// then exclude the other operator/background probes.
		query = relayLogApplyScopeRaw(query, &model.RelayLogScope{HideModelTest: true}, relayLogSeveritySQLLegacy)
		query = query.Where("(request_endpoint IS NULL OR (request_endpoint <> ? AND request_endpoint <> ?))", "circuit_probe", "hlwy_sampling")
		if hasCursor {
			query = query.Where("(time < ? OR (time = ? AND id < ?))", cursorTime, cursorTime, cursorID)
		}

		var batch []model.RelayLog
		if err := query.Order("time DESC, id DESC").Limit(channelAttemptsScanBatch).Find(&batch).Error; err != nil {
			return result, fmt.Errorf("query channel attempts: %w", err)
		}
		if len(batch) == 0 {
			break
		}

		stop := false
		scanStopped := false
		for _, row := range batch {
			if scanned >= channelAttemptsMaxScannedRows {
				scanStopped = true
				break
			}
			scanned++
			if channelAttemptIsActiveTest(row) {
				continue
			}
			// Newest attempt first within one request; rows are already newest first.
			for i := len(row.Attempts) - 1; i >= 0; i-- {
				a := row.Attempts[i]
				if !channelAttemptMatches(row, a, o) {
					continue
				}
				if len(result.Attempts) >= o.Limit {
					result.HasMore = true
					stop = true
					break
				}
				result.Attempts = append(result.Attempts, channelAttemptRecord(row, a))
			}
			if stop {
				break
			}
		}
		if stop {
			break
		}
		if scanStopped {
			break
		}
		if len(batch) < channelAttemptsScanBatch {
			break
		}
		last := batch[len(batch)-1]
		cursorTime, cursorID = last.Time, last.ID
		hasCursor = true
	}
	if scanned >= channelAttemptsMaxScannedRows {
		// The scan budget ended before we could prove there are no more matches.
		result.Truncated = true
		result.HasMore = true
	}
	result.ScannedRows = scanned
	return result, nil
}
