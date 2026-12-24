package requestaudit

import (
	"context"
	"errors"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestRequiredReviewFailureIsNotAPolicyHitOrCachedDenial(t *testing.T) {
	cfg := selectedReviewFixture()
	run := 0
	a := NewAuditor(func(_ context.Context, sc SampleContext, q []Question) (map[string]float64, bool, error) {
		run++
		if run <= 2 {
			return nil, true, errors.New("fixture reviewer unavailable")
		}
		return map[string]float64{q[0].RuleID: .05}, true, nil
	}, fixtureRating(.01))
	in := RequestInput{PolicyScope: "candidate", Body: []byte(`{"input":"demo"}`)}
	for i := 0; i < 4; i++ {
		out := a.AuditRequest(t.Context(), cfg, 68, cfg.Model, in)
		wantBlock, wantCache := i < 2, i == 3
		if len(out.Methods) != 2 || out.Blocked != wantBlock || out.CacheHit != wantCache || len(out.Findings) != 0 {
			t.Fatalf("iteration %d: %+v", i, out)
		}
		openai, decision := out.Methods[0], out.Methods[1]
		if !openai.Audited || openai.Called != (i == 0) || decision.Blocked || decision.Observed ||
			decision.Called == wantCache || decision.Audited == wantBlock {
			t.Fatalf("iteration %d: openai=%+v decisions=%+v", i, openai, decision)
		}
		if wantBlock && (decision.Reason != "fixture reviewer unavailable" || !strings.Contains(out.Reason, decision.Reason) ||
			len(a.cache.entries) != 0 || a.proofs.order.Len() != 0) {
			t.Fatalf("fault lost or cached: %+v", out)
		}
	}
	if run != 3 {
		t.Fatalf("expected two failures and one recovered call, got %d", run)
	}
}

func TestRequiredReviewOnlyFailsClosedForSelectedEnabledBlock(t *testing.T) {
	for _, tc := range []struct {
		name, mode, scope, onError, action string
		target, enabled, wantBlock, called bool
	}{
		{"selected", ModeBlock, "A", ActionBlock, ActionBlock, true, true, true, true},
		{"default", ModeBlock, "A", "", ActionBlock, true, true, false, true},
		{"explicit allow", ModeBlock, "A", "allow", ActionBlock, true, true, false, true},
		{"warn", ModeBlock, "A", ActionBlock, ActionWarn, true, true, false, true},
		{"observe", ModeObserve, "A", ActionBlock, ActionBlock, true, true, false, true},
		{"off", ModeOff, "A", ActionBlock, ActionBlock, true, true, false, false},
		{"disabled", ModeBlock, "A", ActionBlock, ActionBlock, true, false, false, false},
		{"untargeted", ModeBlock, "A", ActionBlock, ActionBlock, false, true, false, true},
		{"legacy scope", ModeBlock, "", ActionBlock, ActionBlock, true, true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := selectedReviewFixture()
			cfg.OpenAI = nil
			cfg.Decision.Mode = tc.mode
			r := &cfg.Rules[0]
			r.OnError, r.Action, r.Enabled = tc.onError, tc.action, tc.enabled
			if !tc.target {
				r.Targets = nil
			}
			calls := 0
			a := NewAuditor(func(context.Context, SampleContext, []Question) (map[string]float64, bool, error) {
				calls++
				return nil, true, context.DeadlineExceeded
			}, nil)
			out := a.AuditRequest(t.Context(), cfg, 68, cfg.Model, RequestInput{PolicyScope: tc.scope, Body: []byte(`{"input":"demo"}`)})
			if out.Blocked != tc.wantBlock || len(out.Findings) != 0 || out.CacheHit || (calls == 1) != tc.called ||
				len(out.Methods) != calls || tc.called && (out.Audited || out.Methods[0].Reason == "" || out.Methods[0].Blocked) {
				t.Fatalf("calls=%d out=%+v", calls, out)
			}
		})
	}
}

func TestRequiredReviewMissingAnswerIsRuleSpecific(t *testing.T) {
	cfg := selectedReviewFixture()
	cfg.OpenAI = nil
	other := nlBlockRule()
	other.ID, other.OnError, other.AlwaysReview = "optional", "", true
	cfg.Rules = append(cfg.Rules, other)
	for _, tc := range []struct {
		name       string
		reply      map[string]float64
		missing    string
		wantDenied bool
		wantHit    bool
	}{
		{"required missing", map[string]float64{"optional": .1}, "fixture-rule", true, false},
		{"required invalid", map[string]float64{"fixture-rule": math.NaN(), "optional": 0}, "fixture-rule", true, false},
		{"optional missing", map[string]float64{"fixture-rule": .1}, "optional", false, false},
		{"actual hit with optional missing", map[string]float64{"fixture-rule": .95}, "optional", true, true},
		{"real independent hit survives", map[string]float64{"optional": .95}, "fixture-rule", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			a := NewAuditor(func(context.Context, SampleContext, []Question) (map[string]float64, bool, error) {
				calls++
				return tc.reply, true, nil
			}, nil)
			for range 2 {
				out := a.AuditRequest(t.Context(), cfg, 68, cfg.Model, RequestInput{PolicyScope: "A", Body: []byte(`{"input":"demo"}`)})
				m := out.Methods[0]
				if out.Blocked != tc.wantDenied || m.Blocked != tc.wantHit || (len(out.Findings) == 1) != tc.wantHit ||
					out.CacheHit || !slices.Contains(m.Uncovered, tc.missing) || !strings.Contains(m.Reason, tc.missing) {
					t.Fatalf("partial decision: %+v", out)
				}
				if !tc.wantHit && tc.wantDenied && m.Audited {
					t.Fatalf("a missing required answer was recorded as audited: %+v", m)
				}
			}
			if calls != 2 || len(a.cache.entries) != 0 || a.proofs.order.Len() != 0 {
				t.Fatal("partial answers must never populate verdict or proof cache")
			}
		})
	}
}

