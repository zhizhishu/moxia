package model

import (
	"time"

	"github.com/zhizhishu/moxia/internal/modelverify/drift"
)

const (
	AuditKindDrift    = "drift_check"
	DriftReportSchema = "moxia-drift-report-v1"
	DriftDisclaimer   = "固定 12 题质量漂移复测（仅反映本题集可观测变化，不等价于官方精度或量化位宽认证）"
)

// DriftRunReport is the terminal report only. A bounded in-flight checkpoint is kept
// in the existing options_json, so a pending run is never advertised as complete.
type DriftRunReport struct {
	Schema         string             `json:"schema"`
	SuiteID        string             `json:"suite_id"`
	SuiteSHA256    string             `json:"suite_sha256"`
	Repeats        int                `json:"repeats"`
	WantLogprobs   bool               `json:"want_logprobs"`
	RequestedModel string             `json:"requested_model"`
	UpstreamModel  string             `json:"upstream_model"`
	ChannelID      int                `json:"channel_id"`
	ChannelName    string             `json:"channel_name"`
	Execution      string             `json:"execution"`
	PlannedCalls   int                `json:"planned_calls"`
	StartedCalls   int                `json:"started_calls"`
	Summary        drift.RunSummary   `json:"summary"`
	Items          []drift.ItemRecord `json:"items"`
	Disclaimer     string             `json:"disclaimer"`
	CreatedAt      time.Time          `json:"created_at"`
}

type DriftJobSummary struct {
	SuiteID        string  `json:"suite_id"`
	Repeats        int     `json:"repeats"`
	WantLogprobs   bool    `json:"want_logprobs"`
	RequestedModel string  `json:"requested_model"`
	UpstreamModel  string  `json:"upstream_model"`
	Execution      string  `json:"execution"`
	PlannedCalls   int     `json:"planned_calls"`
	StartedCalls   int     `json:"started_calls"`
	Passed         int     `json:"passed"`
	Total          int     `json:"total"`
	Invalid        int     `json:"invalid"`
	Failed         int     `json:"failed"`
	PassRate       float64 `json:"pass_rate"`
	LogprobsStatus string  `json:"logprobs_status"`
	ResultID       int64   `json:"result_id"`
}
