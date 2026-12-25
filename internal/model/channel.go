package model

import "strings"

// KeySelectStrategy controls the order in which a channel's available keys are tried.
type KeySelectStrategy int

const (
	// KeySelectStrategyCostBalanced is the zero value (and historical default): among
	// the available (enabled, not-cooling-down) keys, the one with the lowest
	// accumulated TotalCost is tried first. Every channel that predates this field
	// deserialises to 0 and behaves exactly as before.
	KeySelectStrategyCostBalanced KeySelectStrategy = 0
	// KeySelectStrategySticky ("同 key 优先") keeps hammering the SAME key — the
	// lowest-ID enabled key — for as long as it is healthy, ignoring cost. The
	// primary key only yields while it is cooling down / quarantined, and reclaims
	// priority the moment it recovers. This maximises per-key prompt-cache affinity
	// for upstreams (NVIDIA, Anthropic, …) that cache per key/account, where rotating
	// keys would throw the cache away on every turn.
	KeySelectStrategySticky KeySelectStrategy = 1
)

// CapabilityEmbeddings 表示该渠道可承接 /v1/embeddings 流量。
const CapabilityEmbeddings = "embeddings"

type Channel struct {
	ID int `json:"id" gorm:"primaryKey"`
	// ConfigRevision is the optimistic-concurrency revision of channel configuration.
	// New channels start at 1; legacy rows created before migration 050 are 0.
	ConfigRevision int `json:"config_revision" gorm:"not null;default:0"`
	// CredentialGeneration increments only when credential material actually changes.
	// Sessions/sticky/vertex caches bind to the selected credential generation to
	// prevent ABA replay after a key rotation. New channels start at 1; legacy 0.
	CredentialGeneration int               `json:"credential_generation" gorm:"not null;default:0"`
	Name                 string            `json:"name" gorm:"unique;not null"`
	Type                 ChannelType       `json:"type"`
	Enabled              bool              `json:"enabled" gorm:"default:true"`
	Priority             int               `json:"priority" gorm:"default:0"`
	MaxConcurrent        int               `json:"max_concurrent" gorm:"default:0"`      // 单渠道并发上限(在途+预约请求数), 0=不限. 达到上限后该渠道在选路中降档(让请求铺到其它渠道), 但不硬拉黑(无更优时仍可用)
	RPMLimit             int               `json:"rpm_limit" gorm:"default:0"`           // 每分钟发往上游的尝试数上限(含失败、救援、竞速、探测, 滑动60秒, 发送前原子预占), 0=不限.  feat/rpm-tpm 起是硬闸门: 占不到名额就跳下一渠道, 全满排队后 429
	TPMLimit             int               `json:"tpm_limit" gorm:"default:0"`           // 每分钟发往上游的 token 上限(滑动60秒, 估算输入+观测输出混合口径, 第一档), 0=不限. 与 RPM 同一闸门/同一拦截语义
	QueueSize            int               `json:"queue_size" gorm:"default:0"`          // 硬限流闸门占不到位时最多让几个请求排队(按渠道整体算, 跨key/模型), 0=不排队. 照 axonhub ChannelRateLimit.QueueSize 搬过来
	QueueTimeoutMs       int               `json:"queue_timeout_ms" gorm:"default:0"`    // 排队最多等多少毫秒, 0=默认3000. 只在 QueueSize>0 时生效, 而 QueueSize>0 要求 MaxConcurrent>0
	KeySelectStrategy    KeySelectStrategy `json:"key_select_strategy" gorm:"default:0"` // key 选取策略: 0=成本均衡(默认,按TotalCost升序) 1=同key优先(粘住最小ID的健康key,只在它冷却时让位、恢复即切回,最大化按key的prompt缓存命中)
	// DisableCircuitBreaker turns this channel into a "no circuit breaker" pass-through:
	// it forwards EVERY request to the upstream like a direct client — never
	// short-circuited by the per-(channel,key,model) breaker, never benched by key
	// cooldown/quarantine, and failures accumulate no breaker/soft-cool state. It hands
	// the "retry to squeeze into upstream capacity" control back to the client (the exact
	// reason a direct connection can claw into a busy the relay while octopus could not).
	// The zero value (false) — every pre-existing channel — keeps the full breaker
	// behaviour byte-for-byte, so this is opt-in and changes nothing by default.
	DisableCircuitBreaker bool              `json:"disable_circuit_breaker" gorm:"default:false"`
	CircuitMode           string            `json:"circuit_mode" gorm:"size:16;not null;default:''"`
	MaxRestSeconds        int               `json:"max_rest_seconds" gorm:"default:0"`
	RaceMode              bool              `json:"race_mode" gorm:"default:false"`
	RaceKeyConcurrency    int               `json:"race_key_concurrency" gorm:"default:2"`
	RaceDelayMs           int               `json:"race_delay_ms" gorm:"default:0"`
	BaseUrls              []BaseUrl         `json:"base_urls" gorm:"serializer:json"`
	Keys                  []ChannelKey      `json:"keys" gorm:"foreignKey:ChannelID"`
	Model                 string            `json:"model"`
	CustomModel           string            `json:"custom_model"`
	DiscoveredModels      []string          `json:"discovered_models" gorm:"serializer:json"`
	SelectedModels        []string          `json:"selected_models" gorm:"serializer:json"`
	ModelMapping          map[string]string `json:"model_mapping" gorm:"serializer:json"`
	ModelMappingAliasOnly []string          `json:"model_mapping_alias_only" gorm:"serializer:json"`
	AnthropicContext1M    bool              `json:"anthropic_context_1m" gorm:"column:anthropic_context_1m;default:false"`
	// ProbeEnabled 是这个渠道的**自动**熔断探测开关，出厂 false（= 关）。
	//
	// 关着时调度方不会替这个渠道排期任何自动探测；运营商手动/审计探测不受它约束
	// （那些人已经在看现场，不再需要一道“它是不是自己开了”的闸门）。默认关的理由
	// 与 model_audit_enabled 一致：每次探测都是真实出站、真实计费，一次升级不该让
	// 全站渠道自己开始花钱。存量渠道由迁移 027 显式写成 false，行为与改动前一致。
	//
	// 单独一行、不带对齐缩进：它是相邻两组之间的一个新组，往上面那组里插一行会让
	// gofmt 重排十几行空白，把一次两行的改动变成一大片纯空白 diff。
	ProbeEnabled bool `json:"probe_enabled" gorm:"not null;default:false"`

	// ProbeDailyCap 是这个渠道每天最多自动+手动探测几次的上限，0 = 沿用全局 circuit_probe_channel_daily_cap。
	//
	// 与全局口径不同（全局 <=0 视为"不限"），渠道级的 0 表达的是「沿用全局」，不是「不限」：
	// 不想受限的运维会直接用全局开关/额度表达，渠道级覆写只服务"要单渠道更紧"的场景。
	ProbeDailyCap int `json:"probe_daily_cap" gorm:"default:0"`
	// ProbeMaxFailures 是这个渠道「连续多少次探测未恢复就不再自动探」的上限，0 = 沿用全局
	// circuit_probe_max_consecutive_failures。全局一次都没探不算失败停（那是"没探"），这里的同全局语义。
	ProbeMaxFailures int `json:"probe_max_failures" gorm:"default:0"`
	// ProbeModel 是探测实际打上游的模型名，空 = 跟熔断条目里的模型一样。
	//
	// 换便宜模型只能证明 Key 通，不代表坏的模型好了——探测成功仍按既有语义对确切条目做
	// ResetScoped。存的是上游模型名（不许重映射），探测时原样使用。
	ProbeModel string `json:"probe_model" gorm:"default:''"`

	// RedactEnabled (opt-in, default false) enables credential redaction for this
	// channel: outbound request bodies are scanned and secrets are replaced with
	// reversible {{Redact:...}} placeholders BEFORE octopus sends the request with
	// its own TLS/header fingerprint stack (the fingerprint bytes are never touched
	// — only body text content changes, which is the point of redaction). Response
	// text (JSON and SSE, including tool-argument deltas) restores placeholders
	// back to the original values before the client sees them. Detection and
	// restoration logic is vendored from CosyRedactGateway (Apache-2.0).
	RedactEnabled bool `json:"redact_enabled" gorm:"default:false"`
	// RedactFlags selects which detectors run for this channel, as CosyRedactGateway
	// flag letters: H high-entropy credentials, P phone, S sk- keys, I ID card,
	// B bank card, E email, G gitleaks. Empty = all detectors (HPSIBEG).
	RedactFlags  string         `json:"redact_flags" gorm:"default:''"`
	Proxy        bool           `json:"proxy" gorm:"default:false"`
	AutoSync     bool           `json:"auto_sync" gorm:"default:false"` // Legacy database/backup field; never enables upstream discovery.
	CustomHeader []CustomHeader `json:"custom_header" gorm:"serializer:json"`
	Cloak        ChannelCloak   `json:"cloak" gorm:"serializer:json"`
	// ThinkingToContent (opt-in, default false), new-api style: on /v1/chat/completions
	// responses, reasoning is always folded into content as <think>…</think> (stream
	// and non-stream alike) and reasoning_content is dropped; tool-call turns are not
	// folded. Only the copy sent to the client changes — never the upstream request,
	// never the stored response used for billing/logs. See internal/model/channel_toggles.md.
	ThinkingToContent bool `json:"thinking_to_content" gorm:"default:false"`
	// Capabilities 声明本渠道能承接哪些非聊天流量（当前只有 "embeddings"）。
	// 空 = 只接聊天；所有存量渠道初始为空，行为与改动前完全一致。
	// 用 JSON 切片存，将来加 images/videos/rerank 只需加字符串，不必再改表。
	Capabilities         []string           `json:"capabilities" gorm:"serializer:json"`
	ParamOverride        *string            `json:"param_override"`
	SystemPromptOverride string             `json:"system_prompt_override"`
	PromptOverrideMode   PromptOverrideMode `json:"prompt_override_mode" gorm:"default:append_system"`
	// PromptOverrideEnabled is the 启用 switch of this channel's system prompt layer.
	PromptOverrideEnabled bool           `json:"prompt_override_enabled" gorm:"not null;default:false"`
	PromptAudience        PromptAudience `json:"prompt_audience" gorm:"not null;default:'all'"`
	ChannelProxy          *string        `json:"channel_proxy"`
	OpenAIChatPath        string         `json:"openai_chat_path"`
	OpenAIModelsPath      string         `json:"openai_models_path"`
	// OpenAIEmbeddingsPath 是嵌入端点的逃生口（与 OpenAIChatPath 同款）：火山这类
	// 上游的嵌入路径是 /api/v3/embeddings，用 JoinOpenAIPath 拼会变成
	// /api/v3/v1/embeddings。空 = 走标准 /v1/embeddings 拼接，存量渠道行为不变。
	OpenAIEmbeddingsPath string `json:"openai_embeddings_path"`
	// OpenAIImagesPath 图片端点的上游路径覆盖。空 = 沿用 /v1/images/<endpoint>。
	//
	// 用途：上游不是标准 OpenAI 路径时的逃生口（例如某些中转把图片挂在
	// /v1/images 之外的路径上）。存的是**完整路径**，不是前缀片段。
	OpenAIImagesPath string `json:"openai_images_path"`
	// OpenAIVideosPath 视频端点的上游路径覆盖。空 = 沿用 /v1/videos[/<kind>]。
	//
	// 只管**前缀段**：/generations、/edits、/extensions 子路径与 /{id}[/content]
	// 仍然拼在它后面，否则填了逃生口之后 edits 任务会打到 generations 上去。
	OpenAIVideosPath string `json:"openai_videos_path"`
	// OpenAITasksPath 视频/图片任务查询的路径覆盖。空 = 与创建路径同前缀。
	//
	// 单独一个字段的理由：有些上游创建在 /v1/videos，查询却在 /v1/tasks/{id}，
	// 两者不同源。硬绑成「同前缀」就接不上这类。
	OpenAITasksPath string `json:"openai_tasks_path"`
	// BatchImage 是离线批量生图（/v1/images/batches*）的渠道级配置。
	// 空 = 这个渠道不承接批处理流量（存量渠道全是空，行为与改动前完全一致）。
	//
	// 为什么用 JSON 列而不是散列几个顶层字段：批处理的上游只有 Google 两家，
	// 两家的必填项不一样（Gemini 只要 key；Vertex 要 project/location/桶），
	// 而且这属于**一种新流量的接入参数**，不是渠道的通用属性。散成顶层字段会让
	// channels 表为两个上游长出五六个永远为空的列，将来再加一个上游又是一片。
	BatchImage           *ChannelBatchImage     `json:"batch_image,omitempty" gorm:"serializer:json"`
	Stats                *StatsChannel          `json:"stats,omitempty" gorm:"foreignKey:ChannelID"`
	MatchRegex           *string                `json:"match_regex"`
	CircuitTripped       bool                   `json:"circuit_tripped" gorm:"-"`
	CircuitRemainingSecs int                    `json:"circuit_remaining_seconds" gorm:"-"`
	CircuitOpenKeys      int                    `json:"circuit_open_keys" gorm:"-"`
	Protection           *ChannelProtectionView `json:"protection,omitempty" gorm:"-"`

	// AccessPlanIDs 是这个渠道当前被哪些方案当作**显式成员**（access_plan_channels 里
	// channel_id = 本渠道的那些行），升序、去重、永不为 null。
	//
	// 🔴 库里没有这一列（gorm:"-"）：成员关系只存在 (plan_id, channel_id) 关系表里，
	// 本字段是服务端读取时补上的快照——读由 op.ChannelList / op.ChannelGet 填充，
	// 写由 op.ChannelCreate / op.ChannelUpdateAccessPlans 回填。没有成员时是空数组，
	// 不是 null，前端不必再判空就能直接遍历。
	//
	// 为什么不做成 gorm 关联 + Preload：渠道↔方案是多对多，但真正的路由目标行挂在方案的
	// 路由档案下（见 op/access_plan_member.go），成员只是「这个档认这个渠道」的授权位。
	// 写成关联会让 ChannelGet 这类中继读取多一层无谓的预加载。
	AccessPlanIDs []int `json:"access_plan_ids" gorm:"-"`
	// SyncPending/SyncMessage report a committed channel write whose derived
	// access-plan sync could not complete yet ("已保存待同步"). They are not columns.
	SyncPending bool   `json:"sync_pending,omitempty" gorm:"-"`
	SyncMessage string `json:"sync_message,omitempty" gorm:"-"`
}

