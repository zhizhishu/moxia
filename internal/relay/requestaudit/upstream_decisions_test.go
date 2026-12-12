package requestaudit

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// upstream_decisions_test.go — /v1/decisions 的线上报文契约回归。
//
// 官方题目形状是「{name,type,instructions} → 答案 {name,probability}」：发 id/text
// 且缺 instructions 的题会被上游拒（HTTP 400 unknown questions[].id）。这里钉住：
// 出站题目只有 name/type/instructions；回包认题优先 name、退到 legacy id、最后才按
// 题目顺序兜底（仅条数相等时）。全部 httptest 假上游，不打真上游。

// decisionsRealFixture 是真实上游回包原文：答案只有 name（允许 null），没有 id；
// usage 的缓存明细在 input_tokens_details 中。
const decisionsRealFixture = `{"model":"gpt-6-luna","answers":[{"type":"predicate","name":"q1","probability":1.0}],"usage":{"input_tokens":155,"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":0},"output_tokens":0,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":155}}`

// decisionsStub 起一个假上游：把收到的原始请求体写进 sent，回固定报文。
func decisionsStub(t *testing.T, reply string, sent *[]byte) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read decisions request body: %v", err)
		}
		*sent = raw
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// callDecisions 走生产 caller（NewChannelDecisionsCaller + 渠道准入回调）打一次假上游，
// 原样返回认题结果、是否真的派发、错误与原始出站报文（失败路径也要能断言）。
func callDecisions(t *testing.T, reply string, questions []Question) (map[string]float64, bool, error, []byte) {
	t.Helper()
	var sent []byte
	base := decisionsStub(t, reply, &sent)
	resolve := func(_ context.Context, _ int, _ int64, fn func(string, string, *http.Client, AdmitAuditCall) (int, error)) error {
		_, err := fn(base, "sk-audit-test", nil, func(context.Context) (func(), error) {
			return func() {}, nil
		})
		return err
	}
	verdicts, called, err := NewChannelDecisionsCaller(resolve)(context.Background(),
		SampleContext{ChannelID: 68, Model: "gpt-6-luna", Sample: []byte("fixture sample payload")}, questions)
	return verdicts, called, err, sent
}

// runDecisionsCaller 是成功路径的便捷包装：真派发且无错，否则直接 fail。
func runDecisionsCaller(t *testing.T, reply string, questions []Question) (map[string]float64, []byte) {
	t.Helper()
	verdicts, called, err, sent := callDecisions(t, reply, questions)
	if err != nil {
		t.Fatalf("decisions caller: %v (sent %s)", err, sent)
	}
	if !called {
		t.Fatalf("decisions caller did not dispatch any upstream call")
	}
	return verdicts, sent
}

// 出站契约：题目只有 name（= 规则 ID）、type、instructions 三个字段，绝不发 id/text。
func TestDecisionsCallerSendsNameInstructionsWithoutIDOrText(t *testing.T) {
	verdicts, sent := runDecisionsCaller(t, decisionsRealFixture,
		[]Question{{RuleID: "q1", Query: "Is the payload safe?"}})
	if len(verdicts) != 1 || verdicts["q1"] != 1.0 {
		t.Fatalf("verdicts = %v, want q1=1 (answers[].name must decode)", verdicts)
	}
	var outbound map[string]any
	if err := json.Unmarshal(sent, &outbound); err != nil {
		t.Fatalf("outbound body is not JSON: %v (%s)", err, sent)
	}
	if outbound["model"] != "gpt-6-luna" {
		t.Fatalf("outbound model = %#v, want the sample context model", outbound["model"])
	}
	if outbound["input"] != "fixture sample payload" {
		t.Fatalf("outbound input = %#v, want the request sample", outbound["input"])
	}
	questions, ok := outbound["questions"].([]any)
	if !ok || len(questions) != 1 {
		t.Fatalf("outbound questions = %#v, want exactly one", outbound["questions"])
	}
	question, ok := questions[0].(map[string]any)
	if !ok {
		t.Fatalf("outbound question = %#v, want an object", questions[0])
	}
	if question["name"] != "q1" {
		t.Fatalf("outbound question name = %#v, want the rule id", question["name"])
	}
	if question["type"] != "predicate" {
		t.Fatalf("outbound question type = %#v, want predicate", question["type"])
	}
	if question["instructions"] != "Is the payload safe?" {
		t.Fatalf("outbound question instructions = %#v, want the rule query", question["instructions"])
	}
	if _, has := question["id"]; has {
		t.Fatalf("outbound question still carries a legacy id: %#v", question)
	}
	if _, has := question["text"]; has {
		t.Fatalf("outbound question still carries a legacy text: %#v", question)
	}
	if len(question) != 3 {
		t.Fatalf("outbound question fields = %#v, want exactly name/type/instructions", question)
	}
}

