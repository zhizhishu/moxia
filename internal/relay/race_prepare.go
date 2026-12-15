package relay

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// canChannelRace reports whether the channel and request qualify for multi-key racing.
func canChannelRace(req *relayRequest, channel *dbmodel.Channel, availableKeys []dbmodel.ChannelKey) bool {
	if req == nil || channel == nil {
		return false
	}
	if !channel.RaceMode {
		return false
	}
	if req.interventionKeyID > 0 {
		return false
	}
	if len(availableKeys) < 2 {
		return false
	}
	if req.internalRequest == nil {
		return false
	}
	if req.internalRequest.IsEmbeddingRequest() {
		return false
	}
	if req.internalRequest.IsImageGenerationRequest() {
		return false
	}
	if isVideoRequest(req) {
		return false
	}
	return true
}

// isVideoRequest checks if the request is for video generation or manipulation.
func isVideoRequest(req *relayRequest) bool {
	if req == nil || req.c == nil || req.c.Request == nil {
		return false
	}
	path := strings.ToLower(req.c.Request.URL.Path)
	return strings.Contains(path, "/videos")
}

// clampRaceConcurrency clamps channel.RaceKeyConcurrency into [2, 5].
func clampRaceConcurrency(n int) int {
	if n < 2 {
		return 2
	}
	if n > 5 {
		return 5
	}
	return n
}

// raceDelay returns the per-key hedge delay for a channel (RaceDelayMs, never negative).
func raceDelay(channel *dbmodel.Channel) time.Duration {
	if channel == nil {
		return 0
	}
	ms := channel.RaceDelayMs
	if ms < 0 {
		ms = 0
	}
	return time.Duration(ms) * time.Millisecond
}

// runtimeModelForChannel resolves the upstream model name this channel would use for the
// given template (channel.ModelMapping applied, else the request's model).
func runtimeModelForChannel(channel *dbmodel.Channel, req *model.InternalLLMRequest) string {
	if req == nil {
		return ""
	}
	return wireModelForItem(channel, dbmodel.GroupItem{ModelName: req.Model})
}

// raceContentBudget resolves the pre-content wait budget for awaitRaceContent: the
// group's resolved first-token timeout when > 0, else the shipped default
// (DefaultFirstTokenTimeOutSeconds = 120s). Never unbounded — a header-only/empty 200
// that never becomes real content must lose the race, not win it.
func raceContentBudget(firstTokenTimeout int) time.Duration {
	if firstTokenTimeout > 0 {
		return time.Duration(firstTokenTimeout) * time.Second
	}
	if secs, err := strconv.Atoi(dbmodel.DefaultFirstTokenTimeOutSeconds); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	return 120 * time.Second
}

// copyRelayRequestForRacer builds an isolated racer-local relayRequest: every scalar and
// pointer field is copied explicitly (NEVER `*req`, because relayRequest embeds
// suppressPreContentKeepalive atomic.Bool — a struct copy trips `go vet` copylocks). The
// atomic value is copied with Load/Store so a racer keeps the parent's pre-content
// keepalive decision. The racer also gets its OWN RelayMetrics copy (the struct has no
// lock, so a plain value copy is safe) so concurrent prepare never mutates shared metrics.
func copyRelayRequestForRacer(parent *relayRequest, racerInternalRequest *model.InternalLLMRequest) *relayRequest {
	if parent == nil {
		return &relayRequest{internalRequest: racerInternalRequest}
	}
	racer := &relayRequest{
		c:                           parent.c,
		inboundType:                 parent.inboundType,
		inAdapter:                   parent.inAdapter,
		internalRequest:             racerInternalRequest,
		apiKeyID:                    parent.apiKeyID,
		userID:                      parent.userID,
		accessPlanID:                parent.accessPlanID,
		requestModel:                parent.requestModel,
		clientSessionKey:            parent.clientSessionKey,
		clientSessionSource:         parent.clientSessionSource,
		stickyEnabled:               parent.stickyEnabled,
		iter:                        parent.iter,
		interventionKeyID:           parent.interventionKeyID,
		requestState:                parent.requestState,
		totalTimeoutSec:             parent.totalTimeoutSec,
		totalBudget:                 parent.totalBudget,
		totalDeadline:               parent.totalDeadline,
		totalClock:                  parent.totalClock,
		wroteBusinessData:           parent.wroteBusinessData,
		wroteNonStreamJSONKeepalive: parent.wroteNonStreamJSONKeepalive,
		redactRequired:              parent.redactRequired,
		rescueClock:                 parent.rescueClock,
	}
	// Atomic field: explicit value copy, never a struct assignment.
	racer.suppressPreContentKeepalive.Store(parent.suppressPreContentKeepalive.Load())
	if parent.metrics != nil {
		metricsCopy := *parent.metrics
		racer.metrics = &metricsCopy
		// Each racer owns an isolated outbound cache summary lifecycle.
		racer.metrics.clearOutboundCacheSummary()
	}
	return racer
}

