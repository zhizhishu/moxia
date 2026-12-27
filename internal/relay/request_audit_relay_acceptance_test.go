package relay

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

const (
	auditRelayBusinessModel  = "audit-test-business"
	auditRelayOpenAIModel    = "audit-test-openai"
	auditRelayDecisionsModel = "audit-test-decisions"
	auditRelayPass           = `{"results":[{"flagged":false,"categories":{"hate":false},"category_scores":{"hate":0.1}}]}`
	auditRelayBlock          = `{"results":[{"flagged":true,"categories":{"hate":true},"category_scores":{"hate":0.9}}]}`
	auditRelayAnswer         = "business-fixture-answer"
)

// auditRelayDecisionsRequest is the outbound /v1/decisions shape this acceptance
// test pins: the questions stay raw so the exact keys on the wire can be checked.
type auditRelayDecisionsRequest struct {
	Model     string            `json:"model"`
	Questions []json.RawMessage `json:"questions"`
}

// auditRelayDecisionReply is the real OpenAI /v1/decisions answer shape: the
// answer is matched by questions[].name (not the retired id) and usage is present.
func auditRelayDecisionReply(ruleID string, probability float64) string {
	return fmt.Sprintf(`{"model":%q,"answers":[{"type":"predicate","name":%q,"probability":%g}],"usage":{"input_tokens":155,"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":0},"output_tokens":0,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":155}}`, auditRelayDecisionsModel, ruleID, probability)
}

// auditRelayQuestionFault pins the outbound question to OpenAI's real contract:
// name carries the rule id the answers come back on, type selects the predicate
// route, instructions carry the rule text, and the retired id/text keys are gone.
func auditRelayQuestionFault(question json.RawMessage, ruleID, instructions string) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(question, &fields); err != nil {
		return fmt.Errorf("%s is not a JSON object: %v", question, err)
	}
	for _, retired := range []string{"id", "text"} {
		if _, present := fields[retired]; present {
			return fmt.Errorf("%s carries the retired %q key", question, retired)
		}
	}
	values := make(map[string]string, 3)
	for _, key := range []string{"name", "type", "instructions"} {
		raw, present := fields[key]
		if !present {
			return fmt.Errorf("%s misses the %q key", question, key)
		}
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return fmt.Errorf("%s has a non-string %q key", question, key)
		}
		values[key] = value
	}
	if values["name"] != ruleID {
		return fmt.Errorf("%s name = %q, want the rule id %q", question, values["name"], ruleID)
	}
	if values["type"] != "predicate" {
		return fmt.Errorf("%s type = %q, want predicate", question, values["type"])
	}
	if values["instructions"] != instructions {
		return fmt.Errorf("%s instructions = %q, want %q", question, values["instructions"], instructions)
	}
	return nil
}

var auditRelayFixtureSequence atomic.Uint64

type auditRelayFixture struct {
	config        requestaudit.Config
	openaiHits    *int32
	decisionsHits *int32
	businessHits  []*int32
	openaiInput   atomic.Pointer[json.RawMessage]
}

