package model

import (
	"context"
	"encoding/json"
	"time"

	"gorm.io/gorm"
)

type AttemptStatus string

const (
	AttemptSuccess      AttemptStatus = "success"
	AttemptFailed       AttemptStatus = "failed"
	AttemptCircuitBreak AttemptStatus = "circuit_break"
	AttemptSkipped      AttemptStatus = "skipped"
	AttemptResting      AttemptStatus = "resting"
	AttemptRiskStop     AttemptStatus = "risk_stop"
)

// AttemptMsgRacedOut 标记「竞速输家」: 它与兄弟 contender 并发发出, 只因为另一个
// contender 先赢而被取消, 不是一次真实的失败, 也不是一次故障转移/重试。
// 它仍然留在 attempts 里(审计: 谁参与过), 但不算进 relay_logs.total_attempts,
// 否则竞速模式下每一个成功请求都会被标成「重试过」。
const AttemptMsgRacedOut = "raced_out"

// RelayLogOutputIncompleteUpstreamMissingTerminal is the only output-incomplete reason
// produced today: the upstream stream ended before its protocol's terminal marker, so the
// relay wrote its in-band failure frame instead of a synthesized success tail. Protocol
// fact only — no host, channel, key or account identity.
const RelayLogOutputIncompleteUpstreamMissingTerminal = "upstream_missing_terminal"

const (
	RelayLogUsageSourceUpstream        = "upstream_usage"
	RelayLogUsageSourceNoUsage         = "no_usage"
	RelayLogUsageSourceLocalValidation = "local_validation"
	// RelayLogUsageSourceLocalEstimate marks a log whose token/cost figures were
	// counted locally (via the tokenizer) because the upstream omitted usage — the
	// numbers are an estimate, not upstream-authoritative.
	RelayLogUsageSourceLocalEstimate = "local_estimate"

	RelayLogUsageMissingReasonClientAborted        = "client_aborted"
	RelayLogUsageMissingReasonNoInternalResponse   = "no_internal_response"
	RelayLogUsageMissingReasonUpstreamUsageMissing = "upstream_usage_missing"
	RelayLogUsageMissingReasonZeroUsageReported    = "zero_usage_reported"
	RelayLogUsageMissingReasonLocalValidation      = "local_validation"
	RelayLogUsageMissingReasonOpaqueResponse       = "opaque_response"
)

type ChannelAttempt struct {
	ChannelID    int    `json:"channel_id"`
	ChannelKeyID int    `json:"channel_key_id,omitempty"`
	ChannelName  string `json:"channel_name"`
	ModelName    string `json:"model_name"`
	UpstreamPath string `json:"upstream_path,omitempty"`
	Endpoint     string `json:"endpoint_family,omitempty"`
	Capability   string `json:"capability,omitempty"`
	AttemptNum   int    `json:"attempt_num"`
	// DispatchMode records how the attempt was scheduled. Absent on legacy rows.
	DispatchMode string        `json:"dispatch_mode,omitempty"`
	Status       AttemptStatus `json:"status"`
	HTTPStatus   int           `json:"http_status,omitempty"`
	Duration     int           `json:"duration"`
	Sticky       bool          `json:"sticky,omitempty"`
	ProxyUsed    bool          `json:"proxy_used,omitempty"`
	ProxySource  string        `json:"proxy_source,omitempty"`
	ProxyScheme  string        `json:"proxy_scheme,omitempty"`
	ProxyTarget  string        `json:"proxy_target,omitempty"`
	ProxyStatus  int           `json:"proxy_status,omitempty"`
	Msg          string        `json:"msg,omitempty"`
	// OutputIncompleteReason marks an attempt whose output reached the caller but is not
	// complete, even though the attempt is recorded as AttemptSuccess. Empty = nothing
	// observed (the normal case). Observation only: it changes no status, message,
	// severity, error, billing figure or downstream byte.
	OutputIncompleteReason string `json:"output_incomplete_reason,omitempty"`
	// ReasoningTokensSeparate records the usage provenance of this attempt: did the
	// upstream report thinking tokens as a count of their own, next to the visible
	// output (Gemini's candidatesTokenCount vs thoughtsTokenCount)?
	//
	// 三态, 不能是 bool: nil = 不知道 —— 写这个字段之前的所有历史行, 以及用量不是
	// 上游自报的那些尝试(本地估算/干脆没报)。读日志的被动探针遇到 nil 必须保留旧的
	// 按渠道类型推断; 只有 true/false 才是“当时真的知道”, 可以直接定口径。
	// 指针故意和 attempts 一起序列化: 不新增列/不迁移, 与 OutputIncompleteReason
	// 同一个位置。纯解释标记, 不改状态/错误/计费/出站 byte。
	ReasoningTokensSeparate *bool `json:"reasoning_tokens_separate,omitempty"`
	// OpenAI 回执的写入总量与分桶，nil 未报，0 明报。只存证，不是额外用量或命中。
	ReportedCacheWriteTokens    *int64 `json:"reported_cache_write_tokens,omitempty"`
	ReportedCacheWrite30mTokens *int64 `json:"reported_cache_write_30m_tokens,omitempty"`
	ReportedCacheWrite12hTokens *int64 `json:"reported_cache_write_12h_tokens,omitempty"`
	// CacheSummary 是这次尝试**最后一次真实出站**请求体的缓存断点摘要（见
	// log_cache_summary.go）。nil = 没采到（开关关闭 / 不是 Anthropic 形态 / 根本
	// 没发出去）。纯观测：不改状态、消息、错误、计费或任何出站字节。
	// 与 attempts 一起序列化，不新增列/不迁移；非管理员整条 attempts 都不下发
	// （见 op.RelayLogRedact），列表页由 op.RelayLogOmitContent 逐条清掉，只有
	// 管理员详情（op.RelayLogGetByID）看得到。
	CacheSummary *OutboundCacheSummary `json:"cache_summary,omitempty"`
	// RetryAfter is the remaining breaker cooldown of a circuit-break skip, kept in memory
	// only (never logged) so an all-candidates-held 503 can tell the caller when to retry.
	RetryAfter time.Duration `json:"-" gorm:"-"`
}

