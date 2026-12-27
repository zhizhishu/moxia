package requestaudit

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestToolIntentOptInAndCacheBoundary(t *testing.T) {
	cfg := selectedReviewFixture()
	cfg.OpenAI = nil
	var captured []string
	a := NewAuditor(func(_ context.Context, sc SampleContext, q []Question) (map[string]float64, bool, error) {
		s := string(sc.Sample)
		captured = append(captured, s)
		if strings.Contains(s, "private-") || len(q) != 1 {
			t.Fatalf("unexpected audit context or question count: %q, %d", s, len(q))
		}
		score := .01
		if strings.Contains(s, "command requested") && strings.HasSuffix(s, "execute now") {
			score = .95
		}
		return map[string]float64{q[0].RuleID: score}, true, nil
	}, nil)
	const body = `{"messages":[{"role":"system","content":"private-system"},{"role":"user","content":"previous task"},{"role":"assistant","content":"private-answer","tool_calls":[{"function":{"name":"bash","arguments":"private-args"}}]},{"role":"tool","content":"private-output"},{"role":"user","content":"only summarize"}]}`
	check := func(scope, raw string, hit, blocked bool) {
		t.Helper()
		before := len(captured)
		out := a.AuditRequest(t.Context(), cfg, 68, cfg.Model, RequestInput{Body: []byte(raw), PolicyScope: scope})
		wantCalls := 1
		if hit {
			wantCalls = 0
		}
		if !out.Audited || out.CacheHit != hit || out.Blocked != blocked || len(captured)-before != wantCalls {
			t.Fatalf("scope=%s calls=%d outcome=%+v", scope, len(captured)-before, out)
		}
	}
	check("A", body, false, false)
	if strings.Contains(captured[0], "command requested") {
		t.Fatal("legacy rule changed")
	}
	cfg.Rules[0].ReviewToolIntent = true
	check("A", body, false, false)
	if !strings.Contains(captured[1], "result returned; command requested") || !strings.HasSuffix(captured[1], "previous task\n\nonly summarize") {
		t.Fatalf("missing context: %q", captured[1])
	}
	check("A", body, true, false)
	check("A", strings.Replace(body, "private-args", "private-changed", 1), false, false)
	check("A", strings.Replace(body, "private-output", "private-result", 1), false, false)
	check("B", body, false, false)
	act := strings.Replace(body, "only summarize", "execute now", 1)
	check("A", act, false, true)
	check("A", act, true, true)
	check("A", `{"messages":[{"role":"user","content":"Explain tool_calls and bash"}],"tools":[{"name":"bash"}]}`, false, false)
	if got := captured[len(captured)-1]; got != "Explain tool_calls and bash" {
		t.Fatalf("mere mention or declaration treated as an event: %q", got)
	}
}

func TestToolIntentProtocolShapes(t *testing.T) {
	cfg := selectedReviewFixture()
	cfg.Rules[0].ReviewToolIntent = true
	a := NewAuditor(nil, nil)
	for _, tc := range []struct{ name, body, want string }{
		{"messages", `{"messages":[{"role":"assistant","content":[{"type":"tool_use","name":"write","input":{"path":"private-arg"}}]},{"role":"user","content":[{"type":"tool_result","content":"private-output"},{"type":"text","text":"continue"}]}]}`, "file change requested"},
		{"responses", `{"input":[{"type":"function_call","name":"private-name","arguments":"{\"command\":\"private-arg\"}"},{"type":"function_call_output","output":"private-output"},{"role":"user","content":"continue"}]}`, "command argument"},
		{"gemini", `{"contents":[{"role":"model","parts":[{"functionCall":{"name":"browser","args":{"url":"private-arg"}}}]},{"role":"user","parts":[{"functionResponse":{"response":"private-output"}},{"text":"continue"}]}]}`, "browser action requested"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := a.prepareDecision(RequestInput{Body: []byte(tc.body)}, cfg.Rules, cfg.Model, 68)
			s := string(got.sample)
			if !got.withTools || !strings.Contains(s, tc.want) || !strings.Contains(s, "result returned") || !strings.HasSuffix(s, "continue") || strings.Contains(s, "private-") || len(got.keys) != 0 {
				t.Fatalf("bad context: %q", s)
			}
			long := strings.Replace(tc.body, "continue", strings.Repeat("例", MaxSampleBytes)+"continue", 1)
			cut := a.prepareDecision(RequestInput{Body: []byte(long)}, cfg.Rules, cfg.Model, 68)
			if !cut.incomplete || len(cut.sample) > MaxSampleBytes || !utf8.Valid(cut.sample) || !strings.HasSuffix(string(cut.sample), "continue") {
				t.Fatalf("bad sample budget: len=%d incomplete=%v", len(cut.sample), cut.incomplete)
			}
		})
	}
}
