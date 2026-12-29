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

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/admin/assistant"
	adminsetting "github.com/zhizhishu/moxia/internal/admin/setting"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/middleware"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func TestAssistantAgentMappingRoundTrip(t *testing.T) {
	e := setupUserAdminEnv(t)
	middleware.ResetAuthLimitersForTest()
	t.Cleanup(middleware.ResetAuthLimitersForTest)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		for _, disallowed := range []string{"credential-marker", "unrelated-map", "mapping/apply", "password", "admin-private", "internal-host.invalid"} {
			if strings.Contains(string(body), disallowed) {
				t.Error("private data in model request")
			}
		}
		var input struct {
			Messages []struct {
				Role       string
				Content    string
				ToolCallID string            `json:"tool_call_id"`
				ToolCalls  []json.RawMessage `json:"tool_calls"`
			}
			Tools []json.RawMessage
		}
		if json.Unmarshal(body, &input) != nil || len(input.Tools) != 2 {
			t.Error("missing declared tools")
		}
		n := calls.Add(1)
		name, args := "inspect_mapping", `{"client":"translate"}`
		if n == 2 {
			l := len(input.Messages)
			if l < 4 || input.Messages[l-1].Role != "tool" || input.Messages[l-1].ToolCallID != "call_1" || !strings.Contains(input.Messages[l-1].Content, "translate-lite") || !strings.Contains(input.Messages[l-1].Content, "translate-pro") || len(input.Messages[l-2].ToolCalls) != 1 {
				t.Error("second turn did not carry correlated evidence")
			}
			name, args = "draft_mapping", `{"after":"translate-pro"}`
		} else if n > 2 {
			t.Error("unexpected model request")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":"fixture","object":"chat.completion","model":"agent-fixture","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_%d","type":"function","function":{"name":%q,"arguments":%q}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":3,"total_tokens":13}}`, n, name, args)
	}))
	defer server.Close()
	llm := model.Channel{Name: "assistant-test", Type: outbound.OutboundTypeOpenAIChat, Enabled: true, SelectedModels: []string{"agent-fixture"}, BaseUrls: []model.BaseUrl{{URL: server.URL}}, Keys: []model.ChannelKey{{Enabled: true, ChannelKey: "sk-fake-credential-marker"}}}
	target := model.Channel{Name: "admin-private", Type: outbound.OutboundTypeOpenAIChat, Enabled: true, SelectedModels: []string{"translate-lite", "translate-pro", "other"}, ModelMapping: map[string]string{"translate": "translate-lite", "unrelated-map": "other"}, BaseUrls: []model.BaseUrl{{URL: "https://internal-host.invalid"}}}
	for _, row := range []*model.Channel{&llm, &target} {
		if err := op.ChannelCreate(row, e.ctx); err != nil {
			t.Fatal(err)
		}
	}
	const chat = "/api/v1/assistant/chat"
	const apply = "/api/v1/assistant/mapping/apply"
	in := gin.H{"scope": "channels", "selection": gin.H{"channel_id": target.ID}, "channel_id": llm.ID, "model": "agent-fixture", "messages": []gin.H{{"role": "user", "content": "把 translate 改到 translate-pro"}}}
	ordinary := jwtBearer(t, e.newUser(t, "not-an-agent", 0))
	if code, _ := e.do(t, "POST", chat, ordinary, in); code.Code != 403 || calls.Load() != 0 {
		t.Fatal("unauthorized request dispatched")
	}
	code, raw := e.do(t, "POST", chat, e.token, in)
	var result struct {
		Draft  *agentDraft
		Reads  []string
		Input  int64 `json:"input_tokens"`
		Output int64 `json:"output_tokens"`
	}
	if code.Code != 200 || json.Unmarshal(raw, &result) != nil || result.Draft == nil || calls.Load() != 2 || result.Input != 20 || result.Output != 6 || len(result.Reads) != 1 {
		t.Fatalf("draft %d calls=%d usage=%d/%d", code.Code, calls.Load(), result.Input, result.Output)
	}
	d := result.Draft
	if d.Kind != "mapping" || d.Client != "translate" || d.ChannelID != target.ID || d.ExpectedRevision == nil || d.Before != "translate-lite" || d.After != "translate-pro" {
		t.Fatal("wrong draft target")
	}
	check := func(expected string) {
		t.Helper()
		row, err := op.ChannelGet(target.ID, e.ctx)
		if err != nil || row.ModelMapping["translate"] != expected || row.ModelMapping["unrelated-map"] != "other" || len(row.ModelMapping) != 2 {
			t.Fatal("mapping changed unexpectedly")
		}
	}
	check(d.Before)
	body := gin.H{"channel_id": d.ChannelID, "expected_revision": *d.ExpectedRevision, "client": d.Client, "before": d.Before, "after": d.After, "password": "password", "confirm": false}
	post := func(who string, status int) {
		t.Helper()
		rec, b := e.do(t, "POST", apply, who, body)
		if rec.Code != status || strings.Contains(string(b), "password") || strings.Contains(string(b), "internal-host") {
			t.Fatalf("apply %d want %d", rec.Code, status)
		}
	}
	post(e.token, 400)
	body["confirm"] = true
	post(ordinary, 403)
	body["password"] = "wrong"
	post(e.token, 403)
	check(d.Before)
	body["password"] = "password"
	post(e.token, 200)
	check(d.After)
	post(e.token, 409)
	if calls.Load() != 2 {
		t.Fatal("completion on confirmation")
	}
}

func TestAssistantAgentRuleAndRequestEvidence(t *testing.T) {
	e := setupUserAdminEnv(t)
	snap, err := op.ReadAuditSetting(e.ctx, model.SettingKeyRequestAudit)
	if err != nil {
		t.Fatal(err)
	}
	_, err = adminsetting.SaveAudit(e.ctx, model.Setting{Key: model.SettingKeyRequestAudit, Value: auditFixture}, snap.Revision, e.admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	const logID int64 = 9007199254741123
	for _, v := range []any{&model.RelayLog{ID: logID, Time: 123, ErrorStatus: 499, ErrorCode: "moxia_client_canceled", Error: "raw-private", RequestContent: "raw-private"}, &model.RequestAuditRecord{ID: 72, RelayLogID: logID, Method: "decisions", RulesHit: "one", Verdict: "block", SampleText: "raw-private"}, &model.RequestAuditRecord{ID: 73, Method: "local", RulesHit: "one", Verdict: "block"}, &model.RequestAuditRecord{ID: 74, Method: "decisions", RulesHit: "one,second"}, &model.RequestAuditRecord{ID: 75, Method: "decisions", PolicyEvent: model.PolicyEventReplayBlocked, RulesHit: "one"}} {
		if err := db.GetDB().Create(v).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []uint{73, 74, 75} {
		run, err := newAssistantRun(e.ctx, "audit_record", id, agentSelection{})
		if err != nil || len(run.tools) != 0 {
			t.Fatalf("unexpected rule actions for %d", id)
		}
	}
	run, err := newAssistantRun(e.ctx, "logs", 0, agentSelection{LogID: "9007199254741123"})
	if err != nil {
		t.Fatal(err)
	}
	read, stop, err := run.call(e.ctx, "inspect_request", json.RawMessage(`{}`))
	if err != nil || stop || !strings.Contains(read, "客户端取消") || !strings.Contains(read, "#72") || strings.Contains(read, "raw-private") {
		t.Fatal("missing, misattributed or leaked request evidence")
	}
	if _, _, err = run.call(e.ctx, "inspect_rule", json.RawMessage(`{}`)); err == nil {
		t.Fatal("cross-object tool")
	}
	run, err = newAssistantRun(e.ctx, "audit_record", 72, agentSelection{})
	if err != nil {
		t.Fatal(err)
	}
	draft := json.RawMessage(`{"instructions":"只检查当次操作"}`)
	if _, _, err = run.call(e.ctx, "draft_rule", draft); err == nil {
		t.Fatal("blind draft")
	}
	read, _, err = run.call(e.ctx, "inspect_rule", json.RawMessage(`{}`))
	if err != nil || !strings.Contains(read, "old instruction") || strings.Contains(read, "leave alone") || strings.Contains(read, "23") {
		t.Fatal("unrelated rule or scope data")
	}
	if _, stop, err := run.call(e.ctx, "draft_rule", draft); err != nil || !stop || run.draft.RuleID != "one" || run.draft.Before != "old instruction" || run.draft.Revision == "" {
		t.Fatal("missing proof-bound draft")
	}
	list, err := adminsetting.EditableAuditRules(e.ctx)
	if err != nil || list.Rules[0].Instructions != "old instruction" {
		t.Fatal("proposal wrote to the database")
	}
}

func TestAssistantAgentScopeIsReadOnly(t *testing.T) {
	e := setupUserAdminEnv(t)
	row := model.PromptRule{Name: "private-fixture", Text: "z-internal-content", Position: model.PromptRulePositionBefore, Enabled: true, ModelMode: model.PromptRuleModelModeSelected, Models: []string{"internal-model-name"}}
	if err := db.GetDB().Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	run, err := newAssistantRun(e.ctx, "prompts", 0, agentSelection{PromptID: row.ID})
	if err != nil || len(run.tools) != 1 {
		t.Fatal("missing read capability")
	}
	out, stop, err := run.call(e.ctx, "inspect_prompt_scope", json.RawMessage(`{}`))
	if err != nil || stop || run.draft != nil || !strings.Contains(out, "限定模型") || strings.Contains(out, row.Text) || strings.Contains(out, row.Name) || strings.Contains(out, "internal-model-name") {
		t.Fatal("prompt scope was inaccurate or leaked content")
	}
	if _, _, err = run.call(e.ctx, "draft_mapping", json.RawMessage(`{"after":"translate-pro"}`)); err == nil {
		t.Fatal("prompt can change a mapping")
	}
}

func TestAssistantAgentBoundary(t *testing.T) {
	for _, s := range []string{`null`, `{"client":"a","client":"b"}`, `{"Client":"a"}`, `{"client":"sk-test-no-secret-key"}`, `{"client":"x","password":"x"}`, `{"client":"x"} {}`} {
		if _, err := agentArg(json.RawMessage(s), "client"); err == nil {
			t.Fatal("accepted invalid tool arguments")
		}
	}
	for _, input := range []agentSelection{{}, {LogID: "-8"}, {LogID: "+1"}, {LogID: "11", RuleID: "other"}} {
		if _, err := newAssistantRun(context.Background(), "logs", 0, input); !errors.Is(err, assistant.ErrInvalidScope) {
			t.Fatal("ambiguous selection")
		}
	}
	g := gin.New()
	g.POST("/test", func(c *gin.Context) { c.Set("auth_method", "admin_token"); assistantApplyMapping(c) })
	if rec := assistantRequest(g, "POST", "/test", "", "{}"); rec.Code != 403 {
		t.Fatalf("automation token %d", rec.Code)
	}
}
