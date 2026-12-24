package relay

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/relay/intervention"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// The initial response enforces a real Retry-After. Once Pending exists the
// request is already admitted; mutate ONLY the synthetic database rows, leaving
// every routing/authentication cache untouched. A leaked second dispatch would
// succeed, so a 503 alone would not satisfy this regression.
func TestRescueDispatchUsesAuthoritativePrincipalAndMembership(t *testing.T) {
	for _, kind := range []string{"disabled_key", "expired_key", "revoked_key", "disabled_owner", "removed_member", "manual_removed_member", "still_allowed"} {
		t.Run(kind, func(t *testing.T) {
			ctx, owner, key, _, _ := tierRelayFixture(t)
			if err := op.RelayLogClear(ctx, nil); err != nil {
				t.Fatalf("clear fixture relay logs: %v", err)
			}
			enableAutomaticRescue(t)
			withZeroRescueJitter(t)
			withAutoRescueCap(t, 5*time.Second)
			var hits atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if hits.Add(1) == 1 {
					w.Header().Set("Retry-After", "2")
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte(`{"error":{"message":"synthetic transient","type":"server_error"}}`))
					return
				}
				_, _ = w.Write([]byte(`{"id":"synthetic","object":"chat.completion","model":"b2-plan-upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
			}))
			t.Cleanup(up.Close)
			ch := dbmodel.Channel{
				Name: "dispatch-member", Type: outbound.OutboundTypeOpenAIChat,
				Enabled: true, DisableCircuitBreaker: true, Model: b2UpstreamModel,
				ModelMapping: map[string]string{tierRequestModel: b2UpstreamModel},
				BaseUrls:     []dbmodel.BaseUrl{{URL: up.URL}},
				Keys:         []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "synthetic"}},
			}
			if err := op.ChannelCreate(&ch, ctx); err != nil {
				t.Fatal(err)
			}
			plan := seedB2PlanRoute(t, ctx, tierRequestModel, b2UpstreamModel, ch)
			_, foreignHits := b2FakeChannel(t, ctx, "dispatch-foreign", http.StatusOK)
			router := tierChatRouter()
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				done <- doRequestLimitEndpoint(t, router, http.MethodPost, tierChatPath, key.APIKey, "", tierChatBody)
			}()
			snap := waitForPlanPending(t, 4*time.Second)
			if snap == nil || snap.APIKeyID != key.ID || hits.Load() != 1 {
				t.Fatal("fixture must reach the wait after exactly one outbound call")
			}
			tx := db.GetDB().WithContext(ctx)
			mutation := tx
			switch kind {
			case "disabled_key":
				mutation = tx.Model(&dbmodel.APIKey{}).Where("id = ?", key.ID).Update("enabled", false)
			case "expired_key":
				mutation = tx.Model(&dbmodel.APIKey{}).Where("id = ?", key.ID).Update("expire_at", time.Now().Unix()-1)
			case "revoked_key":
				mutation = tx.Model(&dbmodel.APIKey{}).Where("id = ?", key.ID).Update("revoked_at", time.Now().Unix())
			case "disabled_owner":
				mutation = tx.Model(&dbmodel.User{}).Where("id = ?", owner.ID).Update("status", dbmodel.UserStatusDisabled)
			case "removed_member", "manual_removed_member":
				// Leave the original route target and cached plan perfectly intact.
				mutation = tx.Where("plan_id = ? AND channel_id = ?", plan.ID, ch.ID).Delete(&dbmodel.AccessPlanChannel{})
			}
			if mutation.Error != nil || (kind != "still_allowed" && mutation.RowsAffected != 1) {
				t.Fatalf("fixture mutation: %v rows=%d", mutation.Error, mutation.RowsAffected)
			}
			if kind == "manual_removed_member" {
				err := intervention.Resolve(snap.ID, intervention.Resolution{
					Action: intervention.ActionRetryChannel, ChannelID: ch.ID, KeyID: ch.Keys[0].ID,
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			var rec *httptest.ResponseRecorder
			select {
			case rec = <-done:
			case <-time.After(8 * time.Second):
				t.Fatal("relay did not terminate")
			}
			if foreignHits.Load() != 0 || len(intervention.List()) != 0 {
				t.Fatal("foreign dispatch or uncleared pending request")
			}
			if kind == "still_allowed" {
				if rec.Code != http.StatusOK || hits.Load() != 2 {
					t.Fatalf("authorized rescue: status=%d hits=%d", rec.Code, hits.Load())
				}
				return
			}
			wire := rec.Body.String()
			if hits.Load() != 1 || rec.Code != http.StatusServiceUnavailable || !strings.Contains(wire, publicFailureCode) ||
				strings.Contains(wire, "rescue_revoked") || strings.Contains(wire, "rescue_outside_plan") || rec.Header().Get(requestIDHeaderOpenAI) == "" {
				t.Fatalf("public result: status=%d hits=%d body=%s", rec.Code, hits.Load(), rec.Body.String())
			}
			rows, err := op.RelayLogList(ctx, nil, nil, 1, 10, nil)
			if err != nil || len(rows) != 1 {
				t.Fatalf("missing administrator-only terminal evidence: rows=%d err=%v", len(rows), err)
			}
			wantReason := "rescue_revoked"
			if kind == "manual_removed_member" {
				// The principal still holds the plan; the operator's chosen channel is no longer in it.
				wantReason = "rescue_outside_plan"
			}
			admin := rows[0]
			reason, _, _ := strings.Cut(admin.ErrorStrategy, ";")
			if admin.ErrorStatus != http.StatusServiceUnavailable || admin.ErrorCode != "moxia_"+wantReason || reason != wantReason {
				t.Fatalf("admin terminal: status=%d code=%q strategy=%q; want 503 moxia_%s %s", admin.ErrorStatus, admin.ErrorCode, admin.ErrorStrategy, wantReason, wantReason)
			}
			summary := op.RelayLogUserSummary(admin)
			body, err := json.Marshal(summary)
			if err != nil || summary.ErrorStatus != 503 || summary.ErrorCode != publicFailureCode ||
				strings.Contains(string(body), "rescue_revoked") || strings.Contains(string(body), "rescue_outside_plan") || strings.Contains(string(body), "dispatch-member") {
				t.Fatalf("ordinary-user projection %s: %v", body, err)
			}
		})
	}
}

// The gate fixture has no first outbound call at all. Wait for the actual
// skipped round, then disable the principal before releasing the occupied slot.
func TestGateRequeueRechecksBeforeFirstRealDispatch(t *testing.T) {
	ctx, _, key, _, _ := tierRelayFixture(t)
	balancer.ResetChannelGates()
	t.Cleanup(balancer.ResetChannelGates)
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(up.Close)
	ch := dbmodel.Channel{
		Name: "local-gate-fixture", Type: outbound.OutboundTypeOpenAIChat, Enabled: true,
		Model: b2UpstreamModel, MaxConcurrent: 1, QueueSize: 1, QueueTimeoutMs: 4000,
		BaseUrls: []dbmodel.BaseUrl{{URL: up.URL}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "local-fixture"}},
	}
	if err := op.ChannelCreate(&ch, ctx); err != nil {
		t.Fatal(err)
	}
	seedB2PlanRoute(t, ctx, tierRequestModel, b2UpstreamModel, ch)
	release := occupyChannelGate(t, ch.ID, 1)
	defer release()
	router := tierChatRouter()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- doRequestLimitEndpoint(t, router, http.MethodPost, tierChatPath, key.APIKey, "", tierChatBody)
	}()
	waiting := false
	for deadline := time.Now().Add(3 * time.Second); !waiting && time.Now().Before(deadline); {
		for _, s := range GetRequestStateSnapshot() {
			if s.Status == "running" && s.APIKeyID == key.ID && s.TargetChannel == ch.Name && s.Round == 1 && !s.Sending && s.Error != "" {
				waiting = true
				break
			}
		}
		if !waiting {
			time.Sleep(time.Millisecond)
		}
	}
	if !waiting {
		t.Fatal("initial attempt did not reach the closed gate")
	}
	if err := db.GetDB().WithContext(ctx).Model(&dbmodel.APIKey{}).Where("id = ?", key.ID).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	release()
	select {
	case rec := <-done:
		if hits.Load() != 0 || rec.Code != 503 || !strings.Contains(rec.Body.String(), publicFailureCode) {
			t.Fatalf("gate redispatch: hits=%d status=%d body=%s", hits.Load(), rec.Code, rec.Body.String())
		}
	case <-time.After(6 * time.Second):
		t.Fatal("gate requeue did not fail closed")
	}
}

// All contenders are prepared under an initially valid key. The first server
// commits a synthetic revocation before ending its call. Delayed siblings and
// the next wave must consult the same guard, not the race construction snapshot.
func TestDelayedHedgeAndNextWaveRecheckPrincipal(t *testing.T) {
	ctx, _, key, _, _ := tierRelayFixture(t)
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if hits.Add(1) == 1 {
			if err := db.GetDB().WithContext(ctx).Model(&dbmodel.APIKey{}).Where("id = ?", key.ID).Update("revoked_at", time.Now().Unix()).Error; err != nil {
				t.Errorf("fixture revocation: %v", err)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"message":"synthetic transient"}}`))
	}))
	t.Cleanup(up.Close)
	ch := dbmodel.Channel{
		Name: "local-hedge-fixture", Type: outbound.OutboundTypeOpenAIChat, Enabled: true,
		DisableCircuitBreaker: true, Model: b2UpstreamModel, RaceMode: true, RaceDelayMs: 750, RaceKeyConcurrency: 2,
		BaseUrls: []dbmodel.BaseUrl{{URL: up.URL}},
		Keys: []dbmodel.ChannelKey{
			{Enabled: true, ChannelKey: "local-fixture-one"},
			{Enabled: true, ChannelKey: "local-fixture-two"},
			{Enabled: true, ChannelKey: "local-fixture-three"},
		},
	}
	if err := op.ChannelCreate(&ch, ctx); err != nil {
		t.Fatal(err)
	}
	seedB2PlanRoute(t, ctx, tierRequestModel, b2UpstreamModel, ch)
	rec := doRequestLimitEndpoint(t, tierChatRouter(), http.MethodPost, tierChatPath, key.APIKey, "", tierChatBody)
	if hits.Load() != 1 || rec.Code != 503 || !strings.Contains(rec.Body.String(), publicFailureCode) {
		t.Fatalf("hedge/wave: hits=%d status=%d body=%s", hits.Load(), rec.Code, rec.Body.String())
	}
}

