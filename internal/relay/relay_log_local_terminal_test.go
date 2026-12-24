package relay

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func TestChannelGateExhaustedLogDetailsAndClientResponse(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)

	upstream := newGateUpstream(t, http.StatusOK, 0)
	channel := dbmodel.Channel{
		Name:          "gate-log-full",
		Type:          outbound.OutboundTypeOpenAIChat,
		Enabled:       true,
		Model:         "gate-log-model",
		MaxConcurrent: 1,
		BaseUrls:      []dbmodel.BaseUrl{{URL: upstream.URL}},
		Keys:          []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "gate-log-key"}},
		Priority:      1,
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}

	release := occupyChannelGate(t, channel.ID, 1)
	defer release()

	code, body, header := doGateChatRequest("gate-log-model")
	if code != http.StatusTooManyRequests {
		t.Fatalf("gate exhaustion client response = %d, want 429: %s", code, body)
	}
	if !strings.Contains(body, channelRateLimitedCode) {
		t.Fatalf("gate exhaustion body must keep code %s, got: %s", channelRateLimitedCode, body)
	}
	if header.Get("Retry-After") != "1" {
		t.Fatalf("gate exhaustion must keep Retry-After: 1, got %q", header.Get("Retry-After"))
	}

	logs, err := op.RelayLogList(ctx, nil, nil, 1, 10, nil)
	if err != nil {
		t.Fatalf("list relay logs: %v", err)
	}
	var row *dbmodel.RelayLog
	for i := range logs {
		if logs[i].RequestModelName == "gate-log-model" {
			row = &logs[i]
			break
		}
	}
	if row == nil {
		t.Fatalf("expected a gate exhaustion relay log, got %d rows", len(logs))
	}
	if row.ErrorStatus != http.StatusTooManyRequests || row.ErrorCode != channelRateLimitedCode {
		t.Fatalf("admin log gate terminal = %d/%q, want 429/%q", row.ErrorStatus, row.ErrorCode, channelRateLimitedCode)
	}
	if !strings.Contains(row.ErrorStrategy, "upstream_forwarded=false") {
		t.Fatalf("gate log strategy = %q, want upstream_forwarded=false", row.ErrorStrategy)
	}
	if !strings.Contains(row.Error, "all candidates busy") {
		t.Fatalf("gate log error text = %q, want the historical wording", row.Error)
	}

	reason := balancer.ChannelGateReasonConcurrency
	typedErr := newChannelGateExhaustedError(reason)
	legacyErr := fmt.Errorf("channel gate: all candidates busy (%s), no upstream attempt was sent", reason)
	if typedErr.Error() != legacyErr.Error() {
		t.Fatalf("typed gate error wording = %q, want byte-identical %q", typedErr.Error(), legacyErr.Error())
	}
	if _, _, _, ok := relayErrorDetails(typedErr); ok {
		t.Fatal("relayErrorDetails must not learn the log-only gate terminal")
	}
	if got := attemptStatusCode(0, typedErr); got != 0 {
		t.Fatalf("attemptStatusCode must stay unchanged for log-only gate terminal, got %d", got)
	}
	legacyStatus, legacyCode, legacyMessage := relayErrorResponse(legacyErr)
	typedStatus, typedCode, typedMessage := relayErrorResponse(typedErr)
	if typedStatus != legacyStatus || typedCode != legacyCode || typedMessage != legacyMessage {
		t.Fatalf("client projection changed: legacy=%d/%q/%q typed=%d/%q/%q",
			legacyStatus, legacyCode, legacyMessage, typedStatus, typedCode, typedMessage)
	}
}

func TestFirstTokenTimeoutLogDetails(t *testing.T) {
	ctx := setupRelayErrorDB(t)

	err := fmt.Errorf("channel slow-channel failed: %w", newFirstTokenTimeoutError(3))
	metrics := NewRelayMetrics(0, 0, "127.0.0.1", "first-token-model", nil)
	row := metrics.buildRelayLog(ctx, err, 3*time.Second, nil, 0, "")

	if row.ErrorStatus != http.StatusGatewayTimeout || row.ErrorCode != "moxia_first_token_timeout" {
		t.Fatalf("first-token timeout admin log = %d/%q, want 504/moxia_first_token_timeout", row.ErrorStatus, row.ErrorCode)
	}
	if !strings.Contains(row.ErrorStrategy, "first_token_timeout;upstream_forwarded=true") {
		t.Fatalf("first-token timeout strategy = %q, want first_token_timeout;upstream_forwarded=true", row.ErrorStrategy)
	}
	if !strings.Contains(row.Error, "first token timeout (3s)") {
		t.Fatalf("first-token timeout error text = %q", row.Error)
	}
	if _, _, _, ok := relayErrorDetails(err); ok {
		t.Fatal("relayErrorDetails must stay unchanged for first-token timeout")
	}
	if got := attemptStatusCode(0, err); got != 0 {
		t.Fatalf("attemptStatusCode must stay unchanged for first-token timeout, got %d", got)
	}
}

func TestOrdinaryUpstreamErrorLogDetailsUnchanged(t *testing.T) {
	ctx := setupRelayErrorDB(t)

	upErr := newUpstreamError(http.StatusBadGateway, []byte(`{"error":{"code":"upstream_bad","message":"bad gateway"}}`))
	status, code, strategy, ok := relayErrorDetails(upErr)
	if !ok || status != http.StatusBadGateway {
		t.Fatalf("upstream error details = ok:%t status:%d code:%q", ok, status, code)
	}
	metrics := NewRelayMetrics(0, 0, "127.0.0.1", "upstream-model", nil)
	row := metrics.buildRelayLog(ctx, upErr, time.Second, nil, 0, "")

	if row.ErrorStatus != status || row.ErrorCode != code {
		t.Fatalf("ordinary upstream log = %d/%q, want %d/%q", row.ErrorStatus, row.ErrorCode, status, code)
	}
	if !strings.HasPrefix(row.ErrorStrategy, strategy) {
		t.Fatalf("ordinary upstream strategy = %q, want prefix %q", row.ErrorStrategy, strategy)
	}
}
