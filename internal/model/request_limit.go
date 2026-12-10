package model

import (
	"encoding/json"
	"fmt"
	"strings"
)

// 「用户 × 方案 请求次数限制」（next-1129b 第 2 件，用户 2026-11-29 口径）。
//
// 口径是用户原话的 **N 分钟最多 M 次**，不是 RPM，也不是渠道那套「每分钟发往上游的尝试数」：
//   - 渠道 RPM / TPM（balancer/channel_gate.go）护的是上游额度，一行都没动；
//   - 这一层护的是「这个人/这个方案能调多少次」，作用对象是下游调用方，
//     在鉴权之后、渠道闸之前判定，超限回 429 + Retry-After。
//
// 三层配置，优先级 **用户例外 > 方案 > 全站默认**：
//   1. 全站默认：settings 表一条 JSON（SettingKeyUserRequestLimit，本文件的 RequestLimitConfig）；
//   2. 方案覆盖：access_plans.request_limit_requests / success / tpm / max_concurrent
//      （0 = 这一项跟随全站默认；周期共用全站默认的 window_minutes —— 与 new-api
//      的 ModelRequestRateLimitGroup 同口径：分组覆盖请求数，共用同一个周期）；
//   3. 用户独立限速：users.request_limit_*（有自己的开关与周期；开着就无视方案与全站默认）。
//
// 四档口径三层共用：请求数（界面上是 RPM）、成功数、TPM（每分钟 token，固定 60 秒滑窗，
// 见 internal/server/middleware/request_limit_tpm.go）、最大并发
// （见 internal/server/middleware/request_limit_concurrency.go）。
//
// 0 = 不限；服务端拒绝负数（Validate / ValidateRequestLimitCounts 等写入口拦，
// 不存在「负数静默当成不限」这条路）。

const (
	// RequestLimitMinWindowMinutes / RequestLimitMaxWindowMinutes 是周期（分钟）的合法区间：
	// 下限 1 分钟（0 会让滑动窗口失去意义），上限 24 小时（再长就等于「按天配额」，
	// 那是月卡/额度的事，不属于这一层）。
	RequestLimitMinWindowMinutes = 1
	RequestLimitMaxWindowMinutes = 1440

	// RequestLimitMaxCount 是「最大请求数 / 最大成功数 / TPM」的上限：与 new-api
	// rate-limit-section.tsx 的 100000000 同一数量级，够大且不会把计数做溢出。
	RequestLimitMaxCount = 100000000

	// RequestLimitMaxConcurrent 是「最大并发」的上限：进程内同时进行中的请求数，
	// 远小于请求数上限（没有谁的客户端真会开一亿条并行连接），也便于前端给个确定的区间。
	RequestLimitMaxConcurrent = 100000
)

// RequestLimitConfig 是「全站默认」那一层的形状（settings 表里的 JSON 值）。
//
// 字段名与前端 RequestLimit.tsx / locale 对齐；窗口单位是分钟（用户口径「N 分钟」），
// 不是秒——秒是渠道 RPM 的事。MaxTPM / MaxConcurrent 是后加的两档：老 JSON 里没有的键
// 解出来是 0 = 不限，升级后行为不变。
type RequestLimitConfig struct {
	Enabled       bool `json:"enabled"`
	WindowMinutes int  `json:"window_minutes"`
	MaxRequests   int  `json:"max_requests"`
	MaxSuccess    int  `json:"max_success"`
	MaxTPM        int  `json:"max_tpm"`
	MaxConcurrent int  `json:"max_concurrent"`
}

// DefaultRequestLimitConfig 是出厂值：整层关着（升级后行为一个字都不变），
// 周期给 1 分钟、四个上限 0（= 不限），运维打开开关后至少有一个确定的形状可看。
func DefaultRequestLimitConfig() RequestLimitConfig {
	return RequestLimitConfig{Enabled: false, WindowMinutes: 1, MaxRequests: 0, MaxSuccess: 0, MaxTPM: 0, MaxConcurrent: 0}
}

// DefaultRequestLimitSettingValue 是 SettingKeyUserRequestLimit 的出厂 JSON 值
// （DefaultSettings 用它播种，缺键的老库升级后也是这一份）。
func DefaultRequestLimitSettingValue() string {
	raw, err := json.Marshal(DefaultRequestLimitConfig())
	if err != nil {
		// RequestLimitConfig 全是基础类型，Marshal 不可能失败；真失败了也不能静默给空串。
		return `{"enabled":false,"window_minutes":1,"max_requests":0,"max_success":0,"max_tpm":0,"max_concurrent":0}`
	}
	return string(raw)
}