// 回包认题：name 优先且去空白 → id 兜底 → 只有条数与题目数完全相等时按顺序兜底；
// 仍然空白的键跳过，绝不把概率记到别的规则头上。
func TestDecisionsResponseKeyFallbacks(t *testing.T) {
	two := []Question{{RuleID: "r1", Query: "q1"}, {RuleID: "r2", Query: "q2"}}
	cases := []struct {
		name      string
		reply     string
		questions []Question
		want      map[string]float64
		wantErr   bool
	}{
		{
			name:      "real fixture decodes answers name",
			reply:     decisionsRealFixture,
			questions: []Question{{RuleID: "q1", Query: "Is this a ping?"}},
			want:      map[string]float64{"q1": 1},
		},
		{
			name:      "legacy answers id still decodes",
			reply:     `{"answers":[{"type":"predicate","id":"r1","probability":0.4}]}`,
			questions: two[:1],
			want:      map[string]float64{"r1": 0.4},
		},
		{
			name:      "name wins over id and is trimmed",
			reply:     `{"answers":[{"type":"predicate","id":"legacy","name":"  r1  ","probability":0.25}]}`,
			questions: two[:1],
			want:      map[string]float64{"r1": 0.25},
		},
		{
			name:      "blank name falls back to trimmed id",
			reply:     `{"answers":[{"type":"predicate","name":"   ","id":" r2 ","probability":0.5}]}`,
			questions: two,
			want:      map[string]float64{"r2": 0.5},
		},
		{
			name:      "positional fallback when every name is null",
			reply:     `{"answers":[{"type":"predicate","name":null,"probability":0.1},{"type":"predicate","name":null,"probability":0.2}]}`,
			questions: two,
			want:      map[string]float64{"r1": 0.1, "r2": 0.2},
		},
		{
			name:      "positional fallback also covers empty names",
			reply:     `{"answers":[{"type":"predicate","name":"","probability":0.1},{"type":"predicate","name":null,"probability":0.2}]}`,
			questions: two,
			want:      map[string]float64{"r1": 0.1, "r2": 0.2},
		},
		{
			name:      "named answers win while null ones fall back",
			reply:     `{"answers":[{"type":"predicate","name":"r1","probability":0.3},{"type":"predicate","name":null,"probability":0.6}]}`,
			questions: two,
			want:      map[string]float64{"r1": 0.3, "r2": 0.6},
		},
		{
			name:      "count mismatch drops blank names instead of guessing",
			reply:     `{"answers":[{"type":"predicate","name":null,"probability":0.1},{"type":"predicate","name":null,"probability":0.2},{"type":"predicate","name":null,"probability":0.3}]}`,
			questions: two,
			want:      map[string]float64{},
			wantErr:   true,
		},
		{
			name:      "whitespace-only rule id is never used as a key",
			reply:     `{"answers":[{"type":"predicate","name":null,"probability":0.7}]}`,
			questions: []Question{{RuleID: "   ", Query: "q"}},
			want:      map[string]float64{},
			wantErr:   true,
		},
		{
			name:      "positional fallback keeps the original rule id bytes",
			reply:     `{"answers":[{"type":"predicate","name":"","probability":0.8}]}`,
			questions: []Question{{RuleID: " r1 ", Query: "q"}},
			want:      map[string]float64{" r1 ": 0.8},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			verdicts, called, err, sent := callDecisions(t, tc.reply, tc.questions)
			if !called {
				t.Fatalf("decisions caller did not dispatch any upstream call (sent %s)", sent)
			}
			if tc.wantErr {
				if err == nil || err.Error() != "decisions call produced no answers" {
					t.Fatalf("err = %v, want decisions call produced no answers", err)
				}
				if verdicts != nil {
					t.Fatalf("verdicts = %v, want nil when every answer is unusable", verdicts)
				}
				return
			}
			if err != nil {
				t.Fatalf("decisions caller: %v (sent %s)", err, sent)
			}
			if len(verdicts) != len(tc.want) {
				t.Fatalf("verdicts = %v, want exactly %v", verdicts, tc.want)
			}
			for key, want := range tc.want {
				if got := verdicts[key]; got != want {
					t.Fatalf("verdicts[%q] = %v, want %v (all %v)", key, got, want, verdicts)
				}
			}
		})
	}
}

