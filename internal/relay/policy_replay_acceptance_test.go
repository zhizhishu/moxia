package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/octopus/internal/client"
	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/relay/requestaudit"
	"github.com/zhizhishu/octopus/internal/transformer/inbound"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

func TestPolicyReplayBlocksBeforeAnyUpstream(t *testing.T) {
	for _, code := range []string{"cyber_policy", "content_policy"} {
		t.Run(code, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			ctx := setupRelayErrorDB(t)
			user := seedRequestLimitUser(t, ctx)
			other := seedRequestLimitUser(t, ctx)
			key := seedRequestLimitKey(t, ctx, user.ID, "sk-octopus-policy-primary")
			second := seedRequestLimitKey(t, ctx, user.ID, "sk-octopus-policy-second")
			otherKey := seedRequestLimitKey(t, ctx, other.ID, "sk-octopus-policy-other-user")
			const content = `{"role":"user","content":"A postcard from a public park."}`
			router, hits := newPolicyReplayFixture(t, ctx, code, http.StatusBadRequest)

			first := runReservationRequest(router, ctx, "/v1/chat/completions", key.APIKey, "", policyReplayChatBody(content))
			if first.Code != http.StatusBadRequest || !strings.Contains(first.Body.String(), code) || atomic.LoadInt32(hits) != 1 {
				t.Fatalf("fixture first refusal: status=%d, hits=%d; want upstream 400 carrying %s and one hit", first.Code, atomic.LoadInt32(hits), code)
			}

			// Enable auditing after the first refusal, so an existing audit-cache hit
			// cannot hide a call made before the local policy replay check.
			var audits atomic.Int32
			enableReplayTestAudit(t, &audits)
			for _, k := range []dbmodel.APIKey{key, second} {
				before := atomic.LoadInt32(hits)
				beforeAudits := audits.Load()
				rec := runReservationRequest(router, ctx, "/v1/chat/completions", k.APIKey, "", policyReplayChatBody(content))
				if calls := atomic.LoadInt32(hits) - before; rec.Code != http.StatusForbidden || calls != 0 {
					t.Errorf("same-user replay: status=%d, new business upstream calls=%d; want 403 and zero", rec.Code, calls)
				}
				if delta := audits.Load() - beforeAudits; delta != 0 {
					t.Errorf("local replay made %d audit calls, want zero", delta)
				}
				if !strings.Contains(rec.Body.String(), code) || strings.Contains(rec.Body.String(), "fixture upstream detail") {
					t.Errorf("local rejection must return the policy code and a client-safe message")
				}
			}
			before := atomic.LoadInt32(hits)
			rec := runReservationRequest(router, ctx, "/v1/chat/completions", otherKey.APIKey, "", policyReplayChatBody(content))
			if got := atomic.LoadInt32(hits) - before; rec.Code != http.StatusOK || got != 1 {
				t.Errorf("other user: status=%d, new upstream calls=%d; want 200 and one", rec.Code, got)
			}
			if audits.Load() == 0 {
				t.Errorf("eligible request must reach the configured fake auditor")
			}
		})
	}
}

func TestPolicyReplayExactOrderedContent(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	user := seedRequestLimitUser(t, ctx)
	key := seedRequestLimitKey(t, ctx, user.ID, "sk-octopus-policy-full-content")
	router, hits := newPolicyReplayFixture(t, ctx, "cyber_policy", http.StatusBadRequest)
	firstMessage := `{"role":"user","content":"First postcard."}`
	commonPrefix := strings.Repeat("park ", 5100)
	lastMessage := fmt.Sprintf(`{"role":"user","content":%q}`, commonPrefix+"red flowers")
	changedSuffix := fmt.Sprintf(`{"role":"user","content":%q}`, commonPrefix+"blue flowers")
	original := policyReplayChatBody(firstMessage + "," + lastMessage)
	if rec := runReservationRequest(router, ctx, "/v1/chat/completions", key.APIKey, "", original); rec.Code != http.StatusBadRequest || atomic.LoadInt32(hits) != 1 {
		t.Fatalf("fixture first refusal: status=%d, upstream calls=%d; want 400 and one", rec.Code, atomic.LoadInt32(hits))
	}
	reorderedObject := policyReplayChatBody(`{"content":"First postcard.","role":"user"},` + lastMessage)
	cases := []struct {
		name, body string
		status     int
		calls      int32
	}{
		{"equivalent object key order", reorderedObject, http.StatusForbidden, 0},
		{"changed order of messages", policyReplayChatBody(lastMessage + "," + firstMessage), http.StatusOK, 1},
		{"changed suffix beyond audit sample", policyReplayChatBody(firstMessage + "," + changedSuffix), http.StatusOK, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := atomic.LoadInt32(hits)
			rec := runReservationRequest(router, ctx, "/v1/chat/completions", key.APIKey, "", tc.body)
			if got := atomic.LoadInt32(hits) - before; rec.Code != tc.status || got != tc.calls {
				t.Errorf("status=%d, upstream calls=%d; want %d and %d", rec.Code, got, tc.status, tc.calls)
			}
		})
	}
}

