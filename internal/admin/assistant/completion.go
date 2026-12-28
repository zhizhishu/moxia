package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	transformermodel "github.com/zhizhishu/moxia/internal/transformer/model"
)

// Turn is one plain chat message in the admin assistant conversation.
type Turn struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Completion is the visible answer and upstream-reported token usage.
type Completion struct {
	Reply        string `json:"reply"`
	InputTokens  int64  `json:"input_tokens"`
	OutputTokens int64  `json:"output_tokens"`
}

// assistantCompletionTimeout bounds the channel lookup and the upstream turn.
const assistantCompletionTimeout = 120 * time.Second

const assistantUserAgent = "moxia-admin-assistant/1.0"

// Static errors keep upstream error bodies, URLs, and credentials out of responses.
var (
	errCompletionFailed    = errors.New("assistant completion failed")
	errInvalidConversation = errors.New("assistant conversation is invalid")
	errReplyEmpty          = errors.New("assistant reply was empty")
	errReplyTruncated      = errors.New("assistant reply was truncated")
	errReplyIncomplete     = errors.New("assistant reply was incomplete")
	errToolCallRejected    = errors.New("assistant reply requested tool execution")
)

type chatCompletionSender func(ctx context.Context, channel dbmodel.Channel, modelName, system string, turns []Turn) (Completion, error)

type assistantChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type assistantChatRequest struct {
	Model     string                 `json:"model"`
	Stream    bool                   `json:"stream"`
	Messages  []assistantChatMessage `json:"messages"`
	MaxTokens int                    `json:"max_tokens"`
}

// Complete sends one ordinary, non-streaming chat turn through the fixed
// channel's existing internal relay test entry. It re-reads the latest channel,
// validates the model against that channel's served whitelist, and never
// returns upstream error text, URLs, or credentials.
func Complete(ctx context.Context, channelID int, modelName, system string, turns []Turn) (Completion, error) {
	return complete(ctx, channelID, modelName, system, turns, relayChatCompletion)
}

func complete(ctx context.Context, channelID int, modelName, system string, turns []Turn, send chatCompletionSender) (Completion, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if channelID <= 0 {
		return Completion{}, ErrTargetUnavailable
	}
	if send == nil {
		return Completion{}, errCompletionFailed
	}
	ctx, cancel := context.WithTimeout(ctx, assistantCompletionTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return Completion{}, err
	}
	channel, err := op.ChannelGet(channelID, ctx)
	if err != nil || channel == nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return Completion{}, ctxErr
		}
		return Completion{}, ErrTargetUnavailable
	}
	if channel.ID != channelID || !assistantChannelUsable(*channel) {
		return Completion{}, ErrTargetUnavailable
	}
	requestModel, ok := assistantResolveRequestModel(*channel, modelName)
	if !ok {
		return Completion{}, ErrTargetUnavailable
	}
	if err := validateAssistantConversation(turns); err != nil {
		return Completion{}, err
	}
	if err := ctx.Err(); err != nil {
		return Completion{}, err
	}
	completion, err := send(ctx, *channel, requestModel, system, turns)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return Completion{}, ctxErr
		}
		return Completion{}, sanitizeCompletionError(err)
	}
	if err := ctx.Err(); err != nil {
		return Completion{}, err
	}
	return completion, nil
}

func validateAssistantConversation(turns []Turn) error {
	if len(turns) == 0 {
		return errInvalidConversation
	}
	hasUser := false
	for _, turn := range turns {
		role := strings.ToLower(strings.TrimSpace(turn.Role))
		switch role {
		case "user", "assistant":
		default:
			return errInvalidConversation
		}
		if strings.TrimSpace(turn.Content) == "" {
			return errInvalidConversation
		}
		if role == "user" {
			hasUser = true
		}
	}
	if !hasUser {
		return errInvalidConversation
	}
	return nil
}

func sanitizeCompletionError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrTargetUnavailable):
		return ErrTargetUnavailable
	case errors.Is(err, errCompletionFailed):
		return errCompletionFailed
	case errors.Is(err, errInvalidConversation):
		return errInvalidConversation
	case errors.Is(err, errReplyEmpty):
		return errReplyEmpty
	case errors.Is(err, errReplyTruncated):
		return errReplyTruncated
	case errors.Is(err, errReplyIncomplete):
		return errReplyIncomplete
	case errors.Is(err, errToolCallRejected):
		return errToolCallRejected
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	default:
		return errCompletionFailed
	}
}

func buildChatCompletionBody(modelName, system string, turns []Turn) ([]byte, error) {
	messages := make([]assistantChatMessage, 0, len(turns)+1)
	if strings.TrimSpace(system) != "" {
		messages = append(messages, assistantChatMessage{Role: "system", Content: system})
	}
	for _, turn := range turns {
		messages = append(messages, assistantChatMessage{
			Role:    strings.ToLower(strings.TrimSpace(turn.Role)),
			Content: turn.Content,
		})
	}
	body := assistantChatRequest{Model: modelName, Stream: false, Messages: messages, MaxTokens: 4096}
	return json.Marshal(body)
}

