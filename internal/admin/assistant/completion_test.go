package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay"
	"github.com/zhizhishu/moxia/internal/snapshot"
	transformermodel "github.com/zhizhishu/moxia/internal/transformer/model"
)

func TestAssistantCompleteValidatesLatestTarget(t *testing.T) {
	replaceAssistantTestChannels(t,
		dbmodel.Channel{
			ID: 301, Name: "Chat", Type: dbmodel.ChannelTypeOpenAIChat, Enabled: true,
			SelectedModels: []string{"deepseek-chat"},
			ModelMapping:   map[string]string{"DeepSeek-Alias": "deepseek-chat", "bad-alias": "not-selected"},
		},
		dbmodel.Channel{
			ID: 302, Name: "Disabled", Type: dbmodel.ChannelTypeOpenAIChat, Enabled: false,
			SelectedModels: []string{"deepseek-chat"},
		},
		dbmodel.Channel{
			ID: 303, Name: "Embedding", Type: dbmodel.ChannelTypeOpenAIEmbedding, Enabled: true,
			SelectedModels: []string{"deepseek-chat"},
		},
		dbmodel.Channel{
			ID: 304, Name: "SystemOne", Type: dbmodel.ChannelTypeSystemOne, Enabled: true,
			SelectedModels: []string{"deepseek-chat"},
		},
		dbmodel.Channel{
			ID: 305, Name: "Decisions", Type: dbmodel.ChannelTypeOpenAIDecisions, Enabled: true,
			SelectedModels: []string{"deepseek-chat"},
		},
		dbmodel.Channel{
			ID: 306, Name: "Moderation", Type: dbmodel.ChannelTypeOpenAIModeration, Enabled: true,
			SelectedModels: []string{"deepseek-chat"},
		},
	)
	validTurns := []Turn{{Role: "user", Content: "hi"}}
	called := false
	send := func(ctx context.Context, channel dbmodel.Channel, modelName, system string, turns []Turn) (Completion, error) {
		called = true
		return Completion{Reply: "ok"}, nil
	}
	cases := []struct {
		name      string
		channelID int
		model     string
	}{
		{name: "zero channel", channelID: 0, model: "deepseek-chat"},
		{name: "missing channel", channelID: 999, model: "deepseek-chat"},
		{name: "disabled channel", channelID: 302, model: "deepseek-chat"},
		{name: "embedding channel", channelID: 303, model: "deepseek-chat"},
		{name: "systemone channel", channelID: 304, model: "deepseek-chat"},
		{name: "decisions channel", channelID: 305, model: "deepseek-chat"},
		{name: "moderation channel", channelID: 306, model: "deepseek-chat"},
		{name: "unselected model", channelID: 301, model: "other-model"},
		{name: "unselected mapping target", channelID: 301, model: "bad-alias"},
		{name: "blank model", channelID: 301, model: "   "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			called = false
			_, err := complete(context.Background(), tc.channelID, tc.model, "sys", validTurns, send)
			if !errors.Is(err, ErrTargetUnavailable) {
				t.Fatalf("complete() error = %v, want ErrTargetUnavailable", err)
			}
			if called {
				t.Fatal("sender must not run for an unavailable target")
			}
		})
	}

	var gotModel string
	var gotChannelID int
	send = func(ctx context.Context, channel dbmodel.Channel, modelName, system string, turns []Turn) (Completion, error) {
		called = true
		gotModel = modelName
		gotChannelID = channel.ID
		return Completion{Reply: "ok", InputTokens: 3, OutputTokens: 2}, nil
	}
	called = false
	got, err := complete(context.Background(), 301, "DEEPSEEK-CHAT", "", validTurns, send)
	if err != nil {
		t.Fatalf("complete() selected model error = %v", err)
	}
	if !called || gotChannelID != 301 || gotModel != "deepseek-chat" {
		t.Fatalf("sender got channel=%d model=%q called=%v, want 301/deepseek-chat", gotChannelID, gotModel, called)
	}
	if got.Reply != "ok" || got.InputTokens != 3 || got.OutputTokens != 2 {
		t.Fatalf("complete() = %#v, want reply ok with usage", got)
	}

	gotModel = ""
	if _, err = complete(context.Background(), 301, "deepseek-alias", "", validTurns, send); err != nil {
		t.Fatalf("complete() mapped alias error = %v", err)
	}
	if gotModel != "DeepSeek-Alias" {
		t.Fatalf("sender model = %q, want canonical mapped request spelling DeepSeek-Alias", gotModel)
	}

	// Disabling the channel after listing must be observed by the next Complete call.
	snapshot.Channels.Update(301, func(channel dbmodel.Channel, exists bool) (dbmodel.Channel, bool) {
		channel.Enabled = false
		return channel, exists
	})
	called = false
	_, err = complete(context.Background(), 301, "deepseek-chat", "", validTurns, send)
	if !errors.Is(err, ErrTargetUnavailable) {
		t.Fatalf("complete() after disable error = %v, want ErrTargetUnavailable", err)
	}
	if called {
		t.Fatal("sender must not run after the channel is disabled")
	}
}

