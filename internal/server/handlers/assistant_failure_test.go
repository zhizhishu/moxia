package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/admin/assistant"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/middleware"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func TestAssistantFailureOnDemandChat(t *testing.T) {
	e := setupUserAdminEnv(t)
	middleware.ResetAuthLimitersForTest()
	t.Cleanup(middleware.ResetAuthLimitersForTest)
	for key, value := range map[model.SettingKey]string{model.SettingKeyStatsTimezone: "UTC", model.SettingKeyAdminToken: adminTokenBearer()} {
		if err := op.SettingSetString(key, value); err != nil {
			t.Fatal(err)
		}
	}
	ordinary := jwtBearer(t, e.newUser(t, "assistant-failure-reader", 0))
	const sampleID = "9007199254741123"
	const sampleNumber int64 = 9007199254741123
	yesterday := time.Now().UTC().AddDate(0, 0, -1)
	at := time.Date(yesterday.Year(), yesterday.Month(), yesterday.Day(), 12, 0, 0, 0, time.UTC).Unix()
	rows := []model.RelayLog{
		{ID: sampleNumber, Time: at, UserID: 701, ErrorStatus: 499, ErrorCode: model.RelayLogErrorCodeClientCanceled, TotalAttempts: 2,
			Error: "secret-fixture", RequestPath: "https://secret-fixture.invalid", RequestContent: "secret-fixture", ResponseContent: "secret-fixture"},
		{ID: 401, Time: at, UserID: 701, ErrorCode: model.RelayLogErrorCodeClientCanceledLegacy},
		{ID: 402, Time: at, UserID: 703, Cost: 9000, TotalAttempts: 2},
		{ID: 403, Time: at, UserID: 704, ErrorCode: "secret-fixture", ErrorStatus: 500},
	}
	if err := db.GetDB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	stage := model.RequestAuditRecord{ID: 761, RelayLogID: sampleNumber, Method: "local", Verdict: "pass", SampleText: "secret-fixture"}
	if err := db.GetDB().Create(&stage).Error; err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || strings.Contains(string(body), "secret-fixture") || strings.Contains(string(body), "auth-fixture") {
			t.Error("private data sent to model")
			return
		}
		var input struct {
			Tools    []struct{ Function assistant.AgentTool }
			Messages []struct{ Role, Content string }
		}
		if err := json.Unmarshal(body, &input); err != nil || len(input.Messages) < 2 {
			t.Error("bad chat request")
			return
		}
		n := int(calls.Add(1)) - 1
		tools := make(map[string]bool)
		for _, tool := range input.Tools {
			tools[tool.Function.Name] = true
		}
		if !tools["inspect_failures"] || !tools["inspect_failure_sample"] || !strings.Contains(input.Messages[0].Content, "inspect_failures") {
			t.Error("missing on-demand failure tools")
		}
		switch n / 3 {
		case 0:
			if len(tools) != 2 {
				t.Error("none granted page or draft access")
			}
		case 1:
			if len(tools) != 3 || !tools["inspect_page"] {
				t.Error("lost overview capability")
			}
		case 2:
			if len(tools) != 4 || !tools["inspect_mapping"] || !tools["draft_mapping"] {
				t.Error("changed mapping selection")
			}
		default:
			t.Error("unexpected model request")
		}
		last := input.Messages[len(input.Messages)-1]
		w.Header().Set("Content-Type", "application/json")
		name, args := "inspect_failures", `{"period":"yesterday"}`
		switch n % 3 {
		case 0:
			if last.Role != "user" || strings.Contains(string(body), sampleID) {
				t.Error("eager log lookup before model called tool")
			}
		case 1:
			var report op.AssistantFailureReport
			if last.Role != "tool" || json.Unmarshal([]byte(last.Content), &report) != nil || report.Requests != 4 || report.Failed != 3 || report.Recovered != 1 ||
				len(report.Users) != 2 || report.Users[0].UserID != 701 || report.Users[0].Failed != 2 || report.Users[0].Sample == nil ||
				report.Users[0].Sample.LogID != sampleID || report.Users[0].Sample.Category != "客户端取消" {
				t.Error("wrong ranking or missing sample")
			}
			name, args = "inspect_failure_sample", `{"log_id":"`+sampleID+`"}`
		case 2:
			if last.Role != "tool" || !strings.Contains(last.Content, "#761") || !strings.Contains(last.Content, sampleID) {
				t.Error("missing correlated audit evidence")
			}
			_, _ = io.WriteString(w, `{"id":"fixture","object":"chat.completion","model":"failure-fixture","choices":[{"index":0,"message":{"role":"assistant","content":"用户 #701，最终失败两次，记录为客户端取消。"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":3,"total_tokens":13}}`)
			return
		}
		_, _ = fmt.Fprintf(w, `{"id":"fixture","object":"chat.completion","model":"failure-fixture","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"read_%d","type":"function","function":{"name":%q,"arguments":%q}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":3,"total_tokens":13}}`, n, name, args)
	}))
	defer server.Close()
	llm := model.Channel{Name: "assistant-failure-fixture", Type: outbound.OutboundTypeOpenAIChat, Enabled: true, SelectedModels: []string{"failure-fixture"},
		BaseUrls: []model.BaseUrl{{URL: server.URL}}, Keys: []model.ChannelKey{{Enabled: true, ChannelKey: "sk-fake-auth-fixture"}}}
	if err := op.ChannelCreate(&llm, e.ctx); err != nil {
		t.Fatal(err)
	}
	const chat = "/api/v1/assistant/chat"
	in := gin.H{"scope": "none", "on_demand": true, "channel_id": llm.ID, "model": "failure-fixture", "messages": []gin.H{{"role": "user", "content": "昨天谁失败最多，什么原因，能举条记录吗"}}}
	for _, tc := range []struct {
		token  string
		status int
	}{{"", 401}, {ordinary, 403}, {adminTokenBearer(), 403}} {
		if rec, _ := e.do(t, "POST", chat, tc.token, in); rec.Code != tc.status || calls.Load() != 0 {
			t.Fatalf("unauthorized chat dispatched: status=%d, calls=%d", rec.Code, calls.Load())
		}
	}
	for _, field := range []string{"include_sample", "record_id", "selection"} {
		in[field] = map[string]any{"include_sample": true, "record_id": 1, "selection": gin.H{"log_id": "401"}}[field]
		if rec, _ := e.do(t, "POST", chat, e.token, in); rec.Code != 400 || calls.Load() != 0 {
			t.Fatalf("scope none accepted %s: status %d", field, rec.Code)
		}
		delete(in, field)
	}
	for i, scope := range []string{"none", "overview", "channels"} {
		in["scope"] = scope
		if scope == "channels" {
			in["selection"] = gin.H{"channel_id": 97}
		}
		rec, body := e.do(t, "POST", chat, e.token, in)
		var response struct {
			Reads []string
			Draft *agentDraft
			Reply string
		}
		if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(body, &response) != nil || response.Draft != nil ||
			strings.Join(response.Reads, ",") != "inspect_failures,inspect_failure_sample" || !strings.Contains(response.Reply, "#701") || int(calls.Load()) != (i+1)*3 {
			t.Fatalf("scope %s failed: status %d calls=%d reads=%v", scope, rec.Code, calls.Load(), response.Reads)
		}
	}
	delete(in, "selection")
	delete(in, "on_demand")
	in["scope"] = "none"
	stubAssistant(t, nil, nil, func(_ context.Context, _ int, _ string, system string, _ []assistant.Turn) (assistant.Completion, error) {
		if strings.Contains(system, "inspect_failures") {
			t.Error("plain chat received failure tools")
		}
		return assistant.Completion{Reply: "old client"}, nil
	})
	if rec, data := e.do(t, "POST", chat, e.token, in); rec.Code != 200 || !strings.Contains(string(data), "old client") || calls.Load() != 9 {
		t.Fatal("old client changed to on-demand")
	}
}

