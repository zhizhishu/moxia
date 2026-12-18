package gemini

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

func convertLLMToGeminiRequest(request *model.InternalLLMRequest) *model.GeminiGenerateContentRequest {
	geminiReq := &model.GeminiGenerateContentRequest{
		Contents: []*model.GeminiContent{},
	}

	// Convert messages
	var systemInstruction *model.GeminiContent
	toolCallNamesByID := map[string]string{}

	for _, msg := range request.Messages {
		switch msg.Role {
		case "system", "developer":
			// Collect system messages into system instruction
			if systemInstruction == nil {
				systemInstruction = &model.GeminiContent{
					Parts: []*model.GeminiPart{},
				}
			}
			if msg.Content.Content != nil {
				systemInstruction.Parts = append(systemInstruction.Parts, &model.GeminiPart{
					Text: *msg.Content.Content,
				})
			}

		case "user":
			content := &model.GeminiContent{
				Role:  "user",
				Parts: []*model.GeminiPart{},
			}
			if msg.Content.Content != nil {
				content.Parts = append(content.Parts, &model.GeminiPart{
					Text: *msg.Content.Content,
				})
			}

			if msg.Content.MultipleContent != nil {
				content.Parts = append(content.Parts, geminiPartsFromMultipleContent(msg.Content.MultipleContent)...)
			}

			content.RestoreImageMetadata(request.TransformerMetadata, msg.MessageIndex)
			geminiReq.Contents = append(geminiReq.Contents, content)

		case "assistant":
			content := &model.GeminiContent{
				Role:  "model",
				Parts: []*model.GeminiPart{},
			}
			// Re-emit reasoning as a leading thought part (mirrors the inbound
			// thought->ReasoningContent map) so a thought-only assistant turn is not
			// dropped on replay. It must precede the text / functionCall parts.
			if reasoning := msg.GetReasoningContent(); reasoning != "" {
				content.Parts = append(content.Parts, &model.GeminiPart{
					Text:    reasoning,
					Thought: true,
				})
			}
			// Handle text content
			if msg.Content.Content != nil && *msg.Content.Content != "" {
				textPart := &model.GeminiPart{
					Text: *msg.Content.Content,
				}
				// Gemini 4 requires round-tripped signatures on earlier final
				// text turns as well as functionCall turns. Never re-emit a
				// foreign provider's signature into Gemini.
				if geminiFourFamily(request.Model) != "" && len(msg.ToolCalls) == 0 {
					if raw, ok := model.GeminiThoughtSignature(msg.ReasoningSignature); ok {
						textPart.ThoughtSignature = raw
					}
				}
				content.Parts = append(content.Parts, textPart)
			}
			// Handle multimodal content (e.g. images from prior image-generation
			// turns) so multi-turn drawing history is not silently dropped.
			if msg.Content.MultipleContent != nil {
				content.Parts = append(content.Parts, geminiPartsFromMultipleContent(msg.Content.MultipleContent)...)
			}
			// Handle tool calls
			if len(msg.ToolCalls) > 0 {
				signature := thoughtSignatureForMessage(&msg)
				if geminiFourFamily(request.Model) != "" && len(msg.ToolCalls) > 1 {
					// Legacy fallback used a sentinel on *each* parallel
					// functionCall. Gemini 4 requires the real signature on
					// the first call only; sibling calls must have none.
					if raw, ok := model.GeminiThoughtSignature(msg.ReasoningSignature); ok {
						signature = raw
					}
				}
				for index, toolCall := range msg.ToolCalls {
					if toolCall.ID != "" && toolCall.Function.Name != "" {
						toolCallNamesByID[toolCall.ID] = toolCall.Function.Name
					}
					var args map[string]interface{}
					_ = json.Unmarshal([]byte(toolCall.Function.Arguments), &args)
					callSignature := signature
					if index > 0 && geminiFourFamily(request.Model) != "" {
						callSignature = ""
					}
					content.Parts = append(content.Parts, &model.GeminiPart{
						FunctionCall: &model.GeminiFunctionCall{
							ID:   toolCall.ID,
							Name: toolCall.Function.Name,
							Args: args,
						},
						ThoughtSignature: callSignature,
					})
				}
			}
			content.RestoreImageMetadata(request.TransformerMetadata, msg.MessageIndex)
			geminiReq.Contents = append(geminiReq.Contents, content)

		case "tool":
			// Tool result: merge consecutive tool outputs into a single user content block with multiple functionResponse parts
			content := convertLLMToolResultToGeminiContent(&msg, toolCallNamesByID)
			if len(geminiReq.Contents) > 0 && geminiReq.Contents[len(geminiReq.Contents)-1].Role == "user" &&
				len(geminiReq.Contents[len(geminiReq.Contents)-1].Parts) > 0 &&
				geminiReq.Contents[len(geminiReq.Contents)-1].Parts[0].FunctionResponse != nil {
				geminiReq.Contents[len(geminiReq.Contents)-1].Parts = append(geminiReq.Contents[len(geminiReq.Contents)-1].Parts, content.Parts...)
			} else {
				geminiReq.Contents = append(geminiReq.Contents, content)
			}
		}
	}

	geminiReq.SystemInstruction = systemInstruction

	// Convert generation config
	config := &model.GeminiGenerationConfig{}
	hasConfig := false

	if request.MaxCompletionTokens != nil {
		config.MaxOutputTokens = int(*request.MaxCompletionTokens)
		hasConfig = true
	} else if request.MaxTokens != nil {
		config.MaxOutputTokens = int(*request.MaxTokens)
		hasConfig = true
	}
	// Gemini 4 ignores temperature/topP/topK. Do not forward legacy knobs
	// that the provider's migration guide explicitly asks callers to remove.
	if geminiFourFamily(request.Model) == "" && !model.IsNanoBanana3(request.Model) {
		if request.Temperature != nil {
			config.Temperature = request.Temperature
			hasConfig = true
		}
		if request.TopP != nil {
			config.TopP = request.TopP
			hasConfig = true
		}
		// TopK is stored in metadata if present.
		if topKStr, ok := request.TransformerMetadata["gemini_top_k"]; ok {
			var topK int
			fmt.Sscanf(topKStr, "%d", &topK)
			config.TopK = &topK
			hasConfig = true
		}
	}
	if request.Stop != nil && request.Stop.MultipleStop != nil {
		config.StopSequences = request.Stop.MultipleStop
		hasConfig = true
	} else if request.Stop != nil && request.Stop.Stop != nil {
		config.StopSequences = []string{*request.Stop.Stop}
		hasConfig = true
	}

	// Prefer an explicit ReasoningBudget (e.g. round-tripped from a Gemini
	// thinkingConfig.thinkingBudget on the inbound side) over the coarse
	// ReasoningEffort mapping so the original budget is preserved.
	if geminiThreeOrFour(request.Model) {
		// Gemini 3: passing both level and budget returns 400; the legacy
		// budget may also intermittently fail. Gemini 4: any budget is 400.
		// Keep numeric budgets only for legacy Gemini 2.x/other adapters.
		if level := modernGeminiThinkingLevel(request.ReasoningEffort, request.ReasoningBudget, request.Model); level != "" {
			config.ThinkingConfig = &model.GeminiThinkingConfig{
				ThinkingLevel:   level,
				IncludeThoughts: includeThoughtsFromRequest(request),
			}
			hasConfig = true
		}
	} else if request.ReasoningBudget != nil {
		budget := int32(*request.ReasoningBudget)
		config.ThinkingConfig = &model.GeminiThinkingConfig{
			ThinkingBudget:  &budget,
			IncludeThoughts: includeThoughtsFromRequest(request),
			ThinkingLevel:   geminiThinkingLevel(request.ReasoningEffort),
		}
		hasConfig = true
	} else if request.ReasoningEffort != "" {
		// Only build a thinkingConfig when the effort actually maps onto a
		// budget. An unmapped effort (minimal/none/…) now yields no
		// thinkingConfig at all instead of a bogus thinkingBudget:-1.
		if budget, ok := reasoningToThinkingBudget(request.ReasoningEffort, request.Model); ok {
			config.ThinkingConfig = &model.GeminiThinkingConfig{
				ThinkingBudget:  &budget,
				IncludeThoughts: includeThoughtsFromRequest(request),
				ThinkingLevel:   geminiThinkingLevel(request.ReasoningEffort),
			}
			hasConfig = true
		}
	}

	// Gemini 2.5 supports thinkingBudget, not thinkingLevel. The legacy path
	// previously serialized both when effort was set, which is invalid.
	if config.ThinkingConfig != nil {
		name := strings.ToLower(strings.TrimSpace(request.Model))
		if index := strings.LastIndexByte(name, '/'); index >= 0 {
			name = name[index+1:]
		}
		if strings.HasPrefix(name, "gemini-2.5-") {
			config.ThinkingConfig.ThinkingLevel = ""
		}
	}

	// Convert ResponseFormat to ResponseMimeType and ResponseSchema
	if request.ResponseFormat != nil {
		switch request.ResponseFormat.Type {
		case "json_object":
			config.ResponseMimeType = "application/json"
			hasConfig = true
		case "json_schema":
			config.ResponseMimeType = "application/json"
			if schema := convertResponseFormatSchemaToGemini(request.ResponseFormat.JSONSchema); schema != nil {
				config.ResponseSchema = schema
			}
			hasConfig = true
		case "text":
			config.ResponseMimeType = "text/plain"
			hasConfig = true
		}
	}

	// Convert Modalities to ResponseModalities. Gemini/OpenRouter-compatible
	// bridges use enum-style values ("TEXT", "IMAGE"). If the client only
	// identifies image generation by model/tool name, synthesize the image
	// modalities here so Chat/Responses clients can route to Gemini image
	// channels without knowing Gemini's provider dialect.
	if len(request.Modalities) > 0 {
		convertedModalities := make([]string, len(request.Modalities))
		for i, m := range request.Modalities {
			convertedModalities[i] = geminiResponseModality(m)
		}
		config.ResponseModalities = convertedModalities
		hasConfig = true
	} else if request.IsImageGenerationRequest() {
		config.ResponseModalities = []string{"TEXT", "IMAGE"}
		hasConfig = true
	}

	if imageConfig := geminiImageConfigFromRequest(request); imageConfig != nil {
		config.ImageConfig = imageConfig
		hasConfig = true
	}

	if model.IsNanoBanana3(request.Model) {
		raw, explicit := request.TransformerMetadata["gemini_explicit_include_thoughts"]
		explicit = explicit && raw == "true"
		if explicit && config.ThinkingConfig == nil {
			config.ThinkingConfig = &model.GeminiThinkingConfig{}
			hasConfig = true
		}
		if t := config.ThinkingConfig; t != nil {
			t.IncludeThoughtsPresent = explicit
			t.IncludeThoughts = explicit && includeThoughtsFromRequest(request)
		}
		if config.ImageConfig != nil && config.ImageConfig.Task == "UPSCALE" {
			config.ThinkingConfig = nil
		}
	}
	if hasConfig {
		geminiReq.GenerationConfig = config
	}

	// Convert SafetySettings from metadata if present
	if safetyJSON, ok := request.TransformerMetadata["gemini_safety_settings"]; ok {
		var safetySettings []*model.GeminiSafetySetting
		if err := json.Unmarshal([]byte(safetyJSON), &safetySettings); err == nil {
			geminiReq.SafetySettings = safetySettings
		}
	}

	// Convert tools
	if len(request.Tools) > 0 {
		functionDeclarations := make([]*model.GeminiFunctionDeclaration, 0, len(request.Tools))

		for _, tool := range request.Tools {
			if tool.Type != "function" {
				continue
			}

			var params map[string]any
			if len(tool.Function.Parameters) > 0 {
				// Best-effort: if schema can't be parsed, we still send the declaration without parameters.
				_ = json.Unmarshal(tool.Function.Parameters, &params)
			}
			cleanGeminiSchema(params)

			functionDeclarations = append(functionDeclarations, &model.GeminiFunctionDeclaration{
				Name:        tool.Function.Name,
				Description: tool.Function.Description,
				Parameters:  params,
			})
		}

		if len(functionDeclarations) > 0 {
			geminiReq.Tools = []*model.GeminiTool{{FunctionDeclarations: functionDeclarations}}
		}
	}

	var grounding []json.RawMessage
	if raw := request.TransformerMetadata["gemini_google_search"]; raw != "" && json.Unmarshal([]byte(raw), &grounding) == nil {
		for _, g := range grounding {
			geminiReq.Tools = append(geminiReq.Tools, &model.GeminiTool{GoogleSearch: g})
		}
	}

	// Convert tool choice to Gemini toolConfig.functionCallingConfig
	if request.ToolChoice != nil {
		mode := "AUTO"
		var allowed []string

		if request.ToolChoice.ToolChoice != nil {
			switch strings.ToLower(*request.ToolChoice.ToolChoice) {
			case "auto":
				mode = "AUTO"
			case "required":
				mode = "ANY"
			case "none":
				mode = "NONE"
			}
		} else if request.ToolChoice.NamedToolChoice != nil && request.ToolChoice.NamedToolChoice.Type == "function" {
			mode = "ANY"
			if request.ToolChoice.NamedToolChoice.Function.Name != "" {
				allowed = []string{request.ToolChoice.NamedToolChoice.Function.Name}
			}
		}

		geminiReq.ToolConfig = &model.GeminiToolConfig{
			FunctionCallingConfig: &model.GeminiFunctionCallingConfig{
				Mode:                 mode,
				AllowedFunctionNames: allowed,
			},
		}
	}

	return geminiReq

}
