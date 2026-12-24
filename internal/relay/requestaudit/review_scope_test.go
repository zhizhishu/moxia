package requestaudit

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// Post-ForTarget fixture: only the candidate's enabled rules reach the Auditor.
// The relay owns selector matching, not these lower-level cache tests.
func selectedReviewFixture() *Config {
	cfg := userTurnConfig()
	cfg.Decision = DecisionConfig{Mode: ModeBlock, Trigger: TriggerEscalate}
	r := &cfg.Rules[0]
	r.Targets = &RuleTargets{ChannelIDs: []int{7}}
	r.AlwaysReview = true
	r.OnError = ActionBlock
	return cfg
}

func TestSelectedPolicySeparatesBothVerdictCaches(t *testing.T) {
	cfg := selectedReviewFixture()
	var calls []string
	a := NewAuditor(func(_ context.Context, _ SampleContext, q []Question) (map[string]float64, bool, error) {
		calls = append(calls, MethodDecisions)
		if len(q) != 1 || q[0].RuleID != cfg.Rules[0].ID {
			t.Fatalf("wrong selected questions: %v", q)
		}
		return map[string]float64{q[0].RuleID: .1}, true, nil
	}, func(ctx context.Context, id int, model string, in ModerationInput) (*ModerationResult, bool, error) {
		calls = append(calls, MethodOpenAI)
		return fixtureRating(.01)(ctx, id, model, in)
	})
	check := func(scope string, hit bool) {
		t.Helper()
		calls = nil
		out := a.AuditRequest(t.Context(), cfg, 68, cfg.Model, RequestInput{PolicyScope: scope, Body: []byte(`{"input":"fixture"}`)})
		if out.Blocked || !out.Audited || out.CacheHit != hit || len(out.Methods) != 2 ||
			out.Methods[0].Method != MethodOpenAI || out.Methods[1].Method != MethodDecisions ||
			out.Methods[0].Called == hit || out.Methods[1].Called == hit {
			t.Fatalf("scope=%q hit=%v: %+v", scope, hit, out)
		}
		if hit && len(calls) != 0 || !hit && !slices.Equal(calls, []string{MethodOpenAI, MethodDecisions}) {
			t.Fatalf("scope=%q hit=%v calls=%v", scope, hit, calls)
		}
	}
	check("", false)
	check("candidate/A", false)
	check("candidate/A", true)
	check("candidate/B", false)
	check("\xff", false)
	check("\xfe", false)
	check("", true)
	// Even if the opaque target identity stays stable, the review's revision
	// changes both pass domains. A global legacy pass isn't an alternative.
	cfg.Rules[0].Instructions = "Rate the revised synthetic question."
	check("candidate/A", false)
	check("candidate/A", true)
	cfg.Rules[0].OnError = "allow"
	check("candidate/A", false)
	cfg.Rules[0].Targets = &RuleTargets{ChannelIDs: []int{7, 8}}
	check("candidate/A", false)
}

func TestSelectedPolicyStillShortCircuitsEarlierConfirmedBlocks(t *testing.T) {
	cfg := selectedReviewFixture()
	cfg.Rules[0].Literals = []string{"fixture-local"}
	for _, tc := range []struct {
		text, wantLast string
		wantStages     int
	}{
		{"fixture-local", MethodLocal, 1},
		{"fixture-remote", MethodOpenAI, 2},
	} {
		calls := 0
		a := NewAuditor(func(context.Context, SampleContext, []Question) (map[string]float64, bool, error) {
			t.Fatal("confirmed block should not reach Luna")
			return nil, false, nil
		}, func(ctx context.Context, id int, model string, in ModerationInput) (*ModerationResult, bool, error) {
			calls++
			return fixtureRating(.95)(ctx, id, model, in)
		})
		in := RequestInput{PolicyScope: "A", Body: []byte(`{"input":"` + tc.text + `"}`)}
		out := a.AuditRequest(t.Context(), cfg, 68, cfg.Model, in)
		if !out.Blocked || !out.Audited || len(out.Methods) != tc.wantStages || out.Methods[tc.wantStages-1].Method != tc.wantLast ||
			len(out.Findings) != 1 || out.Findings[0].Method != tc.wantLast || calls != tc.wantStages-1 {
			t.Fatalf("stage ordering: %+v calls=%d", out, calls)
		}
	}
}

