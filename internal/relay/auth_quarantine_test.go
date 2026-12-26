package relay

import (
	"net/http"
	"strings"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestAuthQuarantineFastFailureWithRescueEnabled(t *testing.T) {
	for _, mode := range mx16Tiers() {
		for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
			t.Run(mode+"/"+http.StatusText(status), func(t *testing.T) {
				ctx, _, key, _, _ := tierRelayFixture(t)
				enableAutomaticRescue(t)
				var hits atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					hits.Add(1)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(status)
					_, _ = w.Write([]byte(`{"error":{"code":"invalid_api_key"}}`))
				}))
				t.Cleanup(server.Close)
				const upstreamModel = "auth-quarantine-upstream"
				member := rescueSchedulerTierChannel(t, ctx, server.URL, "auth-quarantine", tierRequestModel, upstreamModel, mode)
				withAccessRouteToChannels(t, ctx, tierRequestModel, upstreamModel, member)
				withAutoRescueCap(t, 8*time.Second)
				start := time.Now()
				for i := 0; i < 2; i++ {
					rec := postRequestLimitGate(t, tierChatRouter(), tierChatPath, key.APIKey, tierChatBody)
					if rec.Code < 400 || hits.Load() != 1 {
						t.Fatalf("request %d: status=%d upstream=%d", i+1, rec.Code, hits.Load())
					}
				}
				if elapsed := time.Since(start); elapsed >= 3*time.Second {
					t.Fatalf("auth-only failure waited on rescue: %v", elapsed)
				}
			})
		}
	}
}

func TestAuthQuarantineGenerationAndMixedRescue(t *testing.T) {
	ctx, _, _, _, _ := tierRelayFixture(t)
	url, _ := mx16Accept(t)
	ch := mx16Channel(t, "direct", url, 2)
	m := new(RelayMetrics)
	key := ch.Keys[0]
	bad := newUpstreamError(403, []byte(`{"error":{"code":"invalid_api_key"}}`))
	transient := newUpstreamError(503, nil)
	m.recordKeyFailure(key, 403, time.Now().Unix(), bad, judgeFailureEvidence(bad, 403, true, false))
	if !m.authRefused(key) || isEligibleForInterventionRescue(m.rescueCause(ctx, bad)) {
		t.Fatal("auth-only sweep was rescuable")
	}
	fresh := key
	fresh.CredentialGeneration++
	if m.authRefused(fresh) {
		t.Fatal("old auth refusal tainted a replacement")
	}
	fresh = ch.Keys[1]
	m.recordKeyFailure(fresh, 503, time.Now().Unix(), transient, judgeFailureEvidence(transient, 503, true, false))
	if !isEligibleForInterventionRescue(m.rescueCause(ctx, bad)) {
		t.Fatal("last auth refusal masked a retryable sibling")
	}
	m.recordKeyFailure(fresh, 403, time.Now().Unix(), bad, judgeFailureEvidence(bad, 403, true, false))
	if isEligibleForInterventionRescue(m.rescueCause(ctx, bad)) {
		t.Fatal("now-exhausted sibling kept rescue alive")
	}
}

func TestAuthQuarantineIncorrectAPIKeyRotatesToBackupKey(t *testing.T) {
	for _, mode := range mx16Tiers() {
		for _, tc := range []struct{ name, body string }{
			{"incorrect_api_key", `{"error":{"message":"Incorrect API key provided: fixture-a******. You can find your API key at https://platform.example.","type":"invalid_request_error","code":"invalid_api_key"}}`},
			{"incorrect_api_key_no_code", `{"error":{"message":"Incorrect API key provided: fixture-a******","type":"invalid_request_error"}}`},
			{"account_disabled", `{"error":{"message":"account disabled","type":"authentication_error"}}`},
			{"bare_401", `unauthorized`},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				setupRescueDeadlineDB(t)
				setRetryAfterTestSetting(t, dbmodel.SettingKeyRelayInterventionEnabled, "true")
				url, first, others := mx16KeyedUpstream(t, http.StatusUnauthorized, tc.body, "", false)
				mx16Channel(t, mode, url, 2)
				started := time.Now()
				rec := mx16Request(t)
				if !mx16WireOK(rec) || first.Load() != 1 || others.Load() != 1 {
					t.Fatalf("401 must rotate to the healthy backup key: status=%d first=%d backup=%d body=%s", rec.Code, first.Load(), others.Load(), rec.Body.String())
				}
				if time.Since(started) > 5*time.Second {
					t.Fatalf("401 rotation waited on rescue: %s", time.Since(started))
				}
			})
		}
	}
}

func TestAuthQuarantineIncorrectAPIKeyFastFailsWhenExhausted(t *testing.T) {
	for _, mode := range mx16Tiers() {
		t.Run(mode, func(t *testing.T) {
			setupRescueDeadlineDB(t)
			enableAutomaticRescue(t)
			withAutoRescueCap(t, 8*time.Second)
			var hits atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"message":"Incorrect API key provided: fixture-a******","type":"invalid_request_error"}}`))
			}))
			t.Cleanup(up.Close)
			mx16Channel(t, mode, up.URL, 2)
			started := time.Now()
			rec := mx16Request(t)
			if rec.Code != http.StatusServiceUnavailable || hits.Load() != 2 {
				t.Fatalf("exhausted 401 keys must fast-fail with unified 503 after each key once: status=%d hits=%d body=%s", rec.Code, hits.Load(), rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "Incorrect API key") {
				t.Fatalf("downstream must not see the upstream credential error: %s", rec.Body.String())
			}
			if time.Since(started) > 3*time.Second {
				t.Fatalf("exhausted 401 waited on rescue: %s", time.Since(started))
			}
		})
	}
}