// RelayLogCountedChannelAttempt 是「这一次尝试算不算真的在渠道上跑过」的唯一口径：
// 必须有渠道号、已经落到终态（成功/失败），且不是竞速输家。跳过项（熔断/闸门跳过）、
// raced_out、没有渠道号的审计行都不算。
//
// 抽到 model 里是因为 relay.finalChannel / relay.saveChannelStats 与本次新增的
// 「用量口径钉在哪条尝试上」必须用同一份判断：三处各写一遍必然漂移，而漂移的代价是
// 费用/token 落到一个没被聚合的渠道上，或者把竞速输家的口径写进日志。
func RelayLogCountedChannelAttempt(attempt ChannelAttempt) bool {
	if attempt.ChannelID <= 0 || attempt.Msg == AttemptMsgRacedOut {
		return false
	}
	switch attempt.Status {
	case AttemptSuccess, AttemptFailed:
		return true
	default:
		return false
	}
}

// RelayLogFinalSuccessAttemptIndex 返回「这次请求最终成功的那条尝试」的下标：从后往前
// 找第一条既是有效尝试（RelayLogCountedChannelAttempt）又真正成功的记录。
//
// 与 relay.finalChannel 的选取完全同源：末尾的熔断/闸门跳过、竞速输家都不会把赢家
// 挤掉，所以渠道名、用量、以及本次新增的用量口径都落在同一条尝试上。
// 第二条返回值 false = 这次请求没有成功的尝试（全失败 / 只有跳过项）。
// 只读, 不排序也不改写调用方的切片。
func RelayLogFinalSuccessAttemptIndex(attempts []ChannelAttempt) (int, bool) {
	for i := len(attempts) - 1; i >= 0; i-- {
		if !RelayLogCountedChannelAttempt(attempts[i]) || attempts[i].Status != AttemptSuccess {
			continue
		}
		return i, true
	}
	return 0, false
}

// RelayLogOutputIncomplete derives the neutral top-level boolean from one row's attempts.
// Only the FINAL selected successful attempt counts — the same backward scan
// relay.finalChannel uses to pick the channel label — so a raced-out loser, a failed or
// skipped attempt can never flag the request, and unknown reasons are ignored.
func RelayLogOutputIncomplete(attempts []ChannelAttempt) bool {
	for i := len(attempts) - 1; i >= 0; i-- {
		if attempts[i].Status != AttemptSuccess {
			continue
		}
		return attempts[i].OutputIncompleteReason == RelayLogOutputIncompleteUpstreamMissingTerminal
	}
	return false
}