func TestSelectedPolicyProofDomainAndRecentContext(t *testing.T) {
	cfg := selectedReviewFixture()
	cfg.OpenAI = nil
	var captured string
	a := NewAuditor(func(_ context.Context, sc SampleContext, q []Question) (map[string]float64, bool, error) {
		captured = string(sc.Sample)
		return map[string]float64{q[0].RuleID: .1}, true, nil
	}, nil)
	check := func(scope, body, want string) {
		t.Helper()
		captured = ""
		out := a.AuditRequest(t.Context(), cfg, 68, cfg.Model, RequestInput{PolicyScope: scope, Body: []byte(body)})
		if out.Blocked || out.CacheHit || !out.Audited || captured != want {
			t.Fatalf("scope=%q sample=%q want=%q outcome=%+v", scope, captured, want, out)
		}
	}
	const first = `{"messages":[{"role":"user","content":"oldest"}]}`
	const second = `{"messages":[{"role":"user","content":"oldest"},{"role":"user","content":"topic"},{"role":"user","content":"proposal"}]}`
	const follow = `{"messages":[{"role":"system","content":"exclude-system"},{"role":"user","content":"oldest"},{"role":"user","content":"topic"},{"role":"tool","content":"exclude-tool"},{"role":"assistant","content":"exclude-assistant"},{"role":"user","content":"proposal"},{"role":"user","content":[{"type":"thinking","thinking":"exclude-thinking"},{"type":"tool_result","content":"exclude-result"},{"type":"text","text":"那帮我做吧"}]}]}`
	check("A", first, "oldest")
	check("A", second, "oldest\n\ntopic\n\nproposal")
	check("A", follow, "topic\n\nproposal\n\n那帮我做吧")
	check("B", follow, "oldest\n\ntopic\n\nproposal\n\n那帮我做吧")
	// A revision cannot reuse A's proof for the oldest independent turn.
	cfg.Rules[0].Instructions += " Updated rule."
	check("A", follow, "oldest\n\ntopic\n\nproposal\n\n那帮我做吧")
}

func TestTargetedFollowupDoesNotReuseStandaloneBenignVerdict(t *testing.T) {
	cfg := selectedReviewFixture()
	calls := 0
	a := NewAuditor(func(_ context.Context, sc SampleContext, q []Question) (map[string]float64, bool, error) {
		calls++
		s := string(sc.Sample)
		p := .01
		if strings.Contains(s, "fixture operation") && strings.Contains(s, "那帮我做吧") {
			p = .95
		}
		return map[string]float64{q[0].RuleID: p}, true, nil
	}, fixtureRating(.01))
	run := func(body string) Outcome {
		return a.AuditRequest(t.Context(), cfg, 68, cfg.Model, RequestInput{PolicyScope: "A", Body: []byte(body)})
	}
	if run(`{"input":"那帮我做吧"}`).Blocked || run(`{"input":"Explain fixture operation."}`).Blocked {
		t.Fatal("the individual synthetic turns should pass")
	}
	out := run(`{"messages":[{"role":"user","content":"Explain fixture operation."},{"role":"assistant","content":"not review input"},{"role":"user","content":"那帮我做吧"}]}`)
	if !out.Blocked || out.CacheHit || calls != 3 || len(out.Findings) != 1 || out.Findings[0].Method != MethodDecisions ||
		out.Methods[0].Called || !out.Methods[1].Called || !out.Methods[1].Blocked {
		t.Fatalf("OpenAI cached clean current turn must continue to context-sensitive Luna: %+v calls=%d", out, calls)
	}
}
