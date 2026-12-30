package balancer

import (
	"time"

	"github.com/zhizhishu/moxia/internal/model"
)

// StartRaceAttempt distinguishes concurrent contenders from ordinary retries.
// Spans are appended after completion, not in dispatch order.
func (it *Iterator) StartRaceAttempt(channelID, keyID int, name string) *AttemptSpan {
	s := it.StartAttempt(channelID, keyID, name)
	s.attempt.DispatchMode = "race"
	return s
}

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