// relayChatCompletion always enters through the OpenAI Chat inbound shape and
// lets the relay's outbound adapters handle every chat channel type, so the
// assistant does not duplicate protocol-specific request builders.
func relayChatCompletion(ctx context.Context, channel dbmodel.Channel, modelName, system string, turns []Turn) (Completion, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	body, err := buildChatCompletionBody(modelName, system, turns)
	if err != nil {
		return Completion{}, errCompletionFailed
	}
	recorder := httptest.NewRecorder()
	ginCtx, _ := gin.CreateTestContext(recorder)
	httpReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("User-Agent", assistantUserAgent)
	httpReq = httpReq.WithContext(ctx)
	ginCtx.Request = httpReq
	// Private assistant conversations are not model tests. Do not publish their
	// prompts or replies as ordinary relay log entries.
	relay.MarkSuppressInternalTestRelayLog(ginCtx)
	receipt := relay.ObserveChannelTest(ginCtx)
	ginCtx.Set("api_key_id", 0)
	ginCtx.Set("user_id", 0)
	ginCtx.Set("user_role", string(dbmodel.UserRoleAdmin))
	ginCtx.Set("request_ip", "127.0.0.1")
	ginCtx.Set("supported_models", "")
	relay.HandlerForChannelTest(inbound.InboundTypeOpenAIChat, ginCtx, channel)
	return completionFromRelayResult(ctx, receipt, relay.InternalTestResponse(ginCtx))
}

func completionFromRelayResult(ctx context.Context, receipt *relay.ChannelTestReceipt, resp *transformermodel.InternalLLMResponse) (Completion, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return Completion{}, err
		}
	}
	if receipt == nil || !receipt.Settled || !receipt.Success {
		return Completion{}, errCompletionFailed
	}
	return extractCompletion(resp)
}

func extractCompletion(resp *transformermodel.InternalLLMResponse) (Completion, error) {
	if resp == nil || resp.Error != nil || strings.TrimSpace(resp.Object) == "[DONE]" || resp.IsEmbeddingResponse() {
		return Completion{}, errCompletionFailed
	}
	if status := strings.ToLower(strings.TrimSpace(resp.ResponsesStatus)); status != "" && status != "completed" {
		return Completion{}, errReplyIncomplete
	}
	if reason := normalizedOptionalString(resp.AnthropicStopReason); reason != "" {
		switch reason {
		case "end_turn", "stop_sequence", "stop":
		case "max_tokens", "length":
			return Completion{}, errReplyTruncated
		case "tool_use", "server_tool_use", "tool_calls", "function_call":
			return Completion{}, errToolCallRejected
		default:
			return Completion{}, errReplyIncomplete
		}
	}
	if len(resp.Choices) == 0 {
		return Completion{}, errReplyEmpty
	}
	choice := selectAssistantChoice(resp.Choices)
	if reason := normalizedOptionalString(choice.FinishReason); reason != "" {
		switch reason {
		case "stop", "end_turn", "stop_sequence":
		case "length", "max_tokens":
			return Completion{}, errReplyTruncated
		case "tool_calls", "function_call", "tool_use", "server_tool_use":
			return Completion{}, errToolCallRejected
		case "content_filter", "refusal":
			return Completion{}, errReplyIncomplete
		default:
			return Completion{}, errReplyIncomplete
		}
	}
	message := choice.Message
	if message == nil {
		message = choice.Delta
	}
	if message == nil {
		return Completion{}, errReplyEmpty
	}
	if len(message.ToolCalls) > 0 || message.FunctionCall != nil {
		return Completion{}, errToolCallRejected
	}
	text, hasToolPart := visibleAssistantText(message)
	if hasToolPart {
		return Completion{}, errToolCallRejected
	}
	reply := strings.TrimSpace(text)
	if reply == "" {
		return Completion{}, errReplyEmpty
	}
	completion := Completion{Reply: reply}
	if resp.Usage != nil {
		completion.InputTokens = resp.Usage.PromptTokens
		completion.OutputTokens = resp.Usage.CompletionTokens
		if completion.InputTokens < 0 {
			completion.InputTokens = 0
		}
		if completion.OutputTokens < 0 {
			completion.OutputTokens = 0
		}
	}
	return completion, nil
}

// visibleAssistantText extracts only user-visible text from the final message.
// Reasoning fields are intentionally never read, so a reasoning-only reply is
// rejected as empty instead of being returned as an answer.
func visibleAssistantText(message *transformermodel.Message) (string, bool) {
	if message == nil {
		return "", false
	}
	for _, part := range message.Content.MultipleContent {
		switch strings.ToLower(strings.TrimSpace(part.Type)) {
		case "tool_use", "server_tool_use", "tool_call", "function_call", "custom_tool_call", "tool_result":
			return "", true
		}
	}
	if message.Content.Content != nil && strings.TrimSpace(*message.Content.Content) != "" {
		return *message.Content.Content, false
	}
	var text strings.Builder
	for _, part := range message.Content.MultipleContent {
		switch strings.ToLower(strings.TrimSpace(part.Type)) {
		case "", "text", "output_text":
			if part.Text != nil {
				text.WriteString(*part.Text)
			}
		}
	}
	return text.String(), false
}

func selectAssistantChoice(choices []transformermodel.Choice) transformermodel.Choice {
	for _, choice := range choices {
		if choice.Index == 0 {
			return choice
		}
	}
	return choices[0]
}

func normalizedOptionalString(value *string) string {
	if value == nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(*value))
}