type ChannelCircuitStatus struct {
	Tripped          bool `json:"circuit_tripped"`
	RemainingSeconds int  `json:"circuit_remaining_seconds"`
	OpenKeys         int  `json:"circuit_open_keys"`
}

type BaseUrl struct {
	URL   string `json:"url"`
	Delay int    `json:"delay"`
}

type CustomHeader struct {
	HeaderKey   string `json:"header_key"`
	HeaderValue string `json:"header_value"`
}

type ChannelCloak struct {
	Mode string `json:"mode,omitempty"`
	// Shape overrides the outbound identity family for Chat channels only.
	// "" (zero value) = generic chat identity (byte-identical to today's behaviour).
	// "claude" = dress the chat outbound in the Claude CLI header set + claude TLS face.
	// "codex" = dress the chat outbound in the codex CLI header set + codex TLS face.
	// Ignored on Anthropic/Responses channels (their shape IS their protocol).
	// Any other value fails safe to generic.
	Shape string `json:"shape,omitempty"`
	// ProfileID selects which fingerprint profile this channel cloaks as. 0 (the
	// zero value every existing channel deserialises to) means "use the global
	// default single fingerprint" — i.e. the per-instance seed + global header
	// settings, byte-for-byte identical to the behaviour before profiles existed.
	// A value > 0 points at a FingerprintProfile row so two channels (e.g. two
	// upstream keys behind different egress IPs) can present distinct devices.
	ProfileID int    `json:"profile_id,omitempty"`
	FastMode  string `json:"fast_mode,omitempty"`
}

