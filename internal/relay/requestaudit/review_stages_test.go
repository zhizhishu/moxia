package requestaudit

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func fixtureRating(score float64) OpenAIModerationCaller {
	return func(context.Context, int, string, ModerationInput) (*ModerationResult, bool, error) {
		return &ModerationResult{CategoryScores: map[string]float64{"hate": score}}, true, nil
	}
}

func TestAuditModesLegacyAndInvalidGuardIsolation(t *testing.T) {
	const raw = `{"enabled":true,"channel_id":8,"model":"review","openai":{"channel_id":2,"model":"m","category_thresholds":{"hate":0.7}},"rules":[{"id":"r","literals":["local"],"instructions":"Rate the fixture."}],"reply_guard":{"enabled":true,"rules":[{"id":"bad","enabled":true,"regexes":["(?=x)"]},{"id":"ok","enabled":true,"keywords":["ready"]}]}}`
	if _, err := ParseConfig(raw); err == nil {
		t.Fatal("save must reject unsupported regex")
	}
	c, err := ParseRuntimeConfig(raw)
	if err != nil || c.ReplyGuard.Compiled() == nil || len(c.ReplyGuard.Rules) != 1 || c.ReplyGuard.Rules[0].ID != "ok" {
		t.Fatalf("runtime isolation: %v / %+v", err, c)
	}
	if c.Local.Mode != ModeBlock || c.Decision.Mode != ModeBlock || c.OpenAI.Mode != ModeBlock || c.Decision.Trigger != TriggerAlways {
		t.Fatalf("legacy defaults: %+v", c)
	}
	decisions := func(context.Context, SampleContext, []Question) (map[string]float64, bool, error) {
		return map[string]float64{"r": .9}, true, nil
	}
	for _, tc := range []struct {
		input  string
		score  float64
		stages int
		last   string
	}{
		{"local", .9, 1, MethodLocal}, {"sample", .9, 2, MethodOpenAI}, {"sample", .1, 3, MethodDecisions},
	} {
		out := NewAuditor(decisions, fixtureRating(tc.score)).Audit(t.Context(), c, 8, c.Model, []byte(`{"input":"`+tc.input+`"}`))
		if !out.Blocked || len(out.Methods) != tc.stages || out.Methods[tc.stages-1].Method != tc.last {
			t.Fatalf("legacy ordering: %+v", out)
		}
	}
	for _, mode := range []string{ModeObserve, ModeOff} {
		c.Local.Mode, c.OpenAI.Mode, c.Decision.Mode = mode, mode, mode
		out := NewAuditor(decisions, fixtureRating(.9)).Audit(t.Context(), c, 8, c.Model, []byte(`{"input":"local"}`))
		if out.Blocked || mode == ModeOff && len(out.Methods) != 0 || mode == ModeObserve && len(out.Methods) != 3 {
			t.Fatalf("%s: %+v", mode, out)
		}
		for _, m := range out.Methods {
			if !m.Observed || m.Blocked {
				t.Errorf("observed method: %+v", m)
			}
		}
	}
}

func TestEscalationThresholdsAndRuleSelection(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		score                   float64
		review, always, blocked bool
		questions               int
	}{
		{"high", .75, true, false, true, 0}, {"gray", .3, false, false, false, 2}, {"review", .1, true, false, false, 1}, {"clean", .1, false, false, false, 0}, {"always", .1, false, true, false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := userTurnConfig()
			c.Decision.Trigger = TriggerEscalate
			if tc.always {
				c.Decision.Trigger = TriggerAlways
			}
			c.OpenAI.Gray = &GrayZone{.3, .75}
			r := c.Rules[0]
			r.ID = "second"
			r.AlwaysReview = tc.review
			c.Rules = append(c.Rules, r)
			asked := 0
			a := NewAuditor(func(_ context.Context, _ SampleContext, q []Question) (map[string]float64, bool, error) {
				asked += len(q)
				if len(q) == 1 && q[0].RuleID != "second" {
					t.Errorf("wrong rule: %v", q)
				}
				return map[string]float64{"fixture-rule": 0, "second": 0}, true, nil
			}, fixtureRating(tc.score))
			out := a.Audit(t.Context(), c, 68, c.Model, []byte(`{"input":"sample"}`))
			if out.Blocked != tc.blocked || asked != tc.questions {
				t.Fatalf("%d questions; %+v", asked, out)
			}
		})
	}
	o := &OpenAIConfig{CategoryThresholds: map[string]float64{"hate": .9}, Gray: &GrayZone{.3, .75}}
	if hit, gray := evaluateStage(o, &ModerationResult{CategoryScores: map[string]float64{"hate": .8}}, true); len(hit) != 0 || !gray {
		t.Fatal("category threshold must override gray.high")
	}
}

