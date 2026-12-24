package op

import (
	"cmp"
	"context"
	"errors"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/utils/xredact"
	"gorm.io/gorm"
)

const (
	RelayLogDiagnosticsDefaultHours = 24
	RelayLogDiagnosticsMaxWindow    = 30 * 24 * time.Hour
	RelayLogDiagnosticsDefaultLimit = 20
	RelayLogDiagnosticsMaxLimit     = 100
	relayLogDiagnosticsQueryTimeout = 15 * time.Second
)

type RelayLogDiagnosticsOptions struct {
	StartTime, EndTime                 int64
	UserID, APIKeyID, ChannelID, Limit int
	Endpoint, Provider, Model          string
	HideModelTest                      bool
}
type RelayLogDiagnosticsWindow struct {
	StartTime int64 `json:"start_time"`
	EndTime   int64 `json:"end_time"`
	Seconds   int64 `json:"seconds"`
}
type RelayLogDiagnosticsCounts struct {
	Total   int64 `json:"total"`
	Success int64 `json:"success" gorm:"column:success_ok"`
	Warn    int64 `json:"warn"`
	Error   int64 `json:"error" gorm:"column:success_error"`
	Retried int64 `json:"retried"`
}
type RelayLogDiagnosticRoute struct {
	ChannelID         int    `json:"channel_id"`
	ChannelName       string `json:"channel_name"`
	RequestModelName  string `json:"request_model_name"`
	ActualModelName   string `json:"actual_model_name"`
	APIKeyID          int    `json:"api_key_id"`
	RequestAPIKeyName string `json:"request_api_key_name"`
	RequestEndpoint   string `json:"request_endpoint"`
}
type RelayLogErrorBucket struct {
	RelayLogDiagnosticRoute `gorm:"embedded"`
	ErrorCode               string `json:"error_code"`
	ErrorStatus             int    `json:"error_status"`
	Count                   int64  `json:"count"`
	FirstTime               int64  `json:"first_time"`
	LastTime                int64  `json:"last_time"`
	SampleLogID             int64  `json:"sample_log_id"`
	SampleError             string `json:"sample_error,omitempty"`
	SampleUserAgent         string `json:"sample_user_agent,omitempty"`
}
type RelayLogRetryBucket struct {
	RelayLogDiagnosticRoute `gorm:"embedded"`
	Count                   int64   `json:"count"`
	ErrorCount              int64   `json:"error_count"`
	AvgAttempts             float64 `json:"avg_attempts"`
	AvgUseTimeMs            int64   `json:"avg_use_time_ms"`
	LastTime                int64   `json:"last_time"`
	SampleLogID             int64   `json:"sample_log_id"`
}
type RelayLogDiagnosticActor struct {
	UserID            int    `json:"user_id"`
	UserName          string `json:"user_name"`
	APIKeyID          int    `json:"api_key_id"`
	RequestAPIKeyName string `json:"request_api_key_name"`
	RequestModelName  string `json:"request_model_name"`
	ActualModelName   string `json:"actual_model_name"`
}
type RelayLogHotspot struct {
	RelayLogDiagnosticActor `gorm:"embedded"`
	Requests                int64   `json:"requests"`
	Errors                  int64   `json:"errors"`
	Warns                   int64   `json:"warns"`
	ErrorRate               float64 `json:"error_rate"`
	AvgInputTokens          int64   `json:"avg_input_tokens"`
	AvgOutputTokens         int64   `json:"avg_output_tokens"`
	AvgUseTimeMs            int64   `json:"avg_use_time_ms"`
	LastTime                int64   `json:"last_time"`
}
type RelayLogDiagnosticsDB struct {
	DBCompactInfo
	FreeRatio      *float64 `json:"free_ratio"` // null when unavailable; zero means measured and empty
	ReclaimEnabled bool     `json:"reclaim_enabled"`
	LastReclaimAt  int64    `json:"last_reclaim_at"`
}
type RelayLogDiagnosticsReport struct {
	GeneratedAt        int64                     `json:"generated_at"`
	PersistenceEnabled bool                      `json:"persistence_enabled"`
	Window             RelayLogDiagnosticsWindow `json:"window"`
	Counts             RelayLogDiagnosticsCounts `json:"counts"`
	ErrorBuckets       []RelayLogErrorBucket     `json:"error_buckets"`
	RetryBuckets       []RelayLogRetryBucket     `json:"retry_buckets"`
	Hotspots           []RelayLogHotspot         `json:"hotspots"`
	QueueHealth        RelayLogQueueHealth       `json:"queue_health"`
	Database           RelayLogDiagnosticsDB     `json:"database"`
}