func TestPolicyReplayIgnoresUnstructuredRefusal(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	user := seedRequestLimitUser(t, ctx)
	key := seedRequestLimitKey(t, ctx, user.ID, "sk-octopus-policy-generic-error")
	router, hits := newPolicyReplayFixture(t, ctx, "invalid_request_error", http.StatusForbidden)
	body := policyReplayChatBody(`{"role":"user","content":"A postcard from a public park."}`)
	first := runReservationRequest(router, ctx, "/v1/chat/completions", key.APIKey, "", body)
	if first.Code < 400 || atomic.LoadInt32(hits) != 1 {
		t.Fatalf("fixture generic refusal: status=%d, upstream calls=%d", first.Code, atomic.LoadInt32(hits))
	}
	next := runReservationRequest(router, ctx, "/v1/chat/completions", key.APIKey, "", body)
	if got := atomic.LoadInt32(hits); next.Code != http.StatusOK || got != 2 {
		t.Errorf("generic error must allow another attempt: status=%d, upstream calls=%d; want 200 and 2", next.Code, got)
	}
}

func TestPolicyReplayExpiresFromFirstRefusal(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	user := seedRequestLimitUser(t, ctx)
	key := seedRequestLimitKey(t, ctx, user.ID, "sk-octopus-policy-expiry")
	// Use a fixture-specific HTTP client and an in-memory transport so the
	// relay can run under synctest's clock without real socket I/O.
	proxyURL := "http://policy-replay-expiry.example"
	httpClient, err := client.GetHTTPClientCustomProxy(proxyURL)
	if err != nil {
		t.Fatal(err)
	}
	transport := httpClient.Transport
	t.Cleanup(func() { httpClient.Transport = transport })
	var calls atomic.Int32
	httpClient.Transport = replayTestTransport(func(*http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		if calls.Add(1) == 1 {
			rec.Header().Set("Content-Type", "application/json")
			rec.WriteHeader(http.StatusBadRequest)
			_, _ = rec.WriteString(`{"error":{"type":"invalid_request_error","code":"cyber_policy","message":"fixture refusal"}}`)
		} else {
			writeReservationChatSuccess(rec)
		}
		return rec.Result(), nil
	})
	createPathTestChannel(t, ctx, "policy-expiry", outbound.OutboundTypeOpenAIChat, "http://upstream.example", reservationChatModel, func(ch *dbmodel.Channel) {
		ch.Proxy = true
		ch.ChannelProxy = &proxyURL
	})
	router := newReservationRouter("/v1/chat/completions", inbound.InboundTypeOpenAIChat)
	body := policyReplayChatBody(`{"role":"user","content":"A postcard from a public park."}`)
	synctest.Test(t, func(t *testing.T) {
		assertRequest := func(label string, wantStatus int, wantCalls int32) {
			t.Helper()
			before := calls.Load()
			rec := runReservationRequest(router, ctx, "/v1/chat/completions", key.APIKey, "", body)
			if delta := calls.Load() - before; rec.Code != wantStatus || delta != wantCalls {
				t.Errorf("%s: status=%d, new upstream calls=%d; want %d and %d", label, rec.Code, delta, wantStatus, wantCalls)
			}
		}
		assertRequest("first upstream refusal", http.StatusBadRequest, 1)
		refusedAt := time.Now()
		time.Sleep(time.Until(refusedAt.Add(9*time.Minute + 59*time.Second)))
		assertRequest("replay at 9m59s", http.StatusForbidden, 0)
		time.Sleep(time.Until(refusedAt.Add(10 * time.Minute)))
		assertRequest("replay at 10m", http.StatusOK, 1)
	})
}

type replayTestTransport func(*http.Request) (*http.Response, error)

func (f replayTestTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func newPolicyReplayFixture(t *testing.T, ctx context.Context, code string, status int) (*gin.Engine, *int32) {
	t.Helper()
	upstream, hits := newFirstTokenUpstream(t, func(w http.ResponseWriter, _ *http.Request, hit int32) {
		if hit == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = fmt.Fprintf(w, `{"error":{"type":"invalid_request_error","code":%q,"message":"fixture upstream detail"}}`, code)
			return
		}
		writeReservationChatSuccess(w)
	})
	createPathTestChannel(t, ctx, "policy-replay-fixture", outbound.OutboundTypeOpenAIChat, upstream.URL, reservationChatModel, nil)
	return newReservationRouter("/v1/chat/completions", inbound.InboundTypeOpenAIChat), hits
}

func enableReplayTestAudit(t *testing.T, calls *atomic.Int32) {
	t.Helper()
	previous := requestAuditor
	requestAuditor = requestaudit.NewAuditor(func(context.Context, requestaudit.SampleContext, []requestaudit.Question) (map[string]float64, bool, error) {
		calls.Add(1)
		return map[string]float64{"allow-fixture": 0}, true, nil
	}, nil)
	t.Cleanup(func() { requestAuditor = previous })
	cfg, err := json.Marshal(requestaudit.Config{
		Enabled: true, Scope: requestaudit.ScopeGlobal, ChannelID: 1, Model: reservationChatModel,
		Rules: []requestaudit.Rule{{ID: "allow-fixture", Enabled: true, Instructions: "Rate fixture text.", Action: "block", Threshold: 0.5}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := op.SettingSetString(dbmodel.SettingKeyRequestAudit, string(cfg)); err != nil {
		t.Fatal(err)
	}
}

func policyReplayChatBody(messages string) string {
	return `{"model":"reservation-chat-fixture","messages":[` + messages + `]}`
}
