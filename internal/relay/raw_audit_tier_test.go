package relay

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func TestRawDedicatedTier(t *testing.T) {
	ctx := setupRelayChannelGateDB(t)
	var items []dbmodel.GroupItem
	for i, typ := range []outbound.OutboundType{
		outbound.OutboundTypeOpenAIChat,
		outbound.OutboundTypeOpenAIDecisions,
		outbound.OutboundTypeOpenAIModeration,
		outbound.OutboundTypeSystemOne,
	} {
		// No keys: absence of credentials is not permission to spill.
		ch := dbmodel.Channel{Name: "tier-" + strconv.Itoa(i), Enabled: true, Type: typ, Model: "shared"}
		if err := op.ChannelCreate(&ch, ctx); err != nil {
			t.Fatal(err)
		}
		items = append(items, dbmodel.GroupItem{ChannelID: ch.ID, ModelName: "shared", UpstreamResolved: true})
	}
	for i, endpoint := range []string{"decisions", "moderations", "systemone"} {
		o := RawProtocolOptions{Endpoint: "/" + endpoint}
		generic := dbmodel.Group{Items: items[:1]}
		if g, locked := rawDedicatedTier(o, generic, false); locked || len(g.Items) != 1 {
			t.Fatal("legacy type 0 lost", endpoint)
		}
		for _, candidates := range [][]dbmodel.GroupItem{items, {items[3], items[2], items[1], items[0]}} {
			g, locked := rawDedicatedTier(o, dbmodel.Group{Items: candidates, PlanRoute: true}, false)
			if !locked || !g.PlanRoute || len(g.Items) != 1 || g.Items[0].ChannelID != items[i+1].ChannelID {
				t.Fatal("wrong dedicated selection", endpoint, g)
			}
			if next, held := rawDedicatedTier(o, generic, locked); !held || len(next.Items) != 0 {
				t.Fatal("lock lost on fallback or requeue", endpoint)
			}
		}
	}
	if g, locked := rawDedicatedTier(RawProtocolOptions{Endpoint: "/audio/speech"}, dbmodel.Group{Items: items}, false); locked || len(g.Items) != 4 {
		t.Fatal("ordinary protocol changed")
	}
	if shouldReturnToOriginalGroup(routeGroupResult{AccessRouteUsed: true, AccessRouteRule: &dbmodel.AccessRouteRule{}, PlanMembersOnly: true}, false) {
		t.Fatal("explicit plan allowed spill")
	}
}

func TestRawDecisionsSVIPDoesNotSpendChatCapacity(t *testing.T) {
	for _, scenario := range []string{"success", "no-key", "busy", "tripped", "failure"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := setupRelayChannelGateDB(t)
			plan, err := op.AccessPlanSelect(0, "svip", ctx)
			if err != nil || plan == nil {
				t.Fatal("svip missing", err)
			}
			balancer.ResetChannel(93)
			balancer.ResetChannel(2)
			t.Cleanup(func() {
				balancer.ResetChannel(93)
				balancer.ResetChannel(2)
			})
			var chatCalls, auditCalls atomic.Int32
			chat := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				chatCalls.Add(1)
				if r.URL.Path != "/v1/chat/completions" {
					t.Errorf("non-chat traffic on generic channel: %s", r.URL.Path)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(mappingChatReply))
			}))
			t.Cleanup(chat.Close)
			audit := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				auditCalls.Add(1)
				var req struct {
					Model, Input string
					Questions    map[string]any
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Model != "wire-B" ||
					r.URL.Path != "/v1/decisions" || req.Input != "sample" || req.Questions["q"] == nil {
					t.Errorf("audit request: %+v, %v", req, err)
				}
				w.Header().Set("Content-Type", "application/json")
				if scenario == "failure" {
					w.WriteHeader(503)
					_, _ = w.Write([]byte(`{"error":{"message":"unavailable"}}`))
					return
				}
				_, _ = w.Write([]byte(`{"id":"dec_fixture","model":"wire-B","answers":{"q":{"type":"predicate","probability":0.8}},"usage":{"input_tokens":7,"output_tokens":3}}`))
			}))
			t.Cleanup(audit.Close)
			generic := dbmodel.Channel{
				ID: 2, Name: "generic", Enabled: true, Type: outbound.OutboundTypeOpenAIChat,
				AccessPlanIDs: []int{plan.ID}, Model: "shared", BaseUrls: []dbmodel.BaseUrl{{URL: chat.URL}},
				Keys: []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "chat-fixture"}}, RPMLimit: 5,
			}
			dedicated := dbmodel.Channel{
				ID: 93, Name: "dedicated", Enabled: true, Type: outbound.OutboundTypeOpenAIDecisions,
				AccessPlanIDs: []int{plan.ID}, Model: "wire-B,wire-C", BaseUrls: []dbmodel.BaseUrl{{URL: audit.URL}},
				ModelMapping: map[string]string{"shared": "wire-B", "wire-B": "wire-C"}, ModelMappingAliasOnly: []string{"shared"},
				Keys: []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "audit-fixture"}}, MaxConcurrent: 1,
			}
			if scenario == "no-key" {
				dedicated.Keys = nil
			}
			for _, ch := range []*dbmodel.Channel{&generic, &dedicated} {
				if err := op.ChannelCreate(ch, ctx); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "busy" {
				defer occupyChannelGate(t, dedicated.ID, 1)()
			}
			if scenario == "tripped" {
				for range 12 {
					balancer.RecordFailureWithStatus(dedicated.ID, dedicated.Keys[0].ID, "wire-B", 503)
				}
			}
			rec, c := mappingTestRequest("/v1/decisions", `{"model":"shared","input":"sample","questions":{"q":{"type":"predicate"}}}`)
			c.Request.Header.Set("X-Moxia-Plan", "svip")
			route, status, _, err := selectRouteGroup(c, 0, "shared")
			if err != nil || status != 0 || !route.AccessRouteUsed || len(route.Group.Items) != 2 || route.Group.AccessPlanID != plan.ID {
				t.Fatalf("invalid shared plan fixture: %+v status=%d err=%v", route.Group, status, err)
			}
			RawProtocolHandler(RawProtocolOptions{Endpoint: "/decisions", Name: "decisions", RejectStream: true}, c)
			if (rec.Code == 200) != (scenario == "success") {
				t.Fatalf("unexpected result %d: %s", rec.Code, rec.Body.String())
			}
			if (auditCalls.Load() > 0) != (scenario == "success" || scenario == "failure") {
				t.Fatalf("audit calls=%d", auditCalls.Load())
			}
			if chatCalls.Load() != 0 || balancer.ChannelGateCurrentRPM(2) != 0 {
				t.Fatal("spent generic capacity")
			}
			stored, err := op.ChannelGet(2, ctx)
			if err != nil || len(stored.Keys) != 1 || stored.Keys[0].LastUseTimeStamp != 0 {
				t.Fatal("generic key was touched", err)
			}
			keyID := stored.Keys[0].ID
			if tripped, _ := balancer.IsTripped(2, keyID, "shared"); tripped {
				t.Fatal("generic circuit was tripped")
			}
			if snap := balancer.SnapshotRoutingRuntime(2, "shared", generic.Keys, false); snap.RequestFailed != 0 || snap.PendingSelections != 0 {
				t.Fatal("generic telemetry changed", snap)
			}
			if scenario == "success" {
				if code, reply, _ := doGateChatRequest("shared"); code != 200 || chatCalls.Load() != 1 || auditCalls.Load() != 1 {
					t.Fatalf("chat crossed tiers: %d %s", code, reply)
				}
			}
		})
	}
}

