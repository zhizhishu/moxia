package modeltest

import (
	"context"
	"fmt"
	"strings"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	transformermodel "github.com/zhizhishu/moxia/internal/transformer/model"
)

func normalizeEndpoint(value string) (testEndpoint, error) {
	name := strings.ToLower(strings.TrimSpace(value))
	name = strings.NewReplacer("-", "_", "/", "_").Replace(name)
	if name == "" || name == "chat" || name == "openai" || name == "openai_chat_completions" {
		name = "openai_chat"
	}

	switch name {
	case "openai_chat":
		return testEndpoint{
			name:      "openai_chat",
			apiFormat: transformermodel.APIFormatOpenAIChatCompletion,
			inbound:   inbound.InboundTypeOpenAIChat,
			path:      func(string) string { return "/v1/chat/completions" },
		}, nil
	case "openai_responses", "responses":
		return testEndpoint{
			name:      "openai_responses",
			apiFormat: transformermodel.APIFormatOpenAIResponse,
			inbound:   inbound.InboundTypeOpenAIResponse,
			path:      func(string) string { return "/v1/responses" },
		}, nil
	case "anthropic_messages", "messages", "claude":
		return testEndpoint{
			name:      "anthropic_messages",
			apiFormat: transformermodel.APIFormatAnthropicMessage,
			inbound:   inbound.InboundTypeAnthropic,
			path:      func(string) string { return "/v1/messages" },
		}, nil
	case embeddingTestEndpointName, "embeddings":
		return testEndpoint{
			name:      embeddingTestEndpointName,
			apiFormat: transformermodel.APIFormatOpenAIEmbedding,
			inbound:   inbound.InboundTypeOpenAIEmbedding,
			path:      func(string) string { return "/v1/embeddings" },
		}, nil
	case imageGenerationTestEndpointName, "images", "images_generations", "openai_images":
		return testEndpoint{
			name:      imageGenerationTestEndpointName,
			apiFormat: transformermodel.APIFormatOpenAIImageGeneration,
			// images 没有独立的 inbound 类型：这个字段只在 testChannelKey 的
			// ApplyChannelWireHeaders 里用，而图片分支根本不走那里（转发由 relay
			// 的 ImagesHandler 负责）。填 OpenAI 家族里的 chat 值只是为了不留零值陷阱。
			inbound: inbound.InboundTypeOpenAIChat,
			path:    func(string) string { return "/v1/images/generations" },
		}, nil
	case streamImageGenerationTestEndpointName, "images_stream", "images_generations_stream", "openai_images_stream":
		// 流式出图与上面的非流式图片端点打**同一个**上游地址，差别只在请求体多一个
		// "stream":true 与下游侧的判定口径（累积 SSE 帧判图，见 image_stream_channel.go）。
		return testEndpoint{
			name:      streamImageGenerationTestEndpointName,
			apiFormat: transformermodel.APIFormatOpenAIImageGeneration,
			// 同非流式：这个字段不参与图片分支，填 chat 值只为不留零值陷阱。
			inbound: inbound.InboundTypeOpenAIChat,
			path:    func(string) string { return "/v1/images/generations" },
		}, nil
	case customTestEndpointName:
		// The verbatim custom-channel endpoint. It names no path of its own: the
		// request goes to the channel's stored full URL, so the path the operator
		// sees comes from the built request (result.UpstreamPath), not from here.
		return testEndpoint{
			name:      customTestEndpointName,
			apiFormat: transformermodel.APIFormatOpenAIChatCompletion,
			inbound:   inbound.InboundTypeOpenAIChat,
			path:      func(string) string { return "" },
		}, nil
	case "systemone":
		return testEndpoint{
			name:      "systemone",
			apiFormat: transformermodel.APIFormatOpenAIChatCompletion,
			inbound:   inbound.InboundTypeOpenAIChat,
			path:      func(string) string { return "/v1/systemone" },
		}, nil
	case decisionsTestEndpointName, "decisions":
		// 显式审计端点：Decisions 不是聊天形状（{model,input,questions} ->
		// {answers}），出站由 audit_endpoint_probe.go 的专用探针负责；这里
		// 只登记端点名/路径，好让 result.request_endpoint 与转发日志记的是
		// 操作者真正选的那一个，而不是回落成 chat。
		return testEndpoint{
			name:      decisionsTestEndpointName,
			apiFormat: transformermodel.APIFormatOpenAIChatCompletion,
			inbound:   inbound.InboundTypeOpenAIChat,
			path:      func(string) string { return "/v1/decisions" },
		}, nil
	case moderationTestEndpointName, "moderations", "moderation":
		// 同上：Moderations 的协议是 {model,input} -> {results}。
		return testEndpoint{
			name:      moderationTestEndpointName,
			apiFormat: transformermodel.APIFormatOpenAIChatCompletion,
			inbound:   inbound.InboundTypeOpenAIChat,
			path:      func(string) string { return "/v1/moderations" },
		}, nil
	case "gemini_generate_content", "gemini":
		return testEndpoint{
			name:      "gemini_generate_content",
			apiFormat: transformermodel.APIFormatGeminiContents,
			inbound:   inbound.InboundTypeGemini,
			path: func(modelName string) string {
				return fmt.Sprintf("/v1beta/models/%s:generateContent", modelName)
			},
		}, nil
	default:
		return testEndpoint{}, fmt.Errorf("unsupported endpoint %q", value)
	}
}

