package model

// ChannelCSVImportOptions 是 /channel/import-csv 的两个开关（不落库）。
type ChannelCSVImportOptions struct {
	DryRun     bool `json:"dry_run"`
	ReplaceKey bool `json:"replace_key"`
}

// ChannelCSVImportRowResult 是一行导入的结果（不落库）。
type ChannelCSVImportRowResult struct {
	Row       int    `json:"row"`
	Name      string `json:"name"`
	Action    string `json:"action"`
	ChannelID int    `json:"channel_id,omitempty"`
	Error     string `json:"error,omitempty"`
	Warning   string `json:"warning,omitempty"`
}

// ChannelCSVImportResult 是一次导入的汇总（不落库）。
type ChannelCSVImportResult struct {
	Total   int                         `json:"total"`
	Created int                         `json:"created"`
	Updated int                         `json:"updated"`
	Skipped int                         `json:"skipped"`
	Failed  int                         `json:"failed"`
	Rows    []ChannelCSVImportRowResult `json:"rows"`
}

// ChannelFetchModelRequest is used by /channel/fetch-model (not persisted).
type ChannelFetchModelRequest struct {
	Type    ChannelType `json:"type" binding:"required"`
	BaseURL string      `json:"base_url" binding:"required"`
	Key     string      `json:"key" binding:"required"`
	Proxy   bool        `json:"proxy"`
}