func newAuditRelayFixture(t *testing.T, moderationReply func(http.ResponseWriter, *http.Request), decisionScore float64) *auditRelayFixture {
	t.Helper()
	setupRelayErrorDB(t)
	// 不同 fixture 重用渠道 ID，但上游各自独立，缓存和冷却不得跨库。
	useAuditHookMocks(t, requestAuditCaller, requestAuditModerationCaller)
	setIdleSetting(t, dbmodel.SettingKeyRouteModeOverride, "fill_first")
	f := &auditRelayFixture{}

	// Give each fixture a fresh decision fingerprint, including repeated -count runs.
	ruleID := fmt.Sprintf("fixture-rule-%d", auditRelayFixtureSequence.Add(1))
	const ruleInstructions = "Evaluate the fixture request."
	moderation, moderationHits := newFirstTokenUpstream(t, func(w http.ResponseWriter, r *http.Request, _ int32) {
		var body struct {
			Model string          `json:"model"`
			Input json.RawMessage `json:"input"`
		}
		if !readAuditRelayRequest(t, w, r, "/v1/moderations", auditRelayOpenAIModel, &body) {
			return
		}
		if body.Model != auditRelayOpenAIModel || len(body.Input) == 0 {
			t.Errorf("moderation request did not carry the selected model and input")
		}
		f.openaiInput.Store(&body.Input)
		moderationReply(w, r)
	})
	decisions, decisionsHits := newFirstTokenUpstream(t, func(w http.ResponseWriter, r *http.Request, _ int32) {
		var body auditRelayDecisionsRequest
		if !readAuditRelayRequest(t, w, r, "/v1/decisions", auditRelayDecisionsModel, &body) {
			return
		}
		if body.Model != auditRelayDecisionsModel || len(body.Questions) != 1 {
			t.Errorf("decisions request model = %q with %d questions, want %q and 1", body.Model, len(body.Questions), auditRelayDecisionsModel)
		} else if err := auditRelayQuestionFault(body.Questions[0], ruleID, ruleInstructions); err != nil {
			t.Errorf("decisions question: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, auditRelayDecisionReply(ruleID, decisionScore))
	})
	f.openaiHits, f.decisionsHits = moderationHits, decisionsHits
	openaiChannel := addAuditRelayChannel(t, moderation.URL, auditRelayOpenAIModel, 1)
	decisionsChannel := addAuditRelayChannel(t, decisions.URL, auditRelayDecisionsModel, 1)
	f.config = requestaudit.Config{
		Enabled: true, Scope: requestaudit.ScopeGlobal,
		ChannelID: decisionsChannel.ID, Model: auditRelayDecisionsModel,
		OpenAI: &requestaudit.OpenAIConfig{
			ChannelID: openaiChannel.ID, Model: auditRelayOpenAIModel,
			CategoryThresholds: map[string]float64{"hate": 0.5},
		},
		Rules: []requestaudit.Rule{{
			ID: ruleID, Enabled: true, Action: requestaudit.ActionBlock, Threshold: 0.8,
			Instructions: ruleInstructions, Literals: []string{"fixture-local-marker"},
		}},
	}
	return f
}

func readAuditRelayRequest(t *testing.T, w http.ResponseWriter, r *http.Request, path, model string, payload any) bool {
	t.Helper()
	if r.Method != http.MethodPost || r.URL.Path != path || r.Header.Get("Authorization") != "Bearer "+model+"-key" {
		t.Errorf("unexpected audit upstream request: %s %s or wrong channel key", r.Method, r.URL.Path)
		http.Error(w, "unexpected audit request", http.StatusBadRequest)
		return false
	}
	if err := json.NewDecoder(r.Body).Decode(payload); err != nil {
		t.Errorf("decode %s request: %v", path, err)
		http.Error(w, "invalid audit request", http.StatusBadRequest)
		return false
	}
	return true
}

func auditRelayModerationReply(body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}
}

func addAuditRelayChannel(t *testing.T, url, model string, priority int) dbmodel.Channel {
	t.Helper()
	name := fmt.Sprintf("%s-%d", model, priority)
	channel := createPathTestChannel(t, t.Context(), name, outbound.OutboundTypeOpenAIChat, url, model, func(channel *dbmodel.Channel) {
		channel.Priority = priority
		channel.Keys[0].ChannelKey = model + "-key"
	})
	balancer.ResetChannel(channel.ID)
	t.Cleanup(func() { balancer.ResetChannel(channel.ID) })
	return channel
}

func (f *auditRelayFixture) addBusiness(t *testing.T, status int) (int, *int32) {
	t.Helper()
	server, hits := newFirstTokenUpstream(t, func(w http.ResponseWriter, r *http.Request, _ int32) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected business upstream request: %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if status != http.StatusOK {
			_, _ = io.WriteString(w, `{"error":{"message":"fixture provider unavailable","type":"server_error"}}`)
			return
		}
		_, _ = fmt.Fprintf(w, `{"id":"chatcmpl_audit","object":"chat.completion","created":1,"model":%q,"choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}]}`, auditRelayBusinessModel, auditRelayAnswer)
	})
	channel := addAuditRelayChannel(t, server.URL, auditRelayBusinessModel, len(f.businessHits)+1)
	f.businessHits = append(f.businessHits, hits)
	return channel.ID, hits
}