// NormalizedFastMode returns the channel override, or "" to inherit the global setting.
func (c ChannelCloak) NormalizedFastMode() string {
	switch v := strings.ToLower(strings.TrimSpace(c.FastMode)); v {
	case "on", "off":
		return v
	default:
		return ""
	}
}

type ChannelKey struct {
	ID        int `json:"id" gorm:"primaryKey"`
	ChannelID int `json:"channel_id"`
	// CredentialGeneration is the credential generation of this key material. It is
	// stamped when the key is created or its channel_key material is replaced.
	CredentialGeneration int     `json:"-" gorm:"not null;default:0"`
	Enabled              bool    `json:"enabled" gorm:"default:true"`
	ChannelKey           string  `json:"channel_key"`
	StatusCode           int     `json:"status_code"`
	LastUseTimeStamp     int64   `json:"last_use_time_stamp"`
	TotalCost            float64 `json:"total_cost"`
	Remark               string  `json:"remark"`
	// DisabledReason/DisabledAt record WHY a key was last quarantined (e.g. an auth
	// error) and when, for operator visibility. They are set when the key's last
	// upstream status indicates a dead key and cleared on the next healthy (2xx)
	// response (self-heal). Persisted alongside StatusCode so the reason survives a
	// restart instead of silently retrying a known-bad key.
	DisabledReason string `json:"disabled_reason,omitempty"`
	// DisabledAt is the FIRST time the current quarantine/disable reason was seen.
	// LastAuthErrorAt is the most recent auth-error hit; keeping them separate stops
	// repeated 401 retries from rewriting the first-seen evidence timestamp.
	DisabledAt      int64 `json:"disabled_at,omitempty"`
	LastAuthErrorAt int64 `json:"last_auth_error_at,omitempty"`
}

