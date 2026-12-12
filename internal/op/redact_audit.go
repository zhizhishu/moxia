package op

// 凭据脱敏实证遥测（redact_events）的写入与留存。
//
// 这张表记录「脱敏到底有没有在工作」：每次尝试一行（clean/redacted/restored/failed），
// 带命中/还原计数、检测器字母，以及管理员短留存的原文对比片段（before/after）。
//
// 🔴 绝不进备份：op.DBExportAll 是逐表显式导出（users/channels/.../relay_logs），本表
// 不在其中，也不许被加进去——原文片段只应存在于本机短留存的审计表里。同理，本文件
// 与调用方的任何日志都不得包含原文/片段内容，只允许计数与不含原文的错误文本。
//
// 转发主链路只经 RedactEventRecordAsync 入队（有界缓冲、满则丢弃），写库失败只 warn，
// 绝不让统计失败影响转发。

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/utils/log"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

const (
	// redactAuditQueueSize 是异步写入队列的有界容量。满了就丢：审计统计不值得
	// 让转发主链路付阻塞或内存失控的代价。
	redactAuditQueueSize = 1024
	// redactAuditBatchSize 是一次落库最多合并的事件数。
	redactAuditBatchSize = 64
	// redactAuditPruneBatch 是过期清理/手动清空时的分批大小。
	redactAuditPruneBatch = 500
	// redactAuditWriteTimeout 是单批写入的时限。
	redactAuditWriteTimeout = 10 * time.Second
	// redactAuditWarnInterval 是丢弃/写库失败告警的限频窗口。
	redactAuditWarnInterval = time.Minute
)

var (
	redactAuditQueue        = make(chan model.RedactEvent, redactAuditQueueSize)
	redactAuditQueueOnce    sync.Once
	redactAuditQueueDropped atomic.Int64
	redactAuditWriteMu      sync.Mutex // serialize retention changes with preparation and insert, never enqueue
	redactAuditWarnMu       sync.Mutex
	redactAuditWarnAt       time.Time
)

// redactEventReady reports whether the table exists in this database. Partially
// migrated or hand-trimmed databases must degrade to "no audit rows" instead of
// failing every write.
func redactEventReady(conn *gorm.DB) bool {
	return conn != nil && conn.Migrator().HasTable(&model.RedactEvent{})
}

// redactAuditWarnf logs at most once per redactAuditWarnInterval. Callers must
// never pass request text or snippet text here — counts, table names and errors only.
func redactAuditWarnf(format string, args ...any) {
	now := time.Now()
	redactAuditWarnMu.Lock()
	if !redactAuditWarnAt.IsZero() && now.Sub(redactAuditWarnAt) < redactAuditWarnInterval {
		redactAuditWarnMu.Unlock()
		return
	}
	redactAuditWarnAt = now
	redactAuditWarnMu.Unlock()
	log.Warnf(format, args...)
}

// RedactEventRecord writes one audit row synchronously. CreatedAt==0 means "now";
// snippet storage follows redact_audit_keep_days (0 = statistics only, snippets
// are dropped). It never logs request text.
func RedactEventRecord(ctx context.Context, ev model.RedactEvent) error {
	conn := db.GetDB()
	if !redactEventReady(conn) {
		return fmt.Errorf("redact audit: redact_events table is not ready")
	}
	redactAuditWriteMu.Lock()
	defer redactAuditWriteMu.Unlock()
	row := redactEventPrepare(ev, RedactAuditKeepDays())
	if err := conn.Session(&gorm.Session{Context: ctx, Logger: logger.Discard}).Create(&row).Error; err != nil {
		return fmt.Errorf("redact audit: write event: %T", err)
	}
	return nil
}

// RedactEventRecordAsync enqueues one audit row without blocking. The single
// writer goroutine batches inserts; a full queue drops the event and warns at a
// bounded rate. A missing/inconsistent database only ever produces warnings:
// auditing must never fail, slow down or crash the relay.
func RedactEventRecordAsync(ev model.RedactEvent) {
	redactAuditQueueOnce.Do(func() { go redactAuditWriteLoop() })
	select {
	case redactAuditQueue <- ev:
	default:
		dropped := redactAuditQueueDropped.Add(1)
		redactAuditWarnf("redact audit queue is full: dropped %d event(s) so far (relay forwarding is unaffected)", dropped)
	}
}

func redactAuditWriteLoop() {
	for ev := range redactAuditQueue {
		batch := []model.RedactEvent{ev}
	drain:
		for len(batch) < redactAuditBatchSize {
			select {
			case next := <-redactAuditQueue:
				batch = append(batch, next)
			default:
				break drain
			}
		}
		redactAuditWriteBatch(batch)
	}
}

