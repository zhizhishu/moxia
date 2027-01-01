package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/admin/assistant"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/middleware"
)

const assistantStreamPath = "/api/v1/assistant/chat"

type assistantTestFrame struct {
	Type    string
	Text    string
	Label   string
	Message string
	Result  *struct {
		assistant.Completion
		Reads []string
		Draft *agentDraft
	}
}

type assistantFlushRecorder struct {
	*httptest.ResponseRecorder
	flushed int
	frames  []assistantTestFrame
	onFlush func(assistantTestFrame)
}

func (r *assistantFlushRecorder) Flush() {
	r.ResponseRecorder.Flush()
	line := r.Body.Bytes()[r.flushed:]
	r.flushed += len(line)
	var frame assistantTestFrame
	if bytes.Count(line, []byte{'\n'}) != 1 || line[len(line)-1] != '\n' || json.Unmarshal(line, &frame) != nil {
		frame.Type = "invalid flush"
	}
	r.frames = append(r.frames, frame)
	if r.onFlush != nil {
		r.onFlush(frame)
	}
}

func (r *assistantFlushRecorder) check(t *testing.T, types ...string) {
	t.Helper()
	if r.Code != 200 || r.Header().Get("Content-Type") != "application/x-ndjson" || r.Header().Get("Cache-Control") != "no-store" ||
		r.flushed != r.Body.Len() || len(r.frames) != len(types) {
		t.Fatalf("status=%d flushes=%d body=%s", r.Code, len(r.frames), r.Body.String())
	}
	for i, typ := range types {
		frame := r.frames[i]
		if frame.Type != typ || (frame.Result != nil) != (typ == "done") {
			t.Fatalf("frame %d: got %q want %q; body=%s", i, frame.Type, typ, r.Body.String())
		}
	}
	for _, private := range []string{"hidden-thought", "stream-fixture-key", "upstream-failure-detail", "tool_calls", "<think>"} {
		if strings.Contains(r.Body.String(), private) {
			t.Error("non-public upstream data reached the stream")
		}
	}
}

func assistantStreamFixture(t *testing.T, serve http.HandlerFunc) (userAdminEnv, gin.H) {
	t.Helper()
	e := setupUserAdminEnv(t)
	middleware.ResetAuthLimitersForTest()
	t.Cleanup(middleware.ResetAuthLimitersForTest)
	upstream := httptest.NewServer(serve)
	t.Cleanup(upstream.Close)
	llm := model.Channel{
		Name: "stream-fixture", Type: model.ChannelTypeOpenAIChat, Enabled: true, ThinkingToContent: true,
		SelectedModels: []string{"stream-model"}, BaseUrls: []model.BaseUrl{{URL: upstream.URL}},
		Keys: []model.ChannelKey{{Enabled: true, ChannelKey: "sk-stream-fixture-key"}},
	}
	if err := op.ChannelCreate(&llm, e.ctx); err != nil {
		t.Fatal(err)
	}
	return e, gin.H{"scope": "none", "channel_id": llm.ID, "model": "stream-model", "stream": true,
		"messages": []gin.H{{"role": "user", "content": "请回答"}}}
}

func postAssistantStream(t *testing.T, e userAdminEnv, ctx context.Context, in gin.H, onFlush func(assistantTestFrame)) *assistantFlushRecorder {
	t.Helper()
	body, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, assistantStreamPath, bytes.NewReader(body)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+e.token)
	rec := &assistantFlushRecorder{ResponseRecorder: httptest.NewRecorder(), onFlush: onFlush}
	e.engine.ServeHTTP(rec, req)
	return rec
}

func assistantSSEChunk(w http.ResponseWriter, delta, finish string) {
	stop := "null"
	if finish != "" {
		stop = fmt.Sprintf("%q", finish)
	}
	_, _ = fmt.Fprintf(w, `data: {"id":"chatcmpl-stream","object":"chat.completion.chunk","model":"stream-model","choices":[{"index":0,"delta":%s,"finish_reason":%s}]}`+"\n\n", delta, stop)
}

func assistantSSEEnd(w http.ResponseWriter) {
	_, _ = io.WriteString(w, `data: {"id":"chatcmpl-stream","object":"chat.completion.chunk","model":"stream-model","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":3,"total_tokens":13}}`+"\n\ndata: [DONE]\n\n")
}

