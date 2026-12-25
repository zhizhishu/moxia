package openai

import (
	"encoding/json"
	"strings"

	"github.com/samber/lo"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// Conversion functions

func ConvertToResponsesRequest(req *model.InternalLLMRequest) *ResponsesRequest {
	result := &ResponsesRequest{
		Model:                req.Model,
		KeyOrder:             append([]string(nil), req.ResponsesKeyOrder...),
		Temperature:          req.Temperature,
		TopP:                 req.TopP,
		SafetyIdentifier:     req.SafetyIdentifier,
		Stream:               req.Stream,
		Store:                req.Store,
		ServiceTier:          req.ServiceTier,
		User:                 req.User,
		PromptCacheKey:       req.PromptCacheKey,
		PromptCacheRetention: req.PromptCacheRetention,
		PromptCacheOptions:   cloneRawMessage(req.PromptCacheOptions),
		PreviousResponseID:   req.PreviousResponseID,
		Metadata:             req.Metadata,
		ClientMetadata:       cloneRawMessage(req.ClientMetadata),
		MaxOutputTokens:      req.MaxCompletionTokens,
		ParallelToolCalls:    req.ParallelToolCalls,
		Include:              append([]string(nil), req.Include...),
	}

	// Convert instructions from system messages
	result.Instructions = convertInstructionsFromMessages(req.Messages)

	// Convert input from messages
	result.Input = convertInputFromMessages(req.Messages)

	// Convert tools
	if len(req.Tools) > 0 {
		// Preserve Chat's non-strict default across the protocol boundary. Native
		// Responses tools (including raw overrides) retain the caller's choice.
		defaultNonStrict := req.RawAPIFormat == model.APIFormatOpenAIChatCompletion && len(req.ResponsesToolsRaw) == 0
		result.Tools = convertToolsToResponses(req.Tools, defaultNonStrict)
		result.ToolsPresent = true
	}

	// Convert tool choice
	if req.ToolChoice != nil {
		result.ToolChoice = convertToolChoiceToResponses(req.ToolChoice)
	}

	// Convert text options. Chat's json_schema wrapper (name/description/strict/
	// schema) is unwrapped into the native Responses text.format fields.
	if req.ResponseFormat != nil {
		result.Text = &ResponsesTextOptions{
			Format: responsesTextFormatFromResponseFormat(req.ResponseFormat),
		}
	}

	// Convert reasoning. Summary is carried through faithfully when the client set it.
	// The real Codex CLI 0.145.0 (captured 2026-09-02 via forward_capture_proxy) sends
	// reasoning={context,effort} WITHOUT summary — Octopus no longer injects a default.
	// Context must also materialize a reasoning object ON ITS OWN: the upstream ties
	// reasoning.context="all_turns" to the codex Lite header rather than to reasoning being
	// requested, so a codex turn with no effort/summary at all still has to carry it.
	if req.ReasoningEffort != "" || req.ReasoningSummary != "" || req.ReasoningContext != "" || req.ReasoningBudget != nil {
		result.Reasoning = &ResponsesReasoning{
			Effort:    req.ReasoningEffort,
			Summary:   req.ReasoningSummary,
			Context:   req.ReasoningContext,
			MaxTokens: req.ReasoningBudget,
		}
	}

	applyRawResponsesRequestFields(req, result)

	return result
}

func applyRawResponsesRequestFields(req *model.InternalLLMRequest, result *ResponsesRequest) {
	if req == nil || result == nil || !hasRawResponsesRequestFields(req) {
		return
	}
	if req.ResponsesInstructions != nil {
		result.Instructions = *req.ResponsesInstructions
	}
	if len(req.ResponsesInputRaw) > 0 {
		// Drop ids octopus itself poisoned older histories with (legacy "item_" prefix):
		// strict upstreams 400 on a replayed input item whose id has the wrong per-type
		// prefix. Valid ids (msg_/fc_/rs_/ig_, i.e. all genuine-backend ids) are untouched.
		inputRaw := cloneRawMessage(req.ResponsesInputRaw)
		if sanitized, changed := sanitizeResponsesInputItemIDsRaw(inputRaw); changed {
			inputRaw = sanitized
		}
		result.Input = ResponsesInput{Raw: inputRaw}
	}
	if len(req.ResponsesToolsRaw) > 0 {
		result.Tools = make([]ResponsesTool, 0, len(req.ResponsesToolsRaw))
		for _, raw := range req.ResponsesToolsRaw {
			if len(raw) == 0 {
				continue
			}
			result.Tools = append(result.Tools, ResponsesTool{Raw: cloneRawMessage(raw)})
		}
		result.ToolsPresent = true
	} else if req.ResponsesToolsPresent && len(req.Tools) == 0 {
		result.Tools = make([]ResponsesTool, 0)
		result.ToolsPresent = true
	}
	if len(req.ResponsesToolChoiceRaw) > 0 {
		result.ToolChoice = &ResponsesToolChoice{Raw: cloneRawMessage(req.ResponsesToolChoiceRaw)}
	}
	if len(req.ResponsesTextRaw) > 0 {
		result.Text = &ResponsesTextOptions{Raw: cloneRawMessage(req.ResponsesTextRaw)}
	}
}

func hasRawResponsesRequestFields(req *model.InternalLLMRequest) bool {
	if req == nil {
		return false
	}
	return req.RawAPIFormat == model.APIFormatOpenAIResponse ||
		req.ResponsesInstructions != nil ||
		len(req.ResponsesInputRaw) > 0 ||
		len(req.ResponsesToolsRaw) > 0 ||
		req.ResponsesToolsPresent ||
		len(req.ResponsesToolChoiceRaw) > 0 ||
		len(req.ResponsesTextRaw) > 0
}

func cloneRawMessage(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	out := make([]byte, len(raw))
	copy(out, raw)
	return out
}

func responsesTextFormatFromResponseFormat(rf *model.ResponseFormat) *ResponsesTextFormat {
	if rf == nil {
		return nil
	}
	format := &ResponsesTextFormat{Type: rf.Type}
	if rf.Type == "json_schema" && len(rf.JSONSchema) > 0 {
		var wrapper struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Strict      *bool           `json:"strict"`
			Schema      json.RawMessage `json:"schema"`
		}
		if err := json.Unmarshal(rf.JSONSchema, &wrapper); err == nil &&
			(len(wrapper.Schema) > 0 || wrapper.Name != "" || wrapper.Description != "" || wrapper.Strict != nil) {
			format.Name = wrapper.Name
			format.Description = wrapper.Description
			format.Strict = wrapper.Strict
			format.Schema = wrapper.Schema
			return format
		}
		format.Schema = rf.JSONSchema
		return format
	}
	format.Schema = rf.JSONSchema
	return format
}