var diagnosticUserinfo = regexp.MustCompile(`(?i)\b(https?://)[^/\s?#@]+@`)

// After whitespace folding the header boundary is ambiguous. Redact the entire
// tail rather than preserving secondary cookies after a semicolon or quote.
var diagnosticCookie = regexp.MustCompile(`(?i)\b((?:set-)?cookie["']?\s*[:=]\s*).*`)

func truncateDiagnostic(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i] + "..."
		}
		n--
	}
	return s
}

// Values may be quoted, escaped, nested, or an authentication scheme plus a
// credential. Keep the reason preceding such a field, not the ambiguous tail.
var diagnosticCredential = regexp.MustCompile(`(?i)\b((?:authorization|password|passwd|(?:access[_-]?|refresh[_-]?)?token|(?:x[_-]?)?api[_-]?key|secret)[\\"']*\s*[:=]\s*).*`)

func sanitizeDiagnosticError(raw string) string {
	s := xredact.Secrets(strings.Join(strings.Fields(projectOperatorLogText(raw)), " "))
	s = diagnosticUserinfo.ReplaceAllString(s, `${1}[redacted]@`)
	s = diagnosticCredential.ReplaceAllString(s, `${1}[redacted]`)
	return truncateDiagnostic(diagnosticCookie.ReplaceAllString(s, `${1}[redacted]`), 200)
}
func normalizeDiagnosticUA(raw string) string {
	return truncateDiagnostic(sanitizeDiagnosticError(raw), 80)
}

func RelayLogDiagnostics(ctx context.Context, o RelayLogDiagnosticsOptions) (r RelayLogDiagnosticsReport, err error) {
	now := time.Now().Unix()
	if o.EndTime == 0 && o.StartTime == 0 {
		o.EndTime = now
		o.StartTime = now - RelayLogDiagnosticsDefaultHours*3600
	}
	if o.StartTime < 0 || o.EndTime < o.StartTime || o.EndTime-o.StartTime > int64(RelayLogDiagnosticsMaxWindow/time.Second) {
		return r, errors.New("invalid diagnostics time window")
	}
	if o.Limit <= 0 {
		o.Limit = RelayLogDiagnosticsDefaultLimit
	}
	o.Limit = min(o.Limit, RelayLogDiagnosticsMaxLimit)
	ctx, cancel := context.WithTimeout(ctx, relayLogDiagnosticsQueryTimeout)
	defer cancel()
	r.GeneratedAt = now
	r.Window = RelayLogDiagnosticsWindow{o.StartTime, o.EndTime, o.EndTime - o.StartTime}
	r.ErrorBuckets = []RelayLogErrorBucket{}
	r.RetryBuckets = []RelayLogRetryBucket{}
	r.Hotspots = []RelayLogHotspot{}
	if r.QueueHealth, err = RelayLogQueueHealthGet(); err != nil {
		return r, err
	}
	r.PersistenceEnabled = r.QueueHealth.PersistenceEnabled
	info := DBCompactInfoGet(ctx)
	reclaim, e := SettingGetBool(model.SettingKeyRelayLogReclaimEnabled)
	r.Database = RelayLogDiagnosticsDB{DBCompactInfo: info, ReclaimEnabled: e != nil || reclaim, LastReclaimAt: relayLogLastReclaimUnix.Load()}
	if info.Supported && info.StatsValid {
		r.Database.FreeRatio = diagnosticFreeRatio(ctx, db.GetDB())
	}
	scope := model.RelayLogScope{UserID: o.UserID, APIKeyID: o.APIKeyID, Endpoint: o.Endpoint, Provider: o.Provider, Model: o.Model, HideModelTest: o.HideModelTest}
	if !r.PersistenceEnabled {
		err = diagnosticsMemory(ctx, &r, o, &scope)
	} else {
		err = diagnosticsDB(ctx, &r, o, &scope)
	}
	return r, err
}

