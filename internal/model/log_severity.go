package model

import (
	"strings"

	"gorm.io/gorm"
)

const (
	// RelayLogSeverityUnset marks a row whose bucket has not been written yet.
	// It is the ADD COLUMN default, so rows that predate this column stay 0
	// until the backfill reaches them. Counts fall back to the old TRIM
	// predicate for these rows, which keeps the badges correct mid-backfill.
	RelayLogSeverityUnset = 0
	// Success/warn/error start at 1 on purpose. 0 is the unset sentinel, and
	// GORM omits a zero int from INSERT, so a success encoded as 0 would be
	// stored as "not yet backfilled".
	RelayLogSeveritySuccess = 1
	RelayLogSeverityWarn    = 2
	RelayLogSeverityError   = 3
)

// ClassifyRelayLogSeverity is the only severity implementation.
//
// It matches the web getRelayLogSeverity (String.prototype.trim):
//   - error:   TrimSpace(error) or TrimSpace(error_code) is non-empty, or error_status >= 400
//   - warn:    not an error, and total_attempts > 1
//   - success: everything else, including zero attempts and whitespace-only errors
//
// Do not replace this with SQL TRIM(). SQLite, MySQL and Postgres TRIM strip
// spaces only, not tab/newline, so a hand-written predicate drifts from Go
// and from the web client.
func ClassifyRelayLogSeverity(relayLog RelayLog) int {
	if strings.TrimSpace(relayLog.Error) != "" ||
		strings.TrimSpace(relayLog.ErrorCode) != "" ||
		relayLog.ErrorStatus >= 400 {
		return RelayLogSeverityError
	}
	if relayLog.TotalAttempts > 1 {
		return RelayLogSeverityWarn
	}
	return RelayLogSeveritySuccess
}

// RelayLogSeverityLabel maps a persisted bucket to the API/filter token.
// Unset (0) returns "" — it is not a fourth bucket the page can ask for.
func RelayLogSeverityLabel(severity int) string {
	switch severity {
	case RelayLogSeveritySuccess:
		return "success"
	case RelayLogSeverityWarn:
		return "warn"
	case RelayLogSeverityError:
		return "error"
	default:
		return ""
	}
}

// ClassifyRelayLogPublicSeverity 是**普通用户可见**的三档分类。
//
// 与管理员口径的区别只有一个：公开视图没有 warn。warn 的判定是
// total_attempts > 1，而重试/换渠道属于调度诊断——普通用户连 attempts 都
// 拿不到，却能用“成功 vs warn”的筛选/计数反推出“这条重试过”，等于把
// 藏起来的调度事实又开了个侧信道（B08）。所以公开口径只有：
//   - error:   请求最终失败（公开投影也是错误）；
//   - success: 其余（包括“重试后成功”，对用户就是成功）。
func ClassifyRelayLogPublicSeverity(relayLog RelayLog) int {
	if ClassifyRelayLogSeverity(relayLog) == RelayLogSeverityError {
		return RelayLogSeverityError
	}
	return RelayLogSeveritySuccess
}

// BeforeCreate stamps the bucket on every GORM insert (flush, backup import,
// new-api migration). A caller that leaves Severity at 0 would otherwise
// insert a row the counter treats as not-yet-backfilled.
func (l *RelayLog) BeforeCreate(_ *gorm.DB) error {
	if l == nil {
		return nil
	}
	l.Severity = ClassifyRelayLogSeverity(*l)
	return nil
}
