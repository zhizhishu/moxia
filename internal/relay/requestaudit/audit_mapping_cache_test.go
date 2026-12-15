package requestaudit

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
)

func TestDecisionWireDomain(t *testing.T) {
	cfg := &Config{Enabled: true, Rules: []Rule{nlBlockRule()}}
	var calls, resolved int
	var last SampleContext
	a := NewAuditor(func(_ context.Context, sc SampleContext, _ []Question) (map[string]float64, bool, error) {
		calls++
		last = sc
		return map[string]float64{"nl": .1}, true, nil
	}, nil)
	targets := map[string]string{"A": "B", "D": "B"}
	a.ResolveModel = func(_ int, name string) (string, error) {
		resolved++
		return targets[name], nil
	}
	current := []byte(`{"messages":[{"role":"user","content":"history"}]}`)
	both := []byte(`{"messages":[{"role":"user","content":"history"},{"role":"user","content":"current"}]}`)
	first := a.Audit(t.Context(), cfg, 93, "A", current)
	same := a.Audit(t.Context(), cfg, 93, "D", current)
	if calls != 1 || !first.Audited || !same.CacheHit || same.Methods[0].Model != "D" ||
		same.Methods[0].UpstreamModel != "B" || same.Methods[0].Called || last.Model != "B" {
		t.Fatalf("same wire did not share verdict: %+v, %+v, calls=%d", first, same, calls)
	}
	a.Audit(t.Context(), cfg, 93, "D", both)
	if calls != 2 || string(last.Sample) != "current" {
		t.Fatalf("same wire did not share proof: %d %q", calls, last.Sample)
	}
	targets["A"] = ""
	bad := a.Audit(t.Context(), cfg, 93, "A", both)
	if bad.Audited || bad.CacheHit || calls != 2 || bad.Methods[0].Reason != ReasonConfigIncomplete {
		t.Fatalf("invalid mapping reused a pass: %+v", bad)
	}
	targets["A"] = "C"
	check := func(channel, want int) {
		t.Helper()
		out := a.Audit(t.Context(), cfg, channel, "A", both)
		if calls != want || out.CacheHit || !out.Audited || last.Model != "C" || last.ChannelID != channel ||
			string(last.Sample) != "history\n\ncurrent" {
			t.Fatalf("unexpected domain: calls %d; %q %q; %+v", calls, last.Model, last.Sample, out)
		}
	}
	check(93, 3)
	check(94, 4)
	cfg.Rules[0].Instructions = "second question"
	check(94, 5)
	cfg.Rules[0].Threshold = .7
	check(94, 6)
	cfg.Rules[0].Action = ActionWarn
	check(94, 7)
	before := resolved
	cfg.Rules = append(cfg.Rules, literalBlockRule())
	cfg.OpenAI = openAIBlock()
	out := a.Audit(t.Context(), cfg, 93, "A", []byte("危险词"))
	if !out.Blocked || resolved != before || calls != 7 {
		t.Fatalf("local block reached a remote method: %+v", out)
	}
}

func TestModerationWireDigest(t *testing.T) {
	cfg := multiImageConfig(map[string]float64{"violence": .7})
	oc := cfg.OpenAI
	wire := "B"
	score := .01
	var calls atomic.Int32
	var callErr error
	a := NewAuditor(nil, func(_ context.Context, id int, model string, _ ModerationInput) (*ModerationResult, bool, error) {
		calls.Add(1)
		if id != oc.ChannelID || model != wire {
			t.Errorf("wrong batch: %d/%q", id, model)
		}
		return &ModerationResult{CategoryScores: map[string]float64{"violence": score}}, true, callErr
	})
	resolves := 0
	a.ResolveModel = func(_ int, _ string) (string, error) {
		resolves++
		return wire, nil
	}
	check := func(alias string, want int32) MethodOutcome {
		t.Helper()
		oc.Model = alias
		out := a.Audit(t.Context(), cfg, 0, "", orderTextInput)
		method := multiImageOpenAIMethod(t, out)
		if calls.Load() != want || method.Model != alias || method.UpstreamModel != wire || oc.Model != alias {
			t.Fatalf("model/calls mismatch: %+v, calls=%d want=%d", method, calls.Load(), want)
		}
		return method
	}
	check("A", 1)
	if got := check("D", 1); !got.Audited || got.Called {
		t.Fatalf("same-wire alias missed cache: %+v", got)
	}
	wire = ""
	if got := check("D", 1); got.Audited || got.Called || got.Reason != ReasonConfigIncomplete {
		t.Fatalf("invalid mapping: %+v", got)
	}
	wire = "C"
	check("A", 2)
	oc.CategoryThresholds["violence"] = .65
	check("A", 3)
	cfg.Decision.Trigger = TriggerEscalate
	score = .4
	check("A", 4)
	check("A", 5) // gray must not be cached
	score = .01
	oc.CategoryThresholds["missing"] = .8
	for _, n := range []int32{6, 7} {
		if got := check("A", n); len(got.Uncovered) == 0 {
			t.Fatal("missing category was treated as covered")
		}
	}
	delete(oc.CategoryThresholds, "missing")
	before := resolves
	out := a.Audit(t.Context(), cfg, 0, "", multiImageBody(t, "sample", 2))
	if !out.Audited || calls.Load() != 9 || resolves != before+1 {
		t.Fatalf("batch resolution: %+v calls=%d resolves=%d", out, calls.Load(), resolves)
	}
	callErr = errors.New("429")
	check("A", 10)
	wire = "D"
	if got := check("A", 10); got.Audited || got.Called || got.Reason == "" {
		t.Fatalf("wire change bypassed channel cooldown: %+v", got)
	}
	callErr = nil
	oc.ChannelID++
	check("A", 11)
}