type RelayLog struct {
	ID        int64  `json:"id" gorm:"primaryKey;autoIncrement:false"`
	UserID    int    `json:"user_id" gorm:"index;default:0"`
	APIKeyID  int    `json:"api_key_id" gorm:"index;default:0"`
	RequestIP string `json:"request_ip,omitempty" gorm:"size:128;index"`
	Time      int64  `json:"time" gorm:"index;index:idx_relay_logs_time_severity,priority:1;index:idx_relay_logs_source_time,priority:2"`
	// Severity 是写入时算好的成功/警告/错误桶。日志页计数只读 (time, severity)，
	// 不再为了 TRIM(error) 去翻 request_content / response_content 的溢出页。
	//
	// 0 = 还没回填（升级前的旧行；ADD COLUMN 的默认值）。1 = success，2 = warn，3 = error。
	// success 不能编成 0：GORM 会丢掉整型零值，而且 0 必须留给「未回填」，回填期间
	// 计数才能退回旧的 TRIM 条件，数字不会在半成品上算错。
	// 值由 ClassifyRelayLogSeverity（Go strings.TrimSpace）决定，与前端
	// getRelayLogSeverity 的 String.trim() 一致。不要改回 SQL TRIM()——它只剥空格。
	Severity        int     `json:"-" gorm:"not null;default:0;index:idx_relay_logs_severity;index:idx_relay_logs_time_severity,priority:2"`
	RequestEndpoint string  `json:"request_endpoint" gorm:"size:64;index"`
	RequestPath     string  `json:"request_path" gorm:"size:256"`
	RequestSource   *string `json:"request_source,omitempty" gorm:"size:32;index:idx_relay_logs_source_time,priority:1"`
	ImageCount      int     `json:"image_count,omitempty" gorm:"default:0"`
	// RequestUserAgent 是调用端 User-Agent 的原样快照(512 rune 截断), 供日志页识别
	// 客户端(claude-cli/codex/cursor/cherry/浏览器/SDK)。做法对齐 new-api/axonhub:
	// 原样存库、前端解析展示; 服务端不做 UA→名称映射表, 避免随客户端生态漂移。
	// 纯观测字段: 不参与路由/计费/指纹, 出站 UA 仍由 header 默认值统一覆盖。
	RequestUserAgent  string `json:"request_user_agent,omitempty" gorm:"size:512"`
	RequestModelName  string `json:"request_model_name"`
	RequestAPIKeyName string `json:"request_api_key_name"`
	UserName          string `json:"user_name"`
	ReasoningEffort   string `json:"reasoning_effort" gorm:"size:32"`
	ChannelId         int    `json:"channel"`
	ChannelName       string `json:"channel_name"`
	ChannelKeyRemark  string `json:"channel_key_remark"`
	ActualModelName   string `json:"actual_model_name"`
	// UpstreamResponseModel 是上游响应里自报的模型名, 取的是任何"客户端可见名还原"之前的原值。
	// 与 ActualModelName(我们发出去的名字)比对, 用来发现"点的是 A、上游回的是 B"。
	// 上游没声明时留空(加列之前的老记录同样为空)。纯观测, 不参与转发路径。
	UpstreamResponseModel string `json:"upstream_response_model,omitempty" gorm:"size:200"`
	// UpstreamSystemFingerprint 是上游响应里的 system_fingerprint 原值。
	//
	// 为什么值得单独存一列：这是服务端标识"后端配置"的粗指纹，官方文档说同一模型
	// 在不同后端会给出不同值。存下来是为了给聚合分析留原料。
	//
	// 🔴 但它实测不可采信，绝不能单独当判据（2026-10-21 参考项目实测）：
	//   - modelprint 观察同一条线该字段闪烁 12 次；
	//   - stealthprint 侧 27 个响应拿到 27 个不同的值。
	// 也就是说它可能逐请求变化，与后端身份无关。正确用法只有两种：
	//   ① 作为"上游有没有报这个字段"的存在性事实（很多中转会整个丢掉）；
	//   ② 在足够长的窗口里看它是否成簇——单条日志上的值没有任何判别力。
	//
	// 纯观测字段：不入响应体、不参与路由/计费/指纹判定。
	UpstreamSystemFingerprint string `json:"upstream_system_fingerprint,omitempty" gorm:"size:128;default:''"`
	// UpstreamServiceTier 是上游响应自报的服务档位（free/standard/premium/…）。
	//
	// 用途单一但很实在：发现"付了高级档的钱、拿到免费档的服务"。
	// Anthropic 侧对应 service_tier，OpenAI 侧同名。上游不回就不填，绝不猜。
	// 纯观测字段，不参与路由/计费。
	UpstreamServiceTier string `json:"upstream_service_tier,omitempty" gorm:"size:32;default:''"`
	// RequestServiceTier 是最终发给上游的请求体里的 service_tier（获胜尝试）。
	RequestServiceTier string `json:"request_service_tier,omitempty" gorm:"size:32;default:''"`
	// UpstreamModelMismatch 三态: nil = 无法判定(上游没声明, 或我们不知道发出去的名字),
	// false = 一致, true = 不一致。只作线索——上游回显本身可以撒谎, 一致不等于真, 不一致不等于假。
	UpstreamModelMismatch *bool `json:"upstream_model_mismatch,omitempty"`
	// UpstreamMismatchCode 细分 mismatch 类型: ''=完全不符(旧语义)/非 mismatch;
	// 'alias_variant'=同族别名疑似(剥日期后缀后同族前缀一致, 只有后缀/日期档位不同)。
	// 前端据此区分「别名疑似」与「名字完全不符」。AutoMigrate 自动加列, 旧行为空。
	UpstreamMismatchCode string `json:"upstream_mismatch_code,omitempty" gorm:"size:32;default:''"`
	// ModelFamilyVerdict 是「模型家族」三档判定, 由回显(mismatch 三态)+家族别名表推导:
	// '' = 未判定(AutoMigrate 前的旧行, 或本轮没有可判据);
	// 'trusted' = 无怀疑(上游自报与实际发出一致, 且客户端请求的家族与自报家族同族);
	// 'suspect' = 有怀疑(回显不符: 跨家族被替换 / 同族别名疑似);
	// 'unknown' = 无法判定(上游没自报, 或我们不知道发出去的名字)。
	// 与 UpstreamModelMismatch 一样只作线索(回显本身可撒谎), 不参与路由/计费。
	ModelFamilyVerdict string `json:"model_family_verdict,omitempty" gorm:"size:16;default:''"`
	// ModelVendorHint 是上游自报模型名里的供应商细分提示, 由 '/' 或 ':' 前缀剥出(对齐 price 的
	// vendor-prefixed 逻辑), 如 "vercel-deepseek/deepseek-v4" -> "vercel-deepseek"。
	// 无前缀留空——事实提取, 绝不猜造。判不出家族时也可能留空。
	ModelVendorHint string `json:"model_vendor_hint,omitempty" gorm:"size:64;default:''"`
	// 以下 5 列把「行为审计」结论钉回触发了它的那一条日志行(此前结论只在内存快照里,
	// 重启即丢, 且同渠道同模型的所有日志行共用一份快照)。全部由 AutoMigrate 自动加列,
	// 历史行为空 = 未检测, 不回填。与 modelverify/behavior 的 Verdict 语义对齐:
	// ''=未检测; none/unknown/low/medium/high。
	// ModelAuditVerdict 为空即「本行没被检测过」; 先到先得, 后到的结论不覆盖(见
	// op.RelayLogMarkAudited 的单条 UPDATE WHERE verdict 为空)。
	ModelAuditVerdict  string `json:"model_audit_verdict,omitempty" gorm:"size:16;index;default:''"`
	ModelAuditScore    int    `json:"model_audit_score,omitempty" gorm:"default:0"`
	ModelAuditFindingN int    `json:"model_audit_finding_n,omitempty" gorm:"default:0"`
	// ModelAuditTrigger 记录这次检测由谁触发: schedule(定时快检) / echo_mismatch(回显不一致跟进) / manual(管理员手动)。
	ModelAuditTrigger string `json:"model_audit_trigger,omitempty" gorm:"size:32;default:''"`
	// ModelAuditReport 是 behavior.ViewReport 的 JSON, 只有被检测过的行才有值; 列表查询与
	// request/response_content 一样被 Omit, 详情接口才返回。
	ModelAuditReport string `json:"model_audit_report,omitempty" gorm:"type:text;default:''"`
	// PassiveSummary 是落库前在已脱敏响应副本上算出的纯本地被动观察摘要
	// (见 model/log_passive.go)。nil=旧行或未观察。只存结构化特征, 不存业务正文;
	// AutoMigrate 自动加列, 不参与路由/计费/指纹, 不判模型真假。
	PassiveSummary *RelayLogPassiveSummary `json:"passive_summary,omitempty" gorm:"serializer:json"`
	// PassiveProbes 是与 PassiveSummary 同一次纯本地计算里得出的"硬事实对不上的地方"
	// (见 op/relay_probe.go)。PassiveSummary 说"这条回复长什么样", PassiveProbes 说
	// "这条日志里有没有自相矛盾"。两者都只证伪不认证: 空数组 = 没发现矛盾,
	// **不等于**"这个模型是真的"。AutoMigrate 自动加列, 不参与路由/计费, 不读正文外的任何东西。
	PassiveProbes []RelayProbeFinding `json:"passive_probes,omitempty" gorm:"serializer:json"`
	// PassiveSource 是与 PassiveSummary 同一次纯本地计算得出的"后端来源证据"
	// (见 op/log_passive_source.go): 按 Anthropic / Bedrock / Vertex 三源累计打分,
	// 含"官方必带字段缺失"的反证。零额外请求, 只用这条日志已有的信封字段。
	//
	// 只证伪不认证: 分数高 **不等于**"确认官方", 分数为 0 也 **不等于**"假的"。
	// 单条日志的字段组合不足以定源, 这是留给聚合层的原料。
	// AutoMigrate 自动加列, 不参与路由/计费/指纹。
	PassiveSource      *RelayLogPassiveSource `json:"passive_source,omitempty" gorm:"serializer:json"`
	InputTokens        int                    `json:"input_tokens"`
	OutputTokens       int                    `json:"output_tokens"`
	CacheHitTokens     int                    `json:"cache_hit_tokens"`
	CacheWriteTokens   int                    `json:"cache_write_tokens"`
	CacheWrite5mTokens int                    `json:"cache_write_5m_tokens,omitempty"` // 5 分钟 TTL 缓存写入(Anthropic ephemeral_5m_input_tokens), CacheWriteTokens 的子集
	CacheWrite1hTokens int                    `json:"cache_write_1h_tokens,omitempty"` // 1 小时 TTL 缓存写入(Anthropic ephemeral_1h_input_tokens), 计费高于 5m
	CacheInputTokens   int                    `json:"cache_input_tokens"`
	CacheHitRate       float64                `json:"cache_hit_rate" gorm:"type:real"`
	Ftut               int                    `json:"ftut"`
	UseTime            int                    `json:"use_time"`
	Cost               float64                `json:"cost"`
	RequestContent     string                 `json:"request_content"`
	// UpstreamRequestBody 是**真正发往上游**的请求体（TransformRequest +
	// param_override 之后的字节），由 SettingKeyUpstreamRequestBodyLog 开关控制，
	// 默认关闭（每条请求多存一份 body，存储成本翻倍）。
	//
	// 为什么需要它：RequestContent 是 json.Marshal(m.InternalRequest)，而
	// transformChatRequest 的 defer 收尾时会把 Thinking / ReasoningEffort 还原成
	// **客户端原始意图**——于是日志里的"请求内容"记录的是还原后的假象，不是出站
	// body。排查"我们到底给上游发了什么"时它必然误导（2026-10-27 kimi 案例：
	// 日志显示只发 reasoning_effort、没发 thinking，实测出站恰恰相反）。
	UpstreamRequestBody string `json:"upstream_request_body,omitempty"`
	// ImageHashes 是这条日志正文（真实出站请求体 / 请求内容 / 响应内容）里另存成
	// 文件的图片哈希（只在内存里随日志带到落库那一刻，写进 relay_log_images；
	// 不是 relay_logs 的列，也不出现在 API 里）。可能有重复，写引用行时去重。
	ImageHashes []string `json:"-" gorm:"-"`
	// PendingAttachments 是异步归档侧通道待随日志落库的附件归属记录（状态 pending/omitted 等）。
	// 只在内存里随日志带到落库那一刻，写进 relay_log_attachments；不是 relay_logs 的列。
	// 后台 worker 成功/失败只更新附件行，不二次 RelayLogAdd。
	PendingAttachments []RelayLogAttachment `json:"-" gorm:"-"`
	// Attachments 是管理员详情接口返回的四态附件视图（saved/pending/omitted/unavailable）；
	// 由受权日志详情读取路径填充，列表/普通用户摘要不带。
	Attachments     *RelayLogAttachmentView `json:"attachments,omitempty" gorm:"-"`
	ResponseContent string                  `json:"response_content"`
	Error           string                  `json:"error"`
	ErrorCode       string                  `json:"error_code"`
	ErrorStatus     int                     `json:"error_status"`
	ErrorStrategy   string                  `json:"error_strategy"`
	Attempts        []ChannelAttempt        `json:"attempts" gorm:"serializer:json"`
	// index: 严重程度分桶(warn = total_attempts > 1)和 retried 筛选都按它过,
	// 而它是 relay_logs 里少数高选择性的整型列。没有索引时这两个谓词要对全表
	// 逐行求值(实测 10 万行 847ms), 有了索引降到 10ms 量级。
	TotalAttempts  int    `json:"total_attempts" gorm:"index"`
	SessionKey     string `json:"session_key,omitempty" gorm:"size:96;index"`
	SessionSource  string `json:"session_source,omitempty" gorm:"size:64"`
	RouteStickyHit bool   `json:"route_sticky_hit,omitempty"`
	// OutputIncomplete mirrors "the final selected successful attempt reported an
	// incomplete output" (see RelayLogOutputIncomplete). Derived, never stored: the only
	// durable source is the attempts JSON, which the non-admin summary path drops
	// (op.RelayLogRedact), hence the derivation also runs there. No channel identity.
	OutputIncomplete      bool     `json:"output_incomplete,omitempty" gorm:"-"`
	IsStream              bool     `json:"is_stream"`
	UsageSource           string   `json:"usage_source,omitempty" gorm:"size:64"`
	UsageMissingReason    string   `json:"usage_missing_reason,omitempty" gorm:"size:128"`
	AccessPlanID          int      `json:"access_plan_id"`
	PromptOverrideMode    string   `json:"prompt_override_mode"`
	PromptOverrideSources []string `json:"prompt_override_sources" gorm:"serializer:json"`
	AccessPlanSlug        string   `json:"access_plan_slug"`
	AccessPlanName        string   `json:"access_plan_name"`
	RouteProfileID        int      `json:"route_profile_id"`
	RouteProfileName      string   `json:"route_profile_name"`
	BillingProfileID      int      `json:"billing_profile_id"`
	BillingProfileName    string   `json:"billing_profile_name"`
	BillingModel          string   `json:"billing_model"`
	BaseInputPrice        float64  `json:"base_input_price" gorm:"type:real"`
	BaseOutputPrice       float64  `json:"base_output_price" gorm:"type:real"`
	BaseCacheReadPrice    float64  `json:"base_cache_read_price" gorm:"type:real"`
	BaseCacheWritePrice   float64  `json:"base_cache_write_price" gorm:"type:real"`
	DefaultMultiplier     float64  `json:"default_multiplier" gorm:"type:real"`
	ModelMultiplier       float64  `json:"model_multiplier" gorm:"type:real"`
	FinalMultiplier       float64  `json:"final_multiplier" gorm:"type:real"`
	FinalInputCost        float64  `json:"final_input_cost" gorm:"type:real"`
	FinalOutputCost       float64  `json:"final_output_cost" gorm:"type:real"`
	FinalCacheReadCost    float64  `json:"final_cache_read_cost" gorm:"type:real"`
	FinalCacheWriteCost   float64  `json:"final_cache_write_cost" gorm:"type:real"`
	// DebugInfo 只在「日志模式 = 调试」时才有值（见 log_debug.go）：完整请求/响应头
	// （凭据隐藏）、分段耗时、重试换家链、选路原因、上游错误原文。总量有上限，
	// 3 天后只清这一列。与正文同级：列表/实时流 Omit，非管理员读取时清空。
	// AutoMigrate 自动加列，旧行为 NULL。
	DebugInfo *RelayLogDebugInfo `json:"debug_info,omitempty" gorm:"serializer:json"`

	// UpstreamEnvelope 是收上游回复之后顺手抄下的标识位（响应头家族 / 响应 id /
	// 首个 tool call id / thinking 签名形态 / 流内换模型），见 upstream_envelope.go。
	// 它只是 PassiveSource 的输入：这条日志至少命中一条来源线索时才被读进去。
	// 不落库、不出 API（gorm:"-" / json:"-"）——里面是上游原文前缀，长期留存没价值。
	UpstreamEnvelope RelayLogUpstreamEnvelope `json:"-" gorm:"-"`
}

