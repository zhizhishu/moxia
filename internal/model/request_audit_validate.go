package model

import (
	"github.com/zhizhishu/octopus/internal/relay/requestaudit"
)

// ValidateRequestAuditConfig 把 setting 校验委托给 requestaudit.ParseConfig，
// 再在保存侧收紧（用户 11-28 14:21 + 11-29 升级裁定）：启用必须选齐至少一种审查
// 方法——决策模型渠道+模型，或 OpenAI 方法块（OpenAI-only 合法）。旧配置只在读取
// 侧被容忍（解析不拒、逐笔记「配置不完整·未审」），新写一律按此口径。
func ValidateRequestAuditConfig(raw string) error {
	cfg, err := requestaudit.ParseConfig(raw)
	if err != nil {
		return err
	}
	if cfg != nil && cfg.Enabled && cfg.Incomplete() {
		return requestaudit.ErrInvalidConfig
	}
	return nil
}
