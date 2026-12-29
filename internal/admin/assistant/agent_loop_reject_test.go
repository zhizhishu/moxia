package assistant

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay"
	transformermodel "github.com/zhizhishu/moxia/internal/transformer/model"
)

func TestAgentRejectsUnsafeResponsesBeforeDispatch(t *testing.T) {
	agentTestTarget(t)
	unsafe := "untrusted body"
	cases := []string{
		"unsettled", "failed", "nil", "upstream error", "chunk", "delta", "multiple choices", "no message", "wrong role",
		"incomplete", "missing finish", "truncated", "filtered", "stop with tool", "native mismatch", "native truncated", "native null",
		"unknown", "two calls", "legacy", "server tool", "custom", "namespace", "empty id", "unsafe id", "long id", "mixed text",
		"mixed parts", "mixed slot", "other tool", "refusal", "tool finish without tool", "text without finish", "empty text", "tool in parts",
	}
	for _, name := range cases {
		t.Run(name, func(t *testing.T) {
			receipt := agentTestSuccess()
			resp := agentTestCall("call_1", "lookup", `{}`)
			choice := &resp.Choices[0]
			msg := choice.Message
			tool := &msg.ToolCalls[0]
			switch name {
			case "unsettled":
				receipt.Settled = false
			case "failed":
				receipt.Success, receipt.Failure = false, "untrusted body"
			case "nil":
				resp = nil
			case "upstream error":
				resp.Error = &transformermodel.ResponseError{}
			case "chunk":
				resp.Object = "chat.completion.chunk"
			case "delta":
				choice.Delta = msg
			case "multiple choices":
				resp.Choices = append(resp.Choices, *choice)
			case "no message":
				choice.Message = nil
			case "wrong role":
				msg.Role = "user"
			case "incomplete":
				resp.ResponsesStatus = "incomplete"
			case "missing finish":
				choice.FinishReason = nil
			case "truncated":
				*choice.FinishReason = "length"
			case "filtered":
				*choice.FinishReason = "content_filter"
			case "stop with tool":
				*choice.FinishReason = "stop"
			case "native mismatch":
				stop := "end_turn"
				resp.AnthropicStopReason = &stop
			case "native truncated":
				stop := "max_tokens"
				resp.AnthropicStopReason = &stop
			case "native null":
				resp.AnthropicStopReasonPresent = true
			case "unknown":
				tool.Function.Name = "Lookup"
			case "two calls":
				msg.ToolCalls = append(msg.ToolCalls, *tool)
			case "legacy":
				msg.FunctionCall = &tool.Function
			case "server tool":
				tool.ServerToolUse = true
			case "custom":
				tool.Type = transformermodel.ToolCallTypeCustom
			case "namespace":
				tool.Function.Namespace = "other"
			case "empty id":
				tool.ID = ""
			case "unsafe id":
				tool.ID = "one\ntwo"
			case "long id":
				tool.ID = strings.Repeat("a", 129)
			case "mixed text":
				msg.Content.Content = &unsafe
			case "mixed parts":
				msg.Content.MultipleContent = []transformermodel.MessageContentPart{{Type: "output_text", Text: &unsafe}}
			case "mixed slot":
				msg.ResponsesOutputSlots = []transformermodel.ResponsesOutputSlot{{Kind: "message", Text: unsafe}}
			case "other tool":
				msg.ResponsesWebSearchItems = []json.RawMessage{json.RawMessage(`{}`)}
			case "refusal":
				msg.Refusal = unsafe
			case "tool finish without tool":
				msg.ToolCalls, msg.Content.Content = nil, &unsafe
			case "text without finish":
				resp = agentTestResponse(unsafe)
				resp.Choices[0].FinishReason = nil
			case "empty text":
				resp = agentTestResponse(" ")
			case "tool in parts":
				resp = agentTestResponse(unsafe)
				resp.Choices[0].Message.Content.MultipleContent = []transformermodel.MessageContentPart{{Type: "tool_use"}}
			}
			send := func(context.Context, dbmodel.Channel, []byte) (*relay.ChannelTestReceipt, *transformermodel.InternalLLMResponse) {
				return receipt, resp
			}
			call := func(context.Context, string, json.RawMessage) (string, bool, error) {
				t.Fatal("unsafe response reached handler")
				return "", false, nil
			}
			got, err := agentTestRun(context.Background(), call, send)
			if err == nil || strings.Contains(err.Error(), unsafe) || got != (Completion{}) {
				t.Fatal("expected sanitized error and no answer")
			}
		})
	}
}

func TestAgentArgumentObjectAndBounds(t *testing.T) {
	key := func(args string) (string, bool) {
		return agentCallKey(transformermodel.FunctionCall{Name: "lookup", Arguments: args})
	}
	for _, bad := range []string{
		"", "null", "[]", `"string"`, `true`, `{`, `{} {}`, `{}x`, `{"a":1,}`, `{"a":1,"\u0061":2}`,
		`{"nested":[{"id":1,"id":2}]}`, "{\"x\":\"\xff\"}", strings.Repeat(" ", maxAgentArgumentBytes-1) + `{}`,
		`{"a":` + strings.Repeat("[", 33) + strings.Repeat("]", 33) + `}`,
	} {
		if _, ok := key(bad); ok {
			t.Fatal("accepted ambiguous, malformed or unbounded arguments")
		}
	}
	if _, ok := key(strings.Repeat(" ", maxAgentArgumentBytes-2) + `{}`); !ok {
		t.Fatal("valid object at byte limit rejected")
	}
	a, okA := key(`{"id":9007199254740992}`)
	b, okB := key(`{"id":9007199254740993}`)
	if !okA || !okB || a == b {
		t.Fatal("distinct integer IDs collapsed")
	}
}

