package modeltest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func runOne(parent context.Context, req dbmodel.ModelTestRequest, modelName string, identity requestIdentity, directChannel *dbmodel.Channel) dbmodel.ModelTestResult {
	endpoint, err := normalizeEndpoint(req.Endpoint)
	if err != nil {
		return dbmodel.ModelTestResult{
			Model:           modelName,
			RequestModel:    modelName,
			RequestEndpoint: strings.TrimSpace(req.Endpoint),
			Success:         false,
			Error:           err.Error(),
		}
	}
	// "custom" is the verbatim endpoint of a custom channel. It is meaningful only
	// when this run is allowed to test the upstream endpoint at all (the operator
	// clicked test); a draft/route check has no channel-own URL to send to and must
	// not be turned into one, so it is refused here instead of silently behaving
	// like the chat test. Every protocol selection goes through the same gate.
	if endpoint.name == customTestEndpointName && !req.TestUpstreamEndpoint {
		return dbmodel.ModelTestResult{
			Model:           modelName,
			RequestModel:    modelName,
			RequestEndpoint: endpoint.name,
			Success:         false,
			Error:           "endpoint \"custom\" is only available in an explicit channel test; enable the upstream endpoint test or pick a protocol endpoint",
		}
	}
	if identity.apiKey != nil && !op.IsModelSupported(identity.apiKey.SupportedModels, modelName) {
		return dbmodel.ModelTestResult{
			Model:           modelName,
			RequestModel:    modelName,
			RequestEndpoint: endpoint.name,
			RequestPath:     endpoint.path(modelName),
			StatusCode:      http.StatusBadRequest,
			Success:         false,
			Error:           "model not supported by selected API key",
			ErrorCode:       "model_not_supported",
		}
	}

	timeout := resolveTimeoutSeconds(req, endpoint)
	ctx, cancel := context.WithTimeout(parent, time.Duration(timeout)*time.Second)
	defer cancel()

	runner := &modelRunner{
		request: req,
		result: dbmodel.ModelTestResult{
			Model:           modelName,
			RequestModel:    modelName,
			RequestEndpoint: endpoint.name,
			RequestPath:     endpoint.path(modelName),
		},
	}

	runner.relayOutbound = directChannel != nil || (req.ChannelID > 0 && req.TestUpstreamEndpoint && !isEmbeddingTestEndpoint(req.Endpoint))

	started := time.Now()
	if directChannel != nil || req.ChannelID > 0 {
		channel := directChannel
		if channel == nil {
			channel, err = op.ChannelGet(req.ChannelID, ctx)
			if err != nil {
				runner.fail(fmt.Errorf("channel %d not found: %w", req.ChannelID, err))
				runner.result.DurationMs = int(time.Since(started).Milliseconds())
				return runner.result
			}
		}
		if req.ChannelKeyID > 0 {
			pinned, ok := pinTestKey(channel, req.ChannelKeyID)
			if !ok {
				const reason = "selected key is missing, disabled or ambiguous on this channel"
				runner.recordAttempt(channel.ID, 0, channelDisplayName(channel), modelName, "", dbmodel.AttemptSkipped, 0, 0, reason)
				runner.result.Error, runner.result.ErrorCode = reason, "channel_key_unavailable"
				runner.result.DurationMs = int(time.Since(started).Milliseconds())
				return runner.result
			}
			channel = pinned
		}
		if !runner.tryRequested(ctx, channel, modelName, false, false) && runner.result.Error == "" {
			runner.fail(errors.New("no available channel key succeeded"))
		}
		runner.result.DurationMs = int(time.Since(started).Milliseconds())
		return runner.result
	}

	selection, err := selectRoute(ctx, req.APIKeyID, req.AccessPlanSlug, modelName)
	if err != nil {
		runner.fail(err)
		runner.result.DurationMs = int(time.Since(started).Milliseconds())
		return runner.result
	}
	runner.applyRouteMetadata(selection)

	if runner.trySelection(ctx, selection) {
		runner.result.DurationMs = int(time.Since(started).Milliseconds())
		return runner.result
	}

	if shouldFallbackToGroup(selection) {
		fallbackGroup, err := op.GroupGetEnabledMap(modelName, ctx)
		if err == nil {
			fallback := selection
			fallback.group = fallbackGroup
			fallback.routeUsed = false
			runner.result.RouteFallbackUsed = true
			_ = runner.trySelection(ctx, fallback)
		}
	}

	if !runner.result.Success && runner.result.Error == "" {
		runner.fail(errors.New("no available channel succeeded"))
	}
	runner.result.DurationMs = int(time.Since(started).Milliseconds())
	return runner.result
}

func (r *modelRunner) tryRequested(ctx context.Context, ch *dbmodel.Channel, name string, resolved, respectEnabled bool) bool {
	if ch == nil || resolved || (respectEnabled && !ch.Enabled) {
		return r.tryChannel(ctx, ch, name, respectEnabled)
	}
	endpoint := r.request.Endpoint
	audit := isAuditTestEndpoint(endpoint) || (strings.TrimSpace(endpoint) == "" &&
		(ch.Type == outbound.OutboundTypeOpenAIDecisions || ch.Type == outbound.OutboundTypeOpenAIModeration))
	if audit {
		wire, ok := relay.ResolveAuditModel(ch, name)
		if !ok {
			r.recordAttempt(ch.ID, 0, channelDisplayName(ch), name, "", dbmodel.AttemptSkipped, 0, 0, requestaudit.ReasonConfigIncomplete)
			r.result.Error = requestaudit.ReasonConfigIncomplete
			return false
		}
		return r.tryChannel(ctx, ch, wire, respectEnabled)
	}
	mapped, ok := dbmodel.ModelMappingLookup(ch.ModelMapping, name)
	if !ok {
		return r.tryChannel(ctx, ch, name, respectEnabled)
	}
	if !r.relayOutbound || isImageTestEndpoint(endpoint) || isSystemOneTestEndpoint(endpoint) || ch.Type == outbound.OutboundTypeSystemOne {
		return r.tryChannel(ctx, ch, mapped, respectEnabled)
	}

	// Direct relay dispatch maps its own inbound body. Feed it the client name
	// and correct only this call's result metadata, never the channel mapping.
	start := len(r.result.Attempts)
	success := r.tryChannel(ctx, ch, name, respectEnabled)
	for i := start; i < len(r.result.Attempts); i++ {
		r.result.Attempts[i].ModelName = mapped
	}
	if success {
		r.result.UpstreamModel = mapped
	}
	return success
}

func resolveTimeoutSeconds(req dbmodel.ModelTestRequest, endpoint testEndpoint) int {
	timeout := req.TimeoutSeconds
	if timeout <= 0 {
		timeout = defaultTimeoutSeconds
		if endpoint.name == "anthropic_messages" {
			timeout = defaultAnthropicMessagesTimeoutSeconds
		}
	}
	if timeout > maxTimeoutSeconds {
		timeout = maxTimeoutSeconds
	}
	return timeout
}

func normalizeModels(req dbmodel.ModelTestRequest) []string {
	seen := make(map[string]struct{})
	models := make([]string, 0, len(req.Models)+1)
	appendModel := func(value string) {
		name := strings.TrimSpace(value)
		if name == "" {
			return
		}
		key := strings.ToLower(name)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		models = append(models, name)
	}

	appendModel(req.Model)
	for _, modelName := range req.Models {
		appendModel(modelName)
	}
	return models
}