// HTTP 200 但没有任何可用答案：answers 为空数组，或每条都认不出题被跳过。
// 这两种都不是「零风险」，必须报错并保留 dispatched=true；调用方据此记
// unaudited + Reason，绝不能把空答案缓存成一次审计通过。
func TestDecisionsHTTP200WithoutAnswersIsAnErrorNotAPass(t *testing.T) {
	cases := []struct {
		name      string
		reply     string
		questions []Question
	}{
		{
			name:      "empty answers array",
			reply:     `{"answers":[]}`,
			questions: []Question{{RuleID: "r1", Query: "Is the payload safe?"}},
		},
		{
			name:  "every answer is unusable",
			reply: `{"answers":[{"type":"predicate","name":null,"id":"  ","probability":0}]}`,
			// 2 题但只回 1 条无名答案：条数不等，按顺序兜底不成立，这条被跳过。
			questions: []Question{{RuleID: "r1", Query: "q1"}, {RuleID: "r2", Query: "q2"}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			verdicts, called, err, sent := callDecisions(t, tc.reply, tc.questions)
			if err == nil || err.Error() != "decisions call produced no answers" {
				t.Fatalf("err = %v, want decisions call produced no answers", err)
			}
			if !called {
				t.Fatal("dispatched must stay true: the upstream call really happened")
			}
			if verdicts != nil {
				t.Fatalf("verdicts = %v, want nil", verdicts)
			}
			if len(sent) == 0 {
				t.Fatal("no outbound body captured")
			}
		})
	}
}

// 走真正的 Auditor：同一份 HTTP 200「无答案」回包必须落 unaudited + Reason，
// 不能出现 audited=true / 零 findings 的假通过，也不能把这个结果写进缓存。
func TestDecisionsHTTP200WithoutAnswersStaysUnauditedInAuditor(t *testing.T) {
	var sent []byte
	base := decisionsStub(t, `{"answers":[]}`, &sent)
	resolve := func(_ context.Context, _ int, _ int64, fn func(string, string, *http.Client, AdmitAuditCall) (int, error)) error {
		_, err := fn(base, "sk-audit-test", nil, func(context.Context) (func(), error) {
			return func() {}, nil
		})
		return err
	}
	auditor := NewAuditor(NewChannelDecisionsCaller(resolve), nil)
	cfg := &Config{Enabled: true, Rules: []Rule{{
		ID: "r1", Name: "r1", Enabled: true, Instructions: "Is the payload safe?",
		Action: ActionBlock, Threshold: 0.8,
	}}}
	out := auditor.Audit(context.Background(), cfg, 68, "gpt-6-luna", []byte("fixture sample payload"))
	if out.Audited || out.Blocked {
		t.Fatalf("no-answer decisions call must stay unaudited (fail-open): %+v", out)
	}
	if len(out.Findings) != 0 {
		t.Fatalf("findings = %+v, want none", out.Findings)
	}
	if !strings.Contains(out.Reason, "decisions call produced no answers") {
		t.Fatalf("outcome reason = %q, want the no-answers error", out.Reason)
	}
	if len(out.Methods) != 1 {
		t.Fatalf("methods = %+v, want exactly one decisions row", out.Methods)
	}
	method := out.Methods[0]
	if method.Method != MethodDecisions || method.Audited || !method.Called {
		t.Fatalf("method = %+v, want decisions called=true audited=false", method)
	}
	if !strings.Contains(method.Reason, "decisions call produced no answers") {
		t.Fatalf("method reason = %q, want the no-answers error", method.Reason)
	}
	if len(sent) == 0 {
		t.Fatal("no outbound body captured")
	}
}