func selectRoute(ctx context.Context, apiKeyID int, accessPlanSlug string, requestModel string) (routeSelection, error) {
	plan, err := op.AccessPlanSelect(apiKeyID, accessPlanSlug, ctx)
	if err != nil {
		return routeSelection{}, err
	}

	var originalRule *dbmodel.AccessRouteRule
	for _, candidate := range modelTestRouteCandidates(requestModel) {
		if plan != nil {
			group, rule, ok, err := op.AccessPlanGroupForModel(plan, candidate, ctx)
			if err != nil {
				return routeSelection{}, err
			}
			if rule != nil && strings.EqualFold(strings.TrimSpace(candidate), strings.TrimSpace(requestModel)) {
				originalRule = rule
			}
			if ok {
				return routeSelection{
					group:     group,
					plan:      plan,
					rule:      rule,
					routeUsed: true,
				}, nil
			}
			if rule != nil && strings.EqualFold(strings.TrimSpace(candidate), strings.TrimSpace(requestModel)) && rule.FallbackMode == dbmodel.AccessRouteFallbackNone {
				return routeSelection{plan: plan, rule: rule}, fmt.Errorf("route for %q has no enabled targets", requestModel)
			}
		}

		group, err := op.GroupGetEnabledMap(candidate, ctx)
		if err == nil {
			return routeSelection{
				group: group,
				plan:  plan,
				rule:  originalRule,
			}, nil
		}
	}
	return routeSelection{plan: plan, rule: originalRule}, fmt.Errorf("model %q not found in route or group", requestModel)
}

func modelTestRouteCandidates(requestModel string) []string {
	candidates := []string{requestModel}
	candidates = append(candidates, transformermodel.AnthropicModelAliasCandidates(requestModel)...)
	seen := map[string]bool{}
	result := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" {
			continue
		}
		key := strings.ToLower(candidate)
		if seen[key] {
			continue
		}
		seen[key] = true
		result = append(result, candidate)
	}
	return result
}

func shouldFallbackToGroup(selection routeSelection) bool {
	return selection.routeUsed &&
		selection.rule != nil &&
		selection.rule.FallbackMode != dbmodel.AccessRouteFallbackNone
}

func (r *modelRunner) applyRouteMetadata(selection routeSelection) {
	r.result.RouteUsed = selection.routeUsed
	r.result.GroupName = selection.group.Name
	if selection.plan != nil {
		r.result.AccessPlanID = selection.plan.ID
		r.result.AccessPlanSlug = selection.plan.Slug
		r.result.AccessPlanName = selection.plan.DisplayName
	}
}

func (r *modelRunner) trySelection(ctx context.Context, selection routeSelection) bool {
	group := selection.group
	candidates := balancer.GetBalancer(group.Mode).Candidates(group.Items)
	if len(candidates) == 0 {
		r.recordAttempt(0, 0, "", "", "", dbmodel.AttemptSkipped, 0, 0, "no route candidates")
		return false
	}

	for _, item := range candidates {
		channel, err := op.ChannelGet(item.ChannelID, ctx)
		if err != nil {
			r.recordAttempt(item.ChannelID, 0, fmt.Sprintf("channel_%d", item.ChannelID), item.ModelName, "", dbmodel.AttemptSkipped, 0, 0, err.Error())
			continue
		}
		modelName := item.ModelName
		if mapped, ok := channel.ModelMapping[modelName]; ok && mapped != "" {
			modelName = mapped
		}
		if r.tryChannel(ctx, channel, modelName, true) {
			return true
		}
	}
	return false
}
