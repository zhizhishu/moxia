package modeltest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// A saved channel and the editor must send the same synthetic question through the
// same pinned relay. Check what actually arrived, not just a body-builder helper.
func TestFixedChannelCompatibility(t *testing.T) {
	ctx := setupModelTestDB(t)
	if err := op.SettingSetString(dbmodel.SettingKeyRelayInterventionEnabled, "false"); err != nil {
		t.Fatal(err)
	}
	for _, family := range []struct {
		endpoint, model, path string
		kind                  outbound.OutboundType
	}{
		{"anthropic_messages", "claude-opus-5-5", "/v1/messages", outbound.OutboundTypeAnthropic},
		{"openai_responses", "gpt-6.3-astra", "/v1/responses", outbound.OutboundTypeOpenAIResponse},
	} {
		for _, mode := range []string{"auto", "never"} {
			for _, scenario := range []string{"complete", "cut", "tool", "policy", "budget", "html"} {
				t.Run(family.endpoint+"/"+mode+"/"+scenario, func(t *testing.T) {
					var hits atomic.Int32
					up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
						hits.Add(1)
						var body map[string]any
						if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
							t.Error(err)
							w.WriteHeader(400)
							return
						}
						if req.URL.Path != family.path || body["model"] != family.model || body["stream"] != true {
							t.Errorf("wrong request: path=%q model=%v stream=%v", req.URL.Path, body["model"], body["stream"])
						}
						if family.path == "/v1/messages" && body["max_tokens"] != float64(1024) {
							t.Errorf("unexpected channel budget: %v", body["max_tokens"])
						}
						switch scenario {
						case "policy", "budget":
							w.Header().Set("Content-Type", "application/json")
							w.WriteHeader(403)
							message := "Request rejected by proxy policy."
							if scenario == "budget" {
								message = "Workspace daily budget exceeded."
							}
							fmt.Fprintf(w, `{"error":{"message":%q}}`, message)
						case "html":
							w.Header().Set("Content-Type", "text/html")
							io.WriteString(w, "<html>not a response</html>")
						default:
							writeFixedChannelStream(w, family.path, scenario)
						}
					}))
					defer up.Close()
					ch := dbmodel.Channel{
						Name: t.Name(), Type: family.kind, Model: family.model, Enabled: true,
						BaseUrls: []dbmodel.BaseUrl{{URL: up.URL}}, Cloak: dbmodel.ChannelCloak{Mode: mode},
						Keys: []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "local-fixture"}},
					}
					if err := op.ChannelCreate(&ch, ctx); err != nil {
						t.Fatal(err)
					}
					stored, err := op.ChannelGet(ch.ID, ctx)
					if err != nil {
						t.Fatal(err)
					}
					stream := true
					req := dbmodel.ModelTestRequest{Model: family.model, Endpoint: family.endpoint, ChannelID: ch.ID, TestUpstreamEndpoint: true, Stream: &stream, Prompt: "Reply OK.", TimeoutSeconds: 4}
					for _, entry := range []string{"card", "draft"} {
						var res dbmodel.ModelTestResponse
						if entry == "draft" {
							req.Stream = nil // form default must match the checked stream box
							res, err = RunChannel(ctx, *stored, req)
						} else {
							res, err = Run(ctx, req)
						}
						if err != nil || len(res.Results) != 1 {
							t.Fatalf("%s error: %v", entry, err)
						}
						row := res.Results[0]
						want := scenario == "complete" || scenario == "tool"
						if scenario == "tool" && row.ResponseKind != "tool_call" {
							t.Errorf("%s did not recognize tool-only turn: %q", entry, row.ResponseKind)
						}
						if scenario == "policy" && row.ErrorCode != "upstream_policy_denied" || scenario == "budget" && row.ErrorCode != "workspace_budget_exceeded" {
							t.Errorf("%s wrong diagnostic for %s: %s", entry, scenario, row.ErrorCode)
						}
						if row.Success != want || (scenario == "complete" && row.ResponsePreview != "OK") {
							t.Errorf("%s success=%t preview=%q err=%q", entry, row.Success, row.ResponsePreview, row.Error)
						}
						if !row.IsStream || row.UpstreamPath != family.path || row.ChannelKeyID != stored.Keys[0].ID || len(row.Attempts) != 1 || row.Attempts[0].ChannelID != ch.ID || row.Attempts[0].ChannelKeyID != stored.Keys[0].ID {
							t.Errorf("%s incorrect attempt: stream=%t path=%s key=%d attempts=%+v", entry, row.IsStream, row.UpstreamPath, row.ChannelKeyID, row.Attempts)
						}
						if (scenario == "policy" || scenario == "budget") && (row.StatusCode != 403 || !strings.Contains(row.Error, scenario)) {
							t.Errorf("%s lost original 403: %v %s", entry, row.StatusCode, row.Error)
						}
					}
					if hits.Load() != 2 {
						t.Errorf("got %d requests; expected one per entry", hits.Load())
					}
				})
			}
		}
	}
}