// prepareRacerAttempt keeps the historical 5-arg signature (template == req.internalRequest)
// so existing callers/tests are unaffected; it delegates to prepareRacerAttemptForTemplate.
func prepareRacerAttempt(
	parentCtx context.Context,
	req *relayRequest,
	channel *dbmodel.Channel,
	key dbmodel.ChannelKey,
	outAdapter model.Outbound,
) (*relayAttempt, *http.Request, []string, error) {
	return prepareRacerAttemptForTemplate(parentCtx, req, channel, key, req.internalRequest, outAdapter, false)
}

// prepareRacerAttemptForTemplate creates an isolated clone of relayRequest and internalRequest,
// running all pre-flight transformations (mapping, overrides, fingerprints, shape, history bridge).
// template is the per-channel flat request (its own clone is made here so racer-local
// mutation never touches the shared template). Note:
// applyTransformOptionsWithInboundSetter(false) is called to avoid concurrent mutations on shared inAdapter.
func prepareRacerAttemptForTemplate(
	parentCtx context.Context,
	req *relayRequest,
	channel *dbmodel.Channel,
	key dbmodel.ChannelKey,
	template *model.InternalLLMRequest,
	outAdapter model.Outbound,
	upstreamResolved bool,
) (*relayAttempt, *http.Request, []string, error) {
	// Create an isolated internalRequest clone from the per-channel template.
	clonedReq := cloneInternalRequestForRetry(template)

	// Isolated racer-local relayRequest: explicit field copy (never `*req`) so no lock is
	// copied and the parent stays untouched.
	isolatedReq := copyRelayRequestForRacer(req, clonedReq)

	ra := &relayAttempt{
		relayRequest: isolatedReq,
		outAdapter:   outAdapter,
		channel:      channel,
		usedKey:      key,
	}
	ra.internalRequest = clonedReq
	if upstreamResolved && clonedReq != nil {
		ra.wireModel = clonedReq.Model
	}
	ra.responsesDowngradedToChat = false

	if err := ra.applyTransformOptionsWithInboundSetter(false); err != nil {
		return nil, nil, nil, err
	}

	upstreamPaths := make([]string, 0, 2)
	prepared, err := ra.prepareOutboundAttempt(parentCtx, ra.outAdapter, nil, func(path string) {
		if path != "" {
			upstreamPaths = append(upstreamPaths, path)
		}
	})
	if err != nil {
		ra.redactClose()
		return nil, nil, nil, err
	}
	return ra, prepared.request, upstreamPaths, nil
}

// isRacerFastIncompatible200 checks if an upstream 200 response has a header
// that is obviously incompatible with what was requested (e.g. non-SSE for stream).
func isRacerFastIncompatible200(req *model.InternalLLMRequest, forceStream bool, resp *http.Response) bool {
	if resp == nil || resp.StatusCode != http.StatusOK {
		return false
	}
	wantsStream := (req != nil && req.Stream != nil && *req.Stream) || forceStream
	if wantsStream {
		ct := resp.Header.Get("Content-Type")
		if ct != "" && !strings.Contains(strings.ToLower(ct), "text/event-stream") {
			return true
		}
	}
	return false
}
