package relay

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

const (
	mx16Model = "mx16-fixture-upstream"
	mx16OK    = `{"id":"mx16","object":"chat.completion","model":"mx16-fixture-upstream","choices":[{"index":0,"message":{"role":"assistant","content":"fixture accepted"},"finish_reason":"stop"}]}`
)

func mx16Tiers() []string {
	return []string{dbmodel.CircuitModeDirect, dbmodel.CircuitModeGentle, dbmodel.CircuitModeStandard}
}

// Create a real candidate, but only against an ephemeral SQLite DB and loopback server.
func mx16Channel(t *testing.T, mode, url string, keyCount int) dbmodel.Channel {
	t.Helper()
	ch := dbmodel.Channel{
		Name: "mx16-loopback", Type: outbound.OutboundTypeOpenAIChat, CircuitMode: mode,
		Enabled: true, Priority: 1, Model: mx16Model,
		ModelMapping: map[string]string{"request-model": mx16Model},
		BaseUrls:     []dbmodel.BaseUrl{{URL: url}},
	}
	for i := 0; i < keyCount; i++ {
		ch.Keys = append(ch.Keys, dbmodel.ChannelKey{Enabled: true, ChannelKey: "fixture-" + string(rune('a'+i))})
	}
	if err := op.ChannelCreate(&ch, context.Background()); err != nil {
		t.Fatal(err)
	}
	balancer.ResetChannel(ch.ID)
	t.Cleanup(func() { balancer.ResetChannel(ch.ID) })
	return ch
}

func mx16Request(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	rec, c := newChatGin()
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", strings.NewReader(
		`{"model":"request-model","stream":false,"messages":[{"role":"user","content":"synthetic question"}]}`))
	c.Request.Header.Set("Content-Type", "application/json")
	Handler(inbound.InboundTypeOpenAIChat, c)
	if ctx.Err() != nil {
		t.Fatalf("request timed out instead of reaching a relay terminal: %v", ctx.Err())
	}
	return rec
}

func mx16WireOK(rec *httptest.ResponseRecorder) bool {
	return rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), "fixture accepted")
}

func mx16Accept(t *testing.T) (string, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(mx16OK))
	}))
	t.Cleanup(up.Close)
	return up.URL, &hits
}

// Only local evidence of a transient outage is seeded. No provider quota, credential
// refusal, Retry-After, or administrative disable is present. The receiver is healthy.
func TestMX16DirectCanReachRecoveredLocalCandidate(t *testing.T) {
	for _, seed := range []string{"open_tuple", "soft_cooldown", "poor_history_only"} {
		t.Run(seed, func(t *testing.T) {
			setupRescueDeadlineDB(t)
			setRetryAfterTestSetting(t, dbmodel.SettingKeyRelayInterventionEnabled, "false")
			setRetryAfterTestSetting(t, dbmodel.SettingKeyCircuitBreakerThreshold, "1")
			url, hits := mx16Accept(t)
			ch := mx16Channel(t, dbmodel.CircuitModeDirect, url, 1)
			key := ch.Keys[0]
			switch seed {
			case "open_tuple":
				balancer.RecordFailureWithStatusScoped(ch.ID, key.ID, mx16Model, "chat", "", 500)
				if tripped, left := balancer.IsTrippedScoped(ch.ID, key.ID, mx16Model, "chat", ""); !tripped || left <= 0 {
					t.Fatal("fixture did not open the exact chat tuple")
				}
			case "soft_cooldown":
				balancer.RecordRuntimeFailure(ch.ID, key.ID, mx16Model, 503, time.Millisecond, 0)
				if got := balancer.SnapshotKeyRuntime(ch.ID, key.ID, mx16Model); got.CooldownRemainingMs <= 0 {
					t.Fatalf("no local cooldown: %+v", got)
				}
			case "poor_history_only":
				for range 12 {
					balancer.RecordRuntimeFailure(ch.ID, key.ID, mx16Model, 0, 3*time.Second, 0)
				}
				got := balancer.SnapshotKeyRuntime(ch.ID, key.ID, mx16Model)
				if got.ConsecutiveFailures != 12 || got.RequestSuccess != 0 || got.CooldownRemainingMs != 0 {
					t.Fatalf("bad-history witness contaminated by a cooldown or success: %+v", got)
				}
			}
			rec := mx16Request(t)
			if hits.Load() != 1 || !mx16WireOK(rec) {
				t.Fatalf("recovered route: calls=%d status=%d body=%s", hits.Load(), rec.Code, rec.Body.String())
			}
		})
	}
}

