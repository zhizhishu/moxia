package relay

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// TestHandlerDisableCircuitBreakerBypassesShortCircuit proves the per-channel
// "no circuit breaker" switch makes a channel forward EVERY request to the upstream
// like a direct client. Both variants run the same three-request sequence against an
// upstream that always fails (500), with the trip threshold lowered to 1:
//
//   - default (flag=false): requests 1 & 2 from two distinct sessions reach the
//     single-session anti-false-trip quorum and trip the breaker, so request 3 is
//     short-circuited locally (503 moxia_channel_circuit_open) WITHOUT touching the
//     upstream.
//   - flag=true: failures record no breaker state, so all three requests are forwarded
//     to the upstream instead of being short-circuited.
//
// The discriminator is the upstream hit count (2 vs 3) plus whether request 3 comes back
// as a synthetic circuit-open rejection.
func TestHandlerDisableCircuitBreakerBypassesShortCircuit(t *testing.T) {
	gin.SetMode(gin.TestMode)

	run := func(t *testing.T, disableCircuitBreaker bool) (upstreamHits int, secondCode int, secondBody string) {
		ctx := setupRelayCircuitBypassDB(t)
		// Lower the trip threshold so a single upstream failure opens the breaker on the
		// default path — otherwise it would take getThreshold()=10 failing requests.
		if err := op.SettingSetString(dbmodel.SettingKeyCircuitBreakerThreshold, "1"); err != nil {
			t.Fatalf("set circuit threshold: %v", err)
		}
		// This test is about breaker short-circuiting, not about rescue pacing: with a
		// DisableCircuitBreaker channel the automatic-recovery loop keeps re-attempting
		// the always-failing upstream until the rescue budget runs out, so the hit count
		// would no longer be a breaker signal. Budget 0 is the documented "no auto-rescue"
		// setting (relay_no_breaker_retry_budget_seconds=0), which leaves the forwarding
		// behaviour this test actually asserts untouched.
		if err := op.SettingSetString(dbmodel.SettingKeyRelayNoBreakerRetryBudgetSec, "0"); err != nil {
			t.Fatalf("disable rescue budget: %v", err)
		}
		// 本用例锁的是「熔断短路」这条本地判定在 wire 上的可辨识性（moxia_channel_circuit_open），
		// 所以显式选旧错误体档位；统一档位（默认）下它会被投影成 503 / service_unavailable，
		// 由 TestUnifiedUpstreamFailuresProjectTo503 覆盖。
		if err := op.SettingSetString(dbmodel.SettingKeyUpstreamErrorBodyMode, "redacted_upstream"); err != nil {
			t.Fatalf("pin legacy body mode: %v", err)
		}

		var mu sync.Mutex
		hits := 0
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			hits++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"upstream boom"}}`))
		}))
		t.Cleanup(upstream.Close)

		channel := dbmodel.Channel{
			Name:                  "circuit-bypass-channel",
			Type:                  outbound.OutboundTypeOpenAIChat,
			Enabled:               true,
			DisableCircuitBreaker: disableCircuitBreaker,
			BaseUrls:              []dbmodel.BaseUrl{{URL: upstream.URL}},
			Keys:                  []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "the-key"}},
			Model:                 "upstream-model",
			ModelMapping:          map[string]string{"request-model": "upstream-model"},
			Priority:              1,
		}
		if err := op.ChannelCreate(&channel, ctx); err != nil {
			t.Fatalf("create channel: %v", err)
		}
		// The breaker store is a package global keyed by channel ID; clear any leftover
		// state (e.g. a channel ID reused across tests) so this channel starts closed.
		balancer.ResetChannel(channel.ID)

		doRequest := func(sessionID string) (int, string) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{
				"model":"request-model",
				"messages":[{"role":"user","content":"ping"}]
			}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Session-Id", sessionID)
			c.Request = req
			c.Set("api_key_id", 0)
			c.Set("user_id", 0)
			c.Set("request_ip", "127.0.0.1")
			Handler(inbound.InboundTypeOpenAIChat, c)
			return rec.Code, rec.Body.String()
		}

		// Requests 1 & 2 from two distinct sessions satisfy the breaker quorum on default mode.
		doRequest("sess-1")
		doRequest("sess-2")
		// Request 3: the discriminating one.
		code, body := doRequest("sess-3")

		mu.Lock()
		total := hits
		mu.Unlock()
		return total, code, body
	}

	t.Run("default trips breaker and short-circuits request 3", func(t *testing.T) {
		hits, code, body := run(t, false)
		if hits != 2 {
			t.Fatalf("default: expected upstream hit ONLY on requests 1-2 (breaker short-circuits request 3), got %d hits", hits)
		}
		if code != http.StatusServiceUnavailable {
			t.Fatalf("default: expected request 3 short-circuited with 503, got %d body %s", code, body)
		}
		if !strings.Contains(body, "moxia_channel_circuit_open") {
			t.Fatalf("default: expected circuit-open error code on request 3, got %s", body)
		}
	})

	t.Run("disable_circuit_breaker forwards every request", func(t *testing.T) {
		hits, _, body := run(t, true)
		if hits != 3 {
			t.Fatalf("disable_circuit_breaker: expected ALL THREE requests forwarded to upstream, got %d hits", hits)
		}
		if strings.Contains(body, "moxia_channel_circuit_open") {
			t.Fatalf("disable_circuit_breaker: request 3 must NOT be short-circuited as circuit_open, got %s", body)
		}
	})
}

func setupRelayCircuitBypassDB(t *testing.T) context.Context {
	t.Helper()

	balancer.ResetRuntimeTelemetry()
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "octopus.db"), false); err != nil {
		t.Fatalf("init db: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Fatalf("close db: %v", err)
		}
	})
	if err := op.InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	disableRelayInterventionForTest(t)
	return context.Background()
}
