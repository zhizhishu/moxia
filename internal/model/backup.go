package model

import "time"

// DBDump is a full-database JSON export format for Moxia.
// Import uses incremental semantics (insert new rows, and upsert on certain key-based tables).
type DBDump struct {
	Version      int       `json:"version"`
	ExportedAt   time.Time `json:"exported_at"`
	IncludeLogs  bool      `json:"include_logs"`
	IncludeStats bool      `json:"include_stats"`

	Users       []User       `json:"users,omitempty"`
	Channels    []Channel    `json:"channels,omitempty"`
	ChannelKeys []ChannelKey `json:"channel_keys,omitempty"`
	LLMInfos    []LLMInfo    `json:"llm_infos,omitempty"`
	APIKeys     []APIKey     `json:"api_keys,omitempty"`
	RedeemCodes []RedeemCode `json:"redeem_codes,omitempty"`
	Settings    []Setting    `json:"settings,omitempty"`

	// 方案 / 路由 / 计费 / 绑定（dbDumpVersion 3 起）。只加数组、不改旧字段，所以 v1、v2
	// 备份照常导入：导入端按「版本 < 3 或这九个键一个都没有 = 这几张表一行都不动」处理，
	// 存量方案与 vip/svip/ssvip 默认种子一律保留。
	AccessRouteProfiles     []AccessRouteProfile     `json:"access_route_profiles,omitempty"`
	AccessRouteRules        []AccessRouteRule        `json:"access_route_rules,omitempty"`
	AccessRouteTargets      []AccessRouteTarget      `json:"access_route_targets,omitempty"`
	AccessBillingProfiles   []AccessBillingProfile   `json:"access_billing_profiles,omitempty"`
	AccessBillingModelRules []AccessBillingModelRule `json:"access_billing_model_rules,omitempty"`
	AccessPlans             []AccessPlan             `json:"access_plans,omitempty"`
	AccessPlanChannels      []AccessPlanChannel      `json:"access_plan_channels,omitempty"`
	UserAccessPlans         []UserAccessPlan         `json:"user_access_plans,omitempty"`
	APIKeyAccessPlans       []APIKeyAccessPlan       `json:"api_key_access_plans,omitempty"`

	// Admin-login backup only. Never embed this section in a user-facing response.
	Wallet *WalletBackup `json:"wallet,omitempty"`

	StatsTotal   []StatsTotal   `json:"stats_total,omitempty"`
	StatsDaily   []StatsDaily   `json:"stats_daily,omitempty"`
	StatsHourly  []StatsHourly  `json:"stats_hourly,omitempty"`
	StatsModel   []StatsModel   `json:"stats_model,omitempty"`
	StatsChannel []StatsChannel `json:"stats_channel,omitempty"`
	StatsAPIKey  []StatsAPIKey  `json:"stats_api_key,omitempty"`

	RelayLogs []RelayLog `json:"relay_logs,omitempty"`
}

type DBImportResult struct {
	// RowsAffected contains the rows affected for each table operation (insert/upsert depending on table).
	RowsAffected map[string]int64 `json:"rows_affected"`
}
