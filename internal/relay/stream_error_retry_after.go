package relay

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
)

// writeUpstreamRetryAfterHint forwards the provider's Retry-After hint onto the
// downstream error response when the status we are about to send is itself a
// "come back later" status (429 / 503).
//
// A client routed through the relay must pace itself exactly as it would against the
// provider directly. Dropping the hint leaves claude-code / codex with nothing to wait
// on, so they retry immediately and a brief upstream rate-limit degenerates into a
// self-inflicted hammering loop — the relay looking far worse than the raw provider.
//
// The value is a pure timing hint: it carries no provider identity, so it travels safely
// alongside the redacted body and honours the admin passthrough/body policies unchanged.
// It is only written before the response head is committed; once anything has been
// flushed the failure travels in-band and headers are no longer settable.
func writeUpstreamRetryAfterHint(c *gin.Context, httpStatus int, err error) {
	if c == nil || err == nil || c.Writer.Written() {
		return
	}
	if httpStatus != http.StatusTooManyRequests && httpStatus != http.StatusServiceUnavailable {
		return
	}
	hint := upstreamRetryAfter(err)
	if hint <= 0 {
		var local *localRelayError
		if errors.As(err, &local) && local != nil {
			hint = local.retryAfter
		}
	}
	if hint <= 0 {
		return
	}
	// Retry-After is defined in whole seconds; round up so we never advertise a shorter
	// wait than the provider asked for.
	seconds := int64(hint / time.Second)
	if hint%time.Second != 0 {
		seconds++
	}
	if seconds < 1 {
		seconds = 1
	}
	c.Header("Retry-After", strconv.FormatInt(seconds, 10))
}

func writeFinalRetryAfterHint(c *gin.Context, status int, err error, attempts []dbmodel.ChannelAttempt) {
	if c.Writer.Written() || c.Writer.Header().Get("Retry-After") != "" {
		return
	}
	if status == http.StatusBadGateway {
		// Preserve the pacing signal for an upstream 503 masked by status passthrough.
		upstreamStatus, _, _, _ := upstreamErrorDetails(err)
		if upstreamStatus == http.StatusServiceUnavailable {
			status = http.StatusServiceUnavailable
		}
	}
	if status != http.StatusTooManyRequests && status != http.StatusServiceUnavailable {
		return
	}
	writeUpstreamRetryAfterHint(c, status, err)
	if c.Writer.Header().Get("Retry-After") == "" {
		writeUpstreamRetryAfterHint(c, status, &localRelayError{retryAfter: finalRetryAfterFallback(attempts)})
	}
}

func finalRetryAfterFallback(attempts []dbmodel.ChannelAttempt) time.Duration {
	if remaining := earliestCircuitRetryAfter(attempts); remaining > 0 {
		return min(remaining, time.Minute)
	}
	var earliest time.Duration
	for _, attempt := range attempts {
		if attempt.ChannelID == 0 && attempt.ChannelName == "" {
			continue
		}
		remaining := attempt.RetryAfter
		if attempt.Status == dbmodel.AttemptFailed && attempt.ChannelKeyID > 0 {
			key := balancer.SnapshotKeyRuntime(attempt.ChannelID, attempt.ChannelKeyID, attempt.ModelName)
			remaining = time.Duration(key.CooldownRemainingMs) * time.Millisecond
		}
		if remaining <= 0 {
			return time.Second
		}
		if earliest == 0 || remaining < earliest {
			earliest = remaining
		}
	}
	return min(max(earliest, time.Second), time.Minute)
}
