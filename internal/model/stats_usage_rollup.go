package model

// StatsKeepPeriodMaxDays 是 stats_keep_period 的上限（约 100 年）。
const StatsKeepPeriodMaxDays = 36500

// StatsUsageRollupTextMax 是汇总表里模型名 / 名字列的最大字符数（MySQL utf8mb4 唯一索引键长安全）。
const StatsUsageRollupTextMax = 191

// StatsUsageRollup 是请求日志被删除前折叠进来的轻量用量。
//
// 折叠发生在删除流程的同一个事务里、删 relay_logs 之前，按
// （UTC 整点, 用户, Key, 渠道, 方案, 模型）累加：每条请求只可能在 relay_logs 或
// 这张表之一，统计读侧把两边合并，所以删日志既不会丢用量，也不会重复计。
//
// 它有自己的保留天数 stats_keep_period（0 = 永久，默认），与请求日志的
// relay_log_keep_period / 容量上限互不影响。
type StatsUsageRollup struct {
	ID int64 `json:"id" gorm:"primaryKey;autoIncrement"`
	// BucketHour 是 UTC 整点 unix 秒（time - time%3600）。
	BucketHour int64  `json:"bucket_hour" gorm:"not null;uniqueIndex:idx_stats_usage_rollups_key,priority:1;index:idx_stats_usage_rollups_user_hour,priority:2"`
	UserID     int    `json:"user_id" gorm:"not null;uniqueIndex:idx_stats_usage_rollups_key,priority:2;index:idx_stats_usage_rollups_user_hour,priority:1"`
	APIKeyID   int    `json:"api_key_id" gorm:"not null;uniqueIndex:idx_stats_usage_rollups_key,priority:3"`
	ChannelID  int    `json:"channel_id" gorm:"not null;uniqueIndex:idx_stats_usage_rollups_key,priority:4"`
	PlanID     int    `json:"plan_id" gorm:"not null;uniqueIndex:idx_stats_usage_rollups_key,priority:5"`
	ModelName  string `json:"model_name" gorm:"type:varchar(191);not null;uniqueIndex:idx_stats_usage_rollups_key,priority:6"`
	// 名字只作兜底显示（实体被删时），不进唯一键；后折进来的非空名字覆盖旧的。
	UserName    string `json:"user_name" gorm:"type:varchar(191);not null"`
	APIKeyName  string `json:"api_key_name" gorm:"type:varchar(191);not null"`
	ChannelName string `json:"channel_name" gorm:"type:varchar(191);not null"`
	PlanName    string `json:"plan_name" gorm:"type:varchar(191);not null"`

	// PublicRequests counts contributions with a known client-facing name.
	// A mixed/legacy bucket cannot prove that its saved fallback name is public.
	PublicRequests int64 `json:"-" gorm:"not null;default:0"`

	Requests        int64 `json:"requests" gorm:"not null"`
	Failed          int64 `json:"failed" gorm:"not null"`
	InputToken      int64 `json:"input_token" gorm:"not null"`
	OutputToken     int64 `json:"output_token" gorm:"not null"`
	CacheHitToken   int64 `json:"cache_hit_token" gorm:"not null"`
	CacheWriteToken int64 `json:"cache_write_token" gorm:"not null"`
	CacheInputToken int64 `json:"cache_input_token" gorm:"not null"`

	// TotalCost = 仪表盘口径（cost≠0 用 cost，否则 final_* 四项之和）；ChargedCost = 用量报表口径（记录的 cost，含 0）。
	TotalCost   float64 `json:"total_cost" gorm:"not null"`
	ChargedCost float64 `json:"charged_cost" gorm:"not null"`
	WaitTime    int64   `json:"wait_time" gorm:"not null"`
}

func (StatsUsageRollup) TableName() string { return "stats_usage_rollups" }