type RelayLogUserSummary struct {
	ID              int64   `json:"id"`
	UserID          int     `json:"user_id"`
	APIKeyID        int     `json:"api_key_id"`
	Time            int64   `json:"time"`
	RequestEndpoint string  `json:"request_endpoint"`
	RequestPath     string  `json:"request_path"`
	RequestSource   *string `json:"request_source,omitempty"`
	// 调用端自己的 UA 快照: 属于用户自己的请求信息, 随摘要下发(不含任何上游身份)。
	RequestUserAgent  string `json:"request_user_agent,omitempty"`
	RequestModelName  string `json:"request_model_name"`
	RequestAPIKeyName string `json:"request_api_key_name"`
	// Channel identity is deliberately omitted from the user-facing summary so a
	// normal user cannot see which upstream channel served them (only the model).
	ActualModelName  string  `json:"actual_model_name"`
	InputTokens      int     `json:"input_tokens"`
	OutputTokens     int     `json:"output_tokens"`
	CacheHitTokens   int     `json:"cache_hit_tokens"`
	CacheWriteTokens int     `json:"cache_write_tokens"`
	CacheInputTokens int     `json:"cache_input_tokens"`
	CacheHitRate     float64 `json:"cache_hit_rate"`
	Ftut             int     `json:"ftut"`
	UseTime          int     `json:"use_time"`
	Cost             float64 `json:"cost"`
	// ErrorCode/ErrorStatus 对普通用户是**统一公开值**（上游类失败 → 503 /
	// service_unavailable，客户端自身错误照实），真实值只留在管理员可见的 RelayLog。
	// 换算见 op.RelayLogUserSummary / RelayLogRedact 与 model.RelayLogPublicError。
	ErrorCode   string `json:"error_code"`
	ErrorStatus int    `json:"error_status"`
	// TotalAttempts 对普通用户不下发（omitempty + 置 0）：重试/换家轮次属于调度诊断，
	// 管理员日志同样保留真实值。
	TotalAttempts      int     `json:"total_attempts,omitempty"`
	SessionKey         string  `json:"session_key,omitempty"`
	SessionSource      string  `json:"session_source,omitempty"`
	RouteStickyHit     bool    `json:"route_sticky_hit,omitempty"`
	OutputIncomplete   bool    `json:"output_incomplete,omitempty"`
	IsStream           bool    `json:"is_stream,omitempty"`
	UsageSource        string  `json:"usage_source,omitempty"`
	UsageMissingReason string  `json:"usage_missing_reason,omitempty"`
	AccessPlanSlug     string  `json:"access_plan_slug"`
	AccessPlanName     string  `json:"access_plan_name"`
	BillingModel       string  `json:"billing_model"`
	BaseInputPrice     float64 `json:"base_input_price,omitempty"`
	BaseOutputPrice    float64 `json:"base_output_price,omitempty"`
}