func TestMX16OperatorDisableWinsInEveryTier(t *testing.T) {
	for _, mode := range mx16Tiers() {
		for _, level := range []string{"channel", "key"} {
			t.Run(mode+"/"+level, func(t *testing.T) {
				setupRescueDeadlineDB(t)
				setRetryAfterTestSetting(t, dbmodel.SettingKeyRelayInterventionEnabled, "false")
				url, hits := mx16Accept(t)
				ch := mx16Channel(t, mode, url, 1)
				if rec := mx16Request(t); !mx16WireOK(rec) || hits.Load() != 1 {
					t.Fatalf("enabled control was not routable: calls=%d status=%d", hits.Load(), rec.Code)
				}
				off := false
				if level == "key" {
					_, err := op.ChannelUpdate(&dbmodel.ChannelUpdateRequest{
						ID: ch.ID, KeysToUpdate: []dbmodel.ChannelKeyUpdateRequest{{ID: ch.Keys[0].ID, Enabled: &off}},
					}, context.Background())
					if err != nil {
						t.Fatal(err)
					}
				} else if err := op.ChannelEnabled(ch.ID, false, context.Background()); err != nil {
					t.Fatal(err)
				}
				rec := mx16Request(t)
				if hits.Load() != 1 || rec.Code < http.StatusBadRequest {
					t.Fatalf("disabled candidate dispatched or caller saw success: calls=%d status=%d", hits.Load(), rec.Code)
				}
			})
		}
	}
}

// mx16KeyedUpstream 按 Authorization 区分 key：first 的回答由 refuse 决定，其余 key 恒 200。
// refuseOnce=true 时 first 只拒绝第一次，之后同样回 200（用来看下一个请求是否还会派发它）。
func mx16KeyedUpstream(t *testing.T, status int, body, retryAfter string, refuseOnce bool) (string, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	var first, others atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") == "Bearer fixture-a" {
			if n := first.Add(1); !refuseOnce || n == 1 {
				if retryAfter != "" {
					w.Header().Set("Retry-After", retryAfter)
				}
				w.WriteHeader(status)
				_, _ = w.Write([]byte(body))
				return
			}
		} else {
			others.Add(1)
		}
		_, _ = w.Write([]byte(mx16OK))
	}))
	t.Cleanup(up.Close)
	return up.URL, &first, &others
}

// 用户拍板：上游拒绝（额度耗尽、Retry-After 限流）时，三档都在本请求内立即换下一把 key 成功，
// 不因「同账号」推测而提前结束；内容政策拒绝是客户端问题，终态不换 key。
func TestMX16UpstreamRefusalRotatesWithinRequest(t *testing.T) {
	for _, mode := range mx16Tiers() {
		for _, tc := range []struct {
			name, body, retryAfter string
			status                 int
			rotate                 bool
		}{
			{"retry_after", `{"error":{"code":"rate_limit_exceeded","message":"Account rate limit; wait before retrying"}}`, "300", 429, true},
			{"account_quota", `{"error":{"code":"insufficient_quota","message":"Account quota exhausted for all account keys"}}`, "", 429, true},
			{"auth_401", `{"error":{"code":"invalid_api_key"}}`, "", 401, true},
			{"auth_403", `{"error":{"code":"invalid_api_key"}}`, "", 403, true},
			{"content_policy", `{"error":{"code":"content_policy_violation","message":"Request refused by policy"}}`, "", 403, false},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				setupRescueDeadlineDB(t)
				setRetryAfterTestSetting(t, dbmodel.SettingKeyRelayInterventionEnabled, "false")
				url, first, others := mx16KeyedUpstream(t, tc.status, tc.body, tc.retryAfter, false)
				mx16Channel(t, mode, url, 2)
				started := time.Now()
				rec := mx16Request(t)
				if tc.rotate {
					if !mx16WireOK(rec) || first.Load() != 1 || others.Load() != 1 {
						t.Fatalf("refusal must rotate to the sibling key: status=%d first=%d sibling=%d body=%s", rec.Code, first.Load(), others.Load(), rec.Body.String())
					}
					if time.Since(started) > 5*time.Second {
						t.Fatalf("Retry-After on one key must not delay the sibling: took %s", time.Since(started))
					}
					return
				}
				if rec.Code != http.StatusForbidden || others.Load() != 0 {
					t.Fatalf("content-policy terminal lost: status=%d sibling=%d body=%s", rec.Code, others.Load(), rec.Body.String())
				}
			})
		}
	}
}