func redactAuditWriteBatch(batch []model.RedactEvent) {
	// Per-batch recover: one poisoned row must not kill the only writer goroutine.
	defer func() {
		if r := recover(); r != nil {
			log.Warnf("redact audit writer recovered from a panic (%T), dropped %d event(s)", r, len(batch))
		}
	}()
	conn := db.GetDB()
	if !redactEventReady(conn) {
		redactAuditWarnf("redact audit: redact_events table is not ready, dropped %d event(s)", len(batch))
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), redactAuditWriteTimeout)
	defer cancel()
	redactAuditWriteMu.Lock()
	defer redactAuditWriteMu.Unlock()
	keepDays := RedactAuditKeepDays()
	rows := make([]model.RedactEvent, 0, len(batch))
	for _, ev := range batch {
		rows = append(rows, redactEventPrepare(ev, keepDays))
	}
	if err := conn.Session(&gorm.Session{Context: ctx, Logger: logger.Discard}).CreateInBatches(rows, 100).Error; err != nil {
		redactAuditWarnf("redact audit: batch write failed, dropped %d event(s): %T", len(rows), err)
	}
}

// redactEventPrepare clamps one row to the table's contract. It is the single
// place that enforces the caps shared with the model constants, so both the sync
// and the async path store identical shapes.
func redactEventPrepare(ev model.RedactEvent, keepDays int) model.RedactEvent {
	if ev.CreatedAt == 0 {
		ev.CreatedAt = time.Now().Unix()
	}
	ev.ChannelName = redactAuditTruncate(ev.ChannelName, model.StatsUsageRollupTextMax)
	ev.RequestModel = redactAuditTruncate(ev.RequestModel, model.StatsUsageRollupTextMax)
	ev.Outcome = redactAuditOutcome(ev.Outcome)
	if ev.HitCount < 0 {
		ev.HitCount = 0
	}
	if ev.RestoredCount < 0 {
		ev.RestoredCount = 0
	}
	if ev.RestoredCount > ev.HitCount {
		ev.RestoredCount = ev.HitCount
	}
	ev.DetectorsJSON = redactAuditDetectorsJSON(ev.DetectorsJSON)
	if keepDays == 0 || ev.Outcome == model.RedactOutcomeClean || ev.Outcome == model.RedactOutcomeFailed {
		// Only hit outcomes can legitimately carry comparison samples: clean and
		// failed rows must never hold original text, whatever the producer sent.
		ev.SnippetsJSON = "[]"
	} else {
		ev.SnippetsJSON = redactAuditSnippetsJSON(ev.SnippetsJSON)
	}
	ev.ErrorMsg = redactAuditTruncate(ev.ErrorMsg, model.RedactAuditErrorMax)
	return ev
}

// redactAuditOutcome keeps only the four contract values. An unknown/empty value
// is stored as failed rather than clean: never claim a scan was harmless when the
// producer said something we do not understand.
func redactAuditOutcome(v string) string {
	switch v {
	case model.RedactOutcomeClean, model.RedactOutcomeRedacted, model.RedactOutcomeRestored, model.RedactOutcomeFailed:
		return v
	default:
		return model.RedactOutcomeFailed
	}
}

// redactAuditTruncate caps a string at limit runes, marking the cut with "…".
func redactAuditTruncate(s string, limit int) string {
	if limit <= 0 || utf8.RuneCountInString(s) <= limit {
		return s
	}
	return string([]rune(s)[:limit-1]) + "…"
}

// redactAuditDetectorLetter normalizes one detector letter; anything else is "".
func redactAuditDetectorLetter(v string) string {
	v = strings.ToUpper(strings.TrimSpace(v))
	if len(v) != 1 || !strings.ContainsRune(model.RedactFlagLetters, rune(v[0])) {
		return ""
	}
	return v
}

// redactAuditDetectorList normalizes an arbitrary detector list: dedupe and order
// by the HPSIBEG alphabet. Unknown entries are dropped.
func redactAuditDetectorList(values []string) []string {
	seen := make(map[rune]bool, len(values))
	for _, v := range values {
		if letter := redactAuditDetectorLetter(v); letter != "" {
			seen[rune(letter[0])] = true
		}
	}
	out := make([]string, 0, len(seen))
	for _, letter := range model.RedactFlagLetters {
		if seen[letter] {
			out = append(out, string(letter))
		}
	}
	return out
}

func redactAuditDetectorsJSON(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "[]" {
		return "[]"
	}
	var values []string
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		return "[]"
	}
	normalized := redactAuditDetectorList(values)
	if len(normalized) == 0 {
		return "[]"
	}
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return "[]"
	}
	return string(encoded)
}

