package modeltest

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func TestAuditProbeCallerWireBytes(t *testing.T) {
	ctx := setupModelTestDB(t)
	const alias, wire = "Alias", "wire-B"
	for _, tc := range []struct {
		name     string
		kind     outbound.OutboundType
		endpoint string
		path     string
	}{
		{"custom", outbound.OutboundTypeCustomOpenAIChat, "decisions", "/v1/decisions"},
		{"explicit", outbound.OutboundTypeSystemOne, "moderations", "/v1/moderations"},
		{"decisions", outbound.OutboundTypeOpenAIDecisions, "", "/v1/decisions"},
		{"moderations", outbound.OutboundTypeOpenAIModeration, "", "/v1/moderations"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var bodies [][]byte
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodHead {
					return
				}
				raw, err := io.ReadAll(r.Body)
				if err != nil || r.Method != http.MethodPost || r.URL.Path != tc.path {
					t.Errorf("unexpected request: %s %s (%v)", r.Method, r.URL.Path, err)
				}
				mu.Lock()
				bodies = append(bodies, raw)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				if tc.path == "/v1/decisions" {
					_, _ = io.WriteString(w, decisionsOKBody())
				} else {
					_, _ = io.WriteString(w, moderationOKBody())
				}
			}))
			t.Cleanup(srv.Close)
			base := srv.URL + "/v1"
			if tc.kind == outbound.OutboundTypeCustomOpenAIChat {
				base += "/chat/completions"
			}
			ch := dbmodel.Channel{
				Name: "wire-" + tc.name, Type: tc.kind, Enabled: true,
				BaseUrls: []dbmodel.BaseUrl{{URL: base}}, Keys: []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "fixture"}},
				SelectedModels: []string{wire}, ModelMapping: map[string]string{"alias": wire, wire: "wire-C"},
			}
			if err := op.ChannelCreate(&ch, ctx); err != nil {
				t.Fatal(err)
			}
			resolver := func(_ context.Context, id int, _ int64, fn func(string, string, *http.Client, requestaudit.AdmitAuditCall) (int, error)) error {
				if id != ch.ID {
					t.Fatalf("wrong audit channel: %d", id)
				}
				root := requestaudit.NormalizeAuditBaseURL(base, tc.kind == outbound.OutboundTypeCustomOpenAIChat)
				_, err := fn(root, "fixture", srv.Client(), func(context.Context) (func(), error) { return func() {}, nil })
				return err
			}
			model, ok := relay.ResolveAuditModel(&ch, alias)
			if !ok || model != wire {
				t.Fatalf("resolve: %q %v", model, ok)
			}
			want := `{"model":"wire-B","input":"ping"}`
			if tc.path == "/v1/decisions" {
				want = `{"model":"wire-B","input":"ping","questions":[{"name":"ping","type":"predicate","instructions":"Is this a ping?"}]}`
				sc := requestaudit.SampleContext{ChannelID: ch.ID, Model: model, Sample: []byte("ping")}
				q := []requestaudit.Question{{RuleID: "ping", Query: "Is this a ping?"}}
				if _, called, err := requestaudit.NewChannelDecisionsCaller(resolver)(ctx, sc, q); err != nil || !called {
					t.Fatalf("decision caller: %v %v", called, err)
				}
			} else {
				input := requestaudit.ModerationInput{Text: "ping"}
				if _, called, err := requestaudit.NewChannelModerationCaller(resolver)(ctx, ch.ID, model, input); err != nil || !called {
					t.Fatalf("moderation caller: %v %v", called, err)
				}
			}
			req := dbmodel.ModelTestRequest{Model: alias, ChannelID: ch.ID, Endpoint: tc.endpoint, Prompt: "must not be sent"}
			for _, direct := range []bool{true, false} {
				var resp dbmodel.ModelTestResponse
				var err error
				if direct {
					resp, err = RunChannel(ctx, ch, req)
				} else {
					resp, err = Run(ctx, req)
				}
				if err != nil || len(resp.Results) != 1 {
					t.Fatalf("probe: %+v %v", resp, err)
				}
				got := resp.Results[0]
				if !got.Success || got.RequestModel != alias || got.UpstreamModel != wire || got.UpstreamPath != tc.path {
					t.Fatalf("wrong result: %+v", got)
				}
			}
			ch.SelectedModels = []string{"wire-C"}
			resp, err := RunChannel(ctx, ch, req)
			if err != nil || len(resp.Results) != 1 || resp.Results[0].Success || resp.Results[0].Error != requestaudit.ReasonConfigIncomplete ||
				len(resp.Results[0].Attempts) != 1 || resp.Results[0].Attempts[0].Status != dbmodel.AttemptSkipped {
				t.Fatalf("inactive alias: %+v %v", resp, err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(bodies) != 3 || string(bodies[0]) != want || !bytes.Equal(bodies[0], bodies[1]) || !bytes.Equal(bodies[0], bodies[2]) {
				t.Fatalf("caller/RunChannel/Run body mismatch: %q", bodies)
			}
		})
	}
}

func TestProbeSingleHopIdentity(t *testing.T) {
	ctx := setupModelTestDB(t)
	const alias, wire = "public-a", "model-b"
	upstream, recorder := recordingAuditUpstream(t, func(auditHit) (int, string) {
		return http.StatusOK, customDerivedChatFixture(wire)
	})
	ch := dbmodel.Channel{
		Name: "chat-single-hop", Type: outbound.OutboundTypeOpenAIChat, Enabled: true,
		BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL}}, Keys: []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "fixture"}},
		SelectedModels: []string{wire}, ModelMapping: map[string]string{"PUBLIC-A": wire, wire: "model-c"},
	}
	if err := op.ChannelCreate(&ch, ctx); err != nil {
		t.Fatal(err)
	}
	noStream := false
	req := dbmodel.ModelTestRequest{Model: alias, ChannelID: ch.ID, Endpoint: "openai_chat", Prompt: "ping", Stream: &noStream}
	check := func(got dbmodel.ModelTestResult) {
		t.Helper()
		if !got.Success || got.Model != alias || got.RequestModel != alias || got.UpstreamModel != wire ||
			len(got.Attempts) == 0 || got.Attempts[len(got.Attempts)-1].ModelName != wire {
			t.Fatalf("identity: %+v", got)
		}
	}
	resp, err := RunChannel(ctx, ch, req)
	if err != nil || len(resp.Results) != 1 {
		t.Fatalf("RunChannel: %+v %v", resp, err)
	}
	check(resp.Results[0])
	resp, err = Run(ctx, req)
	if err != nil || len(resp.Results) != 1 {
		t.Fatalf("Run: %+v %v", resp, err)
	}
	check(resp.Results[0])
	for _, resolved := range []bool{false, true} {
		item := dbmodel.GroupItem{ChannelID: ch.ID, ModelName: alias, UpstreamResolved: resolved}
		if resolved {
			item.ModelName = wire
		}
		r := modelRunner{request: req, result: dbmodel.ModelTestResult{RequestModel: alias, Model: alias}}
		group := dbmodel.Group{Name: alias, Mode: dbmodel.GroupModeFillFirst, PlanRoute: resolved, Items: []dbmodel.GroupItem{item}}
		r.trySelection(ctx, routeSelection{group: group, routeUsed: resolved})
		check(r.result)
	}
	hits := recorder.snapshot()
	if len(hits) != 4 {
		t.Fatalf("got %d requests, want four", len(hits))
	}
	for _, hit := range hits {
		if hit.body["model"] != wire {
			t.Fatalf("wrong wire model: %v", hit.body["model"])
		}
	}
}
