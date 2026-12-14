package model

import "github.com/zhizhishu/moxia/internal/snapshot/decisionbase"

// ValidateDecisionBaseConfig 委托 snapshot/decisionbase 校验全站共享的决策模型底座配置。
func ValidateDecisionBaseConfig(raw string) error {
	return decisionbase.Validate(raw)
}