// serve 用当前 fixture 的设置跑一次真实 Handler，返回记录器。
func (f *auditRelayFixture) serve(t *testing.T, path string, protocol inbound.InboundType, body string) *httptest.ResponseRecorder {
	t.Helper()
	rawConfig, err := json.Marshal(f.config)
	if err != nil {
		t.Fatal(err)
	}
	setIdleSetting(t, dbmodel.SettingKeyRequestAudit, string(rawConfig))
	rec, c := newPathTestGin(http.MethodPost, path, body)
	Handler(protocol, c)
	return rec
}

func (f *auditRelayFixture) run(t *testing.T, path string, protocol inbound.InboundType, body string, wantStatus int) {
	t.Helper()
	rec := f.serve(t, path, protocol, body)
	if rec.Code != wantStatus {
		t.Errorf("relay HTTP status = %d, want %d, body = %s", rec.Code, wantStatus, rec.Body.String())
		return
	}
	if wantStatus == http.StatusBadRequest && !strings.Contains(rec.Body.String(), requestAuditBlockedCode) {
		t.Errorf("response lacks the audit block code: %s", rec.Body.String())
	}
	if wantStatus == http.StatusOK && !strings.Contains(rec.Body.String(), auditRelayAnswer) {
		t.Errorf("response lacks the business answer: %s", rec.Body.String())
	}
}

// runBlocked 断言「这笔被风控拦住」的响应体：默认友好档是 200 + 拒答文案 +
// content_filter（且绝不带业务答案）；显式 block_response_mode=http_400 仍是 400 +
// request_audit_blocked + 同一份文案。
func (f *auditRelayFixture) runBlocked(t *testing.T, path string, protocol inbound.InboundType, body string, wantStatus int) {
	t.Helper()
	rec := f.serve(t, path, protocol, body)
	if rec.Code != wantStatus {
		t.Fatalf("relay HTTP status = %d, want %d, body = %s", rec.Code, wantStatus, rec.Body.String())
	}
	raw := rec.Body.String()
	if strings.Contains(raw, auditRelayAnswer) {
		t.Errorf("a blocked request must not carry the business answer: %s", raw)
	}
	if wantStatus == http.StatusOK {
		if !strings.Contains(raw, requestaudit.DefaultBlockMessage) || !strings.Contains(raw, "content_filter") {
			t.Errorf("friendly refusal must carry the block message and content_filter: %s", raw)
		}
		return
	}
	if !strings.Contains(raw, requestAuditBlockedCode) || !strings.Contains(raw, requestaudit.DefaultBlockMessage) {
		t.Errorf("http_400 refusal lacks the audit block code or the block message: %s", raw)
	}
}

func (f *auditRelayFixture) assertCalls(t *testing.T, want [3]int32) {
	t.Helper()
	var businessCalls int32
	for _, hits := range f.businessHits {
		businessCalls += atomic.LoadInt32(hits)
	}
	if got := [3]int32{atomic.LoadInt32(f.openaiHits), atomic.LoadInt32(f.decisionsHits), businessCalls}; got != want {
		t.Errorf("HTTP calls (OpenAI, decisions, business) = %v, want %v", got, want)
	}
}

func auditRelayChatBody(content string) string {
	return fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":%s}]}`, auditRelayBusinessModel, content)
}

type auditRelayRecord struct {
	method  string
	verdict string
	called  bool
}

func assertAuditRelayRecords(t *testing.T, expected ...auditRelayRecord) {
	t.Helper()
	rows, total, err := op.RequestAuditRecordList(t.Context(), op.RequestAuditRecordListFilter{})
	if err != nil || total != int64(len(expected)) {
		t.Fatalf("audit records: got %d rows (%v), want %d", total, err, len(expected))
	}
	for i, want := range expected {
		row := rows[len(rows)-1-i]
		if row.Method != want.method || row.Verdict != want.verdict || row.Called != want.called {
			t.Errorf("audit record %d (method, verdict, called) = (%s, %s, %t), want %+v", i, row.Method, row.Verdict, row.Called, want)
		}
	}
}