// A three-key queue has two racers in wave one and one already selected in
// wave two. Only the fake primary DB changes; the prepared queue is untouched.
// Mutating on the second response is a deterministic barrier for wave two.
func TestPreparedOutboundKeyAtRaceHandoff(t *testing.T) {
	for _, tc := range []struct {
		kind   string
		prefix int32 // number of legitimate calls before mutation
	}{
		{"disable_hedge", 1},
		{"delete_next_wave", 2},
		{"replace_next_wave", 2},
		{"move_next_wave", 2},
		{"unchanged_next_wave", 2},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			ctx, _, inboundKey, _, _ := tierRelayFixture(t)
			balancer.ResetChannelGates()
			t.Cleanup(balancer.ResetChannelGates)
			foreign := dbmodel.Channel{Name: "other-fixture", Model: "unrelated", Enabled: true}
			if err := op.ChannelCreate(&foreign, ctx); err != nil {
				t.Fatal(err)
			}
			var channelID atomic.Int64
			var hits atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				n := hits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				if n == tc.prefix {
					rows := db.GetDB().WithContext(ctx).Model(&dbmodel.ChannelKey{}).Where("channel_id = ?", channelID.Load())
					switch tc.kind {
					case "disable_hedge":
						rows = rows.Update("enabled", false)
					case "delete_next_wave":
						rows = rows.Delete(&dbmodel.ChannelKey{})
					case "replace_next_wave":
						rows = rows.Update("channel_key", "SYNTHETIC-PREPARED")
					case "move_next_wave":
						rows = rows.Update("channel_id", foreign.ID)
					case "unchanged_next_wave":
						rows = rows.Update("remark", "still authorized")
					}
					if rows.Error != nil || rows.RowsAffected != 3 {
						t.Errorf("fixture mutation failed: rows=%d", rows.RowsAffected)
					}
				}
				if n <= tc.prefix {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte(`{"error":{"message":"fixture"}}`))
					return
				}
				_, _ = w.Write([]byte(`{"id":"fixture","object":"chat.completion","model":"b2-plan-upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
			}))
			t.Cleanup(up.Close)
			ch := dbmodel.Channel{
				Name: "prepared-fixture", Type: outbound.OutboundTypeOpenAIChat, Enabled: true,
				Model: b2UpstreamModel, DisableCircuitBreaker: true, RaceMode: true, RaceKeyConcurrency: 2,
				BaseUrls: []dbmodel.BaseUrl{{URL: up.URL}},
			}
			if tc.prefix == 1 {
				ch.RaceDelayMs = 750
			}
			for i := 0; i < 3; i++ {
				ch.Keys = append(ch.Keys, dbmodel.ChannelKey{Enabled: true, ChannelKey: "synthetic-prepared"})
			}
			if err := op.ChannelCreate(&ch, ctx); err != nil {
				t.Fatal(err)
			}
			channelID.Store(int64(ch.ID))
			seedB2PlanRoute(t, ctx, tierRequestModel, b2UpstreamModel, ch)
			rec := doRequestLimitEndpoint(t, tierChatRouter(), http.MethodPost, tierChatPath, inboundKey.APIKey, "", tierChatBody)
			want, status := tc.prefix, http.StatusServiceUnavailable
			if tc.kind == "unchanged_next_wave" {
				want++
				status = http.StatusOK
			}
			if got := hits.Load(); got != want || rec.Code != status {
				t.Fatalf("physical calls=%d status=%d; want %d/%d", got, rec.Code, want, status)
			}
			if rpm := balancer.ChannelGateCurrentRPM(ch.ID); rpm != int(want) {
				t.Fatalf("sealed or unreleased gate tickets: RPM=%d, physical calls=%d", rpm, want)
			}
		})
	}
}