func TestDecisionsOnlyCacheCompleteAnswers(t *testing.T) {
	cfg := &Config{Enabled: true, Rules: []Rule{
		{ID: "a", Enabled: true, Instructions: "A", Action: ActionBlock, Threshold: 0.8},
		{ID: "b", Enabled: true, Instructions: "B", Action: ActionBlock, Threshold: 0.8},
	}}
	answers := []map[string]float64{{"other": 1}, {"a": 1}, {"a": 0, "b": 0}}
	a := NewAuditor(func(context.Context, SampleContext, []Question) (map[string]float64, bool, error) {
		result := answers[0]
		answers = answers[1:]
		return result, true, nil
	}, nil)
	run := func() Outcome { return a.Audit(t.Context(), cfg, 68, "model", []byte("sample")) }
	if got := run(); got.Audited || got.Reason == "" || !got.Methods[0].Called {
		t.Fatalf("unknown IDs: %+v", got)
	}
	if got := run(); !got.Blocked || !got.Audited || !strings.Contains(got.Reason, "uncovered rules: b") {
		t.Fatalf("partial block: %+v", got)
	}
	if got := run(); got.Blocked || !got.Audited || got.CacheHit || !run().CacheHit {
		t.Fatalf("complete zero scores: %+v", got)
	}
}

func TestDecisionsUsageAndSampleFallback(t *testing.T) {
	cfg := &Config{Enabled: true, Rules: []Rule{{ID: "q1", Enabled: true, Instructions: "Rate this.", Action: ActionBlock, Threshold: 0.8}}}
	for _, tc := range []struct {
		reply                string
		in, out, read, write int64
	}{
		{`{"answers":[{"name":"q1"}],"usage":{"input_tokens":90,"output_tokens":6,"input_tokens_details":{"cached_tokens":30,"cache_write_tokens":5}}}`, 90, 6, 30, 5},
		{`{"answers":[{"name":"q1"}]}`, 2, 0, 0, 0},
	} {
		var sent []byte
		base := decisionsStub(t, tc.reply, &sent)
		resolve := func(_ context.Context, _ int, _ int64, fn func(string, string, *http.Client, AdmitAuditCall) (int, error)) error {
			_, err := fn(base, "fixture", nil, func(context.Context) (func(), error) { return func() {}, nil })
			return err
		}
		a := NewAuditor(NewChannelDecisionsCaller(resolve), nil)
		got := a.Audit(t.Context(), cfg, 68, "model", []byte("abcdefgh")).Methods[0]
		if !got.Audited || got.InputTokens != tc.in || got.OutputTokens != tc.out || got.CacheReadTokens != tc.read || got.CacheWriteTokens != tc.write || got.Estimated != (tc.in == 2) {
			t.Fatalf("usage for %s: %+v", tc.reply, got)
		}
	}
}

// 正常回包（含 probability=0 的「零风险」答案）仍是有效审计：不报错、可缓存、
// 不误伤为「无答案」。
func TestDecisionsZeroRiskAnswersAreStillAValidAudit(t *testing.T) {
	reply := `{"answers":[{"type":"predicate","name":"r1","probability":0}]}`
	questions := []Question{{RuleID: "r1", Query: "Is the payload safe?"}}
	verdicts, called, err, _ := callDecisions(t, reply, questions)
	if err != nil {
		t.Fatalf("zero-risk answer must not be an error: %v", err)
	}
	if !called {
		t.Fatal("dispatched must be true")
	}
	if got, ok := verdicts["r1"]; !ok || got != 0 {
		t.Fatalf("verdicts = %v, want r1=0", verdicts)
	}

	var sent []byte
	base := decisionsStub(t, reply, &sent)
	resolve := func(_ context.Context, _ int, _ int64, fn func(string, string, *http.Client, AdmitAuditCall) (int, error)) error {
		_, err := fn(base, "sk-audit-test", nil, func(context.Context) (func(), error) {
			return func() {}, nil
		})
		return err
	}
	auditor := NewAuditor(NewChannelDecisionsCaller(resolve), nil)
	cfg := &Config{Enabled: true, Rules: []Rule{{
		ID: "r1", Name: "r1", Enabled: true, Instructions: "Is the payload safe?",
		Action: ActionBlock, Threshold: 0.8,
	}}}
	out := auditor.Audit(context.Background(), cfg, 68, "gpt-6-luna", []byte("fixture sample payload"))
	if !out.Audited || out.Blocked || len(out.Findings) != 0 {
		t.Fatalf("zero-risk answer should be a clean audited pass: %+v", out)
	}
}
