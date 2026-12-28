package model

import "time"

// RequestAuditRecord 每笔请求风控审查落一条（next-1129 第 8 件）。
// 字段照 gpt-load internal/jev/observation.go:5-24 的 Observation 适配裁剪：
// reason/provider/group/credential 这套维度在 octopus 里分别对应
// Verdict/固定 decisions 通道/无分组/渠道内 key 轮换（不逐 key 记账），故省略；
// tokens 与费用维度保留，成本口径见 CostState。
//
// 费用拍板（用户 02:56）：审查是平台风控开销，平台自担、绝不扣下游 key——
// 审查链路本身不走下游计费（hook 里无任何下游扣费调用），本表只记账供「花费」块查询。
type RequestAuditRecord struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	CreatedAt time.Time `gorm:"index" json:"created_at"`

	APIKeyID   int    `gorm:"index" json:"api_key_id"` // 被审查的下游 key
	RelayLogID int64  `gorm:"index;default:0" json:"relay_log_id"`
	ChannelID  int    `json:"channel_id"`  // 审查用的决策渠道
	AuditModel string `json:"audit_model"` // upstream_model：decisions 模型
	DurationMs int64  `json:"duration_ms"`
	Called     bool   `json:"called"` // false=指纹缓存命中，未真打上游

	// Method 审查方法标识（next-1130 第 3 笔）：local / openai / decisions。
	// 旧行没有这列（空串）——查询/展示按 decisions 读（「旧行仍是 decisions」）。
	Method string `gorm:"index" json:"method,omitempty"`
	// Categories OpenAI 方法命中类别（逗号串）；其它方法为空。
	Categories string `json:"categories,omitempty"`

	InputTokens  int64   `json:"input_tokens"` // 无 usage 时按样本估算
	OutputTokens int64   `json:"output_tokens"`
	Cost         float64 `json:"cost"`                 // 平台自担的美元费用
	Verdict      string  `gorm:"index" json:"verdict"` // pass / block / unaudited（fail-open）
	RulesHit     string  `json:"rules_hit,omitempty"`  // 命中规则 id 逗号串
	MaxScore     float64 `json:"max_score,omitempty"`
	CostState    string  `json:"cost_state"` // platform / platform_estimated / platform_unpriced / platform_zero / platform_unknown
	// 计量口径：历史行没有这些列，按 nil/空/零读。
	// DispatchCount 是真实派发上游次数（Do 即尝试；缓存/未派发为 0）；
	// CacheHit 只在真正命中审查结果缓存时为 true；
	// UsageState 取 reported/estimated/missing/partial/none（历史空串）；
	// MissingUsageCalls 是已派发但上游未报 usage 的调用数。
	DispatchCount     *int64 `json:"dispatch_count,omitempty"`
	CacheHit          bool   `json:"cache_hit,omitempty"`
	UsageState        string `json:"usage_state,omitempty"`
	MissingUsageCalls int64  `json:"missing_usage_calls,omitempty"`
	Reason            string `json:"reason,omitempty"`

	// SampleText 只在拦截时保存取样原文原样（拦截记录块要查）；pass/unaudited 不存，
	// 免得全量复制用户请求体。原文原样、不打码（用户 11-28 拍板）。
	SampleText string `gorm:"type:text" json:"sample_text,omitempty"`

	// 以下是 next-1130 第 2 件（同用户同内容重发本地拒绝）的三类事件字段，沿用本表：
	// 初次拒绝、重发拦截、管理员解除。旧记录没有这些字段，按空值读。
	//
	// UserID 是 APIKeyAuth 的 owner.ID（同用户两把 Key 共用一条拦截）；PolicyBlockID
	// 是拦截代 ID（Manager 解除按它来）；PolicyExpiresAt 是这一代的失效时间（首次明确
	// 拒绝 + 10 分钟，重发命中不续期）；PolicyCategory 是规范化后的政策码。
	UserID          int        `gorm:"index" json:"user_id"`
	PolicyEvent     string     `gorm:"index" json:"policy_event,omitempty"`
	PolicyBlockID   string     `gorm:"index" json:"policy_block_id,omitempty"`
	PolicyExpiresAt *time.Time `json:"expires_at,omitempty"`
	PolicyCategory  string     `json:"policy_category,omitempty"`
}

// 政策拒绝记录的事件类型（next-1130 第 2 件）：管理员视图要能区分「上游第一次
// 明确拒绝这份内容」「同样的内容又被本地拦下」「管理员手动解除了哪一代」。
const (
	PolicyEventInitialRejection = "initial_rejection"
	PolicyEventReplayBlocked    = "replay_blocked"
	PolicyEventAdminRelease     = "admin_release"
)

func (RequestAuditRecord) TableName() string {
	return "request_audit_records"
}