func TestAssistantStreamFirstDeltaBeforeFinish(t *testing.T) {
	first := make(chan struct{}, 1)
	var calls atomic.Int32
	e, in := assistantStreamFixture(t, func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Model  string
			Stream bool
		}
		n := calls.Add(1)
		if json.NewDecoder(r.Body).Decode(&input) != nil || input.Model != "stream-model" || r.URL.Path != "/v1/chat/completions" ||
			r.Header.Get("Authorization") != "Bearer sk-stream-fixture-key" || input.Stream != (n == 1) {
			t.Error("unexpected target, auth or stream flag")
		}
		if !input.Stream {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"object":"chat.completion","model":"stream-model","choices":[{"index":0,"message":{"role":"assistant","content":"原版"},"finish_reason":"stop"}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		assistantSSEChunk(w, `{"role":"assistant","reasoning_content":"hidden-thought"}`, "")
		assistantSSEChunk(w, `{"content":"第一"}`, "")
		w.(http.Flusher).Flush()
		select {
		case <-first:
		case <-time.After(5 * time.Second):
			t.Error("first delta was buffered until upstream completion")
		case <-r.Context().Done():
			t.Error("stream closed before the first delta")
		}
		assistantSSEChunk(w, `{"content":" "}`, "")
		assistantSSEChunk(w, `{"content":"段\n第二段"}`, "")
		assistantSSEChunk(w, `{}`, "stop")
		assistantSSEEnd(w)
	})
	rec := postAssistantStream(t, e, e.ctx, in, func(f assistantTestFrame) {
		if f.Type == "delta" && f.Text == "第一" {
			select {
			case first <- struct{}{}:
			default:
			}
		}
	})
	rec.check(t, "delta", "delta", "delta", "done")
	frames := rec.frames
	want := assistant.Completion{Reply: "第一 段\n第二段", InputTokens: 10, OutputTokens: 3}
	if frames[0].Text+frames[1].Text+frames[2].Text != want.Reply || frames[3].Result.Completion != want || calls.Load() != 1 {
		t.Fatalf("incorrect fragments, usage or extra send: %s", rec.Body.String())
	}
	delete(in, "stream")
	original := postAssistantStream(t, e, e.ctx, in, nil)
	var out assistant.Completion
	if original.Code != 200 || !strings.HasPrefix(original.Header().Get("Content-Type"), "application/json") ||
		json.Unmarshal(decodeAssistantEnvelope(t, original.ResponseRecorder).Data, &out) != nil || out.Reply != "原版" || calls.Load() != 2 {
		t.Fatal("omitting stream must preserve the original JSON contract")
	}
	in["stream"], in["model"] = true, "unselected"
	bad := postAssistantStream(t, e, e.ctx, in, nil)
	if bad.Code != 503 || len(bad.frames) != 0 || decodeAssistantEnvelope(t, bad.ResponseRecorder).Message != "assistant target unavailable" || calls.Load() != 2 {
		t.Fatal("pre-stream validation committed a stream or dispatched a request")
	}
}

func TestAssistantStreamReadBeforeNextRound(t *testing.T) {
	var calls atomic.Int32
	var read atomic.Bool
	e, in := assistantStreamFixture(t, func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		var input struct {
			Stream   bool
			Tools    []json.RawMessage
			Messages []struct {
				Role       string
				Content    string
				ToolCallID string `json:"tool_call_id"`
			}
		}
		if err != nil || json.Unmarshal(body, &input) != nil || !input.Stream || len(input.Tools) != 2 || bytes.Contains(body, []byte("hidden-thought")) {
			t.Error("agent must stream every round without forwarding reasoning")
		}
		n := calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 || n == 3 {
			assistantSSEChunk(w, `{"role":"assistant","reasoning":"hidden-thought"}`, "")
			assistantSSEChunk(w, `{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"inspect_mapping","arguments":"{\"client\":"}}]}`, "")
			assistantSSEChunk(w, `{"tool_calls":[{"index":0,"function":{"arguments":"\"translate\"}"}}]}`, "")
			assistantSSEChunk(w, `{}`, "tool_calls")
		} else {
			m := input.Messages
			if !read.Load() || len(m) < 4 || m[len(m)-1].Role != "tool" || m[len(m)-1].ToolCallID != "call_1" || !strings.Contains(m[len(m)-1].Content, "translate-lite") {
				t.Error("second request preceded the flushed read or lacked the real tool result")
			}
			switch n {
			case 2:
				assistantSSEChunk(w, `{"role":"assistant","content":"查询完成"}`, "stop")
			case 4:
				assistantSSEChunk(w, `{"role":"assistant","tool_calls":[{"index":0,"id":"call_2","type":"function","function":{"name":"draft_mapping","arguments":"{\"after\":\"translate-pro\"}"}}]}`, "tool_calls")
			default:
				t.Error("unexpected extra model request")
			}
		}
		assistantSSEEnd(w)
	})
	target := model.Channel{Name: "edit-fixture", Type: model.ChannelTypeOpenAIChat, Enabled: true,
		SelectedModels: []string{"translate-lite", "translate-pro"}, ModelMapping: map[string]string{"translate": "translate-lite"},
		BaseUrls: []model.BaseUrl{{URL: "https://upstream.example"}}}
	if err := op.ChannelCreate(&target, e.ctx); err != nil {
		t.Fatal(err)
	}
	in["scope"], in["selection"] = "channels", gin.H{"channel_id": target.ID}
	for _, draft := range []bool{false, true} {
		read.Store(false)
		rec := postAssistantStream(t, e, e.ctx, in, func(f assistantTestFrame) {
			if f.Type == "read" && f.Label == "已读取渠道映射" {
				read.Store(true)
			}
		})
		if draft {
			rec.check(t, "read", "done")
			d := rec.frames[1].Result.Draft
			if d == nil || d.Before != "translate-lite" || d.After != "translate-pro" || d.ChannelID != target.ID {
				t.Fatal("draft missing or not bound to selected channel")
			}
		} else {
			rec.check(t, "read", "delta", "done")
			if rec.frames[1].Text != "查询完成" || rec.frames[2].Result.Reply != "查询完成" {
				t.Fatal("wrong agent reply")
			}
		}
		result := rec.frames[len(rec.frames)-1].Result
		if len(result.Reads) != 1 || result.Reads[0] != "inspect_mapping" || result.InputTokens != 20 || result.OutputTokens != 6 {
			t.Fatal("final receipt must retain read IDs and usage from both rounds")
		}
	}
	if current, err := op.ChannelGet(target.ID, e.ctx); err != nil || current.ModelMapping["translate"] != "translate-lite" || calls.Load() != 4 {
		t.Fatal("draft wrote data or triggered another send")
	}
}

