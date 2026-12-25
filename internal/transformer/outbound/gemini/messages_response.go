package gemini

import (
	"encoding/json"
	"strings"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

func convertGeminiToLLMResponse(geminiResp *model.GeminiGenerateContentResponse, isStream bool) *model.InternalLLMResponse {
	resp := &model.InternalLLMResponse{
		Choices: []model.Choice{},
	}

	if isStream {
		resp.Object = "chat.completion.chunk"
	} else {
		resp.Object = "chat.completion"
	}

	// Carry the upstream self-declared model back to the relay so the audit
	// path can compare it against the model we actually sent (modelVersion is
	// the only place Gemini reports it). Blank/missing stays unset: absence of
	// a self-report must never be backfilled with the request model.
	//
	// Written to the audit-only field, NOT to resp.Model: Model is the
	// client-visible name (and the field model_mapping rewrites), so setting it
	// here would leak the upstream version into an unmapped Gemini→Chat response
	// and change the old client contract. The relay reads the audit field first
	// (relayAttempt.captureUpstreamDeclaredModel).
	if v := strings.TrimSpace(geminiResp.ModelVersion); v != "" {
		resp.UpstreamDeclaredModel = v
	}

	// Convert candidates to choices
	for _, candidate := range geminiResp.Candidates {
		choice := model.Choice{
			Index: candidate.Index,
		}

		// Convert finish reason
		if candidate.FinishReason != nil {
			reason := convertGeminiFinishReason(*candidate.FinishReason)
			choice.FinishReason = &reason
		}

		// Convert content
		if candidate.Content != nil {
			msg := &model.Message{
				Role: "assistant",
			}

			// Extract text, images and function calls from parts
			var textParts []string
			var contentParts []model.MessageContentPart
			var toolCalls []model.ToolCall
			// Gemini signs the specific part that may be replayed on the next
			// turn. Keep the first genuine upstream signature in our tagged slot
			// rather than silently discarding it after a successful response.
			var replaySignature string
			// P0-1: a single Gemini candidate can carry multiple thought:true parts
			// (thinking-chain segments). The prior `reasoningContent == nil` guard
			// kept only the first segment and dropped the rest, leaking as a
			// truncated reasoningContent. Accumulate every thought Text in order
			// via a strings.Builder and assign once after the loop.
			var reasoningContentBuilder strings.Builder
			var hasReasoning bool
			var reasoningContent *string
			var hasInlineData bool
			// thought 图是模型推理过程中的草稿：实测 4K 请求先给一张 1K 的 thought 图，
			// 再给 thought:false 的成品。它不是交付物，混进 contentParts 会让客户端同时
			// 收到草稿和成品（并且只取第一张的客户端就等于拿了 1K）。先攒着，整段一张
			// 非 thought 图都没有时才退回面积最大的一张，免得把"只吐了草稿"变成"没给图"。
			var thoughtImages []model.GeminiBlob

			for _, part := range candidate.Content.Parts {
				if replaySignature == "" && part.ThoughtSignature != "" {
					replaySignature = model.TagGeminiThoughtSignature(part.ThoughtSignature)
				}
				if part.Thought {
					// Handle thinking/reasoning content: append every thought part;
					// do NOT gate on a nil pointer (that drops all but the first).
					if part.Text != "" {
						reasoningContentBuilder.WriteString(part.Text)
						hasReasoning = true
					}
				} else if part.Text != "" {
					textParts = append(textParts, part.Text)
					// Also add to content parts for multimodal response
					text := part.Text
					contentParts = append(contentParts, model.MessageContentPart{
						Type: "text",
						Text: &text,
					})
				}
				// Handle inline data (images, audio, etc.)
				if part.InlineData != nil {
					if part.Thought {
						thoughtImages = append(thoughtImages, *part.InlineData)
					} else {
						hasInlineData = true
						contentParts = append(contentParts, geminiInlineDataContentPart(*part.InlineData))
					}
				}
				if part.FunctionCall != nil {
					argsJSON, _ := json.Marshal(part.FunctionCall.Args)
					// Index must count tool calls only; using the parts-loop idx
					// (which also covers text/thought parts) makes the streaming
					// tool_call index jump or collide when multiple part kinds
					// interleave. Use the current tool-call count instead.
					toolCallIndex := len(toolCalls)
					toolCall := model.ToolCall{
						Index: toolCallIndex,
						ID:    geminiResponseToolCallID(part.FunctionCall.ID, part.FunctionCall.Name, toolCallIndex),
						Type:  "function",
						Function: model.FunctionCall{
							Name:      part.FunctionCall.Name,
							Arguments: string(argsJSON),
						},
					}
					toolCalls = append(toolCalls, toolCall)
				}
			}

			// 整段没有任何非 thought 图时才用 thought 图保底（面积最大那张）。
			if !hasInlineData && len(thoughtImages) > 0 {
				if best := largestGeminiImageBlob(thoughtImages); best != nil {
					hasInlineData = true
					contentParts = append(contentParts, geminiInlineDataContentPart(*best))
				}
			}

			// P0-1: materialize accumulated thoughts once after the loop.
			if hasReasoning {
				s := reasoningContentBuilder.String()
				reasoningContent = &s
			}

			// Set content - use MultipleContent if we have inline data (images)
			if hasInlineData {
				msg.Content = model.MessageContent{
					MultipleContent: contentParts,
				}
			} else if len(textParts) > 0 {
				text := strings.Join(textParts, "")
				msg.Content = model.MessageContent{
					Content: &text,
				}
			}

			// Set reasoning content
			if reasoningContent != nil {
				msg.ReasoningContent = reasoningContent
			}
			if replaySignature != "" {
				msg.ReasoningSignature = &replaySignature
			}

			// Set tool calls
			if len(toolCalls) > 0 {
				msg.ToolCalls = toolCalls
				if choice.FinishReason == nil {
					reason := "tool_calls"
					choice.FinishReason = &reason
				}
			}

			if isStream {
				choice.Delta = msg
			} else {
				choice.Message = msg
			}
		}

		resp.Choices = append(resp.Choices, choice)
	}

	// An upstream prompt-level block answers with promptFeedback.blockReason and
	// an EMPTY candidates array. The loop above then never runs, so the response
	// used to ship HTTP 200 + choices: [] — the client reads that as "the model
	// said nothing" instead of "a safety policy stopped the request", and an
	// agent loop silently loses the turn. Emit one empty choice carrying
	// finish_reason=content_filter (the same value convertGeminiFinishReason
	// reports for SAFETY, and the value convertStopReason maps Anthropic's
	// "refusal" to). A missing/blank blockReason keeps the old empty-choices
	// behaviour: an absence of candidates is not by itself proof of a block.
	if len(geminiResp.Candidates) == 0 && geminiResp.PromptFeedback != nil && geminiResp.PromptFeedback.BlockReason != "" {
		reason := "content_filter"
		resp.Choices = append(resp.Choices, model.Choice{
			Index:        0,
			FinishReason: &reason,
		})
	}

	// Convert usage metadata
	if geminiResp.UsageMetadata != nil {
		usage := &model.Usage{
			PromptTokens:        int64(geminiResp.UsageMetadata.PromptTokenCount),
			CompletionTokens:    int64(geminiResp.UsageMetadata.CandidatesTokenCount),
			TotalTokens:         int64(geminiResp.UsageMetadata.TotalTokenCount),
			PromptTokensPresent: geminiResp.UsageMetadata.PromptTokenCountPresent || geminiResp.UsageMetadata.PromptTokenCount != 0,
		}
		// Gemini 的 candidatesTokenCount 与 thoughtsTokenCount 是并列两栏：思考 token
		// 从来不在 candidates 里。这是**协议的形状**，与这次到底思考了多少无关，所以
		// 即便 thoughtsTokenCount=0（甚至报文根本没写这个字段）也要打上标记——下游若按
		// “有 thoughts 明细就说明 completion 含思考”去扣，会把可见输出扣成负数。
		// 只影响本地解释（探针/落库口径），json:"-" 保证它不上线、不计费。
		usage.SeparateReasoningTokens = true
		usage.CompletionTokensReported = geminiResp.UsageMetadata.CandidateCountReported
		usage.PromptModalityTokenDetails = model.GeminiModalityDetails(geminiResp.UsageMetadata.PromptTokensDetails)
		usage.CompletionModalityTokenDetails = model.GeminiModalityDetails(geminiResp.UsageMetadata.CandidatesTokensDetails)
		for _, v := range geminiResp.UsageMetadata.CacheTokensDetails {
			if strings.EqualFold(v.Modality, "IMAGE") {
				usage.PromptModalityTokenDetails = append(usage.PromptModalityTokenDetails, model.ModalityTokenCount{Modality: "CACHED_IMAGE", TokenCount: int64(v.TokenCount)})
			}
		}

		// Add cached tokens to prompt tokens details when reported, including an
		// explicit zero, so missing and explicit-zero stay distinguishable.
		if geminiResp.UsageMetadata.CachedContentTokenCount > 0 || geminiResp.UsageMetadata.CachedContentTokenCountPresent {
			if usage.PromptTokensDetails == nil {
				usage.PromptTokensDetails = &model.PromptTokensDetails{}
			}
			usage.PromptTokensDetails.CachedTokens = int64(geminiResp.UsageMetadata.CachedContentTokenCount)
			usage.PromptTokensDetails.CachedTokensPresent = true
			usage.CacheReadInputTokensPresent = true
		}

		// Add thoughts tokens to completion tokens details if present
		if geminiResp.UsageMetadata.HasThoughtsTokenCount() {
			usage.CompletionTokensDetails = &model.CompletionTokensDetails{
				ReasoningTokens:        int64(geminiResp.UsageMetadata.ThoughtsTokenCount),
				ReasoningTokensPresent: true,
			}
		}

		resp.Usage = usage
	}

	return resp
}

// convertGeminiFinishReason maps Gemini's finishReason onto the internal enum.
//
// Every upstream termination that means "the model did NOT finish talking" must
// not be reported as "stop": a caller (especially an agent loop) reads "stop"
// as a complete answer and silently drops the step that was actually cut off.
func convertGeminiFinishReason(reason string) string {
	switch reason {
	case "STOP":
		return "stop"
	case "MAX_TOKENS":
		return "length"
	case "SAFETY", "RECITATION", "PROHIBITED_CONTENT", "IMAGE_SAFETY", "BLOCKLIST", "SPII":
		// Output suppressed by a policy filter.
		return "content_filter"
	case "MALFORMED_FUNCTION_CALL", "UNEXPECTED_TOOL_CALL":
		// The generation died on a broken call, so the reply is incomplete, but
		// it is not a policy refusal either. The signature here can only return a
		// string (no error channel) and the switch is not the place to invent a
		// new enum, so use the codebase's existing "upstream ended in error"
		// finish reason: outbound/openai/response.go emits "error" for a failed
		// response, and inbound/openai/response.go maps it to failed/incomplete
		// rather than completed. Trade-off: a chat client sees finish_reason
		// "error" rather than one of the four canonical OpenAI values; that is
		// still honest (not a completed answer) and is what the passive audit
		// treats as "unknown finish", never as a complete reply.
		return "error"
	default:
		// Genuinely unknown values keep the tolerant historical fallback.
		return "stop"
	}
}