func TestRequiredReviewNoMethodOrCurrentUserText(t *testing.T) {
	for _, tc := range []struct {
		name, model, body, unavailable, reason string
	}{
		{"missing model", "", `{"input":"demo"}`, "", ReasonConfigIncomplete},
		{"missing caller", "fixture", `{"input":"demo"}`, "", "no caller"},
		{"empty", "fixture", `{"messages":[]}`, "", "no auditable user text"},
		{"unavailable", "fixture", "", "fixture read failed", "fixture read failed"},
		{"media only after text", "fixture", `{"messages":[{"role":"user","content":"old text"},{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"AA==","format":"wav"}}]}]}`, "", "no auditable user text"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := selectedReviewFixture()
			cfg.OpenAI = nil
			a := NewAuditor(nil, nil)
			out := a.AuditRequest(t.Context(), cfg, 68, tc.model, RequestInput{PolicyScope: "A", Body: []byte(tc.body), Uncovered: tc.unavailable})
			m := out.Methods[0]
			if !out.Blocked || out.Audited || out.CacheHit || m.Blocked || m.Called || m.Audited || len(out.Findings) != 0 ||
				!strings.Contains(out.Reason, tc.reason) || !strings.Contains(m.Reason, tc.reason) {
				t.Fatalf("unaudited gate: %+v", out)
			}
		})
	}
}

func TestRequiredReviewIncompleteSampleCannotCertifyWholeInput(t *testing.T) {
	cfg := selectedReviewFixture()
	cfg.OpenAI = nil
	in := RequestInput{PolicyScope: "A", Body: []byte(`{"input":"` + strings.Repeat("x", MaxSampleBytes+1) + `"}`)}
	calls := 0
	a := NewAuditor(func(_ context.Context, sc SampleContext, q []Question) (map[string]float64, bool, error) {
		calls++
		if len(sc.Sample) > MaxSampleBytes {
			t.Fatalf("sample exceeded budget: %d", len(sc.Sample))
		}
		return map[string]float64{q[0].RuleID: 0}, true, nil
	}, nil)
	for range 2 {
		out := a.AuditRequest(t.Context(), cfg, 68, cfg.Model, in)
		if !out.Blocked || out.Audited || out.CacheHit || len(out.Findings) != 0 || out.Methods[0].Blocked ||
			out.Methods[0].Reason != "incomplete decision sample" || !out.Methods[0].Called {
			t.Fatalf("incomplete sample got a content verdict: %+v", out)
		}
	}
	if calls != 2 || len(a.cache.entries) != 0 || a.proofs.order.Len() != 0 {
		t.Fatal("an excerpt must not create a cached decision or proof")
	}
}

func TestRequiredReviewWireDistinguishesZeroFromAbsentOrAmbiguousScore(t *testing.T) {
	for _, tc := range []struct {
		name, answers string
		wantBlock     bool
	}{
		{"zero", `{"name":"fixture-rule","probability":0}`, false},
		{"absent", `{"name":"fixture-rule"}`, true},
		{"null", `{"name":"fixture-rule","probability":null}`, true},
		{"outside range", `{"name":"fixture-rule","probability":1.5}`, true},
		{"duplicate", `{"name":"fixture-rule","probability":0.9},{"name":"fixture-rule","probability":0}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent []byte
			base := decisionsStub(t, `{"answers":[`+tc.answers+`]}`, &sent)
			cfg := selectedReviewFixture()
			cfg.OpenAI = nil
			a := NewAuditor(NewChannelDecisionsCaller(func(_ context.Context, _ int, _ int64, call func(string, string, *http.Client, AdmitAuditCall) (int, error)) error {
				_, err := call(base, "fixture", nil, func(context.Context) (func(), error) { return func() {}, nil })
				return err
			}), nil)
			out := a.AuditRequest(t.Context(), cfg, 68, cfg.Model, RequestInput{PolicyScope: "private-target-scope", Body: []byte(`{"input":"demo"}`)})
			m := out.Methods[0]
			if out.Blocked != tc.wantBlock || m.Audited == tc.wantBlock || m.Blocked || !m.Called || len(out.Findings) != 0 ||
				len(sent) == 0 || strings.Contains(string(sent), "private-target-scope") || tc.wantBlock && m.Reason == "" {
				t.Fatalf("wire outcome %+v request=%s", out, sent)
			}
		})
	}
}
