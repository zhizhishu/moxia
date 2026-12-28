package assistant

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/utils/xredact"
)

// Evidence 是提供给管理端问答的只读上下文材料。
// Title 与 Lines 面向直接展示；Sample 只在用户主动请求样本时携带
// 有界、去除明显令牌后的单条审查原文片段。
type Evidence struct {
	Title  string   `json:"title"`
	Lines  []string `json:"lines"`
	Sample string   `json:"sample,omitempty"`
}

var (
	ErrInvalidScope   = errors.New("evidence scope is invalid")
	ErrRecordNotFound = errors.New("audit record not found")
)

const (
	evidenceScopeNone        = "none"
	evidenceScopeOverview    = "overview"
	evidenceScopeAudit       = "audit"
	evidenceScopeAuditRecord = "audit_record"
	evidenceScopeChannels    = "channels"
	evidenceScopePrompts     = "prompts"
	evidenceScopeDetection   = "detection"
	evidenceScopeLogs        = "logs"
)

const (
	evidenceAuditDays        = 7
	evidenceLogWindow        = 24 * time.Hour
	evidenceMaxLines         = 16
	evidenceMaxRuleIDs       = 8
	evidenceMaxChannelRows   = 8
	evidenceMaxPromptRows    = 8
	evidenceMaxDetectionJobs = 5
	evidenceMaxLabelRunes    = 80
	evidenceMaxSampleRunes   = 600
	evidenceMaxRawSample     = 4096
)

// evidenceReadError keeps raw storage errors out of display text while still
// supporting errors.Is/As for callers that log the underlying cause.
type evidenceReadError struct {
	section string
	cause   error
}

func (e evidenceReadError) Error() string {
	return "读取" + e.section + "证据失败，请稍后重试"
}

func (e evidenceReadError) Unwrap() error {
	return e.cause
}

func evidenceWrapReadError(section string, err error) error {
	if err == nil {
		return nil
	}
	return evidenceReadError{section: section, cause: err}
}

func evidenceCheckStore(section string) error {
	if db.GetDB() == nil || db.GetReadDB() == nil {
		return evidenceReadError{section: section, cause: errors.New("evidence store unavailable")}
	}
	return nil
}

// BuildContext 按严格白名单读取真实数据并构造证据。
// 允许的 scope：none / overview / audit / audit_record / channels / prompts / detection / logs。
// 除 audit_record 外禁止非零 recordID 或 includeSample；audit_record 必须命中
// 指定记录，缺失时返回 ErrRecordNotFound，绝不改选其他记录。
func BuildContext(ctx context.Context, scope string, recordID uint, includeSample bool) (Evidence, error) {
	switch scope {
	case evidenceScopeNone, evidenceScopeOverview, evidenceScopeAudit, evidenceScopeAuditRecord,
		evidenceScopeChannels, evidenceScopePrompts, evidenceScopeDetection, evidenceScopeLogs:
	default:
		return Evidence{}, ErrInvalidScope
	}
	if scope != evidenceScopeAuditRecord && (recordID != 0 || includeSample) {
		return Evidence{}, ErrInvalidScope
	}
	if ctx == nil {
		ctx = context.Background()
	}

	var (
		ev  Evidence
		err error
	)
	switch scope {
	case evidenceScopeNone:
		ev = Evidence{
			Title: "无附加记录",
			Lines: []string{"本次仅问答，未读取站点记录。"},
		}
	case evidenceScopeOverview:
		ev, err = evidenceBuildOverview(ctx)
	case evidenceScopeAudit:
		ev, err = evidenceBuildAudit(ctx)
	case evidenceScopeAuditRecord:
		ev, err = evidenceBuildAuditRecord(ctx, recordID, includeSample)
	case evidenceScopeChannels:
		ev, err = evidenceBuildChannels(ctx)
	case evidenceScopePrompts:
		ev, err = evidenceBuildPrompts(ctx)
	case evidenceScopeDetection:
		ev, err = evidenceBuildDetection(ctx)
	case evidenceScopeLogs:
		ev, err = evidenceBuildLogs(ctx)
	}
	if err != nil {
		return Evidence{}, err
	}
	if ev.Lines == nil {
		ev.Lines = []string{}
	}
	if len(ev.Lines) > evidenceMaxLines {
		ev.Lines = ev.Lines[:evidenceMaxLines]
	}
	return ev, nil
}

func evidenceSingleLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func evidenceTruncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	if max == 1 {
		return "…"
	}
	return string(runes[:max-1]) + "…"
}

func evidenceSafeLabel(s string) string {
	s = evidenceSingleLine(s)
	s = evidenceSampleURL.ReplaceAllString(s, "[url]")
	s = xredact.Secrets(s)
	return evidenceTruncateRunes(s, evidenceMaxLabelRunes)
}

func evidenceFormatTime(t time.Time) string {
	if t.IsZero() {
		return "未记录"
	}
	return t.UTC().Format("2006-01-02 15:04:05 UTC")
}

func evidenceFormatCost(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "$0.0000"
	}
	return fmt.Sprintf("$%.4f", v)
}

func evidenceFormatScore(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "未记录"
	}
	s := strconv.FormatFloat(v, 'f', 4, 64)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	if s == "" || s == "-0" {
		return "0"
	}
	return s
}
