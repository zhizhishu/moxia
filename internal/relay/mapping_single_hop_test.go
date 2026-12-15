package relay

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func mappingTestRequest(path, body string) (*httptest.ResponseRecorder, *gin.Context) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set("request_ip", "127.0.0.1")
	return rec, c
}

const mappingChatReply = `{"id":"chatcmpl-fixture","object":"chat.completion","created":123,"model":"declared-private","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`

func TestMappingWireForSerialAndRace(t *testing.T) {
	t.Run("serial second key and stream projection", func(t *testing.T) {
		ctx := setupRelayChannelGateDB(t)
		var calls atomic.Int32
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Model    string
				Stream   bool
				Messages []struct{ Content string }
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model != "wire-B" ||
				len(body.Messages) != 1 || body.Messages[0].Content != "ping" {
				t.Errorf("wrong wire model or message: %+v %v", body, err)
			}
			if calls.Add(1) == 1 {
				http.Error(w, `{"error":{"message":"rate limit"}}`, http.StatusTooManyRequests)
				return
			}
			if body.Stream {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte("data: " + `{"id":"chatcmpl-fixture","object":"chat.completion.chunk","model":"declared-private","choices":[{"index":0,"delta":{"role":"assistant","content":"ok"}}]}` + "\n\n" +
					"data: " + `{"id":"chatcmpl-fixture","object":"chat.completion.chunk","model":"declared-private","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(mappingChatReply))
		}))
		t.Cleanup(up.Close)
		ch := createRawProtocolChannelWithModel(t, ctx, "serial", up.URL, []string{"first", "second"},
			"wire-B,wire-C", map[string]string{"Alias-A": "wire-B", "wire-B": "wire-C"})
		t.Cleanup(func() { balancer.ResetChannel(ch.ID) })
		code, reply, _ := doGateChatRequest("ALIAS-a")
		if code != 200 || calls.Load() != 2 || !strings.Contains(reply, "ALIAS-a") || strings.Contains(reply, "declared-private") {
			t.Fatalf("serial: calls=%d status=%d body=%s", calls.Load(), code, reply)
		}
		logs, err := op.RelayLogList(ctx, nil, nil, 1, 10, nil)
		if err != nil || len(logs) == 0 || logs[0].ActualModelName != "wire-B" || len(logs[0].Attempts) != 2 {
			t.Fatalf("unexpected audit: %v %v", logs, err)
		}
		for _, attempt := range logs[0].Attempts {
			if attempt.ModelName != "wire-B" {
				t.Fatal("wrong attempt scope", attempt.ModelName)
			}
		}
		rec, c := mappingTestRequest("/v1/chat/completions", `{"model":"ALIAS-a","stream":true,"messages":[{"role":"user","content":"ping"}]}`)
		Handler(inbound.InboundTypeOpenAIChat, c)
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), "ALIAS-a") || strings.Contains(rec.Body.String(), "declared-private") {
			t.Fatalf("stream: %d %s", rec.Code, rec.Body.String())
		}
		for _, name := range []string{"wire-C", "ALIAS-a"} {
			snap := balancer.SnapshotRoutingRuntime(ch.ID, name, ch.Keys, false)
			if snap.InFlight != 0 || snap.PendingSelections != 0 || snap.RequestSuccess != 0 || snap.RequestFailed != 0 {
				t.Fatalf("stray scope %q: %+v", name, snap)
			}
		}
	})

	t.Run("group and raw single-channel templates", func(t *testing.T) {
		_, req, first := setupRaceTestRequest(t, "https://upstream.example")
		first.ModelMapping = map[string]string{"GPT-4O": "wire-B", "wire-B": "wire-C"}
		second := *first
		second.ID = 2
		second.ModelMapping = map[string]string{"gpt-4o": "wire-D", "wire-D": "wire-E"}
		var candidates []groupRaceCandidate
		for _, ch := range []*dbmodel.Channel{first, &second} {
			item := dbmodel.GroupItem{ChannelID: ch.ID, ModelName: "gpt-4o"}
			if ch == first {
				item.ModelName, item.UpstreamResolved = "wire-B", true
			}
			keys := []dbmodel.ChannelKey{{ID: ch.ID, ChannelID: ch.ID, Enabled: true, ChannelKey: "fixture"}}
			got, ok := buildGroupRaceCandidate(req, item, ch, routeGroupResult{}, "chat", keys, nil)
			if !ok {
				t.Fatal("missing contender")
			}
			candidates = append(candidates, got)
		}
		racers := interleaveGroupRaceContenders(candidates)
		if len(racers) != 2 {
			t.Fatal("expected both channels")
		}
		for i, want := range []string{"wire-B", "wire-D"} {
			r := racers[i]
			if !r.upstreamResolved || r.runtimeModel != want {
				t.Fatal("wrong runtime scope", r.runtimeModel)
			}
			ra, out, _, err := prepareRacerAttemptForTemplate(context.Background(), req, r.channel, r.key,
				r.internalRequest, outbound.Get(r.channel.Type), r.upstreamResolved)
			if err != nil {
				t.Fatal(err)
			}
			defer ra.redactClose()
			defer out.Body.Close()
			var payload struct{ Model string }
			if err := json.NewDecoder(out.Body).Decode(&payload); err != nil || payload.Model != want || ra.resolveRuntimeModel() != want {
				t.Fatalf("racer payload=%s scope=%s err=%v", payload.Model, ra.resolveRuntimeModel(), err)
			}
		}
		if req.internalRequest.Model != "gpt-4o" {
			t.Fatal("parent template mutated")
		}
		ra, out, _, err := prepareRacerAttempt(context.Background(), req, first, racers[0].key, outbound.Get(first.Type))
		if err != nil {
			t.Fatal(err)
		}
		defer ra.redactClose()
		defer out.Body.Close()
		if !ra.modelMapped || ra.internalRequest.Model != "wire-B" || ra.resolveRuntimeModel() != "wire-B" {
			t.Fatal("single-channel race lost its mapping")
		}
		// A downgraded request starts again from the pre-transform clone.
		ra.internalRequest = cloneInternalRequestForRetry(req.internalRequest)
		ra.applyModelMapping()
		ra.applyModelMapping()
		if ra.internalRequest.Model != "wire-B" {
			t.Fatal("downgrade remapped the RHS")
		}
	})
}

func TestClientAliasProjectionAllPaths(t *testing.T) {
	for _, mapped := range []bool{false, true} {
		ra := &relayAttempt{relayRequest: &relayRequest{requestModel: "Client"}, modelMapped: mapped}
		raw := &model.InternalLLMResponse{Model: "declared", SystemFingerprint: "private"}
		ra.captureUpstreamDeclaredModel(raw)
		for range 3 {
			got := ra.projectClientResponse(raw)
			if got == raw || got.Model != "Client" || got.SystemFingerprint != "" || raw.Model != "declared" || ra.upstreamDeclaredModel != "declared" {
				t.Fatal("response projection altered audit data")
			}
		}
	}
	ch := &dbmodel.Channel{ModelMapping: map[string]string{"client": "Hidden", "hidden": "Hidden-Long"}}
	terms := appendAttemptTerms(nil, ch, "Client", "Hidden")
	text, ok := sanitizeClientErrorText("metadata amusement Hidden-Long and Hidden", clientErrorScope{RequestModel: "Client", Terms: terms})
	if !ok || text != "metadata amusement Client and Client" {
		t.Fatalf("unexpected error projection: %q", text)
	}
}
