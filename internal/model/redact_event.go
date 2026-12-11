package model

// 凭据脱敏的实证遥测表（redact_events）。
//
// 一行 = 一次尝试（attempt）的脱敏结论：干净、改写、改写后还原、失败。它服务的
// 是「脱敏到底有没有在工作」这一问题：命中率、检测器分布、按渠道的命中/失败趋势，
// 以及管理员短留存的原文对比样本（before/after 片段）。
//
// 边界（硬要求）：
//   - 绝不进备份：op.DBExportAll 是逐表显式导出，本表不在其中，也不许被加进去
//     （见 op/redact_audit.go 顶部注释）。
//   - 短留存：保留天数由 redact_audit_keep_days 控制（0 = 只记统计、不存原文片段；
//     1..90 = 留存 N 天后自动删除过期行）。keep_days=0 时统计行按 30 天保留。
//   - 原文只可能出现在 snippets_json 里，且只在管理员可见的审计接口回读；任何
//     日志行都不得包含原文。
const (
	// RedactOutcomeClean 扫描完成、零命中。
	RedactOutcomeClean = "clean"
	// RedactOutcomeRedacted 有命中且已改写，本次尝试没有还原任何原文。
	RedactOutcomeRedacted = "redacted"
	// RedactOutcomeRestored 有命中，且至少一个原文被还原给了客户端。
	RedactOutcomeRestored = "restored"
	// RedactOutcomeFailed 扫描/改写失败（含 fail-closed 的超大请求拦截），请求未裸发。
	RedactOutcomeFailed = "failed"

	// RedactEventMaxSnippets 是单事件最多保留的原文对比片段数。
	RedactEventMaxSnippets = 8
	// RedactSnippetContextMax 是片段上下文窗口的最大字符数（按 rune）。
	RedactSnippetContextMax = 240
	// RedactSnippetValueMax 是片段 before/after 各自的最大字符数（按 rune）。
	RedactSnippetValueMax = 512
	// RedactAuditErrorMax 是 error_msg 的最大字符数（按 rune）。
	RedactAuditErrorMax = 512

	// RedactAuditKeepDaysDefault 是 redact_audit_keep_days 的出厂值（7 天）。
	RedactAuditKeepDaysDefault = 7
	// RedactAuditKeepDaysMax 是 redact_audit_keep_days 的上限。
	RedactAuditKeepDaysMax = 90
	// RedactAuditStatsKeepDays 是 keep_days=0 时统计行的保留天数。
	RedactAuditStatsKeepDays = 30
)

// RedactSnippet 是事件里的一条原文对比片段。
//
// Before / After 就是原文与占位符本身，所以它只出现在本表与管理员审计接口里，
// 绝不进日志、绝不进备份。
type RedactSnippet struct {
	Detector string `json:"detector"`
	Before   string `json:"before"`
	After    string `json:"after"`
	Context  string `json:"context"`
	// RawInUpstream 只在能确证原文仍出现在发往上游的文本里时才置 true（指针：
	// nil = 未知/不填，序列化时省略）。脱敏层只做正向证据，不会声称"没出现"。
	RawInUpstream *bool `json:"raw_in_upstream,omitempty"`
}

// RedactEvent 是一次脱敏尝试的审计行。
//
// 长文本列（detectors_json / snippets_json / error_msg）用 text 且不设 DEFAULT：
// MySQL 的 TEXT 不接受默认值，三种数据库（SQLite/MySQL/PostgreSQL）共用同一份 tag。
type RedactEvent struct {
	ID        int64 `json:"id" gorm:"primaryKey;autoIncrement"`
	CreatedAt int64 `json:"created_at" gorm:"not null;index:idx_redact_events_created_at"`
	ChannelID int   `json:"channel_id" gorm:"not null;index:idx_redact_events_channel_id"`
	// ChannelName / RequestModel 是实体被删后的兜底显示，长度对齐
	// StatsUsageRollupTextMax（MySQL utf8mb4 索引键长同款安全线）。
	ChannelName  string `json:"channel_name" gorm:"type:varchar(191);not null"`
	UserID       int    `json:"user_id" gorm:"not null"`
	APIKeyID     int    `json:"api_key_id" gorm:"not null"`
	RequestModel string `json:"request_model" gorm:"type:varchar(191);not null"`
	Outcome      string `json:"outcome" gorm:"type:varchar(16);not null"`
	HitCount     int    `json:"hit_count" gorm:"not null"`
	// RestoredCount 按原文去重：SSE 跨事件拆分只算一次。
	RestoredCount int `json:"restored_count" gorm:"not null"`
	// DetectorsJSON 是去重并按 HPSIBEG 顺序排好的检测器字母数组（"[]" = 无）。
	DetectorsJSON string `json:"detectors_json" gorm:"type:text;not null"`
	// SnippetsJSON 是 []RedactSnippet（"[]" = 不存原文，keep_days=0 时恒为空）。
	SnippetsJSON string `json:"snippets_json" gorm:"type:text;not null"`
	// ErrorMsg 是不含原文的错误文本（≤512 rune）。
	ErrorMsg string `json:"error_msg" gorm:"type:text;not null"`
}

func (RedactEvent) TableName() string { return "redact_events" }
