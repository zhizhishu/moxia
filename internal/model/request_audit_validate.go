package model

import (
	"fmt"
	"strings"

	"github.com/zhizhishu/octopus/internal/relay/requestaudit"
)

// ValidateRequestAuditConfig 把 setting 校验委托给 requestaudit.ParseConfig。
// 分层说明：requestaudit 包零依赖（纯逻辑），model 反向 import 它不构成循环；
// 配置形状是 relay 层语义，不该在 model 里复制第二份校验。
func ValidateRequestAuditConfig(raw string) error {
	cfg, err := requestaudit.ParseConfig(raw)
	if err != nil {
		return err
	}
	// 保存侧严格（用户 11-28 14:21 + 11-29 升级裁定）：启用必须选齐审查渠道和模型，
	// 没有「留空=默认模型」兜底。旧配置只在读取侧被容忍（逐笔记未审），新写一律拒。
	if cfg != nil && cfg.Enabled {
		if cfg.ChannelID <= 0 {
			return fmt.Errorf("%w: audit channel is required when enabled", requestaudit.ErrInvalidConfig)
		}
		if strings.TrimSpace(cfg.Model) == "" {
			return fmt.Errorf("%w: audit model is required when enabled", requestaudit.ErrInvalidConfig)
		}
	}
	return nil
}