// redactAuditSnippetsJSON normalizes stored snippets: cap the count, clamp each
// field to the documented rune limits, drop empty/unknown shapes. Invalid JSON is
// replaced with "[]" — a broken producer must not smuggle arbitrary text through
// an unparsed column.
func redactAuditSnippetsJSON(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "[]" {
		return "[]"
	}
	var values []model.RedactSnippet
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		return "[]"
	}
	out := make([]model.RedactSnippet, 0, len(values))
	for _, snippet := range values {
		if len(out) >= model.RedactEventMaxSnippets {
			break
		}
		snippet.Before = redactAuditTruncate(snippet.Before, model.RedactSnippetValueMax)
		snippet.After = redactAuditTruncate(snippet.After, model.RedactSnippetValueMax)
		snippet.Context = redactAuditTruncate(snippet.Context, model.RedactSnippetContextMax)
		snippet.Detector = redactAuditDetectorLetter(snippet.Detector)
		if snippet.Before == "" || snippet.After == "" {
			continue
		}
		out = append(out, snippet)
	}
	if len(out) == 0 {
		return "[]"
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return "[]"
	}
	return string(encoded)
}

// RedactAuditKeepDays reads redact_audit_keep_days from the settings snapshot,
// falling back to the shipped default on a read/parse failure and clamping the
// result to 0..90.
func RedactAuditKeepDays() int {
	raw, err := SettingGetString(model.SettingKeyRedactAuditKeepDays)
	if err != nil {
		return model.RedactAuditKeepDaysDefault
	}
	days, convErr := strconv.Atoi(strings.TrimSpace(raw))
	if convErr != nil {
		return model.RedactAuditKeepDaysDefault
	}
	return redactAuditClampKeepDays(days)
}

func redactAuditClampKeepDays(days int) int {
	if days < 0 {
		return 0
	}
	if days > model.RedactAuditKeepDaysMax {
		return model.RedactAuditKeepDaysMax
	}
	return days
}

// RedactAuditSetKeepDays validates 0..90, writes the setting through the existing
// cache-refreshing path, and — when switched to 0 — wipes snippet text already
// stored (statistics rows stay until their own 30-day pass).
func RedactAuditSetKeepDays(ctx context.Context, days int) error {
	if days < 0 || days > model.RedactAuditKeepDaysMax {
		return fmt.Errorf("%s must be an integer between 0 and %d", model.SettingKeyRedactAuditKeepDays, model.RedactAuditKeepDaysMax)
	}
	redactAuditWriteMu.Lock()
	defer redactAuditWriteMu.Unlock()
	if err := SettingSetString(model.SettingKeyRedactAuditKeepDays, strconv.Itoa(days)); err != nil {
		return err
	}
	if days != 0 {
		return nil
	}
	conn := db.GetDB()
	if !redactEventReady(conn) {
		return nil
	}
	if err := conn.WithContext(ctx).Model(&model.RedactEvent{}).
		Where("snippets_json <> ?", "[]").
		Update("snippets_json", "[]").Error; err != nil {
		return fmt.Errorf("redact audit: clear stored snippets: %w", err)
	}
	return nil
}

// RedactEventsPrune deletes expired rows and returns how many were removed.
// keepDays<=0 keeps statistics rows for RedactAuditStatsKeepDays (30) instead.
func RedactEventsPrune(ctx context.Context, keepDays int) (int64, error) {
	days := keepDays
	if days <= 0 {
		days = model.RedactAuditStatsKeepDays
	}
	days = redactAuditClampKeepDays(days)
	conn := db.GetDB()
	if !redactEventReady(conn) {
		return 0, nil
	}
	cutoff := time.Now().Add(-time.Duration(days) * 24 * time.Hour).Unix()
	var removed int64
	for {
		var ids []int64
		if err := conn.WithContext(ctx).Model(&model.RedactEvent{}).
			Where("created_at < ?", cutoff).
			Order("id ASC").
			Limit(redactAuditPruneBatch).
			Pluck("id", &ids).Error; err != nil {
			return removed, err
		}
		if len(ids) == 0 {
			return removed, nil
		}
		result := conn.WithContext(ctx).Where("id IN ?", ids).Delete(&model.RedactEvent{})
		if result.Error != nil {
			return removed, result.Error
		}
		removed += result.RowsAffected
		if len(ids) < redactAuditPruneBatch {
			return removed, nil
		}
		if err := ctx.Err(); err != nil {
			return removed, err
		}
	}
}

// RedactEventsClear deletes every audit row (admin "clear" action).
func RedactEventsClear(ctx context.Context) (int64, error) {
	conn := db.GetDB()
	if !redactEventReady(conn) {
		return 0, nil
	}
	result := conn.WithContext(ctx).Where("id > ?", 0).Delete(&model.RedactEvent{})
	if result.Error != nil {
		return 0, result.Error
	}
	return result.RowsAffected, nil
}