// WAL can contain logical database pages not yet present in the main file.
// Read both counters in one statement/transaction snapshot, in page units.
func diagnosticFreeRatio(ctx context.Context, conn *gorm.DB) *float64 {
	var pages, free int64
	err := conn.WithContext(ctx).Raw("SELECT page_count, freelist_count FROM pragma_page_count CROSS JOIN pragma_freelist_count").Row().Scan(&pages, &free)
	if err != nil || pages <= 0 || free < 0 || free > pages {
		return nil
	}
	ratio := round4(float64(free) / float64(pages))
	return &ratio
}

const diagnosticRouteCols = "channel_id, channel_name, request_model_name, actual_model_name, api_key_id, request_api_key_name, request_endpoint"
const diagnosticActorCols = "user_id, user_name, api_key_id, request_api_key_name, request_model_name, actual_model_name"
const diagnosticBucketOrder = "count DESC, last_time DESC, sample_log_id DESC"

func diagnosticBase(ctx context.Context, o RelayLogDiagnosticsOptions, scope *model.RelayLogScope, mode relayLogSeveritySQLMode) *gorm.DB {
	q := db.GetDB().WithContext(ctx).Model(&model.RelayLog{}).Where("time >= ? AND time <= ?", o.StartTime, o.EndTime)
	if o.ChannelID > 0 {
		q = q.Where("channel_id = ?", o.ChannelID)
	}
	return relayLogApplyScopeRaw(q, scope, mode)
}
func diagnosticHotspotQuery(q *gorm.DB, mode relayLogSeveritySQLMode, limit int) *gorm.DB {
	e, ea := relayLogSeverityBucketSQL(mode, "error")
	w, wa := relayLogSeverityBucketSQL(mode, "warn")
	return q.Select(diagnosticActorCols+", COUNT(*) AS requests, SUM(CASE WHEN "+e+" THEN 1 ELSE 0 END) AS errors, SUM(CASE WHEN "+w+" THEN 1 ELSE 0 END) AS warns, COALESCE(SUM(input_tokens),0) AS sum_input, COALESCE(SUM(output_tokens),0) AS sum_output, COALESCE(SUM(use_time),0) AS sum_time, MAX(time) AS last_time", append(ea, wa...)...).Group(diagnosticActorCols).Order("requests DESC, errors DESC, last_time DESC, " + diagnosticActorCols).Limit(limit)
}
func diagnosticsDB(ctx context.Context, r *RelayLogDiagnosticsReport, o RelayLogDiagnosticsOptions, scope *model.RelayLogScope) error {
	mode := relayLogSeveritySQLModeOf(db.GetDB().WithContext(ctx))
	base := func() *gorm.DB { return diagnosticBase(ctx, o, scope, mode) }
	sel, args := relayLogSeverityCountSelect(mode)
	if err := base().Select(sel, args...).Scan(&r.Counts).Error; err != nil {
		return err
	}
	if err := base().Where("total_attempts > 1").Count(&r.Counts.Retried).Error; err != nil {
		return err
	}
	e, ea := relayLogSeverityBucketSQL(mode, "error")
	const groups = "error_code, error_status, " + diagnosticRouteCols
	if err := base().Where(e, ea...).Select(groups + ", COUNT(*) AS count, MIN(time) AS first_time, MAX(time) AS last_time, MAX(id) AS sample_log_id").Group(groups).Order(diagnosticBucketOrder).Limit(o.Limit).Scan(&r.ErrorBuckets).Error; err != nil {
		return err
	}
	ids := make([]int64, 0, len(r.ErrorBuckets))
	byID := map[int64]*RelayLogErrorBucket{}
	for i := range r.ErrorBuckets {
		b := &r.ErrorBuckets[i]
		if b.SampleLogID != 0 {
			ids = append(ids, b.SampleLogID)
			byID[b.SampleLogID] = b
		}
	}
	if len(ids) > 0 {
		var samples []struct {
			ID                      int64
			Error, RequestUserAgent string
		}
		if err := db.GetDB().WithContext(ctx).Model(&model.RelayLog{}).Select("id,error,request_user_agent").Where("id IN ?", ids).Scan(&samples).Error; err != nil {
			return err
		}
		for _, s := range samples {
			b := byID[s.ID]
			b.SampleError = sanitizeDiagnosticError(s.Error)
			b.SampleUserAgent = normalizeDiagnosticUA(s.RequestUserAgent)
		}
	}
	var retries []struct {
		RelayLogRetryBucket  `gorm:"embedded"`
		SumAttempts, SumTime int64
	}
	if err := base().Where("total_attempts > 1").Select(diagnosticRouteCols+", COUNT(*) AS count,SUM(CASE WHEN "+e+" THEN 1 ELSE 0 END) AS error_count,SUM(total_attempts) AS sum_attempts,COALESCE(SUM(use_time),0) AS sum_time,MAX(time) AS last_time,MAX(id) AS sample_log_id", ea...).Group(diagnosticRouteCols).Order(diagnosticBucketOrder).Limit(o.Limit).Scan(&retries).Error; err != nil {
		return err
	}
	for _, row := range retries {
		b := row.RelayLogRetryBucket
		b.finish(row.SumAttempts, row.SumTime)
		r.RetryBuckets = append(r.RetryBuckets, b)
	}
	var hotspots []struct {
		RelayLogHotspot              `gorm:"embedded"`
		SumInput, SumOutput, SumTime int64
	}
	if err := diagnosticHotspotQuery(base(), mode, o.Limit).Scan(&hotspots).Error; err != nil {
		return err
	}
	for _, row := range hotspots {
		b := row.RelayLogHotspot
		b.finish(row.SumInput, row.SumOutput, row.SumTime)
		r.Hotspots = append(r.Hotspots, b)
	}
	return nil
}
func (b *RelayLogRetryBucket) finish(attempts, ms int64) {
	b.AvgAttempts = math.Round(float64(attempts)*100/float64(b.Count)) / 100
	b.AvgUseTimeMs = int64(math.Round(float64(ms) / float64(b.Count)))
}
func (b *RelayLogHotspot) finish(input, output, ms int64) {
	b.ErrorRate = round4(float64(b.Errors) / float64(b.Requests))
	b.AvgInputTokens = input / b.Requests
	b.AvgOutputTokens = output / b.Requests
	b.AvgUseTimeMs = ms / b.Requests
}

