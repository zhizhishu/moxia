package relay

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	transformermodel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

const (
	userPauseRejectReason  = "user_paused"
	userPauseRejectCode    = "moxia_user_paused"
	userPauseRejectMessage = "request rejected: the user or session is paused"
)

// rejectPausedRelayRequest is the entry gate for the main relay chain. It only
// blocks a server-identified principal (userID > 0) on public traffic; channel
// tests and identity-less invocations are untouched. A missing session key
// never widens a session pause to the user's other sessions.
func rejectPausedRelayRequest(c *gin.Context, inboundType inbound.InboundType, req *transformermodel.InternalLLMRequest, userID int, sessionKey string, publicRequest bool) bool {
	if !publicRequest || c == nil || c.Request == nil || userID <= 0 {
		return false
	}
	paused, err := op.UserPauseActive(c.Request.Context(), userID, sessionKey, time.Now())
	if err != nil {
		// A pause-store read failure must not become a new rejection type for
		// otherwise valid users; the existing dispatch authorization still fails
		// closed on database errors at the send boundary.
		log.Warnf("user pause check failed user=%d: %v", userID, err)
		return false
	}
	if !paused {
		return false
	}
	requestID := relayRequestIDString(c)
	writePublicRequestIDHeader(c, requestID)
	writeRelayErrorPreStream(c, inboundType, http.StatusForbidden, "permission_error", userPauseRejectCode, userPauseRejectMessage)
	// Reuse the existing pre-routing local-validation audit row: no upstream
	// was touched, so this row is never billable and stays out of model telemetry.
	savePreRoutingFailureRelayLog(c.Request.Context(), c, inboundType, req, userPauseRejectReason, userPauseRejectCode, http.StatusForbidden, userPauseRejectMessage)
	return true
}

// UserPauseBlocks reports whether the persisted pause overlay blocks this
// server-identified principal at this instant. An unreadable overlay is not
// widened into a new rejection; the existing dispatch authorization still fails
// closed on database errors at the send boundary.
func UserPauseBlocks(ctx context.Context, userID int, sessionKey string) bool {
	if userID <= 0 {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	paused, err := op.UserPauseActive(ctx, userID, sessionKey, time.Now())
	if err != nil {
		log.Warnf("dispatch pause check failed user=%d: %v", userID, err)
		return false
	}
	return paused
}

// userPauseBlocksDispatch checks the pause overlay for dispatch scopes created
// outside the main handler (images/raw).
func userPauseBlocksDispatch(c *gin.Context, userID int, sessionKey string) bool {
	ctx := context.Background()
	if c != nil && c.Request != nil {
		ctx = c.Request.Context()
	}
	return UserPauseBlocks(ctx, userID, sessionKey)
}

func (g *rescueDispatchGuard) pauseActive(ctx context.Context) bool {
	if g == nil {
		return false
	}
	return UserPauseBlocks(ctx, g.scope.UserID, g.sessionKey)
}

// bindClientSessionKey publishes the server-derived session key on the live
// request state for administrator pause targeting. It is excluded from the
// ordinary-user projection by publicRequestState's field whitelist.
func (s *RequestState) bindClientSessionKey(key string) {
	if s == nil || !op.ReliablePauseSession(key) {
		return
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	if s.ClientSessionKey == key {
		return
	}
	s.ClientSessionKey = key
	publishStateLocked(s)
}

// CancelPausedRequests terminates currently running requests matching a pause.
// An empty sessionKey targets the whole user; a non-empty key targets only
// requests whose server-derived session key matches exactly (an unbound key is
// not treated as a match, so a session pause is never widened to the user).
func CancelPausedRequests(userID int, sessionKey string) int {
	if userID <= 0 {
		return 0
	}
	stateMu.Lock()
	cancels := make([]context.CancelFunc, 0, 4)
	for _, state := range stateRequests {
		if state == nil || state.Status != "running" || state.UserID != userID {
			continue
		}
		if sessionKey != "" && state.ClientSessionKey != sessionKey {
			continue
		}
		if state.cancelCanceled || state.cancel == nil {
			continue
		}
		state.cancelCanceled = true
		cancels = append(cancels, state.cancel)
	}
	stateMu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	return len(cancels)
}