// Direct keeps its quota behavior. Auth quarantine applies to all three modes.
func TestMX16DirectKeepsDispatchingRefusedKey(t *testing.T) {
	for _, mode := range mx16Tiers() {
		for _, tc := range []struct {
			name, body string
			status     int
			checkTiers bool // 是否连 gentle/standard 也断言「下一请求不再派发」
		}{
			{"strong_auth", `{"error":{"code":"invalid_api_key","message":"Incorrect API key provided"}}`, 401, true},
			{"account_quota", `{"error":{"code":"insufficient_quota","message":"Account quota exhausted"}}`, 429, false},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				setupRescueDeadlineDB(t)
				setRetryAfterTestSetting(t, dbmodel.SettingKeyRelayInterventionEnabled, "false")
				url, first, _ := mx16KeyedUpstream(t, tc.status, tc.body, "", true)
				mx16Channel(t, mode, url, 1)
				if rec := mx16Request(t); mx16WireOK(rec) || first.Load() != 1 {
					t.Fatalf("first request must see the refusal once: status=%d calls=%d", rec.Code, first.Load())
				}
				rec := mx16Request(t)
				switch {
				case mode == dbmodel.CircuitModeDirect && !tc.checkTiers:
					if first.Load() != 2 || !mx16WireOK(rec) {
						t.Fatalf("direct must dispatch the refused key again: calls=%d status=%d body=%s", first.Load(), rec.Code, rec.Body.String())
					}
				case tc.checkTiers:
					if first.Load() != 1 {
						t.Fatalf("%s must stop dispatching a credential the upstream declared dead: calls=%d", mode, first.Load())
					}
				}
			})
		}
	}
}