// Copy only matching metadata: never retain payloads while ranking the memory ring.
type diagnosticEvent struct {
	route                                         RelayLogDiagnosticRoute
	actor                                         RelayLogDiagnosticActor
	id, at                                        int64
	severity, attempts, ms, input, output, status int
	code, reason, ua                              string
}

func diagnosticEvents(o RelayLogDiagnosticsOptions, scope *model.RelayLogScope) []diagnosticEvent {
	relayLogCacheLock.Lock()
	defer relayLogCacheLock.Unlock()
	rows := make([]diagnosticEvent, 0, relayLogCache.n)
	for i := range relayLogCache.n {
		l := &relayLogCache.slot(i).row
		if l.Time < o.StartTime || l.Time > o.EndTime || (o.ChannelID > 0 && l.ChannelId != o.ChannelID) || !relayLogMatchScope(*l, scope) {
			continue
		}
		severity := l.Severity
		if severity == model.RelayLogSeverityUnset {
			severity = model.ClassifyRelayLogSeverity(*l)
		}
		rows = append(rows, diagnosticEvent{route: RelayLogDiagnosticRoute{l.ChannelId, l.ChannelName, l.RequestModelName, l.ActualModelName, l.APIKeyID, l.RequestAPIKeyName, l.RequestEndpoint}, actor: RelayLogDiagnosticActor{l.UserID, l.UserName, l.APIKeyID, l.RequestAPIKeyName, l.RequestModelName, l.ActualModelName}, id: l.ID, at: l.Time, severity: severity, attempts: l.TotalAttempts, ms: l.UseTime, input: l.InputTokens, output: l.OutputTokens, status: l.ErrorStatus, code: l.ErrorCode, reason: l.Error, ua: l.RequestUserAgent})
	}
	return rows
}
func diagnosticsMemory(ctx context.Context, r *RelayLogDiagnosticsReport, o RelayLogDiagnosticsOptions, scope *model.RelayLogScope) error {
	type errorKey struct {
		route  RelayLogDiagnosticRoute
		code   string
		status int
	}
	type retry struct {
		RelayLogRetryBucket
		attempts, ms int64
	}
	type hot struct {
		RelayLogHotspot
		input, output, ms int64
	}
	errs := map[errorKey]*RelayLogErrorBucket{}
	retries := map[RelayLogDiagnosticRoute]*retry{}
	hotspots := map[RelayLogDiagnosticActor]*hot{}
	samples := map[int64]diagnosticEvent{}
	for _, l := range diagnosticEvents(o, scope) {
		if err := ctx.Err(); err != nil {
			return err
		}
		r.Counts.Total++
		h := hotspots[l.actor]
		if h == nil {
			h = &hot{RelayLogHotspot: RelayLogHotspot{RelayLogDiagnosticActor: l.actor}}
			hotspots[l.actor] = h
		}
		h.Requests++
		h.input += int64(l.input)
		h.output += int64(l.output)
		h.ms += int64(l.ms)
		h.LastTime = max(h.LastTime, l.at)
		switch l.severity {
		case model.RelayLogSeverityError:
			r.Counts.Error++
			h.Errors++
			key := errorKey{l.route, l.code, l.status}
			b := errs[key]
			if b == nil {
				b = &RelayLogErrorBucket{RelayLogDiagnosticRoute: l.route, ErrorCode: l.code, ErrorStatus: l.status, FirstTime: l.at}
				errs[key] = b
			}
			b.Count++
			b.FirstTime = min(b.FirstTime, l.at)
			b.LastTime = max(b.LastTime, l.at)
			b.SampleLogID = max(b.SampleLogID, l.id)
			samples[l.id] = l
		case model.RelayLogSeverityWarn:
			r.Counts.Warn++
			h.Warns++
		case model.RelayLogSeveritySuccess:
			r.Counts.Success++
		}
		if l.attempts > 1 {
			r.Counts.Retried++
			b := retries[l.route]
			if b == nil {
				b = &retry{RelayLogRetryBucket: RelayLogRetryBucket{RelayLogDiagnosticRoute: l.route}}
				retries[l.route] = b
			}
			b.Count++
			if l.severity == model.RelayLogSeverityError {
				b.ErrorCount++
			}
			b.attempts += int64(l.attempts)
			b.ms += int64(l.ms)
			b.LastTime = max(b.LastTime, l.at)
			b.SampleLogID = max(b.SampleLogID, l.id)
		}
	}
	for _, b := range errs {
		r.ErrorBuckets = append(r.ErrorBuckets, *b)
	}
	slices.SortFunc(r.ErrorBuckets, func(a, b RelayLogErrorBucket) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(b.LastTime, a.LastTime), cmp.Compare(b.SampleLogID, a.SampleLogID))
	})
	r.ErrorBuckets = r.ErrorBuckets[:min(o.Limit, len(r.ErrorBuckets))]
	for i := range r.ErrorBuckets {
		b := &r.ErrorBuckets[i]
		if l, ok := samples[b.SampleLogID]; ok && b.SampleLogID != 0 {
			b.SampleError = sanitizeDiagnosticError(l.reason)
			b.SampleUserAgent = normalizeDiagnosticUA(l.ua)
		}
	}
	for _, b := range retries {
		b.finish(b.attempts, b.ms)
		r.RetryBuckets = append(r.RetryBuckets, b.RelayLogRetryBucket)
	}
	slices.SortFunc(r.RetryBuckets, func(a, b RelayLogRetryBucket) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(b.LastTime, a.LastTime), cmp.Compare(b.SampleLogID, a.SampleLogID))
	})
	r.RetryBuckets = r.RetryBuckets[:min(o.Limit, len(r.RetryBuckets))]
	for _, b := range hotspots {
		b.finish(b.input, b.output, b.ms)
		r.Hotspots = append(r.Hotspots, b.RelayLogHotspot)
	}
	slices.SortFunc(r.Hotspots, func(a, b RelayLogHotspot) int {
		return cmp.Or(cmp.Compare(b.Requests, a.Requests), cmp.Compare(b.Errors, a.Errors), cmp.Compare(b.LastTime, a.LastTime), cmp.Compare(a.UserID, b.UserID), cmp.Compare(a.UserName, b.UserName), cmp.Compare(a.APIKeyID, b.APIKeyID), cmp.Compare(a.RequestAPIKeyName, b.RequestAPIKeyName), cmp.Compare(a.RequestModelName, b.RequestModelName), cmp.Compare(a.ActualModelName, b.ActualModelName))
	})
	r.Hotspots = r.Hotspots[:min(o.Limit, len(r.Hotspots))]
	return ctx.Err()
}
