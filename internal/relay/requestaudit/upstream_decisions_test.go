package requestaudit

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// upstream_decisions_test.go — /v1/decisions 的线上报文契约回归。
//
// 官方题目形状是「{name,type,instructions} → 答案 {name,probability}」：发 id/text
// 且缺 instructions 的题会被上游拒（HTTP 400 unknown questions[].id）。这里钉住：
// 出站题目只有 name/type/instructions；回包认题优先 name、退到 legacy id、最后才按
// 题目顺序兜底（仅条数相等时）。全部 httptest 假上游，不打真上游。

// decisionsRealFixture 是真实上游回包原文：答案只有 name（允许 null），没有 id；
// usage 及其嵌套明细一律忽略。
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

// runDecisionsCaller 走生产 caller（NewChannelDecisionsCaller + 渠道准入回调）打一次
// 假上游，返回认题结果和原始出站报文。
func runDecisionsCaller(t *testing.T, reply string, questions []Question) (map[string]float64, []byte) {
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
		},
		{
			name:      "whitespace-only rule id is never used as a key",
			reply:     `{"answers":[{"type":"predicate","name":null,"probability":0.7}]}`,
			questions: []Question{{RuleID: "   ", Query: "q"}},
			want:      map[string]float64{},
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
			verdicts, _ := runDecisionsCaller(t, tc.reply, tc.questions)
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