func TestAssistantFailureReadDoesNotAuthorizeDraft(t *testing.T) {
	e := setupUserAdminEnv(t)
	a, err := newAssistantRun(e.ctx, "channels", 0, agentSelection{ChannelID: 81})
	if err != nil {
		t.Fatal(err)
	}
	reject := func(name, args string) {
		t.Helper()
		if _, _, err := a.call(e.ctx, name, json.RawMessage(args)); !errors.Is(err, assistant.ErrInvalidScope) {
			t.Fatalf("unexpected permission for %s: %v", name, err)
		}
	}
	const query = `{"period":"yesterday"}`
	reject("inspect_failures", query)
	reject("inspect_failure_sample", `{"log_id":"12"}`)
	a.addFailureTools()
	reject("inspect_failures", `{"period":"yesterday","channel_id":2}`)
	reject("inspect_failure_sample", `{"log_id":"12"}`)
	if _, stop, err := a.call(e.ctx, "inspect_failures", json.RawMessage(query)); err != nil || stop {
		t.Fatalf("unexpected failure inspection: stop=%t, err=%v", stop, err)
	}
	for _, raw := range []string{`{"log_id":12}`, `{"log_id":"12","user_id":7}`, `{"Log_ID":"12"}`, `{"log_id":"12","log_id":"13"}`} {
		reject("inspect_failure_sample", raw)
	}
	reject("inspect_request", `{}`)
	reject("inspect_mapping", `{"client":"a","channel_id":82}`)
	reject("draft_mapping", `{"after":"other"}`)
	reject("draft_rule", `{"instructions":"other"}`)
	if a.selection.ChannelID != 81 || a.draft != nil || a.mapping != nil || a.rule != nil || strings.Join(a.reads, ",") != "inspect_failures" {
		t.Fatal("failure read changed the permitted target or registered a rejected tool")
	}
}