// MarshalJSON lets the authorized full-row detail path (including cache-hit rows that
// never went through AfterFind) expose the four-state attachment view without the
// model package importing op/db. List/SSE rows omit content columns and skip this query.
func (l RelayLog) MarshalJSON() ([]byte, error) {
	type relayLogJSON RelayLog
	if l.Attachments == nil && l.ID > 0 && RelayLogDetailAttachmentsLoader != nil &&
		(l.RequestContent != "" || l.ResponseContent != "" || l.UpstreamRequestBody != "") {
		if view, err := RelayLogDetailAttachmentsLoader(context.Background(), l.ID); err == nil &&
			len(view.Saved)+len(view.Pending)+len(view.Omitted)+len(view.Unavailable) > 0 {
			v := view
			l.Attachments = &v
		}
	}
	return json.Marshal(relayLogJSON(l))
}

// AfterFind derives OutputIncomplete on every row coming back from the DB: the field is
// gorm:"-" (no column), so the attempts JSON is its only durable source and a hydrated
// row would otherwise always report false.
func (l *RelayLog) AfterFind(tx *gorm.DB) error {
	if l == nil {
		return nil
	}
	l.OutputIncomplete = RelayLogOutputIncomplete(l.Attempts)
	l.loadDetailAttachments(tx)
	return nil
}

