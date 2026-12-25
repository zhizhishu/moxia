package balancer

import (
	"time"

	"github.com/zhizhishu/moxia/internal/model"
)

func (s *AttemptSpan) SetRouteScope(endpoint, capability string) {
	if s == nil || s.ended {
		return
	}
	s.attempt.Endpoint = endpoint
	s.attempt.Capability = capability
}

// SetCacheSummary records the last dispatched request's summary before End.
func (s *AttemptSpan) SetCacheSummary(summary *model.OutboundCacheSummary) {
	if s == nil || s.ended {
		return
	}
	s.attempt.CacheSummary = summary
}

// Duration 返回从开始到现在的耗时
func (s *AttemptSpan) Duration() time.Duration {
	return time.Since(s.startTime)
}

// StartedAt returns the attempt start time for per-channel runtime telemetry.
func (s *AttemptSpan) StartedAt() time.Time {
	if s == nil {
		return time.Time{}
	}
	return s.startTime
}
