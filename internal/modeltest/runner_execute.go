package modeltest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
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

	runner.relayOutbound = directChannel != nil

	started := time.Now()
	if directChannel != nil {
		upstreamModel := modelName
		if mapped, ok := directChannel.ModelMapping[upstreamModel]; ok && mapped != "" {
			upstreamModel = mapped
		}
		if runner.tryChannel(ctx, directChannel, upstreamModel, false) {
			runner.result.DurationMs = int(time.Since(started).Milliseconds())
			return runner.result
		}
		if !runner.result.Success && runner.result.Error == "" {
			runner.fail(errors.New("no available channel key succeeded"))
		}
		runner.result.DurationMs = int(time.Since(started).Milliseconds())
		return runner.result
	}

	if req.ChannelID > 0 {
		channel, err := op.ChannelGet(req.ChannelID, ctx)
		if err != nil {
			runner.fail(fmt.Errorf("channel %d not found: %w", req.ChannelID, err))
			runner.result.DurationMs = int(time.Since(started).Milliseconds())
			return runner.result
		}
		upstreamModel := modelName
		if mapped, ok := channel.ModelMapping[upstreamModel]; ok && mapped != "" {
			upstreamModel = mapped
		}
		if runner.tryChannel(ctx, channel, upstreamModel, false) {
			runner.result.DurationMs = int(time.Since(started).Milliseconds())
			return runner.result
		}
		if !runner.result.Success && runner.result.Error == "" {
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
