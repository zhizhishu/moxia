package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay"
	transformermodel "github.com/zhizhishu/moxia/internal/transformer/model"
)

// CompleteStream reports provisional text only. The final reply and usage come
// from the same settled relay response as Complete, not the HTTP wire view.
func CompleteStream(ctx context.Context, channelID int, modelName, system string, turns []Turn, delta func(string) error) (Completion, error) {
	send := streamAssistantSender(false, delta)
	return complete(ctx, channelID, modelName, system, turns, func(ctx context.Context, channel dbmodel.Channel, modelName, system string, turns []Turn) (Completion, error) {
		if err := prepareAssistantStream(&channel); err != nil {
			return Completion{}, err
		}
		request := newAssistantChatRequest(modelName, system, turns)
		request.Stream = true
		body, err := json.Marshal(request)
		if err != nil {
			return Completion{}, errCompletionFailed
		}
		receipt, resp := send(ctx, channel, body)
		return completionFromRelayResult(ctx, receipt, resp)
	})
}

// Operate only on the validated per-run copy, before the first paid turn.
// HandlerForChannelTest can otherwise retry a failed call with another key.
// Anthropic also has an unconditional same-key non-stream retry on some 5xx
// responses, with no opt-out at this entry point. Fail closed before dispatch.
func prepareAssistantStream(channel *dbmodel.Channel) error {
	if channel.Type == dbmodel.ChannelTypeAnthropic {
		return ErrTargetUnavailable
	}
	if keys := channel.GetAllEnabledChannelKeys(); len(keys) > 1 {
		channel.Keys = keys[:1:1]
	}
	// Chat's optional wire projection would fold private reasoning into content.
	channel.ThinkingToContent = false
	return nil
}

func streamAssistantSender(tools bool, delta func(string) error) agentSender {
	return func(ctx context.Context, channel dbmodel.Channel, body []byte) (*relay.ChannelTestReceipt, *transformermodel.InternalLLMResponse) {
		if delta == nil || ctx.Err() != nil {
			return nil, nil
		}
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		w := &assistantStreamWriter{ctx: ctx, cancel: cancel, header: make(http.Header), tools: tools, delta: delta}
		receipt, resp := relayAssistantTo(ctx, channel, body, w)
		if !w.complete(receipt, resp) {
			return nil, nil // no non-stream retry, even if no text was received
		}
		return receipt, resp
	}
}

// The fixed Chat inbound writes single-data-line SSE events. It may coalesce
// the prelude and content, split writes, or send keepalive comments. Never
// expose its headers, error bodies, reasoning, or function arguments.
type assistantStreamWriter struct {
	ctx    context.Context
	cancel context.CancelFunc
	header http.Header
	delta  func(string) error
	tools  bool

	line     []byte
	boundary bool
	failed   bool
	done     bool
	finish   string
	textSeen bool
	toolSeen bool
	toolID   string
	toolName string
	argBytes int
}

func (w *assistantStreamWriter) Header() http.Header { return w.header }
func (w *assistantStreamWriter) Flush()              {} // delta flushes the outer response synchronously

func (w *assistantStreamWriter) WriteHeader(status int) {
	if status < 200 || status >= 300 {
		w.failed = true
	}
}

func (w *assistantStreamWriter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) != 0 {
		part, rest, eol := bytes.Cut(p, []byte{'\n'})
		if w.failed || w.ctx.Err() != nil || len(w.line)+len(part) > 1<<20 {
			return w.abort()
		}
		w.line = append(w.line, part...)
		if eol {
			if err := w.acceptLine(bytes.TrimSpace(w.line)); err != nil {
				return w.abort()
			}
			w.line = w.line[:0]
		}
		p = rest
	}
	return n, nil
}

func (w *assistantStreamWriter) abort() (int, error) {
	w.failed = true
	w.cancel()
	return 0, errCompletionFailed
}