func TestRequestAuditMappedBlockKeepsClientModel(t *testing.T) {
	const alias, target = "public-a", "internal-b"
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			f := newAuditRelayFixture(t, auditRelayModerationReply(auditRelayPass), 0.95)
			up := newProdWireUpstream(t, prodWireChatReply)
			createPathTestChannel(t, t.Context(), "mapped-audit", outbound.OutboundTypeOpenAIChat, up.baseURL(), target, func(ch *dbmodel.Channel) {
				ch.ModelMapping = map[string]string{alias: target}
			})
			body := fmt.Sprintf(`{"model":%q,"stream":%t,"messages":[{"role":"user","content":"fixture request"}]}`, alias, stream)
			rec := f.serve(t, "/v1/chat/completions", inbound.InboundTypeOpenAIChat, body)
			wire := rec.Body.String()
			if rec.Code != 200 || len(up.captured()) != 0 || !strings.Contains(wire, `"model":"public-a"`) || !strings.Contains(wire, "content_filter") {
				t.Fatalf("unexpected refusal: %d %s", rec.Code, wire)
			}
			for _, private := range []string{target, auditRelayDecisionsModel, auditRelayOpenAIModel, f.config.Rules[0].ID} {
				if strings.Contains(wire, private) {
					t.Fatalf("private value %q in refusal", private)
				}
			}
			if err := op.RelayLogSaveDBTask(t.Context()); err != nil {
				t.Fatal(err)
			}
			rows := logsByModel(t, alias)
			if len(rows) != 1 || rows[0].ActualModelName != target || rows[0].ErrorCode != dbmodel.RelayLogErrorCodeRequestAuditBlocked {
				t.Fatalf("lost requested or mapped model: %+v", rows)
			}
			view := op.RelayLogUserSummary(rows[0])
			if view.RequestModelName != alias || view.ActualModelName != alias || view.BillingModel != alias {
				t.Fatalf("wrong user-facing model: %+v", view)
			}
		})
	}
}