func convertInstructionsFromMessages(msgs []model.Message) string {
	var instructions []string
	for _, msg := range msgs {
		if msg.Role != "system" && msg.Role != "developer" {
			continue
		}
		if msg.Content.Content != nil {
			instructions = append(instructions, *msg.Content.Content)
		}
		if len(msg.Content.MultipleContent) > 0 {
			var sb strings.Builder
			for _, p := range msg.Content.MultipleContent {
				if p.Type == "text" && p.Text != nil {
					if sb.Len() > 0 {
						sb.WriteString("\n")
					}
					sb.WriteString(*p.Text)
				}
			}
			if sb.Len() > 0 {
				instructions = append(instructions, sb.String())
			}
		}
	}
	return strings.Join(instructions, "\n")
}

func convertInputFromMessages(msgs []model.Message) ResponsesInput {
	if len(msgs) == 0 {
		return ResponsesInput{}
	}

	var items []ResponsesItem
	for _, msg := range msgs {
		switch msg.Role {
		case "system", "developer":
			continue
		case "user":
			items = append(items, convertUserMessageToResponses(msg))
		case "assistant":
			items = append(items, convertAssistantMessageToResponses(msg)...)
		case "tool":
			items = append(items, convertToolMessageToResponses(msg))
		}
	}

	return ResponsesInput{Items: items}
}

func convertUserMessageToResponses(msg model.Message) ResponsesItem {
	var contentItems []ResponsesItem

	if msg.Content.Content != nil {
		contentItems = append(contentItems, ResponsesItem{
			Type: "input_text",
			Text: msg.Content.Content,
		})
	} else {
		for _, p := range msg.Content.MultipleContent {
			switch p.Type {
			case "text":
				if p.Text != nil {
					contentItems = append(contentItems, ResponsesItem{
						Type: "input_text",
						Text: p.Text,
					})
				}
			case "image_url":
				if p.ImageURL != nil {
					contentItems = append(contentItems, ResponsesItem{
						Type:     "input_image",
						ImageURL: &p.ImageURL.URL,
						Detail:   p.ImageURL.Detail,
					})
				}
			case "file":
				if fileItem := convertFileToInputFile(p); fileItem != nil {
					contentItems = append(contentItems, *fileItem)
				}
			case "input_audio":
				if audioItem := convertAudioToInputAudio(p); audioItem != nil {
					contentItems = append(contentItems, *audioItem)
				}
			}
		}
	}

	return ResponsesItem{
		Type:    "message",
		Role:    msg.Role,
		Content: &ResponsesInput{Items: contentItems},
	}
}

