package model

import "github.com/zhizhishu/moxia/internal/snapshot/auditconfig"

var ErrInvalidRequestAuditConfig = auditconfig.ErrInvalidConfig

// ValidateRequestAuditConfig applies the full save contract, including public
// scope, per-rule targets and on_error. Validate already handles "custom".
// Pass the original JSON: a map-based rewrite can discard an earlier invalid
// rules field before validation. Runtime still tolerates legacy incomplete setups.
func ValidateRequestAuditConfig(raw string) error {
	return auditconfig.Validate(raw)
}