func TestRequestAuditRelayCallCounts(t *testing.T) {
	localPass := auditRelayRecord{requestaudit.MethodLocal, "pass", false}
	openaiPass := auditRelayRecord{requestaudit.MethodOpenAI, "pass", true}
	openaiUnaudited := auditRelayRecord{requestaudit.MethodOpenAI, "unaudited", true}
	decisionsPass := auditRelayRecord{requestaudit.MethodDecisions, "pass", true}
	tests := []struct {
		name            string
		content         string
		moderationReply func(http.ResponseWriter, *http.Request)
		score           float64
		scope           string
		openaiOnly      bool
		blockMode       string
		wantBlocked     bool
		wantStatus      int
		wantCalls       [3]int32
		wantRecords     []auditRelayRecord
	}{
		{name: "local_block", content: "fixture-local-marker", wantBlocked: true, wantStatus: http.StatusOK, wantRecords: []auditRelayRecord{{requestaudit.MethodLocal, "block", false}}},
		{name: "openai_block", moderationReply: auditRelayModerationReply(auditRelayBlock), wantBlocked: true, wantStatus: http.StatusOK, wantCalls: [3]int32{1, 0, 0}, wantRecords: []auditRelayRecord{localPass, {requestaudit.MethodOpenAI, "block", true}}},
		{name: "decisions_block", score: 0.95, wantBlocked: true, wantStatus: http.StatusOK, wantCalls: [3]int32{1, 1, 0}, wantRecords: []auditRelayRecord{localPass, openaiPass, {requestaudit.MethodDecisions, "block", true}}},
		// 显式选回旧口径：同一次拦截仍然是 400 + request_audit_blocked，文案不变。
		{name: "http_400_block", content: "fixture-local-marker", blockMode: requestaudit.BlockResponseModeHTTP400, wantBlocked: true, wantStatus: http.StatusBadRequest, wantRecords: []auditRelayRecord{{requestaudit.MethodLocal, "block", false}}},
		{name: "all_pass", wantStatus: http.StatusOK, wantCalls: [3]int32{1, 1, 1}, wantRecords: []auditRelayRecord{localPass, openaiPass, decisionsPass}},
		{name: "openai_timeout", moderationReply: func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, wantStatus: http.StatusOK, wantCalls: [3]int32{1, 1, 1}, wantRecords: []auditRelayRecord{localPass, openaiUnaudited, decisionsPass}},
		{name: "openai_429", moderationReply: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) }, wantStatus: http.StatusOK, wantCalls: [3]int32{1, 1, 1}, wantRecords: []auditRelayRecord{localPass, openaiUnaudited, decisionsPass}},
		{name: "out_of_scope", scope: requestaudit.ScopeChannels, wantStatus: http.StatusOK, wantCalls: [3]int32{0, 0, 1}},
		{name: "audit_off", scope: requestaudit.ScopeOff, wantStatus: http.StatusOK, wantCalls: [3]int32{0, 0, 1}},
		{name: "openai_only_pass", openaiOnly: true, wantStatus: http.StatusOK, wantCalls: [3]int32{1, 0, 1}, wantRecords: []auditRelayRecord{openaiPass}},
		{name: "openai_only_block", openaiOnly: true, moderationReply: auditRelayModerationReply(auditRelayBlock), wantBlocked: true, wantStatus: http.StatusOK, wantCalls: [3]int32{1, 0, 0}, wantRecords: []auditRelayRecord{{requestaudit.MethodOpenAI, "block", true}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			reply := tc.moderationReply
			if reply == nil {
				reply = auditRelayModerationReply(auditRelayPass)
			}
			f := newAuditRelayFixture(t, reply, tc.score)
			f.addBusiness(t, http.StatusOK)
			switch tc.scope {
			case requestaudit.ScopeChannels:
				f.config.Scope = tc.scope
				f.config.ChannelIDs = []int{f.config.OpenAI.ChannelID}
			case requestaudit.ScopeOff:
				f.config.Enabled = false
				f.config.Scope = tc.scope
			}
			if tc.openaiOnly {
				f.config.ChannelID, f.config.Model, f.config.Rules = 0, "", nil
			}
			if tc.blockMode != "" {
				f.config.BlockResponseMode = tc.blockMode
			}
			content := tc.content
			if content == "" {
				content = "fixture request"
			}
			body := auditRelayChatBody(fmt.Sprintf("%q", content))
			if tc.wantBlocked {
				f.runBlocked(t, "/v1/chat/completions", inbound.InboundTypeOpenAIChat, body, tc.wantStatus)
			} else {
				f.run(t, "/v1/chat/completions", inbound.InboundTypeOpenAIChat, body, tc.wantStatus)
			}
			f.assertCalls(t, tc.wantCalls)
			assertAuditRelayRecords(t, tc.wantRecords...)
		})
	}
}

func TestRequestAuditRelayReusesConclusionAcrossBusinessChannels(t *testing.T) {
	f := newAuditRelayFixture(t, auditRelayModerationReply(auditRelayPass), 0.1)
	primaryID, primaryHits := f.addBusiness(t, http.StatusServiceUnavailable)
	backupID, backupHits := f.addBusiness(t, http.StatusOK)
	f.config.Scope = requestaudit.ScopeChannels
	f.config.ChannelIDs = []int{primaryID, backupID}
	f.run(t, "/v1/chat/completions", inbound.InboundTypeOpenAIChat, auditRelayChatBody(`"fixture failover request"`), http.StatusOK)
	f.assertCalls(t, [3]int32{1, 1, 2})
	if primary, backup := atomic.LoadInt32(primaryHits), atomic.LoadInt32(backupHits); primary != 1 || backup != 1 {
		t.Errorf("business calls by channel (primary, backup) = (%d, %d), want (1, 1)", primary, backup)
	}
	assertAuditRelayRecords(t,
		auditRelayRecord{requestaudit.MethodLocal, "pass", false},
		auditRelayRecord{requestaudit.MethodOpenAI, "pass", true},
		auditRelayRecord{requestaudit.MethodDecisions, "pass", true},
	)
}
