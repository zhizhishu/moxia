package modeltest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
)

func resolveRequestIdentity(ctx context.Context, req *dbmodel.ModelTestRequest) (requestIdentity, error) {
	var identity requestIdentity
	if req == nil {
		return identity, nil
	}

	if req.UserID > 0 {
		if _, err := op.UserGet(req.UserID); err != nil {
			return identity, fmt.Errorf("user not found")
		}
		identity.userID = req.UserID
	}

	if req.APIKeyID > 0 {
		apiKey, err := op.APIKeyGet(req.APIKeyID, ctx)
		if err != nil {
			return identity, err
		}
		if req.UserID > 0 && apiKey.UserID != req.UserID {
			return identity, fmt.Errorf("API key does not belong to selected user")
		}
		req.UserID = apiKey.UserID
		identity.userID = apiKey.UserID
		identity.apiKey = &apiKey
	}

	return identity, nil
}

func addAuditLog(ctx context.Context, req dbmodel.ModelTestRequest, result dbmodel.ModelTestResult, identity requestIdentity) error {
	userID := identity.userID
	if userID == 0 {
		userID = req.UserID
	}
	apiKeyID := req.APIKeyID
	apiKeyName := ""
	if identity.apiKey != nil {
		apiKeyID = identity.apiKey.ID
		apiKeyName = identity.apiKey.Name
	}

	requestContent, _ := json.Marshal(map[string]any{
		"kind":             "model_test",
		"model":            result.RequestModel,
		"endpoint":         result.RequestEndpoint,
		"request_path":     result.RequestPath,
		"access_plan_slug": req.AccessPlanSlug,
		"user_id":          userID,
		"api_key_id":       apiKeyID,
		"prompt":           req.Prompt,
	})
	responseContent, _ := json.Marshal(map[string]any{
		"status":           modelTestStatus(result.Success),
		"status_code":      result.StatusCode,
		"upstream_model":   result.UpstreamModel,
		"upstream_path":    result.UpstreamPath,
		"latency_ms":       result.DurationMs,
		"attempts":         len(result.Attempts),
		"input_tokens":     result.InputTokens,
		"output_tokens":    result.OutputTokens,
		"response_preview": result.ResponsePreview,
		"error":            result.Error,
		"error_code":       result.ErrorCode,
	})

	relayLog := dbmodel.RelayLog{
		UserID:            userID,
		APIKeyID:          apiKeyID,
		Time:              time.Now().Unix(),
		RequestEndpoint:   modelTestAuditEndpoint(result.RequestEndpoint),
		RequestPath:       result.RequestPath,
		RequestModelName:  result.RequestModel,
		RequestAPIKeyName: apiKeyName,
		ChannelId:         result.ChannelID,
		ChannelName:       result.ChannelName,
		ActualModelName:   result.UpstreamModel,
		InputTokens:       int(result.InputTokens),
		OutputTokens:      int(result.OutputTokens),
		UseTime:           result.DurationMs,
		IsStream:          result.IsStream,
		Cost:              0,
		RequestContent:    string(requestContent),
		ResponseContent:   string(responseContent),
		Error:             result.Error,
		ErrorCode:         result.ErrorCode,
		ErrorStatus:       modelTestErrorStatus(result),
		ErrorStrategy:     "model_test;billable=false;stats_counted=false",
		Attempts:          append([]dbmodel.ChannelAttempt(nil), result.Attempts...),
		TotalAttempts:     len(result.Attempts),
		AccessPlanID:      result.AccessPlanID,
		AccessPlanSlug:    result.AccessPlanSlug,
		AccessPlanName:    result.AccessPlanName,
		BillingModel:      result.RequestModel,
	}
	if user, getErr := op.UserGet(userID); getErr == nil {
		relayLog.UserName = user.Username
	}
	return op.RelayLogAdd(ctx, relayLog)
}

func modelTestStatus(success bool) string {
	if success {
		return "success"
	}
	return "failed"
}

func modelTestErrorStatus(result dbmodel.ModelTestResult) int {
	if result.Success {
		return 0
	}
	if result.StatusCode > 0 {
		return result.StatusCode
	}
	return http.StatusServiceUnavailable
}

func modelTestAuditEndpoint(endpoint string) string {
	switch strings.TrimSpace(endpoint) {
	case "openai_chat":
		return "model_test_chat"
	case "openai_responses":
		return "model_test_responses"
	case "anthropic_messages":
		return "model_test_anthropic_messages"
	case "gemini_generate_content":
		return "model_test_gemini"
	case embeddingTestEndpointName:
		return "model_test_embeddings"
	case imageGenerationTestEndpointName:
		return "model_test_images"
	case streamImageGenerationTestEndpointName:
		return "model_test_images_stream"
	case "":
		return "model_test"
	default:
		return "model_test_" + strings.NewReplacer("/", "_", "-", "_", " ", "_").Replace(strings.ToLower(endpoint))
	}
}
