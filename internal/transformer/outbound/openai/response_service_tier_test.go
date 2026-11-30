package openai

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestResponsesServiceTierComesOnlyFromTerminalCompletedEvent(t *testing.T) {
	out := &ResponseOutbound{}
	created, err := out.TransformStream(context.Background(), []byte(`{"type":"response.created","response":{"id":"resp_1","model":"gpt-5.6","service_tier":"auto","status":"in_progress"}}`))
	if err != nil {
		t.Fatalf("created transform: %v", err)
	}
	if created == nil || created.ServiceTier != "" {
		t.Fatalf("created/in_progress service_tier must be ignored, got %#v", created)
	}
	completed, err := out.TransformStream(context.Background(), []byte(`{"type":"response.completed","response":{"id":"resp_1","model":"gpt-5.6","service_tier":"default","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}}`))
	if err != nil {
		t.Fatalf("completed transform: %v", err)
	}
	if completed == nil || completed.ServiceTier != "default" {
		t.Fatalf("terminal service_tier = %#v, want default", completed)
	}
}

func TestResponsesServiceTierTerminalPriorityAndNonStreamTopLevel(t *testing.T) {
	out := &ResponseOutbound{}
	completed, err := out.TransformStream(context.Background(), []byte(`{"type":"response.completed","response":{"id":"resp_1","model":"gpt-5.6","service_tier":"priority","status":"completed","output":[]}}`))
	if err != nil {
		t.Fatalf("completed transform: %v", err)
	}
	if completed == nil || completed.ServiceTier != "priority" {
		t.Fatalf("terminal priority service_tier = %#v", completed)
	}

	res, err := (&ResponseOutbound{}).TransformResponse(context.Background(), &http.Response{
		StatusCode: 200,
		Body:       io.NopCloser(strings.NewReader(`{"object":"response","id":"resp_1","model":"gpt-5.6","service_tier":"priority","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`)),
	})
	if err != nil {
		t.Fatalf("non-stream transform: %v", err)
	}
	if res.ServiceTier != "priority" {
		t.Fatalf("non-stream top-level service_tier = %q, want priority", res.ServiceTier)
	}
}