// convertFileToInputFile rebuilds the internal "file" content part into a Codex
// / OpenAI Responses `input_file` item, mirroring the input_image handling. It
// preserves base64 data, remote url, file id and filename. Returns nil when the
// part carries no usable file reference.
func convertFileToInputFile(p model.MessageContentPart) *ResponsesItem {
	if p.File == nil {
		return nil
	}
	file := p.File

	item := &ResponsesItem{Type: "input_file"}
	has := false
	if file.Filename != "" {
		item.Filename = &file.Filename
		has = true
	}
	if file.FileData != "" {
		data := file.FileData
		item.FileData = &data
		has = true
	}
	if file.FileURL != "" {
		url := file.FileURL
		item.FileURL = &url
		has = true
	}
	if file.FileID != "" {
		id := file.FileID
		item.FileID = &id
		has = true
	}
	if !has {
		return nil
	}
	return item
}

// convertAudioToInputAudio rebuilds the internal "input_audio" content part into
// an OpenAI Responses `input_audio` item, mirroring the input_image / input_file
// handling. Internal audio (carried as model.Audio by chat / gemini inbounds)
// holds base64 data and a format; without this the audio is silently dropped on
// the way out to a Responses upstream. Returns nil when no audio data is present.
func convertAudioToInputAudio(p model.MessageContentPart) *ResponsesItem {
	if p.Audio == nil || p.Audio.Data == "" {
		return nil
	}
	return &ResponsesItem{
		Type: "input_audio",
		InputAudio: &ResponsesInputAudio{
			Data:   p.Audio.Data,
			Format: p.Audio.Format,
		},
	}
}

func convertAssistantMessageToResponses(msg model.Message) []ResponsesItem {
	var items []ResponsesItem

	// Only emit reasoning.encrypted_content when the signature is an OpenAI-encrypted one
	// this path owns (strip the source tag). A foreign/untagged blob (Gemini thoughtSignature,
	// Anthropic thinking/redacted, or an internal tag) must never be sent as encrypted_content
	// — the upstream would reject it — so it degrades to a summary-only reasoning item instead.
	// Mirrors codexAssistantItems' gate.
	if raw, ok := model.OpenAIEncryptedContent(msg.ReasoningSignature); ok && strings.TrimSpace(raw) != "" {
		encrypted := raw
		item := ResponsesItem{
			Type:             "reasoning",
			EncryptedContent: &encrypted,
		}
		if text := strings.TrimSpace(msg.GetReasoningContent()); text != "" {
			item.Summary = []ResponsesReasoningSummary{{
				Type: "summary_text",
				Text: text,
			}}
		}
		items = append(items, item)
	} else if text := strings.TrimSpace(msg.GetReasoningContent()); text != "" {
		items = append(items, ResponsesItem{
			Type: "reasoning",
			Summary: []ResponsesReasoningSummary{{
				Type: "summary_text",
				Text: text,
			}},
		})
	}

	// Handle tool calls
	for _, tc := range msg.ToolCalls {
		// A custom (freeform) tool call must be re-emitted as a custom_tool_call
		// carrying its freeform payload in `input`, not a function_call carrying
		// `arguments`; the internal marker (model.ToolCallTypeCustom) is the only
		// signal that survives, and a codex upstream that registered a custom tool
		// rejects a function_call in its place. Mirror the response-reading path
		// (the custom_tool_call case in convertToLLMResponseFromResponses).
		if tc.Type == model.ToolCallTypeCustom {
			items = append(items, ResponsesItem{
				Type:      "custom_tool_call",
				CallID:    tc.ID,
				Name:      tc.Function.Name,
				Namespace: tc.Function.Namespace,
				Input:     tc.Function.Arguments,
			})
			continue
		}
		items = append(items, ResponsesItem{
			Type:      "function_call",
			CallID:    tc.ID,
			Name:      tc.Function.Name,
			Namespace: tc.Function.Namespace,
			Arguments: tc.Function.Arguments,
		})
	}

	// Handle content
	var contentItems []ResponsesItem
	if msg.Content.Content != nil {
		contentItems = append(contentItems, ResponsesItem{
			Type: "output_text",
			Text: msg.Content.Content,
		})
	} else {
		for _, p := range msg.Content.MultipleContent {
			if p.Type == "text" && p.Text != nil {
				contentItems = append(contentItems, ResponsesItem{
					Type: "output_text",
					Text: p.Text,
				})
			}
		}
	}

	if len(contentItems) > 0 {
		items = append(items, ResponsesItem{
			Type:    "message",
			Role:    msg.Role,
			Status:  lo.ToPtr("completed"),
			Content: &ResponsesInput{Items: contentItems},
			// Preserve a carried phase (e.g. "commentary") on the rebuilt input
			// message item so the client's replayed history round-trips it.
			Phase: msg.ResponsesPhase,
		})
	}

	return items
}