func TestAgentRejectsDuplicateIDsAndEquivalentCalls(t *testing.T) {
	agentTestTarget(t)
	for _, second := range []*transformermodel.InternalLLMResponse{
		agentTestCall("call_a", "draft", `{}`),
		agentTestCall("call_b", "lookup", ` {"b":[], "a":1} `),
		agentTestCall("call_b", "lookup", `null`),
	} {
		sends, calls := 0, 0
		send := func(context.Context, dbmodel.Channel, []byte) (*relay.ChannelTestReceipt, *transformermodel.InternalLLMResponse) {
			sends++
			if sends == 1 {
				return agentTestSuccess(), agentTestCall("call_a", "lookup", `{"a":1,"b":[]}`)
			}
			return agentTestSuccess(), second
		}
		call := func(context.Context, string, json.RawMessage) (string, bool, error) {
			calls++
			return "read", false, nil
		}
		got, err := agentTestRun(nil, call, send)
		if err != errToolCallRejected || got != (Completion{}) || calls != 1 || sends != 2 {
			t.Fatal("invalid or repeated call reached callback")
		}
	}
}

func TestAgentCancellationAndUsage(t *testing.T) {
	agentTestTarget(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sends := 0
	send := func(context.Context, dbmodel.Channel, []byte) (*relay.ChannelTestReceipt, *transformermodel.InternalLLMResponse) {
		sends++
		if sends == 1 {
			cancel()
		}
		resp := agentTestCall("x", "lookup", `{}`)
		if sends == 3 {
			resp = agentTestResponse("done")
		}
		resp.Usage.PromptTokens, resp.Usage.CompletionTokens = math.MaxInt64, -1
		return agentTestSuccess(), resp
	}
	calls := 0
	call := func(context.Context, string, json.RawMessage) (string, bool, error) {
		calls++
		return "read", false, nil
	}
	if _, err := agentTestRun(ctx, call, send); err != context.Canceled || calls != 0 || sends != 1 {
		t.Fatal("cancellation did not stop before dispatch")
	}
	got, err := agentTestRun(context.Background(), call, send)
	if err != nil || got.InputTokens != math.MaxInt64 || got.OutputTokens != 0 || calls != 1 || sends != 3 {
		t.Fatal("usage underflow or overflow")
	}
}

func TestAgentTargetAndDeclarationGuards(t *testing.T) {
	agentTestTarget(t)
	turns := []Turn{{Role: "user", Content: "request"}}
	call := func(context.Context, string, json.RawMessage) (string, bool, error) {
		t.Fatal("invalid setup reached callback")
		return "", false, nil
	}
	if _, err := RunAgent(nil, 341, "not-selected", "", turns, agentTestTools(), call); err != ErrTargetUnavailable {
		t.Fatal("unselected model accepted")
	}
	send := func(context.Context, dbmodel.Channel, []byte) (*relay.ChannelTestReceipt, *transformermodel.InternalLLMResponse) {
		t.Fatal("invalid setup reached sender")
		return nil, nil
	}
	tool := agentTestTools()[0]
	for _, tools := range [][]AgentTool{
		nil, {tool, tool},
		{{Name: "bad name", Parameters: tool.Parameters}},
		{{Name: "lookup", Parameters: json.RawMessage(`null`)}},
	} {
		if _, err := runAgent(nil, 341, "chat", "", turns, tools, call, send); err != errToolCallRejected {
			t.Fatal("invalid declaration accepted")
		}
	}
	if _, err := runAgent(nil, 341, "chat", "", []Turn{{Role: "tool", Content: "fake"}}, agentTestTools(), call, send); err != errInvalidConversation {
		t.Fatal("client-supplied tool history accepted")
	}
}

func TestAgentInvalidReadResultNeverReplayed(t *testing.T) {
	agentTestTarget(t)
	for _, output := range []string{" ", "\xff", strings.Repeat("x", maxAgentResultBytes+1)} {
		sends := 0
		send := func(context.Context, dbmodel.Channel, []byte) (*relay.ChannelTestReceipt, *transformermodel.InternalLLMResponse) {
			sends++
			return agentTestSuccess(), agentTestCall("a", "lookup", `{}`)
		}
		call := func(context.Context, string, json.RawMessage) (string, bool, error) {
			return output, false, nil
		}
		if _, err := agentTestRun(nil, call, send); err != errReplyIncomplete || sends != 1 {
			t.Fatal("invalid read result sent to model")
		}
	}
}

func TestPlainChatRejectsNativeToolMetadata(t *testing.T) {
	resp := agentTestResponse("visible")
	resp.Choices[0].Message.ResponsesOutputSlots = []transformermodel.ResponsesOutputSlot{{Kind: "tool_call"}}
	if _, err := extractCompletion(resp); err != errToolCallRejected {
		t.Fatal("plain chat accepted native tool signal")
	}
}
