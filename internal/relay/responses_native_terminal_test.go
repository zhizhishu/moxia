package relay

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	openaiInbound "github.com/zhizhishu/moxia/internal/transformer/inbound/openai"
	transformermodel "github.com/zhizhishu/moxia/internal/transformer/model"
	openaiOutbound "github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
)

type nativeTerminalSignalWriter struct {
	gin.ResponseWriter
	completed chan struct{}
	once      sync.Once
}

func (w *nativeTerminalSignalWriter) Write(b []byte) (int, error) {
	if bytes.Contains(b, []byte(`"type":"response.completed"`)) {
		w.once.Do(func() { close(w.completed) })
	}
	return w.ResponseWriter.Write(b)
}

func TestNativeResponsesSSEIgnoresBusinessEventsAfterCompleted(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	sig := &nativeTerminalSignalWriter{ResponseWriter: c.Writer, completed: make(chan struct{})}
	c.Writer = sig
	var tickMu sync.Mutex
	tick := time.Unix(0, 0)
	nextTick := func() time.Time {
		tickMu.Lock()
		defer tickMu.Unlock()
		tick = tick.Add(time.Second)
		return tick
	}
	clock := &relayTotalClock{now: nextTick}
	ra := &relayAttempt{relayRequest: &relayRequest{
		c:               c,
		inboundType:     inbound.InboundTypeOpenAIResponse,
		inAdapter:       &openaiInbound.ResponseInbound{},
		requestModel:    "gpt-5.5",
		internalRequest: &transformermodel.InternalLLMRequest{Model: "gpt-5.5", RawAPIFormat: transformermodel.APIFormatOpenAIResponse},
		totalClock:      clock,
	}}
	pr, pw := io.Pipe()
	response := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       pr,
	}
	done := make(chan error, 1)
	go func() {
		done <- ra.handleStreamResponse(c.Request.Context(), response, &openaiOutbound.ResponseOutbound{})
	}()
	postTimes := make(chan time.Time, 1)
	go func() {
		defer pw.Close()
		write := func(data string) { _, _ = fmt.Fprintf(pw, "data: %s\n\n", data) }
		write(`{"type":"response.created","sequence_number":0,"response":{"id":"resp_post","object":"response","created_at":123,"model":"gpt-5.5","status":"in_progress","output":[]}}`)
		write(`{"type":"response.output_text.delta","sequence_number":1,"item_id":"msg_post","output_index":0,"content_index":0,"delta":"A"}`)
		write(`{"type":"response.completed","sequence_number":2,"response":{"id":"resp_post","object":"response","created_at":123,"model":"gpt-5.5","status":"completed","output":[]}}`)
		<-sig.completed
		postTimes <- nextTick()
		write(`{"type":"response.output_text.delta","sequence_number":3,"item_id":"msg_post","output_index":0,"content_index":0,"delta":"AFTER"}`)
		write(`[DONE]`)
	}()
	if err := <-done; err != nil {
		t.Fatalf("handle stream response: %v", err)
	}
	postTime := <-postTimes
	body := rec.Body.String()
	if strings.Contains(body, "AFTER") {
		t.Fatalf("post-completed business event was forwarded: %s", body)
	}
	if strings.Count(body, `"type":"response.completed"`) != 1 || strings.Count(body, "[DONE]") != 1 {
		t.Fatalf("terminal event/DONE duplicated or lost: %s", body)
	}
	clock.mu.Lock()
	last := clock.lastContentAt
	clock.mu.Unlock()
	if !last.Before(postTime) {
		t.Fatalf("post-completed event refreshed content timing: last=%v post=%v", last, postTime)
	}
}
