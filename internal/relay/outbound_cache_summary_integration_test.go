package relay

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
)

func TestOutboundCacheSummaryPreparationDispatchAndNormalSpan(t *testing.T) {
	_, parent, channel := setupRaceTestRequest(t, "http://upstream.example")
	if err := op.InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	enableOutboundBodyLogForTest(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()
	body := `{"system":"s","messages":[{"role":"user","content":[{"type":"text","text":"` +
		strings.Repeat("x", upstreamRequestBodyLogLimit+1024) +
		`"},{"type":"tool_result","tool_use_id":"t","content":"","is_error":true,"cache_control":{"type":"ephemeral"}}]}]}`
	adapter := outboundPrepTestAdapter{transform: func(ctx context.Context, _ *transformerModel.InternalLLMRequest, _, _ string) (*http.Request, error) {
		return http.NewRequestWithContext(ctx, http.MethodPost, upstream.URL, strings.NewReader(body))
	}}
	ra := &relayAttempt{relayRequest: parent, channel: channel, usedKey: dbmodel.ChannelKey{ID: 1}}
	span := parent.iter.StartAttempt(channel.ID, 1, channel.Name)
	for _, payload := range []string{body, `{"messages":[`} {
		body = payload
		prepared, err := ra.prepareOutboundAttempt(context.Background(), adapter, &outboundRetryOptions{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if parent.metrics.cacheSummarySent != nil && payload == `{"messages":[` && parent.metrics.cacheSummarySent.Total != 1 {
			t.Fatal("preparing a resend must preserve the previous actual send")
		}
		resp, err := ra.dispatchUpstream(upstream.Client(), prepared.request)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if payload != `{"messages":[` {
			summary := parent.metrics.cacheSummarySent
			if summary == nil || summary.BodyBytes != len(payload) || summary.Slots[0].Path != "messages[0].content[1]" {
				t.Fatalf("full post-override capture missing: %#v", summary)
			}
			if !strings.Contains(parent.metrics.upstreamRequestBody, "truncated") {
				t.Fatal("existing body storage truncation must remain")
			}
		}
	}
	ra.endAttemptSpan(span, dbmodel.AttemptFailed, 500, "fixture")
	summary := parent.iter.Attempts()[0].CacheSummary
	if summary == nil || summary.Status != dbmodel.OutboundCacheSummaryStatusParseError || summary.Total != 0 {
		t.Fatalf("normal attempt must carry its last actual malformed send: %#v", summary)
	}
	if parent.metrics.debug != nil {
		t.Fatal("summary collection must not require debug mode")
	}
}

func TestOutboundCacheSummaryRaceWinnerAndLoserAttempts(t *testing.T) {
	loserSeen := make(chan struct{})
	loser := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(loserSeen)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"fixture"}}`))
	}))
	defer loser.Close()
	winner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-loserSeen:
		case <-time.After(5 * time.Second):
			w.WriteHeader(http.StatusGatewayTimeout)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-fixture","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer winner.Close()
	_, parent, loserChannel := setupRaceTestRequest(t, loser.URL)
	if err := op.InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	enableOutboundBodyLogForTest(t)
	loserOverride := `{"system":[{"type":"text","text":"s","cache_control":{"type":"ephemeral"}}]}`
	winnerOverride := `{"tools":[{"name":"fixture","input_schema":{},"cache_control":{"type":"ephemeral","ttl":"1h"}}]}`
	loserChannel.ParamOverride = &loserOverride
	winnerChannel := *loserChannel
	winnerChannel.ID = 2
	winnerChannel.Name = "winner"
	winnerChannel.BaseUrls = []dbmodel.BaseUrl{{URL: winner.URL}}
	winnerChannel.ParamOverride = &winnerOverride
	result, selected := runRaceContenders(parent, []raceContender{
		{channel: loserChannel, key: dbmodel.ChannelKey{ID: 1, ChannelID: 1, Enabled: true, ChannelKey: "loser"}, internalRequest: parent.internalRequest, runtimeModel: "gpt-4o"},
		{channel: &winnerChannel, key: dbmodel.ChannelKey{ID: 2, ChannelID: 2, Enabled: true, ChannelKey: "winner"}, internalRequest: parent.internalRequest, runtimeModel: "gpt-4o"},
	}, "chat", 30)
	if !result.Success || selected == nil {
		t.Fatalf("race result: %#v", result)
	}
	seen := map[int]string{}
	for _, attempt := range parent.iter.Attempts() {
		if attempt.CacheSummary == nil || len(attempt.CacheSummary.Slots) != 1 {
			t.Fatalf("each sent racer must retain its own summary: %#v", attempt)
		}
		seen[attempt.ChannelID] = attempt.CacheSummary.Slots[0].Path
	}
	if seen[1] != "system[0]" || seen[2] != "tools[0]" {
		t.Fatalf("winner/loser attribution mixed: %#v", seen)
	}
	if bytes.Contains([]byte(parent.metrics.upstreamRequestBody), []byte(`"system"`)) {
		t.Fatal("winner body must not contain the loser's override")
	}
}