func TestAssistantStreamTruncationAndCancellation(t *testing.T) {
	var calls atomic.Int32
	e, in := assistantStreamFixture(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Stream bool }
		if json.NewDecoder(r.Body).Decode(&req) != nil || !req.Stream {
			t.Error("unexpected non-stream retry")
		}
		n := calls.Add(1)
		switch n {
		case 5:
			http.Error(w, "upstream-failure-detail", http.StatusBadRequest)
			return
		case 6:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"object":"chat.completion","choices":[{"message":{"role":"assistant","content":"not a stream"},"finish_reason":"stop"}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		assistantSSEChunk(w, `{"role":"assistant","content":"片段"}`, "")
		w.(http.Flusher).Flush()
		switch n {
		case 1: // bare EOF
		case 2:
			assistantSSEEnd(w) // [DONE] without finish_reason
		case 3:
			assistantSSEChunk(w, `{}`, "length")
			assistantSSEEnd(w)
		case 4:
			assistantSSEChunk(w, `{}`, "stop")
			assistantSSEEnd(w)
		default:
			t.Error("extra upstream call")
		}
	})
	for i := 1; i <= 4; i++ {
		ctx, cancel := context.WithCancel(e.ctx)
		rec := postAssistantStream(t, e, ctx, in, func(f assistantTestFrame) {
			if i == 4 && f.Type == "delta" {
				cancel()
			}
		})
		cancel()
		rec.check(t, "delta", "error")
		if rec.frames[1].Message == "" || calls.Load() != int32(i) {
			t.Fatal("missing safe terminal error or unexpected retry")
		}
	}
	for i := 5; i <= 6; i++ {
		bad := postAssistantStream(t, e, e.ctx, in, nil)
		if bad.Code < 400 || len(bad.frames) != 0 || decodeAssistantEnvelope(t, bad.ResponseRecorder).Message != "assistant chat failed" ||
			strings.Contains(bad.Body.String(), "upstream-failure-detail") || calls.Load() != int32(i) {
			t.Fatal("upstream errors and non-SSE responses must fail before commit without retry")
		}
	}
}

func TestAssistantStreamRejectsConflictingToolBeforeRead(t *testing.T) {
	var calls atomic.Int32
	e, in := assistantStreamFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) != 1 {
			http.Error(w, "unexpected second request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		assistantSSEChunk(w, `{"role":"assistant","tool_calls":[{"index":0,"id":"one","type":"function","function":{"name":"inspect_page","arguments":"{}"}}]}`, "")
		// A normal Chat aggregate keeps only the first non-empty function name.
		assistantSSEChunk(w, `{"tool_calls":[{"index":0,"function":{"name":"inspect_record","arguments":""}}]}`, "tool_calls")
		assistantSSEEnd(w)
	})
	in["scope"], in["on_demand"] = "overview", true
	rec := postAssistantStream(t, e, e.ctx, in, nil)
	if rec.Code < 400 || len(rec.frames) != 0 || calls.Load() != 1 || decodeAssistantEnvelope(t, rec.ResponseRecorder).Message == "" {
		t.Fatal("ambiguous tool must not execute, emit a read, or enter another round")
	}
}