func TestRawGenericUnsupportedPreservesChat(t *testing.T) {
	o := RawProtocolOptions{Name: "decisions", Endpoint: "/decisions"}
	for _, status := range []int{404, 405, 501} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			ctx := setupRelayChannelGateDB(t)
			for _, typ := range []outbound.OutboundType{outbound.OutboundTypeOpenAIChat, outbound.OutboundTypeOpenAIResponse} {
				if !rawUnsupportedOnGeneric(o, typ, status) || rawUnsupportedOnGeneric(o, typ, 429) ||
					rawUnsupportedOnGeneric(RawProtocolOptions{Name: "speech"}, typ, status) {
					t.Fatal("incorrect unsupported exception", typ, status)
				}
			}
			if rawUnsupportedOnGeneric(o, outbound.OutboundTypeOpenAIDecisions, status) {
				t.Fatal("dedicated failure incorrectly exempt")
			}
			var calls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/v1/decisions" {
					w.WriteHeader(status)
					_, _ = w.Write([]byte(`{"error":{"message":"unsupported endpoint"}}`))
					return
				}
				_, _ = w.Write([]byte(mappingChatReply))
			}))
			t.Cleanup(up.Close)
			ch := createRawProtocolGroup(t, ctx, up.URL, "generic-test", "generic-test", "generic-fixture")
			balancer.ResetChannel(ch.ID)
			t.Cleanup(func() { balancer.ResetChannel(ch.ID) })
			rec, c := mappingTestRequest("/v1/decisions", `{"model":"generic-test","input":"sample"}`)
			RawProtocolHandler(o, c)
			if rec.Code == 200 || calls.Load() != 1 {
				t.Fatalf("expected one failed generic dispatch: %d %s", rec.Code, rec.Body.String())
			}
			snap := balancer.SnapshotKeyRuntime(ch.ID, ch.Keys[0].ID, "generic-test")
			if snap.RequestFailed != 0 || snap.CooldownRemainingMs > 0 || snap.InFlight != 0 {
				t.Fatal("unsupported audit hurt chat health", snap)
			}
			stored, err := op.ChannelGet(ch.ID, ctx)
			if err != nil || len(stored.Keys) != 1 || stored.Keys[0].LastUseTimeStamp == 0 {
				t.Fatal("dispatch accounting missing", err)
			}
			logs, err := op.RelayLogList(ctx, nil, nil, 1, 5, nil)
			if err != nil || len(logs) == 0 || len(logs[0].Attempts) == 0 || logs[0].Attempts[0].Status != dbmodel.AttemptFailed {
				t.Fatal("missing failed audit span", err)
			}
			if code, reply, _ := doGateChatRequest("generic-test"); code != 200 || calls.Load() != 2 {
				t.Fatalf("subsequent chat failed: %d %s", code, reply)
			}
		})
	}
}
