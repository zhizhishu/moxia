package requestaudit

import (
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"
)

// Frozen baseline oracle: repeat ToLower on the whole sample per rule, visit
// every literal and collect every matching literal, just as the old stage did.
func referenceLocal(rules []Rule, sample string) (findings []Finding, blocked bool) {
	for _, r := range rules {
		if !r.Enabled || len(r.Literals) == 0 {
			continue
		}
		lower := strings.ToLower(sample)
		hits := make([]string, 0, 1)
		for _, word := range r.Literals {
			if word != "" && strings.Contains(lower, strings.ToLower(word)) {
				hits = append(hits, word)
			}
		}
		if len(hits) != 0 {
			findings = append(findings, Finding{Method: MethodLocal, RuleID: r.ID, Name: r.Name, Action: r.Action, Probability: 1})
			blocked = blocked || r.Action == ActionBlock
		}
	}
	return findings, blocked
}

func TestLocalMatcherDifferential(t *testing.T) {
	// Includes overlapping dictionary suffixes, prefix terminals, shared and
	// repeated words, non-ASCII folds of different byte lengths and invalid UTF-8.
	words := []string{"", "a", "AA", "aaa", "he", "sHe", "hers", "s", "İ", "i", "K", "K", "猫", "Ω", "ß", "SS", "\xff", "�", "a b"}
	rng := rand.New(rand.NewSource(144))
	for round := 0; round < 100; round++ {
		var rules []Rule
		for i := 0; i < 1+round%23; i++ {
			r := Rule{ID: fmt.Sprint(i), Name: fmt.Sprintf("n-%d", i), Enabled: i%5 != 2, Action: ActionWarn}
			if i%3 == 0 {
				r.Action = ActionBlock
			}
			for j := 0; j < i%7+1; j++ {
				r.Literals = append(r.Literals, words[rng.Intn(len(words))])
			}
			rules = append(rules, r)
		}
		m := compileLocalRules(rules)
		for trial := 0; trial < 24; trial++ {
			var s strings.Builder
			s.WriteString([]string{"", "xxxx", "uSHers", "aaaaa", " Kİ猫Ω\xff "}[trial%5])
			for j := 0; j < trial%11; j++ {
				s.WriteString(words[rng.Intn(len(words))])
			}
			got, block := m.find(s.String())
			want, wantBlock := referenceLocal(rules, s.String())
			if !reflect.DeepEqual(got, want) || block != wantBlock {
				t.Fatalf("round %d trial %d: got %v/%t; want %v/%t", round, trial, got, block, want, wantBlock)
			}
		}
	}
}

func TestCompiledLocalModesAndMethodOrder(t *testing.T) {
	raw := `{"enabled":true,"openai":{"channel_id":7,"model":"fixture"},"rules":[
		{"id":"suffix","name":"one","action":"warn","literals":["he"]},
		{"id":"disabled","enabled":false,"literals":["sHe"]},
		{"id":"full","name":"two","action":"block","literals":[" she ","sHE","HE"]},
		{"id":"later","name":"three","action":"warn","literals":["S","synthetic1","synthetic2","synthetic3","synthetic4","synthetic5"]},
		{"id":"nl","instructions":"Synthetic review"}]}`
	for _, mode := range []string{ModeBlock, ModeObserve, ModeOff} {
		cfg, err := ParseRuntimeConfig(raw)
		if err != nil {
			t.Fatal(err)
		}
		cfg.Local.Mode = mode
		cfg.PrepareLocalRules()
		if mode != ModeOff && (cfg.localRules() != cfg.localMatcher || cfg.localMatcher.machine == nil) {
			t.Fatal("expected snapshot-owned multi-pattern plan")
		}
		f := &orderFixture{openaiResult: &ModerationResult{}, decisionsOut: map[string]float64{"nl": 0}}
		out := f.auditor().Audit(t.Context(), cfg, 5, "fixture", []byte(`{"input":"uSHers SHESHE"}`))
		want, _ := referenceLocal(cfg.Rules, "uSHers SHESHE")
		if mode == ModeOff {
			want = nil
		}
		if out.Blocked != (mode == ModeBlock) || !out.Audited || !reflect.DeepEqual(out.Findings, want) {
			t.Fatalf("%s: unexpected outcome %+v, want findings %+v", mode, out, want)
		}
		if mode != ModeOff {
			if len(out.Methods) == 0 {
				t.Fatal("missing local stage")
			}
			m := out.Methods[0]
			if m.Method != MethodLocal || !m.Audited || m.Called || m.Blocked != (mode == ModeBlock) || m.Observed != (mode == ModeObserve) {
				t.Fatalf("%s: %+v", mode, m)
			}
		}
		if mode == ModeBlock {
			if len(out.Methods) != 1 || f.openaiCalls != 0 || f.decisionsCalls != 0 {
				t.Fatalf("expected local short circuit: %+v, %+v", out, f)
			}
		} else {
			n := len(out.Methods)
			if n != map[string]int{ModeOff: 2, ModeObserve: 3}[mode] || out.Methods[n-2].Method != MethodOpenAI || out.Methods[n-1].Method != MethodDecisions || f.openaiCalls != 1 || f.decisionsCalls != 1 {
				t.Fatalf("expected later calls in order: %+v, %+v", out, f)
			}
		}
	}
}

func TestCompiledLocalSampleBoundary(t *testing.T) {
	cfg := &Config{Enabled: true, Rules: []Rule{
		{ID: "cross", Enabled: true, Action: ActionBlock, Literals: []string{"猫", "after"}},
		{ID: "replacement", Enabled: true, Action: ActionWarn, Literals: []string{"�", "ZZ0", "ZZ1", "ZZ2", "ZZ3", "ZZ4", "ZZ5"}},
	}}
	cfg.PrepareLocalRules()
	a := NewAuditor(nil, nil)
	for _, tc := range []struct {
		body []byte
		want string
	}{
		{[]byte(strings.Repeat(".", MaxSampleBytes-1) + "猫after"), "replacement"},
		{[]byte(strings.Repeat(".", MaxSampleBytes-3) + "猫after"), "cross"},
		{[]byte(strings.Repeat(".", MaxSampleBytes) + "猫after"), ""},
	} {
		out := a.Audit(t.Context(), cfg, 0, "", tc.body)
		if tc.want == "" {
			if len(out.Findings) != 0 || out.Blocked {
				t.Fatalf("matched outside sample: %+v", out)
			}
		} else if len(out.Findings) != 1 || out.Findings[0].RuleID != tc.want || out.Blocked != (tc.want == "cross") {
			t.Fatalf("sample boundary: want %s, got %+v", tc.want, out)
		}
	}
}

func TestLocalStateBudgetNeverDropsRules(t *testing.T) {
	rules := []Rule{{ID: "last", Enabled: true, Action: ActionBlock, Literals: []string{
		"a0", "a1", "a2", "a3", "a4", "a5", "a6", strings.Repeat("q", maxLiteralNodes), "LaSt",
	}}}
	m := compileLocalRules(rules)
	got, block := m.find("contains LAST")
	if m.machine != nil || !block || len(got) != 1 || got[0].RuleID != "last" {
		t.Fatalf("budget fallback lost late term: %+v / %t", got, block)
	}
}
