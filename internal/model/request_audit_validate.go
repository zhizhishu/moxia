package model

import "github.com/zhizhishu/octopus/internal/snapshot/auditconfig"

var ErrInvalidRequestAuditConfig = auditconfig.ErrInvalidConfig

// ValidateRequestAuditConfig applies the model-owned save contract; runtime
// parsing continues to tolerate legacy enabled-but-incomplete configurations.
func ValidateRequestAuditConfig(raw string) error {
	return auditconfig.Validate(raw)
}