// convertToolMessageToResponses rebuilds one internal tool message onto a
// Responses `function_call_output` item.
//
// A string tool result keeps its prior shape: `output` is the plain string the
// client/upstream sent (`content: "..."` on the internal model). Only an explicit
// content-part array is expanded into `output: [{type:"input_text"|"input_image"|
// "input_file"}]`, so a text-only array keeps byte-identical behaviour to the old
// text-only loop while image/file tool results survive instead of being dropped
// (see ConvertToolOutputContentItems).
func convertToolMessageToResponses(msg model.Message) ResponsesItem {
	var output ResponsesInput

	if msg.Content.Content != nil {
		output.Text = msg.Content.Content
	} else if items := ConvertToolOutputContentItems(msg.Content.MultipleContent); len(items) > 0 {
		output.Items = items
	}

	if output.Text == nil && len(output.Items) == 0 {
		output.Text = lo.ToPtr("")
	}

	return ResponsesItem{
		Type:   "function_call_output",
		CallID: lo.FromPtr(msg.ToolCallID),
		Output: &output,
	}
}

func convertToolsToResponses(tools []model.Tool, defaultNonStrict bool) []ResponsesTool {
	result := make([]ResponsesTool, 0, len(tools))
	for _, tool := range tools {
		switch tool.Type {
		case "function":
			rt := ResponsesTool{
				Type:        "function",
				Name:        tool.Function.Name,
				Description: tool.Function.Description,
				Strict:      tool.Function.Strict,
			}
			if rt.Strict == nil && defaultNonStrict {
				rt.Strict = lo.ToPtr(false)
			}
			if len(tool.Function.Parameters) > 0 {
				var params map[string]any
				if err := json.Unmarshal(tool.Function.Parameters, &params); err == nil {
					rt.Parameters = params
				}
			}
			result = append(result, rt)
		case "image_generation":
			rt := ResponsesTool{
				Type: "image_generation",
			}
			if image := tool.ImageGeneration; image != nil {
				rt.Model = image.Model
				rt.Action = image.Action
				rt.Complexity = image.Complexity
				rt.FrameCount = image.FrameCount
				rt.FrameDurationMs = image.FrameDurationMs
				rt.SVG = append(json.RawMessage(nil), image.SVG...)
				rt.Background = image.Background
				rt.InputFidelity = image.InputFidelity
				rt.InputImageMask = image.InputImageMask
				rt.Moderation = image.Moderation
				rt.OutputFormat = image.OutputFormat
				rt.Quality = image.Quality
				rt.Size = image.Size
				rt.OutputCompression = image.OutputCompression
				rt.PartialImages = image.PartialImages
				rt.Watermark = image.Watermark
			}
			result = append(result, rt)
		}
	}
	return result
}

func convertToolChoiceToResponses(tc *model.ToolChoice) *ResponsesToolChoice {
	if tc == nil {
		return nil
	}

	result := &ResponsesToolChoice{}
	if tc.ToolChoice != nil {
		result.Mode = tc.ToolChoice
	} else if tc.NamedToolChoice != nil {
		toolType := strings.ToLower(strings.TrimSpace(tc.NamedToolChoice.Type))
		if toolType == "" || toolType == "tool" {
			toolType = "function"
		}
		name := strings.TrimSpace(tc.NamedToolChoice.Function.Name)
		if toolType == "function" && name == "" {
			return nil
		}
		result.Type = &toolType
		if name != "" {
			result.Name = &name
		}
	}
	return result
}