// ParseRequestLimitConfig 解析 settings 里的 JSON。空串 = 出厂值（老库升级 / 行被清空都不算错误）。
func ParseRequestLimitConfig(raw string) (RequestLimitConfig, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return DefaultRequestLimitConfig(), nil
	}
	var cfg RequestLimitConfig
	if err := json.Unmarshal([]byte(trimmed), &cfg); err != nil {
		return RequestLimitConfig{}, fmt.Errorf("invalid request limit config: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return RequestLimitConfig{}, err
	}
	return cfg, nil
}

// Validate 校验一层配置：负数一律拒绝（不做「负数=不限」的静默收敛），
// 开关打开时周期必须落在区间内。上限 0 合法（= 这一项不限）。
// 四档各用自己的上限：TPM 复用 ValidateRequestLimitTokens，并发用
// ValidateRequestLimitMaxConcurrent（并发不可能到一亿，单独一条上限）。
func (c RequestLimitConfig) Validate() error {
	if err := ValidateRequestLimitWindow(c.WindowMinutes, c.Enabled); err != nil {
		return err
	}
	if err := ValidateRequestLimitCounts(c.MaxRequests, c.MaxSuccess); err != nil {
		return err
	}
	if err := ValidateRequestLimitTokens(c.MaxTPM); err != nil {
		return err
	}
	return ValidateRequestLimitMaxConcurrent(c.MaxConcurrent)
}

// Unlimited 报告这一层是否等于「什么都不限」：开关关着，或者四档上限都是 0。
// 闸门在这种情况下连时钟都不读、一个表项都不建。
func (c RequestLimitConfig) Unlimited() bool {
	return !c.Enabled || (c.MaxRequests <= 0 && c.MaxSuccess <= 0 && c.MaxTPM <= 0 && c.MaxConcurrent <= 0)
}

// ValidateRequestLimitWindow 校验周期（分钟）。
//   - 负数永远非法；
//   - requirePositive=true 时（= 这一层真的启用）必须 ≥ 1；
//   - 未启用的层允许 0（「还没填」的空白态），闸门那侧会回退到全站默认周期。
func ValidateRequestLimitWindow(minutes int, requirePositive bool) error {
	if minutes < 0 {
		return fmt.Errorf("request limit window minutes must not be negative")
	}
	if minutes > RequestLimitMaxWindowMinutes {
		return fmt.Errorf("request limit window minutes must be <= %d", RequestLimitMaxWindowMinutes)
	}
	if requirePositive && minutes < RequestLimitMinWindowMinutes {
		return fmt.Errorf("request limit window minutes must be >= %d when the limit is enabled", RequestLimitMinWindowMinutes)
	}
	return nil
}

// ValidateRequestLimitCounts 校验两个上限（请求数 / 成功数）。两个都是 0 = 不限，合法。
func ValidateRequestLimitCounts(requests, success int) error {
	if requests < 0 || success < 0 {
		return fmt.Errorf("request limit counts must not be negative")
	}
	if requests > RequestLimitMaxCount || success > RequestLimitMaxCount {
		return fmt.Errorf("request limit counts must be <= %d", RequestLimitMaxCount)
	}
	return nil
}

// ValidateRequestLimitTokens 校验每分钟 token 上限（TPM）。0 = 不限，合法；负数拒绝。
//
// 三层都用它（全站默认 / 方案覆盖 / 用户例外，见本文件头部三层配置）：TPM 的窗口固定
// 60 秒，不跟各层的统计周期走。上限复用 RequestLimitMaxCount：同一个数量级够用，
// 也不会把计数做溢出。
func ValidateRequestLimitTokens(tpm int) error {
	if tpm < 0 {
		return fmt.Errorf("request limit tpm must not be negative")
	}
	if tpm > RequestLimitMaxCount {
		return fmt.Errorf("request limit tpm must be <= %d", RequestLimitMaxCount)
	}
	return nil
}

// ValidateRequestLimitMaxConcurrent 校验最大并发（同时在途的请求数）。0 = 不限，合法；负数拒绝。
// 上限是 RequestLimitMaxConcurrent：并发是「同时在途的连接数」，与次数不是一个量级。
func ValidateRequestLimitMaxConcurrent(n int) error {
	if n < 0 {
		return fmt.Errorf("request limit max_concurrent must not be negative")
	}
	if n > RequestLimitMaxConcurrent {
		return fmt.Errorf("request limit max_concurrent must be <= %d", RequestLimitMaxConcurrent)
	}
	return nil
}

// RequestLimitLayerCounts 是方案层的四项覆盖值（0 = 这一项跟随全站默认）。
type RequestLimitLayerCounts struct {
	Requests      int
	Success       int
	TPM           int
	MaxConcurrent int
}

// Overrides 报告方案层是否真的做了覆盖（四项都是 0 = 没覆盖，按全站默认走）。
func (c RequestLimitLayerCounts) Overrides() bool {
	return c.Requests > 0 || c.Success > 0 || c.TPM > 0 || c.MaxConcurrent > 0
}
