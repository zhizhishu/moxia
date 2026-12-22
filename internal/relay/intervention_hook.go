package relay

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay/errorjudge"
	"github.com/zhizhishu/moxia/internal/relay/intervention"
)

// terminalCandidateResult reports request-wide terminal refusals (policy denial,
// deterministic client/payload fault, or client abort) that must stop remaining
// keys, channels, fallback pools, and rescue loops. Channel-local non-retryable
// failures (ambiguous first-token timeout, prelude-only empty stream) return
// false so the outer candidate loop still fails over to the next channel.
func terminalCandidateResult(r attemptResult) bool {
	if r.Success || r.Written || r.Skipped || r.Err == nil {
		return false
	}
	if r.Fatal || isClientAbortError(r.Err) || isDeterministicClientRejection(r.Err) {
		return true
	}
	if r.Retryable {
		return false
	}
	answered := r.StatusCode >= 200 && r.StatusCode < 300
	d := judgeFailureEvidence(r.Err, r.StatusCode, answered, false)
	return d.Category == errorjudge.CategoryContentPolicy || d.Category == errorjudge.CategoryClientError
}

func isEligibleForInterventionRescue(err error) bool {
	if err == nil || isClientAbortError(err) || isDeterministicClientRejection(err) {
		return false
	}
	d := judgeFailureEvidence(err, 0, false, false)
	return d.Rescue && d.Category != errorjudge.CategoryContentPolicy
}

// isExhaustedQuotaWithoutRetryWindow matches only specific provider quota
// refusals. A bare 429, concurrency limit or Retry-After is still recoverable.
func isExhaustedQuotaWithoutRetryWindow(upErr *upstreamError) bool {
	if upErr == nil || upErr.StatusCode() != http.StatusTooManyRequests || upErr.hasRetryAfter {
		return false
	}
	body := strings.ToLower(upErr.Body())
	if strings.Contains(body, "try again") || strings.Contains(body, "retry after") ||
		strings.Contains(body, "retry-after") {
		return false
	}
	if strings.Contains(body, "resource has been exhausted (e.g. check quota)") {
		return true
	}
	switch normalizeErrorCode(extractUpstreamErrorCode([]byte(upErr.Body()))) {
	case "quota_exhausted", "insufficient_quota":
		return true
	}
	return false
}

// isRescueableHeldRequest evaluates whether a request whose automatic attempts/fallbacks
// failed may enter the automatic-recovery hold: an eligible (transient) upstream failure
// with nothing committed downstream yet. The client's stream preference is deliberately
// NOT part of this test — a non-stream caller's request is every bit as rescuable as a
// streaming one (it just gets no SSE heartbeats while it waits), so gating on it silently
// turned off the whole rescue chain for plain HTTP clients.
func isRescueableHeldRequest(req *relayRequest, fatalClientErr, finalErr error) bool {
	if req == nil || req.internalRequest == nil {
		return false
	}
	if req.wroteBusinessData {
		return false
	}
	if fatalClientErr != nil {
		return false
	}
	return isEligibleForInterventionRescue(finalErr)
}

func shouldHoldForOperator(req *relayRequest, fatalClientErr, finalErr error) bool {
	return intervention.Enabled() && isRescueableHeldRequest(req, fatalClientErr, finalErr)
}

// waitRescueRound paces one automatic-rescue round. A request that is also registered for
// an operator decision waits through intervention.WaitRound so a human click preempts the
// sleep; an unregistered automatic rescue has no registry entry to watch, so it just waits
// out the backoff under the rescue deadline context.
func waitRescueRound(ctx context.Context, id string, registered bool, backoff time.Duration) (intervention.Resolution, bool, error) {
	if registered {
		return intervention.WaitRound(ctx, id, backoff)
	}
	if backoff <= 0 {
		return intervention.Resolution{}, false, nil
	}
	timer := time.NewTimer(backoff)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return intervention.Resolution{}, false, ctx.Err()
	case <-timer.C:
		return intervention.Resolution{}, false, nil
	}
}

// relayStop reports client abort vs rescue/operator abort. parent is the original
// client context; current may already be the rescue deadline context. rescueFired marks
// whether a rescue context cancel came from the automatic-recovery deadline.
func relayStop(parent, current, rescueCtx context.Context, rescueFired *atomic.Bool) (clientGone bool, stopErr error) {
	if parent != nil && parent.Err() != nil {
		return true, parent.Err()
	}
	if current != nil && current.Err() != nil {
		return false, rescueStopError(rescueCtx, parent, rescueFired)
	}
	return false, nil
}

// rescueStopError distinguishes the automatic-recovery deadline from every other cancel
// (operator abort, client lifetime). The deadline is now a releasable time.AfterFunc (not
// a context deadline), so its fire flag — not DeadlineExceeded — decides
// "rescue_timeout" vs "rescue_stopped". Semantics are unchanged.
func rescueStopError(rescueCtx, clientCtx context.Context, rescueFired *atomic.Bool) error {
	if rescueCtx == nil || rescueCtx.Err() == nil || clientCtx.Err() != nil {
		return nil
	}
	if rescueFired != nil && rescueFired.Load() {
		return &localRelayError{status: http.StatusServiceUnavailable, code: "moxia_rescue_timeout", strategy: "rescue_timeout", message: "automatic rescue timed out"}
	}
	return &localRelayError{status: http.StatusServiceUnavailable, code: "moxia_rescue_stopped", strategy: "rescue_stopped", message: "automatic rescue stopped"}
}

// singleChannelGroup packages an operator-selected channel and model into a single-item Group.
func singleChannelGroup(resolution intervention.Resolution, requestModel string) model.Group {
	modelName := resolution.ModelName
	if modelName == "" {
		modelName = requestModel
	}

	return model.Group{
		Name: modelName,
		Mode: 0,
		Items: []model.GroupItem{
			{
				ChannelID:     resolution.ChannelID,
				ModelName:     modelName,
				Priority:      1,
				Weight:        1,
				RoutingWeight: 1,
			},
		},
	}
}
