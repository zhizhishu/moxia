package relay

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/relay/balancer"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

func TestU4IndependentSendersShareChannelCapacityWithChat(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	t.Cleanup(func() { _ = op.RelayLogClear(context.Background(), nil) })

	for _, tc := range []struct {
		name, path string
		handle     gin.HandlerFunc
	}{
		{"images", "/images/generations", func(c *gin.Context) { ImagesHandler("/images/generations", c) }},
		{"raw", "/completions", func(c *gin.Context) {
			RawProtocolHandler(RawProtocolOptions{Endpoint: "/completions", Name: "completions"}, c)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != "/v1"+tc.path {
					t.Errorf("unexpected upstream request: %s %s", r.Method, r.URL.Path)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":{"type":"invalid_request_error","message":"invalid fixture input"}}`)
			}))
			t.Cleanup(upstream.Close)

			model := "u4-gate-" + tc.name
			channel := createPathTestChannel(t, ctx, model, outbound.OutboundTypeOpenAIChat, upstream.URL, model, func(ch *dbmodel.Channel) {
				ch.MaxConcurrent = 1
				ch.RPMLimit = 1
				ch.TPMLimit = 1000
			})
			body := `{"model":"` + model + `","prompt":"u4 gate fixture"}`
			call := func() *httptest.ResponseRecorder {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1"+tc.path, strings.NewReader(body))
				c.Request.Header.Set("Content-Type", "application/json")
				c.Set("request_ip", "127.0.0.1")
				tc.handle(c)
				return rec
			}

			release := occupyChannelGate(t, channel.ID, 1)
			defer release()
			beforeRPM := balancer.ChannelGateCurrentRPM(channel.ID)
			beforeTPM := balancer.ChannelGateCurrentTPM(channel.ID)
			blocked := call()
			if blocked.Code != http.StatusTooManyRequests || hits.Load() != 0 ||
				balancer.ChannelGateCurrentRPM(channel.ID) != beforeRPM ||
				balancer.ChannelGateCurrentTPM(channel.ID) != beforeTPM {
				t.Fatalf("occupied channel: HTTP %d hits=%d body=%s", blocked.Code, hits.Load(), blocked.Body)
			}
			release()
			failed := call()
			if failed.Code != http.StatusBadRequest || hits.Load() != 1 ||
				balancer.ChannelGateCurrentRPM(channel.ID) != 1 ||
				balancer.ChannelGateCurrentTPM(channel.ID) != int64(len(body))/4 {
				t.Fatalf("dispatched failure: HTTP %d hits=%d rpm=%d tpm=%d body=%s", failed.Code, hits.Load(),
					balancer.ChannelGateCurrentRPM(channel.ID), balancer.ChannelGateCurrentTPM(channel.ID), failed.Body)
			}
			if !balancer.ChannelGateHasRoom(channel.ID, 1, 0, 0) {
				t.Fatal("failed upstream request leaked its concurrency slot")
			}
			status, response, _ := doGateChatRequest(model)
			if status != http.StatusTooManyRequests || hits.Load() != 1 || !strings.Contains(response, "channel_rate_limited") {
				t.Fatalf("chat request after shared RPM was used: HTTP %d hits=%d body=%s", status, hits.Load(), response)
			}
		})
	}
}

func TestU4AsyncImageReleasesChannelAfterCancel(t *testing.T) {
	balancer.ResetChannelGates()
	t.Cleanup(balancer.ResetChannelGates)
	sent := make(chan struct{})
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			close(sent)
			<-r.Context().Done()
			return
		}
		_, _ = io.WriteString(w, `{"data":[]}`)
	}))
	t.Cleanup(upstream.Close)
	channel := &dbmodel.Channel{
		ID: 9704, Type: outbound.OutboundTypeOpenAIChat, MaxConcurrent: 1, RPMLimit: 2, TPMLimit: 1000,
		BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL}},
	}
	run := func(ctx context.Context, payload string) (int, error) {
		status, _, _, err := ImageTaskRunUpstream(ctx, channel, "u4-fake-key", dbmodel.ImageTaskEndpointGenerations, "u4-model", []byte(payload), nil)
		return status, err
	}
	if status, err := run(t.Context(), "{"); status != 0 || err == nil ||
		calls.Load() != 0 || balancer.ChannelGateCurrentRPM(channel.ID) != 0 || balancer.ChannelGateCurrentTPM(channel.ID) != 0 {
		t.Fatalf("invalid stored request: HTTP %d hits=%d err=%v", status, calls.Load(), err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	const payload = `{"prompt":"u4 async fixture"}`
	go func() { _, err := run(ctx, payload); done <- err }()
	select {
	case <-sent:
	case err := <-done:
		t.Fatalf("request returned before response headers: %v", err)
	case <-ctx.Done():
		t.Fatal("upstream did not send response headers")
	}
	if status, err := run(ctx, payload); status != 0 || !errors.Is(err, ErrImageTaskChannelGateBusy) ||
		calls.Load() != 1 || balancer.ChannelGateCurrentRPM(channel.ID) != 1 {
		t.Fatalf("response body still open: HTTP %d hits=%d rpm=%d err=%v",
			status, calls.Load(), balancer.ChannelGateCurrentRPM(channel.ID), err)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled in-flight read returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled request did not return")
	}
	retryCtx, cancelRetry := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelRetry()
	if status, err := run(retryCtx, payload); status != http.StatusOK || err != nil ||
		calls.Load() != 2 || balancer.ChannelGateCurrentRPM(channel.ID) != 2 {
		t.Fatalf("request after cancel: HTTP %d hits=%d rpm=%d err=%v",
			status, calls.Load(), balancer.ChannelGateCurrentRPM(channel.ID), err)
	}
}