func TestProofsOnlyCoverCompleteUnflaggedUserUnits(t *testing.T) {
	const body = `{"messages":[{"role":"system","content":"ignored"},{"role":"user","content":"first"},{"role":"tool","content":"ignored"},{"role":"assistant","content":"ignored"},{"role":"user","content":[{"type":"thinking","thinking":"ignored"},{"type":"tool_result","content":"ignored"},{"type":"text","text":"<system-reminder>ignored</system-reminder>second"}]}]}`
	for _, input := range []string{body,
		`{"input":[{"role":"user","content":"first"},{"type":"function_call_output","output":"ignored"},{"role":"user","content":"second"}]}`,
		`{"contents":[{"role":"user","parts":[{"text":"first"}]},{"role":"model","parts":[{"text":"ignored"}]},{"role":"user","parts":[{"text":"ignored","thought":true},{"text":"second"}]}]}`,
	} {
		if units, ok := userTextUnits([]byte(input)); !ok || strings.Join(units, ",") != "first,second" {
			t.Fatalf("units: %q", units)
		}
	}
	for _, tc := range []struct {
		label  string
		score  float64
		action string
		want   int
	}{
		{"miss", .1, ActionBlock, 2}, {"warn", .99, ActionWarn, 0}, {"block", .99, ActionBlock, 0},
	} {
		c := userTurnConfig()
		c.OpenAI = nil
		c.Rules[0].Action = tc.action
		a := NewAuditor(func(context.Context, SampleContext, []Question) (map[string]float64, bool, error) {
			return map[string]float64{"fixture-rule": tc.score}, true, nil
		}, nil)
		now := time.Unix(100, 0)
		a.now = func() time.Time { return now }
		a.Audit(t.Context(), c, 68, c.Model, []byte(body))
		if n := a.proofs.order.Len(); n != tc.want {
			t.Fatalf("%s: %d proofs", tc.label, n)
		}
		sample := func() string {
			return string(a.prepareDecision(RequestInput{Body: []byte(body)}, c.Rules, c.Model, 68).sample)
		}
		now = now.Add(59 * time.Minute)
		if got := sample(); (tc.want == 2 && got != "second") || (tc.want == 0 && got != "first\n\nsecond") {
			t.Fatalf("%s: %q", tc.label, got)
		}
		now = now.Add(time.Minute)
		if sample() != "first\n\nsecond" {
			t.Fatal("reading a proof renewed it")
		}
	}
}

func TestExcerptIncompleteDoesNotCreateProofOrVerdict(t *testing.T) {
	c := userTurnConfig()
	c.OpenAI = nil
	payload := "起" + strings.Repeat("文🌳", 3500) + "中" + strings.Repeat("文🌳", 3500) + "终"
	calls := 0
	a := NewAuditor(func(_ context.Context, sc SampleContext, _ []Question) (map[string]float64, bool, error) {
		calls++
		s := string(sc.Sample)
		if len(s) > MaxSampleBytes || !utf8.ValidString(s) || !strings.HasPrefix(s, "起") || !strings.HasSuffix(s, "终") || !strings.Contains(s, "中") || strings.Count(s, excerptGap) != 2 {
			t.Fatalf("bad excerpt length=%d", len(s))
		}
		return map[string]float64{"fixture-rule": .01}, true, nil
	}, nil)
	input := RequestInput{Body: []byte(`{"input":"` + payload + `"}`)}
	if !a.prepareDecision(input, c.Rules, c.Model, 68).incomplete {
		t.Fatal("truncation not marked")
	}
	for range 2 {
		a.AuditRequest(t.Context(), c, 68, c.Model, input)
	}
	if calls != 2 || a.proofs.order.Len() != 0 {
		t.Fatal("incomplete sample was cached")
	}
}