func (w *assistantStreamWriter) acceptLine(line []byte) error {
	if len(line) == 0 {
		w.boundary = false
		return nil
	}
	if line[0] == ':' {
		return nil
	}
	data, ok := bytes.CutPrefix(line, []byte("data:"))
	if !ok || w.done || w.boundary {
		return errReplyIncomplete
	}
	w.boundary = true
	data = bytes.TrimSpace(data)
	if bytes.Equal(data, []byte("[DONE]")) {
		if w.finish == "" {
			return errReplyIncomplete
		}
		w.done = true
		return nil
	}
	var chunk transformermodel.InternalLLMResponse
	if json.Unmarshal(data, &chunk) != nil || checkAssistantResponse(&chunk) != nil ||
		(chunk.Object != "" && chunk.Object != "chat.completion.chunk") {
		return errCompletionFailed
	}
	if len(chunk.Choices) == 0 {
		return nil // metadata or final usage; never a completion signal
	}
	choice := chunk.Choices[0]
	if len(chunk.Choices) != 1 || choice.Index != 0 || choice.Message != nil || w.finish != "" {
		return errReplyIncomplete
	}
	if choice.Delta != nil {
		if err := w.acceptDelta(choice.Delta); err != nil {
			return err
		}
	}
	if choice.FinishReason != nil {
		w.finish = normalizedOptionalString(choice.FinishReason)
		return checkAssistantStop(w.finish, w.toolSeen)
	}
	return nil
}

func (w *assistantStreamWriter) acceptDelta(msg *transformermodel.Message) error {
	if (msg.Role != "" && msg.Role != "assistant") || msg.Refusal != "" {
		return errReplyIncomplete
	}
	if err := checkAgentMessage(msg); err != nil {
		return err
	}
	text, _ := visibleAssistantText(msg)
	if msg.Content.Content != nil {
		text = *msg.Content.Content // whitespace-only tokens also join words
	}
	if len(msg.ToolCalls) != 0 {
		if !w.tools || w.textSeen || text != "" {
			return errToolCallRejected
		}
		return w.acceptTool(msg.ToolCalls[0])
	}
	if text == "" {
		return nil
	}
	if w.toolSeen {
		return errToolCallRejected
	}
	w.textSeen = true
	return w.delta(text)
}

// The relay aggregates arguments by index. Reject conflicting identities before
// merging can erase them; agentRounds still validates the complete JSON, tool
// allowlist, duplicate calls and remaining budget before invoking any callback.
func (w *assistantStreamWriter) acceptTool(tc transformermodel.ToolCall) error {
	if tc.Index != 0 || (tc.Type != "" && tc.Type != "function") || tc.ServerToolUse || tc.Function.Namespace != "" {
		return errToolCallRejected
	}
	if tc.ID != "" {
		if !agentCallID.MatchString(tc.ID) || (w.toolID != "" && tc.ID != w.toolID) {
			return errToolCallRejected
		}
		w.toolID = tc.ID
	}
	if name := tc.Function.Name; name != "" {
		if !agentToolName.MatchString(name) || (w.toolName != "" && name != w.toolName) {
			return errToolCallRejected
		}
		w.toolName = name
	}
	w.argBytes += len(tc.Function.Arguments)
	if w.argBytes > maxAgentArgumentBytes {
		return errToolCallRejected
	}
	w.toolSeen = true
	return nil
}

func (w *assistantStreamWriter) complete(receipt *relay.ChannelTestReceipt, resp *transformermodel.InternalLLMResponse) bool {
	if w.failed || !w.done || w.boundary || len(w.line) != 0 || checkAssistantReceipt(w.ctx, receipt) != nil || !receipt.Stream ||
		checkAssistantResponse(resp) != nil || len(resp.Choices) != 1 {
		return false
	}
	choice := resp.Choices[0]
	if choice.Index != 0 || choice.Message == nil || normalizedOptionalString(choice.FinishReason) != w.finish {
		return false
	}
	calls := choice.Message.ToolCalls
	if !w.toolSeen {
		return w.textSeen && len(calls) == 0
	}
	return len(calls) == 1 && calls[0].ID == w.toolID && calls[0].Function.Name == w.toolName &&
		len(calls[0].Function.Arguments) == w.argBytes
}