func TestAssistantCompleteRejectsInvalidConversation(t *testing.T) {
	replaceAssistantTestChannels(t, dbmodel.Channel{
		ID: 311, Name: "Chat", Type: dbmodel.ChannelTypeOpenAIChat, Enabled: true,
		SelectedModels: []string{"deepseek-chat"},
	})
	called := false
	send := func(ctx context.Context, channel dbmodel.Channel, modelName, system string, turns []Turn) (Completion, error) {
		called = true
		return Completion{Reply: "ok"}, nil
	}
	cases := []struct {
		name  string
		turns []Turn
	}{
		{name: "no turns", turns: nil},
		{name: "empty content", turns: []Turn{{Role: "user", Content: "   "}}},
		{name: "unknown role", turns: []Turn{{Role: "tool", Content: "hi"}}},
		{name: "assistant only", turns: []Turn{{Role: "assistant", Content: "hi"}}},
		{name: "system only", turns: []Turn{{Role: "system", Content: "sys"}}},
		{name: "embedded system", turns: []Turn{{Role: "system", Content: "sys"}, {Role: "user", Content: "hi"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			called = false
			_, err := complete(context.Background(), 311, "deepseek-chat", "", tc.turns, send)
			if !errors.Is(err, errInvalidConversation) {
				t.Fatalf("complete() error = %v, want errInvalidConversation", err)
			}
			if called {
				t.Fatal("sender must not run for an invalid conversation")
			}
		})
	}
}

func TestAssistantBuildChatCompletionBodyKeepsPlainChatShape(t *testing.T) {
	body, err := buildChatCompletionBody("deepseek-chat", "You are the admin helper.", []Turn{
		{Role: "User", Content: "hello"},
		{Role: "assistant", Content: "hi"},
		{Role: "user", Content: "next"},
	})
	if err != nil {
		t.Fatalf("buildChatCompletionBody() error = %v", err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("body is not valid JSON: %v", err)
	}
	if len(raw) != 4 || string(raw["max_tokens"]) != "4096" {
		t.Fatalf("body keys = %v, want bounded model/stream/messages/max_tokens", raw)
	}
	if string(raw["stream"]) != "false" {
		t.Fatalf("stream = %s, want false", raw["stream"])
	}
	if _, ok := raw["tools"]; ok {
		t.Fatal("plain assistant chat must not send tools")
	}
	var decoded assistantChatRequest
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode request: %v", err)
	}
	if decoded.Model != "deepseek-chat" || decoded.Stream {
		t.Fatalf("decoded model/stream = %q/%v, want deepseek-chat/false", decoded.Model, decoded.Stream)
	}
	wantMessages := []assistantChatMessage{
		{Role: "system", Content: "You are the admin helper."},
		{Role: "user", Content: "hello"},
		{Role: "assistant", Content: "hi"},
		{Role: "user", Content: "next"},
	}
	if !reflect.DeepEqual(decoded.Messages, wantMessages) {
		t.Fatalf("messages = %#v, want %#v", decoded.Messages, wantMessages)
	}

	body, err = buildChatCompletionBody("deepseek-chat", "   ", []Turn{{Role: "user", Content: "hi"}})
	if err != nil {
		t.Fatalf("buildChatCompletionBody() without system error = %v", err)
	}
	var withoutSystem assistantChatRequest
	if err := json.Unmarshal(body, &withoutSystem); err != nil {
		t.Fatalf("decode request without system: %v", err)
	}
	if len(withoutSystem.Messages) != 1 || withoutSystem.Messages[0] != (assistantChatMessage{Role: "user", Content: "hi"}) {
		t.Fatalf("messages without system = %#v", withoutSystem.Messages)
	}
}

func TestAssistantExtractCompletionReturnsVisibleTextAndUsage(t *testing.T) {
	finish := "stop"
	reasoning := "internal reasoning must not become the answer"
	answer := "  final answer  "
	resp := &transformermodel.InternalLLMResponse{
		Choices: []transformermodel.Choice{{
			Index: 0,
			Message: &transformermodel.Message{
				Role:             "assistant",
				Content:          transformermodel.MessageContent{Content: &answer},
				ReasoningContent: &reasoning,
				Reasoning:        &reasoning,
			},
			FinishReason: &finish,
		}},
		Usage: &transformermodel.Usage{PromptTokens: 12, CompletionTokens: 5},
	}
	got, err := extractCompletion(resp)
	if err != nil {
		t.Fatalf("extractCompletion() error = %v", err)
	}
	if got.Reply != "final answer" || got.InputTokens != 12 || got.OutputTokens != 5 {
		t.Fatalf("extractCompletion() = %#v, want final answer with 12/5 tokens", got)
	}

	textA, textB, textC := "hello", " world", "!"
	multipart := &transformermodel.InternalLLMResponse{
		Choices: []transformermodel.Choice{{
			Index: 0,
			Message: &transformermodel.Message{
				Role: "assistant",
				Content: transformermodel.MessageContent{MultipleContent: []transformermodel.MessageContentPart{
					{Type: "text", Text: &textA},
					{Type: "image_url"},
					{Type: "output_text", Text: &textB},
					{Type: "", Text: &textC},
				}},
			},
			FinishReason: &finish,
		}},
	}
	got, err = extractCompletion(multipart)
	if err != nil {
		t.Fatalf("extractCompletion() multipart error = %v", err)
	}
	if got.Reply != "hello world!" {
		t.Fatalf("extractCompletion() multipart reply = %q, want %q", got.Reply, "hello world!")
	}
}

func TestAssistantExtractCompletionRejectsEmptyTruncatedAndToolCalls(t *testing.T) {
	stop, length, maxTokens, toolFinish, filter := "stop", "length", "max_tokens", "tool_calls", "content_filter"
	empty, content, thinking := "", "partial answer", "thinking only"
	buildResp := func(message *transformermodel.Message, finish *string) *transformermodel.InternalLLMResponse {
		return &transformermodel.InternalLLMResponse{
			Choices: []transformermodel.Choice{{Index: 0, Message: message, FinishReason: finish}},
		}
	}
	withContent := func(finish *string) *transformermodel.InternalLLMResponse {
		return buildResp(&transformermodel.Message{
			Content: transformermodel.MessageContent{Content: &content},
		}, finish)
	}
	withFinishAndStop := func(status string) *transformermodel.InternalLLMResponse {
		return &transformermodel.InternalLLMResponse{
			ResponsesStatus: status,
			Choices: []transformermodel.Choice{{
				Index: 0,
				Message: &transformermodel.Message{
					Content: transformermodel.MessageContent{Content: &content},
				},
				FinishReason: &stop,
			}},
		}
	}
	cases := []struct {
		name string
		resp *transformermodel.InternalLLMResponse
		want error
	}{
		{name: "nil response", resp: nil, want: errCompletionFailed},
		{
			name: "error response",
			resp: &transformermodel.InternalLLMResponse{Error: &transformermodel.ResponseError{}},
			want: errCompletionFailed,
		},
		{
			name: "embedding response",
			resp: &transformermodel.InternalLLMResponse{EmbeddingData: []transformermodel.EmbeddingObject{{}}},
			want: errCompletionFailed,
		},
		{name: "no choices", resp: &transformermodel.InternalLLMResponse{}, want: errReplyEmpty},
		{
			name: "empty content",
			resp: buildResp(&transformermodel.Message{
				Content: transformermodel.MessageContent{Content: &empty},
			}, &stop),
			want: errReplyEmpty,
		},
		{
			name: "reasoning only",
			resp: buildResp(&transformermodel.Message{
				ReasoningContent: &thinking,
				Reasoning:        &thinking,
			}, &stop),
			want: errReplyEmpty,
		},
		{name: "truncated length", resp: withContent(&length), want: errReplyTruncated},
		{
			name: "truncated anthropic stop reason",
			resp: &transformermodel.InternalLLMResponse{
				AnthropicStopReason: &maxTokens,
				Choices: []transformermodel.Choice{{
					Index: 0,
					Message: &transformermodel.Message{
						Content: transformermodel.MessageContent{Content: &content},
					},
					FinishReason: &stop,
				}},
			},
			want: errReplyTruncated,
		},
		{name: "incomplete responses status", resp: withFinishAndStop("incomplete"), want: errReplyIncomplete},
		{
			name: "tool calls message",
			resp: buildResp(&transformermodel.Message{
				Content: transformermodel.MessageContent{Content: &content},
				ToolCalls: []transformermodel.ToolCall{{
					ID:       "call_1",
					Function: transformermodel.FunctionCall{Name: "lookup"},
				}},
			}, &stop),
			want: errToolCallRejected,
		},
		{
			name: "function call message",
			resp: buildResp(&transformermodel.Message{
				Content:      transformermodel.MessageContent{Content: &content},
				FunctionCall: &transformermodel.FunctionCall{Name: "lookup"},
			}, &stop),
			want: errToolCallRejected,
		},
		{name: "tool finish reason", resp: withContent(&toolFinish), want: errToolCallRejected},
		{
			name: "tool content part",
			resp: buildResp(&transformermodel.Message{
				Content: transformermodel.MessageContent{MultipleContent: []transformermodel.MessageContentPart{
					{Type: "text", Text: &content},
					{Type: "tool_use"},
				}},
			}, &stop),
			want: errToolCallRejected,
		},
		{name: "content filter", resp: withContent(&filter), want: errReplyIncomplete},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := extractCompletion(tc.resp)
			if !errors.Is(err, tc.want) {
				t.Fatalf("extractCompletion() error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestAssistantCompletionFromRelayResultRequiresSettledSuccess(t *testing.T) {
	finish, content := "stop", "answer"
	resp := &transformermodel.InternalLLMResponse{
		Choices: []transformermodel.Choice{{
			Index: 0,
			Message: &transformermodel.Message{
				Content: transformermodel.MessageContent{Content: &content},
			},
			FinishReason: &finish,
		}},
	}
	got, err := completionFromRelayResult(context.Background(), &relay.ChannelTestReceipt{Settled: true, Success: true}, resp)
	if err != nil || got.Reply != "answer" {
		t.Fatalf("completionFromRelayResult() = %#v, %v; want answer", got, err)
	}
	cases := []struct {
		name    string
		receipt *relay.ChannelTestReceipt
		resp    *transformermodel.InternalLLMResponse
	}{
		{name: "nil receipt", receipt: nil, resp: resp},
		{name: "unsettled receipt", receipt: &relay.ChannelTestReceipt{Success: true}, resp: resp},
		{
			name:    "failed receipt with sensitive detail",
			receipt: &relay.ChannelTestReceipt{Settled: true, Failure: "secret-token https://internal.example/v1"},
			resp:    resp,
		},
		{name: "success without response", receipt: &relay.ChannelTestReceipt{Settled: true, Success: true}, resp: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := completionFromRelayResult(context.Background(), tc.receipt, tc.resp)
			if err == nil {
				t.Fatal("completionFromRelayResult() error = nil, want failure")
			}
			if strings.Contains(err.Error(), "secret-token") || strings.Contains(err.Error(), "https://") {
				t.Fatalf("error leaked upstream detail: %v", err)
			}
		})
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = completionFromRelayResult(canceled, &relay.ChannelTestReceipt{Settled: true, Success: true}, resp)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("completionFromRelayResult() canceled error = %v, want context.Canceled", err)
	}
}

func TestAssistantCompleteSanitizesErrorsAndAppliesTimeout(t *testing.T) {
	replaceAssistantTestChannels(t, dbmodel.Channel{
		ID: 321, Name: "Chat", Type: dbmodel.ChannelTypeOpenAIChat, Enabled: true,
		SelectedModels: []string{"deepseek-chat"},
	})
	validTurns := []Turn{{Role: "user", Content: "hi"}}

	send := func(ctx context.Context, channel dbmodel.Channel, modelName, system string, turns []Turn) (Completion, error) {
		return Completion{}, errors.New("upstream said secret-token https://internal.example/v1")
	}
	_, err := complete(context.Background(), 321, "deepseek-chat", "", validTurns, send)
	if !errors.Is(err, errCompletionFailed) {
		t.Fatalf("complete() raw sender error = %v, want errCompletionFailed", err)
	}
	if strings.Contains(err.Error(), "secret-token") || strings.Contains(err.Error(), "https://") {
		t.Fatalf("complete() leaked sender error detail: %v", err)
	}

	send = func(ctx context.Context, channel dbmodel.Channel, modelName, system string, turns []Turn) (Completion, error) {
		return Completion{}, context.DeadlineExceeded
	}
	_, err = complete(context.Background(), 321, "deepseek-chat", "", validTurns, send)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("complete() deadline error = %v, want context.DeadlineExceeded", err)
	}

	var deadline time.Time
	var hasDeadline bool
	send = func(ctx context.Context, channel dbmodel.Channel, modelName, system string, turns []Turn) (Completion, error) {
		deadline, hasDeadline = ctx.Deadline()
		return Completion{Reply: "ok"}, nil
	}
	if _, err = complete(context.Background(), 321, "deepseek-chat", "", validTurns, send); err != nil {
		t.Fatalf("complete() timeout probe error = %v", err)
	}
	if !hasDeadline {
		t.Fatal("complete() must give the sender a bounded deadline")
	}
	if remaining := time.Until(deadline); remaining <= 0 || remaining > assistantCompletionTimeout+time.Second {
		t.Fatalf("complete() deadline remaining = %s, want within %s", remaining, assistantCompletionTimeout)
	}

	parent, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err = complete(parent, 321, "deepseek-chat", "", validTurns, send); err != nil {
		t.Fatalf("complete() with shorter parent deadline error = %v", err)
	}
	if remaining := time.Until(deadline); remaining > 6*time.Second {
		t.Fatalf("complete() ignored shorter parent deadline, remaining = %s", remaining)
	}

	canceled, cancelCanceled := context.WithCancel(context.Background())
	cancelCanceled()
	called := false
	send = func(ctx context.Context, channel dbmodel.Channel, modelName, system string, turns []Turn) (Completion, error) {
		called = true
		return Completion{Reply: "ok"}, nil
	}
	_, err = complete(canceled, 321, "deepseek-chat", "", validTurns, send)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("complete() canceled context error = %v, want context.Canceled", err)
	}
	if called {
		t.Fatal("sender must not run with an already canceled context")
	}
}