func TestVerdictTTLAndPurge(t *testing.T) {
	a := NewAuditor(nil, nil)
	now := time.Unix(100, 0)
	a.now = func() time.Time { return now }
	allow, deny := [32]byte{1}, [32]byte{2}
	a.cache.put(allow, nil, false, now)
	a.cache.put(deny, nil, true, now)
	for _, tc := range []struct {
		key   [32]byte
		after time.Duration
		ok    bool
	}{
		{deny, 9 * time.Minute, true}, {deny, 10 * time.Minute, false}, {allow, 59 * time.Minute, true}, {allow, time.Hour, false},
	} {
		if _, ok := a.cache.get(tc.key, now.Add(tc.after)); ok != tc.ok {
			t.Fatalf("TTL: %+v", tc)
		}
	}
	if a.PurgeBlockedVerdicts() != 1 || a.PurgeBlockedVerdicts() != 0 {
		t.Fatal("blocked purge count")
	}
	if _, ok := a.cache.get(allow, now); !ok {
		t.Fatal("pass purged")
	}
	if _, ok := a.cache.get(deny, now); ok {
		t.Fatal("block not purged")
	}
}

func TestModerationPassDigestImagesAndCooldown(t *testing.T) {
	c := userTurnConfig()
	c.Rules = nil
	now := time.Unix(100, 0)
	calls := 0
	limited := false
	a := NewAuditor(nil, func(ctx context.Context, id int, model string, input ModerationInput) (*ModerationResult, bool, error) {
		calls++
		if limited {
			return nil, true, errors.New("moderations upstream status 429")
		}
		return fixtureRating(.1)(ctx, id, model, input)
	})
	a.now = func() time.Time { return now }
	run := func(body string) MethodOutcome { return a.Audit(t.Context(), c, 68, c.Model, []byte(body)).Methods[0] }
	const plain = `{"input":"demo"}`
	if !run(plain).Called || run(plain).Called || calls != 1 {
		t.Fatal("text pass should be reused")
	}
	now = now.Add(5 * time.Minute)
	if !run(plain).Called {
		t.Fatal("stale moderation pass")
	}
	for _, change := range []func(){
		func() { c.OpenAI.Model = "new" }, func() { c.OpenAI.ChannelID++ }, func() { c.OpenAI.CategoryThresholds = map[string]float64{"hate": .8} },
		func() { c.OpenAI.Gray = &GrayZone{.3, .8} }, func() { c.Decision.Trigger = TriggerEscalate },
	} {
		change()
		if !run(plain).Called {
			t.Fatal("stale evalDigest")
		}
	}
	const image = `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgo="}}]}]}`
	for range 2 {
		if !run(image).Called {
			t.Fatal("image must not use cache")
		}
	}
	limited = true
	if !run(`{"input":"limited"}`).Called {
		t.Fatal("expected first 429")
	}
	before := calls
	if got := run(plain); got.Called || got.Audited || got.Reason != "限流冷却未审" || calls != before {
		t.Fatalf("cooldown: %+v", got)
	}
	now = now.Add(time.Minute)
	limited = false
	if !run(`{"input":"limited"}`).Called {
		t.Fatal("cooldown did not expire")
	}
}

func TestDecisionBaseTimeoutReachesAdmission(t *testing.T) {
	var remaining time.Duration
	caller := NewChannelDecisionsCaller(func(_ context.Context, _ int, _ int64, call func(string, string, *http.Client, AdmitAuditCall) (int, error)) error {
		_, err := call("https://example.org", "fixture", nil, func(ctx context.Context) (func(), error) {
			deadline, _ := ctx.Deadline()
			remaining = time.Until(deadline)
			return nil, context.Canceled
		})
		return err
	})
	_, _, _ = caller(t.Context(), SampleContext{ChannelID: 1, Model: "review", Sample: []byte("sample"), Timeout: 7 * time.Second}, []Question{{RuleID: "r", Query: "Rate sample."}})
	if remaining <= 6*time.Second || remaining > 7*time.Second {
		t.Fatalf("timeout = %s", remaining)
	}
}
