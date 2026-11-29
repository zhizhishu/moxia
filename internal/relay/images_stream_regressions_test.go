package relay

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/price"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

func TestImagesIncompleteEventWithCommentIsDiscardedOnFailover(t *testing.T) {
	ctx := setupRelayErrorDB(t)
	setIdleSetting(t, dbmodel.SettingKeyRouteModeOverride, "fill_first")
	setIdleSetting(t, dbmodel.SettingKeyRelayFirstTokenTimeoutSwitchChannel, "true")
	setIdleSetting(t, dbmodel.SettingKeyFirstTokenTimeOutDefault, "1")
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamDataTimeoutSec, "30")
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "0")

	const modelName = "img-incomplete-event-with-comment"
	stalled, stalledHits := newFirstTokenUpstream(t, func(w http.ResponseWriter, r *http.Request, _ int32) {
		w.Header().Set("Content-Type", "text/event-stream")
		// Complete the wire frame so the identity reader can release it, but send no data.
		_, _ = w.Write([]byte("event: incomplete-image-event\n: waiting\n\n"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	healthy, healthyHits := newFirstTokenUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ int32) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: image_generation.completed\n" +
			`data: {"type":"image_generation.completed","data":[{"url":"https://img.example/completed.png"}]}` + "\n\n"))
	})
	createPathTestChannel(t, ctx, "incomplete-event", outbound.OutboundTypeOpenAIChat, stalled.URL, modelName, nil)
	createPathTestChannel(t, ctx, "completed-event", outbound.OutboundTypeOpenAIChat, healthy.URL, modelName, func(channel *dbmodel.Channel) {
		channel.Priority = 2
	})

	rec, c := newPathTestGin(http.MethodPost, "/v1/images/generations",
		`{"model":"`+modelName+`","prompt":"a cat","stream":true}`)
	ImagesHandler("/images/generations", c)

	if a, b := atomic.LoadInt32(stalledHits), atomic.LoadInt32(healthyHits); a != 1 || b != 1 {
		t.Fatalf("upstream attempts = (%d, %d), want (1, 1)", a, b)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "event: image_generation.completed\n") || !strings.Contains(body, "https://img.example/completed.png") {
		t.Fatalf("expected the replacement stream to complete, got %q", body)
	}
	if strings.Contains(body, "event: incomplete-image-event") {
		t.Errorf("an incomplete event name was sent to the client before failover")
	}
}

func TestImagesProviderErrorAtEOFDoesNotChargePerImage(t *testing.T) {
	t.Run("named_error", func(t *testing.T) {
		assertImagesProviderErrorAtEOFDoesNotCharge(t, "event: error\n"+
			`data: {"error":{"message":"image generation did not finish","type":"invalid_request_error"}}`+"\n\n")
	})
	t.Run("typed_error", func(t *testing.T) {
		assertImagesProviderErrorAtEOFDoesNotCharge(t,
			`data: {"type":"error","message":"image generation did not finish"}`+"\n\n")
	})
}

func assertImagesProviderErrorAtEOFDoesNotCharge(t *testing.T, terminalEvent string) {
	t.Helper()
	ctx := setupRelayErrorDB(t)
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "0")

	const modelName = "img-provider-error-at-eof"
	upstream, hits := newFirstTokenUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ int32) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(`data: {"type":"image_generation.partial_image","b64_json":"partial-image"}` + "\n\n" + terminalEvent))
	})
	createPathTestChannel(t, ctx, "image-provider-error", outbound.OutboundTypeOpenAIChat, upstream.URL, modelName, nil)
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{PerCall: 0.25})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })

	const startingBalance = 10
	user, err := op.UserCreate(dbmodel.UserCreateRequest{
		Username: "images-eof-billing", Password: "test-password-123",
		Role: dbmodel.UserRoleUser, Status: dbmodel.UserStatusActive, Balance: startingBalance,
	}, ctx)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	rec, c := newPathTestGin(http.MethodPost, "/v1/images/generations",
		`{"model":"`+modelName+`","prompt":"a cat","stream":true,"n":1}`)
	c.Set("user_id", user.ID)
	beforeStats := op.StatsTotalGet()
	ImagesHandler("/images/generations", c)

	if got := atomic.LoadInt32(hits); got != 1 {
		t.Fatalf("upstream attempts = %d, want 1", got)
	}
	if got := strings.Count(rec.Body.String(), imagesSafeErrorFrameMarker); got != 1 {
		t.Errorf("terminal error frames = %d, want one", got)
	}
	afterStats := op.StatsTotalGet()
	successes := afterStats.RequestSuccess - beforeStats.RequestSuccess
	failures := afterStats.RequestFailed - beforeStats.RequestFailed
	if successes != 0 || failures != 1 {
		t.Errorf("request counts after provider error: success +%d, failure +%d, want +0 and +1", successes, failures)
	}
	after, err := op.UserGet(user.ID)
	if err != nil {
		t.Fatalf("reload user: %v", err)
	}
	if after.Balance != startingBalance {
		t.Errorf("balance after failed image stream = %v, want %v (no image charge)", after.Balance, startingBalance)
	}
}