// Exercise admission and settlement on the real clock-reading gates. Inside
// synctest only logical time advances: no service, scheduler tick or wall sleep.
func TestMX16TemporaryOutageSingleTrialThenRecovery(t *testing.T) {
	for _, mode := range []string{dbmodel.CircuitModeGentle, dbmodel.CircuitModeStandard} {
		t.Run(mode, func(t *testing.T) {
			setupRescueDeadlineDB(t)
			setRetryAfterTestSetting(t, dbmodel.SettingKeyCircuitBreakerThreshold, "10")
			setRetryAfterTestSetting(t, dbmodel.SettingKeyCircuitBreakerCooldown, "30")
			synctest.Test(t, func(t *testing.T) {
				ch := dbmodel.Channel{ID: 761604, Enabled: true, CircuitMode: mode, MaxRestSeconds: 120}
				const key, api = 17, 11
				balancer.ResetChannel(ch.ID)
				defer balancer.ResetChannel(ch.ID)
				defer balancer.SetChannelRestCap(ch.ID, 0)
				fail := func(caller string) {
					recordProtection(&ch, key, api, caller, mx16Model, "chat", "", 503, nil, time.Millisecond)
				}
				blocked := func() (bool, time.Duration) {
					if mode == dbmodel.CircuitModeStandard {
						return balancer.IsTrippedScoped(ch.ID, key, mx16Model, "chat", "")
					}
					state, left := restDecision(&ch, api, "ordinary")
					return state != "", left
				}
				threshold := 3
				if mode == dbmodel.CircuitModeStandard {
					threshold = 10
				}
				for i := 1; i <= threshold; i++ {
					caller := "independent-A"
					if i%2 == 0 {
						caller = "independent-B"
					}
					fail(caller)
					if i < threshold {
						if stop, _ := blocked(); stop {
							t.Fatalf("blocked prematurely at failure %d", i)
						}
					}
				}
				for trial := 1; trial <= 2; trial++ {
					stop, left := blocked()
					if !stop || left <= 0 || left > 120*time.Second {
						t.Fatalf("trial %d: missing bounded rest: blocked=%v left=%v", trial, stop, left)
					}
					time.Sleep(left - time.Nanosecond)
					if stop, _ := blocked(); !stop {
						t.Fatalf("trial %d admitted early", trial)
					}
					time.Sleep(time.Nanosecond)
					if stop, _ := blocked(); stop {
						t.Fatalf("trial %d did not open at expiry", trial)
					}
					if stop, _ := blocked(); !stop {
						t.Fatalf("trial %d admitted a second in-flight request", trial)
					}
					if trial == 1 {
						fail("independent-A")
					} else {
						balancer.RecordProtectedSuccess(ch.ID, key, mx16Model, "chat", "", api, "ordinary")
					}
				}
				for range 2 {
					if stop, _ := blocked(); stop {
						t.Fatal("a successful trial did not restore ordinary traffic")
					}
				}
			})
		})
	}
}

func TestMX16DirectStillEnforcesConfiguredCapacity(t *testing.T) {
	for _, limit := range []string{"RPM", "TPM", "concurrency"} {
		t.Run(limit, func(t *testing.T) {
			setupRescueDeadlineDB(t)
			balancer.ResetChannelGates()
			t.Cleanup(balancer.ResetChannelGates)
			setRetryAfterTestSetting(t, dbmodel.SettingKeyRelayInterventionEnabled, "false")
			url, hits := mx16Accept(t)
			ch := mx16Channel(t, dbmodel.CircuitModeDirect, url, 1)
			setLimit := func(value int) {
				req := dbmodel.ChannelUpdateRequest{ID: ch.ID}
				switch limit {
				case "RPM":
					req.RPMLimit = &value
				case "TPM":
					req.TPMLimit = &value
				case "concurrency":
					req.MaxConcurrent = &value
				}
				if _, err := op.ChannelUpdate(&req, context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			setLimit(1)
			release := func() {}
			if limit == "concurrency" {
				release = occupyChannelGate(t, ch.ID, 1)
				defer release()
			} else {
				// The first actual relay attempt fills the selected sliding window.
				if rec := mx16Request(t); !mx16WireOK(rec) || hits.Load() != 1 {
					t.Fatalf("first attempt did not fill %s: calls=%d status=%d", limit, hits.Load(), rec.Code)
				}
			}
			before := hits.Load()
			rpm, tpm := balancer.ChannelGateCurrentRPM(ch.ID), balancer.ChannelGateCurrentTPM(ch.ID)
			if (limit == "RPM" && rpm != 1) || (limit == "TPM" && tpm < 1) {
				t.Fatalf("fixture did not fill %s: rpm=%d tpm=%d", limit, rpm, tpm)
			}
			rec := mx16Request(t)
			if hits.Load() != before || rec.Code < http.StatusBadRequest ||
				balancer.ChannelGateCurrentRPM(ch.ID) != rpm || balancer.ChannelGateCurrentTPM(ch.ID) != tpm {
				t.Fatalf("occupied %s: status=%d calls before/after=%d/%d", limit, rec.Code, before, hits.Load())
			}
			if limit == "concurrency" {
				release()
			} else {
				setLimit(10000) // Explicit operator change, not a circuit reset.
			}
			rec = mx16Request(t)
			if hits.Load() != before+1 || !mx16WireOK(rec) {
				t.Fatalf("available %s: status=%d calls before/after=%d/%d", limit, rec.Code, before, hits.Load())
			}
		})
	}
}