type RelayLogStorage struct {
	StoredBytes int64   `json:"stored_bytes"`
	MaxBytes    int64   `json:"max_bytes"`
	MaxGB       float64 `json:"max_gb"`
}

type RelayLogScope struct {
	UserID        int
	APIKeyID      int
	Endpoint      string
	Provider      string
	Model         string
	RequestSource string
	// Severity narrows to a single severity bucket: "success" | "warn" | "error".
	// Empty means all. Kept in lockstep with the SQL / Go / web severity rules.
	Severity string
	// RetriedOnly narrows to requests that took more than one channel attempt
	// (a retry / failover happened), regardless of final outcome — spans both the
	// "warn" bucket (recovered) and multi-attempt errors. Orthogonal to Severity.
	RetriedOnly bool
	// HideModelTest, when true, excludes channel-test probe rows (request_endpoint
	// "model_test*") from the list. A repeat/stress test — or an upstream capacity
	// bad-window — can emit many test-probe failures; this filter keeps them from
	// drowning out real traffic in the log view. Orthogonal to every other field.
	HideModelTest bool
	// UpstreamModelMismatch, when non-nil, narrows to rows whose upstream-declared
	// model name did (true) or did not (false) match the model we sent upstream.
	// nil means "no filter". Rows where the upstream declared nothing stay out of
	// both buckets — that is the third state, not a match and not a mismatch.
	// Orthogonal to every other field.
	UpstreamModelMismatch *bool
	// Search filters by user_name, request_api_key_name, request_model_name,
	// actual_model_name, channel_name, request_endpoint, request_path,
	// session_key, error, and error_code case-insensitively, or numeric log/channel id.
	Search string
	Redact bool
	// UserProjection is set only from the authenticated caller, independently of
	// content redaction. It also participates in serialized scope cache keys.
	UserProjection bool
	// IncludeContent 让 RelayLogList 保留 request_content / response_content 并
	// 在 DB 查询时真的把这两列取出来。
	//
	// 默认 false 是**有意的**：列表页一次翻 20~5000 行，正文动辄几十 KB，
	// 全取出来会把内存和带宽吃光，而列表页根本不显示正文。只有"导出完整内容"
	// （handlers/log.go 的 include_content=1，仅管理员）才置 true。
	//
	// 之前没有这个开关，RelayLogList 无条件调 RelayLogOmitContent 清空正文，
	// 于是 include_content=1 导出的 NDJSON 里 request_content/response_content
	// 恒为 ""——界面承诺"完整正文"，排障人拿到空正文，会把真实事故
	// 误判成"客户端发的是空请求"。
	IncludeContent bool
}

// RelayLogSeverityCounts is the global severity breakdown for the current filter,
// used to render the log page's 全部 / 成功 / Warn / Error badges with real totals
// (not just the current page). Total == Success + Warn + Error.
type RelayLogSeverityCounts struct {
	Total   int64 `json:"total"`
	Success int64 `json:"success"`
	Warn    int64 `json:"warn"`
	Error   int64 `json:"error"`
}

// RelayLogImage 记录「哪条日志引用了哪张另存的图片」（请求内容 / 响应内容 / 真实出站请求体里的内联图片，
// 文件在 data/log_images/，见 internal/logimage）。
//
// 一张图按内容哈希去重，可能被很多条日志共用，所以不能「删一行删一张」：
// 日志被保留期 / 容量 / 手动清空删掉时，先删这里对应的行；清理任务再把
// 一条引用都没有的文件删掉。
type RelayLogImage struct {
	ID    int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	LogID int64  `json:"log_id" gorm:"not null;index:idx_relay_log_images_log_id"`
	Hash  string `json:"hash" gorm:"size:64;not null;index:idx_relay_log_images_hash"`
	Time  int64  `json:"time" gorm:"not null;default:0"`
}
