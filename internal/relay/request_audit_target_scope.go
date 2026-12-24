package relay

import (
	"fmt"
	"sync"
	"time"

	"github.com/zhizhishu/moxia/internal/policyscope"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
)

// A channels/custom policy can select targets entirely within individual rules.
// Inspect its declared mode without turning unknown, empty or explicit off into global.
func requestAuditSnapshotEnabled(cfg *requestaudit.Config) bool {
	if cfg == nil || !cfg.Enabled {
		return false
	}
	if cfg.AuditScope() != requestaudit.ScopeOff {
		return true
	}
	mode, ok := policyscope.NormalizeScopeMode(cfg.Scope)
	return ok && mode == requestaudit.ScopeChannels && cfg.HasTargetRules()
}

type auditTargetIdentity struct {
	user, plan, channel int
}

func (id auditTargetIdentity) policyScope(version uint64, withModeration bool) string {
	if version == 0 {
		return "" // preserve the existing untargeted cache and message-proof namespace
	}
	// Explicit targets retain the enabled shared moderation stage even outside the
	// public scope. Encode its effective presence independently of rule selection.
	return fmt.Sprintf("target:v%d/u%d/p%d/c%d/m%t", version, id.user, id.plan, id.channel, withModeration)
}

// The auditor's caches live in this process. Publishing a different immutable
// request-audit snapshot or changing its effective decision-base override must
// move the cache domain too. A shallow withDecisionBase copy is not a revision:
// consecutive requests using the same two settings need the same domain.
type auditTargetVersionState struct {
	mu      sync.Mutex
	source  *requestaudit.Config
	channel int
	model   string
	timeout time.Duration
	current uint64
}

var auditTargetVersions auditTargetVersionState

func (s *auditTargetVersionState) version(source, effective *requestaudit.Config) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.source != source || s.channel != effective.ChannelID || s.model != effective.Model || s.timeout != effective.DecisionTimeout {
		s.current++
		s.source, s.channel, s.model, s.timeout = source, effective.ChannelID, effective.Model, effective.DecisionTimeout
	}
	return s.current
}