// ChannelUpdateRequest 渠道更新请求 - 仅包含变更的数据
type ChannelUpdateRequest struct {
	ID int `json:"id" binding:"required"`
	// ExpectedRevision is the config_revision the caller observed. Required by the
	// admin HTTP endpoint (missing -> 428); stale -> 409 channel_revision_conflict.
	ExpectedRevision      *int                `json:"expected_revision,omitempty"`
	Name                  *string             `json:"name,omitempty"`
	Type                  *ChannelType        `json:"type,omitempty"`
	Enabled               *bool               `json:"enabled,omitempty"`
	Priority              *int                `json:"priority,omitempty"`
	MaxConcurrent         *int                `json:"max_concurrent,omitempty"`
	RPMLimit              *int                `json:"rpm_limit,omitempty"`
	TPMLimit              *int                `json:"tpm_limit,omitempty"`
	QueueSize             *int                `json:"queue_size,omitempty"`
	QueueTimeoutMs        *int                `json:"queue_timeout_ms,omitempty"`
	KeySelectStrategy     *KeySelectStrategy  `json:"key_select_strategy,omitempty"`
	DisableCircuitBreaker *bool               `json:"disable_circuit_breaker,omitempty"`
	CircuitMode           *string             `json:"circuit_mode,omitempty"`
	MaxRestSeconds        *int                `json:"max_rest_seconds,omitempty"`
	RaceMode              *bool               `json:"race_mode,omitempty"`
	RaceKeyConcurrency    *int                `json:"race_key_concurrency,omitempty"`
	RaceDelayMs           *int                `json:"race_delay_ms,omitempty"`
	BaseUrls              *[]BaseUrl          `json:"base_urls,omitempty"`
	Model                 *string             `json:"model,omitempty"`
	CustomModel           *string             `json:"custom_model,omitempty"`
	DiscoveredModels      *[]string           `json:"discovered_models,omitempty"`
	SelectedModels        *[]string           `json:"selected_models,omitempty"`
	AnthropicContext1M    *bool               `json:"anthropic_context_1m,omitempty"`
	RedactEnabled         *bool               `json:"redact_enabled,omitempty"`
	RedactFlags           *string             `json:"redact_flags,omitempty"`
	ThinkingToContent     *bool               `json:"thinking_to_content,omitempty"`
	Capabilities          *[]string           `json:"capabilities,omitempty"`
	Proxy                 *bool               `json:"proxy,omitempty"`
	CustomHeader          *[]CustomHeader     `json:"custom_header,omitempty"`
	Cloak                 *ChannelCloak       `json:"cloak,omitempty"`
	ChannelProxy          *string             `json:"channel_proxy,omitempty"`
	ParamOverride         *string             `json:"param_override,omitempty"`
	SystemPromptOverride  *string             `json:"system_prompt_override,omitempty"`
	PromptOverrideMode    *PromptOverrideMode `json:"prompt_override_mode,omitempty"`
	PromptOverrideEnabled *bool               `json:"prompt_override_enabled,omitempty"`
	PromptAudience        *PromptAudience     `json:"prompt_audience,omitempty"`
	MatchRegex            *string             `json:"match_regex,omitempty"`
	ModelMapping          *map[string]string  `json:"model_mapping,omitempty"`
	ModelMappingAliasOnly *[]string           `json:"model_mapping_alias_only,omitempty"`
	OpenAIChatPath        *string             `json:"openai_chat_path,omitempty"`
	OpenAIModelsPath      *string             `json:"openai_models_path,omitempty"`
	OpenAIEmbeddingsPath  *string             `json:"openai_embeddings_path,omitempty"`
	OpenAIImagesPath      *string             `json:"openai_images_path,omitempty"`
	OpenAIVideosPath      *string             `json:"openai_videos_path,omitempty"`
	OpenAITasksPath       *string             `json:"openai_tasks_path,omitempty"`
	// ProbeEnabled 用指针：显式 false 必须能真的把开关关掉，而整体省略（nil）表示
	// 本次没提这个字段，库里的值不动。
	ProbeEnabled *bool `json:"probe_enabled,omitempty"`
	// 探测口径的渠道级覆写：0 = 沿用全局（见 Channel 上同名字段）；指针省略 = 本次不改。
	ProbeDailyCap    *int    `json:"probe_daily_cap,omitempty"`
	ProbeMaxFailures *int    `json:"probe_max_failures,omitempty"`
	ProbeModel       *string `json:"probe_model,omitempty"`
	// BatchImage 部分更新批处理接入参数。nil = 不动这一列（与其余指针字段同语义）。
	// 传一个空对象 `{}` 则是**清空**（= 这个渠道不再承接批处理流量）。
	BatchImage *ChannelBatchImage `json:"batch_image,omitempty"`
	// AccessPlanIDs 是这个渠道的方案成员关系（哪些方案把它当成员）。
	//
	// nil = 本次请求根本没提这个字段，库里的绑定一行不动（老前端与 CSV 导入都走这条）；
	// 非 nil（含空数组 []）= 整体替换成这个集合，并在同一次调用里同步这些方案下
	// 该渠道的路由目标。成员 ID 必须都真实存在，否则整次更新在写库前就回错。
	AccessPlanIDs *[]int `json:"access_plan_ids,omitempty"`

	KeysToAdd    []ChannelKeyAddRequest    `json:"keys_to_add,omitempty"`
	KeysToUpdate []ChannelKeyUpdateRequest `json:"keys_to_update,omitempty"`
	KeysToDelete []int                     `json:"keys_to_delete,omitempty"`
}

type ChannelKeyAddRequest struct {
	Enabled    bool   `json:"enabled"`
	ChannelKey string `json:"channel_key" binding:"required"`
	Remark     string `json:"remark"`
}

type ChannelKeyUpdateRequest struct {
	ID         int     `json:"id" binding:"required"`
	Enabled    *bool   `json:"enabled,omitempty"`
	ChannelKey *string `json:"channel_key,omitempty"`
	Remark     *string `json:"remark,omitempty"`
}