func TestFixedChannelPinMappingAndAudit(t *testing.T) {
	ctx := setupModelTestDB(t)
	alias := fmt.Sprintf("check-alias-%d", time.Now().UnixNano())
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		hits.Add(1)
		var body map[string]any
		if json.NewDecoder(req.Body).Decode(&body) != nil || body["model"] != "wire-b" || body["stream"] == true || req.Header.Get("Authorization") != "Bearer local-second" {
			t.Error("key, stream or single-hop mapping did not match")
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, customDerivedChatFixture("wire-b"))
	}))
	defer up.Close()
	ch := dbmodel.Channel{
		Name: alias, Type: outbound.OutboundTypeOpenAIChat, Enabled: true, Model: "wire-b", RaceMode: true, RaceKeyConcurrency: 2,
		ModelMapping: map[string]string{alias: "wire-b", "wire-b": "must-not-remap"},
		BaseUrls:     []dbmodel.BaseUrl{{URL: up.URL}}, Cloak: dbmodel.ChannelCloak{Mode: "never"},
		Keys: []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "local-first"}, {Enabled: true, ChannelKey: "local-second"}},
	}
	if err := op.ChannelCreate(&ch, ctx); err != nil {
		t.Fatal(err)
	}
	stored, err := op.ChannelGet(ch.ID, ctx)
	if err != nil || len(stored.Keys) != 2 {
		t.Fatalf("get channel: %v", err)
	}
	stream := false
	req := dbmodel.ModelTestRequest{ChannelID: ch.ID, ChannelKeyID: stored.Keys[1].ID, Model: alias, Endpoint: "openai_chat", TestUpstreamEndpoint: true, Stream: &stream, Prompt: "OK"}
	for _, entry := range []string{"summary", "saved", "draft"} {
		req.AuditLog = entry != "summary"
		var res dbmodel.ModelTestResponse
		if entry == "draft" {
			res, err = RunChannel(ctx, *stored, req)
		} else {
			res, err = Run(ctx, req)
		}
		if err != nil || res.Summary.Success != 1 || res.Results[0].ChannelKeyID != req.ChannelKeyID || res.Results[0].UpstreamModel != "wire-b" || res.Results[0].IsStream {
			t.Fatalf("%s: err=%v result=%+v", entry, err, res.Results)
		}
	}
	logs, err := op.RelayLogList(ctx, nil, nil, 1, 20, &dbmodel.RelayLogScope{Model: alias})
	if err != nil || len(logs) != 2 {
		t.Fatalf("expected no summary row and one per single check, got %d, err=%v", len(logs), err)
	}
	for _, row := range logs {
		if row.UserID != 0 || row.APIKeyID != 0 || row.RequestSource == nil || *row.RequestSource != "model_test" || len(row.Attempts) != 1 || row.Attempts[0].ChannelKeyID != req.ChannelKeyID {
			t.Errorf("wrong identity or attempts on internal log %d", row.ID)
		}
	}
	req.ChannelKeyID += 100000
	res, err := Run(ctx, req)
	if err != nil || len(res.Results) != 1 || res.Results[0].ErrorCode != "channel_key_unavailable" || res.Results[0].Success {
		t.Errorf("missing pinned key was not rejected: %+v err=%v", res, err)
	}
	req.ChannelID = 0
	if _, err := Run(ctx, req); err == nil {
		t.Error("unscoped pin should not resolve a route")
	}
	if hits.Load() != 3 || len(stored.Keys) != 2 {
		t.Fatalf("unexpected dispatches=%d or mutated keys=%d", hits.Load(), len(stored.Keys))
	}
}

func writeFixedChannelStream(w http.ResponseWriter, path, scenario string) {
	w.Header().Set("Content-Type", "text/event-stream")
	event := func(name, fields string) {
		fmt.Fprintf(w, "event: %s\ndata: {\"type\":%q%s}\n\n", name, name, fields)
	}
	if path == "/v1/messages" {
		event("message_start", `,"message":{"id":"msg_local","type":"message","model":"claude-opus-5-5","role":"assistant","content":[],"usage":{"input_tokens":4,"output_tokens":1}}`)
		stop := "end_turn"
		if scenario == "tool" {
			stop = "tool_use"
			event("content_block_start", `,"index":0,"content_block":{"type":"tool_use","id":"toolu_fixture","name":"echo","input":{}}`)
			event("content_block_delta", `,"index":0,"delta":{"type":"input_json_delta","partial_json":"{}"}`)
		} else {
			event("content_block_start", `,"index":0,"content_block":{"type":"text","text":""}`)
			event("content_block_delta", `,"index":0,"delta":{"type":"text_delta","text":"OK"}`)
		}
		if scenario == "cut" {
			return
		}
		event("content_block_stop", `,"index":0`)
		event("message_delta", fmt.Sprintf(`,"delta":{"stop_reason":%q},"usage":{"output_tokens":2}`, stop))
		event("message_stop", "")
		return
	}
	event("response.created", `,"response":{"id":"resp_local","object":"response","model":"gpt-6.3-astra","status":"in_progress","output":[]}`)
	item := `{"id":"msg_local","type":"message","role":"assistant","content":[{"type":"output_text","text":"OK"}]}`
	if scenario == "tool" {
		item = `{"id":"fc_local","type":"function_call","call_id":"call_local","name":"echo","arguments":"{}","status":"completed"}`
		event("response.output_item.added", `,"output_index":0,"item":{"id":"fc_local","type":"function_call","call_id":"call_local","name":"echo","arguments":""}`)
		event("response.function_call_arguments.delta", `,"item_id":"fc_local","output_index":0,"delta":"{}"`)
	} else {
		event("response.output_text.delta", `,"output_index":0,"item_id":"msg_local","content_index":0,"delta":"OK"`)
	}
	if scenario == "cut" {
		return
	}
	event("response.output_item.done", `,"output_index":0,"item":`+item)
	event("response.completed", fmt.Sprintf(`,"response":{"id":"resp_local","object":"response","model":"gpt-6.3-astra","status":"completed","output":[%s],"usage":{"input_tokens":4,"output_tokens":2,"total_tokens":6}}`, item))
}
