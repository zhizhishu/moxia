package relay

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
	"github.com/zhizhishu/moxia/internal/requestctx"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
)

func targetLiteralRule(id, literal string, channel int) requestaudit.Rule {
	return requestaudit.Rule{
		ID: id, Enabled: true, Action: requestaudit.ActionBlock, Threshold: 0.8,
		Literals: []string{literal}, Targets: &requestaudit.RuleTargets{ChannelIDs: []int{channel}},
	}
}

func targetedAuditFixture(first, second int, marker string) *requestaudit.Config {
	return &requestaudit.Config{
		Enabled: true, Scope: requestaudit.ScopeChannels,
		Rules: []requestaudit.Rule{
			targetLiteralRule("first-pass", "never-in-the-fixture", first),
			targetLiteralRule("second-block", marker, second),
		},
	}
}

// The first candidate is in scope and passes, then the business upstream returns
// 503. Only that upstream may see the request: the next candidate has its own
// blocking rule, and neither its upstream nor any later fallback may be called.
func TestTargetedAuditRelayStopsSerialFailoverBeforeBackup(t *testing.T) {
	f := newAuditRelayFixture(t, auditRelayModerationReply(auditRelayPass), 0.1)
	first, firstHits := f.addBusiness(t, http.StatusServiceUnavailable)
	second, secondHits := f.addBusiness(t, http.StatusOK)
	_, thirdHits := f.addBusiness(t, http.StatusOK)
	f.config = *targetedAuditFixture(first, second, "backup-only-marker")
	f.runBlocked(t, "/v1/chat/completions", inbound.InboundTypeOpenAIChat,
		auditRelayChatBody(`"backup-only-marker"`), http.StatusOK)
	f.assertCalls(t, [3]int32{0, 0, 1})
	if a, b, c := atomic.LoadInt32(firstHits), atomic.LoadInt32(secondHits), atomic.LoadInt32(thirdHits); a != 1 || b != 0 || c != 0 {
		t.Fatalf("business calls = %d/%d/%d, want 1/0/0", a, b, c)
	}
	assertAuditRelayRecords(t,
		auditRelayRecord{requestaudit.MethodLocal, "pass", false},
		auditRelayRecord{requestaudit.MethodLocal, "block", false},
	)
}

// Force the ordered counterexample as well: a different key on the allowed
// channel reuses its check, but the next channel cannot consume its allow.
func TestTargetedAuditOrderedRaceKeepsTerminalEvidence(t *testing.T) {
	rows := captureAuditRecords(t)
	cfg := targetedAuditFixture(61, 62, "second-marker")
	cfg.PrepareLocalRules()
	p := newRequestAuditPlan(cfg, 1)
	reads := 0
	read := func() requestaudit.RequestInput {
		reads++
		return requestaudit.RequestInput{Body: []byte("second-marker")}
	}
	a, b := &dbmodel.Channel{ID: 61}, &dbmodel.Channel{ID: 62}
	contenders := []raceContender{{channel: a}, {channel: a}, {channel: b}}
	if !p.blocksAnyChannel(t.Context(), contenders, read) || reads != 2 {
		t.Fatalf("targeted race must block on second distinct candidate after two checks; reads=%d", reads)
	}
	if len(rows.rows) != 2 || rows.rows[0].Verdict != "pass" || rows.rows[1].RulesHit != "second-block" {
		t.Fatalf("wrong candidate evidence: %+v", rows.rows)
	}
	if !p.blocksChannel(t.Context(), 63, read) || reads != 2 || !p.outcome.Blocked {
		t.Fatal("a terminal rejection was lost on a subsequent candidate")
	}
}

// Run the actual streaming Handler with two same-tier opt-in racers. A single
// targeted rejection ends the entire wave before either fake upstream is hit.
func TestTargetedAuditRelayRaceRefusesBeforeEitherBusinessSend(t *testing.T) {
	ctx, profileID, _ := rpcNeutralSetup(t)
	const model = "audit-target-race-fixture"
	up := func(w http.ResponseWriter, r *http.Request, _ int) {
		rpcStreamContent(w, r, "unexpected-business-content")
	}
	first, second := rpcNewUpstream(t, up), rpcNewUpstream(t, up)
	a := rpcChannel(t, ctx, "audit-racer-a", first.url(), true, false, "test-a")
	b := rpcChannel(t, ctx, "audit-racer-b", second.url(), true, false, "test-b")
	route := rpcRule(t, ctx, profileID, model, dbmodel.GroupModeSpreadTiered)
	rpcTarget(t, ctx, route.ID, a.ID, 1)
	rpcTarget(t, ctx, route.ID, b.ID, 1)
	rpcVerifyMode(t, ctx, profileID, model, dbmodel.GroupModeSpreadTiered)
	rpcAssertTier(t, dbmodel.GroupModeSpreadTiered, rpcTierItem(a.ID, 1, 0), rpcTierItem(b.ID, 1, 0), true)
	raw, err := json.Marshal(targetedAuditFixture(a.ID, b.ID, "ping"))
	if err != nil {
		t.Fatal(err)
	}
	setIdleSetting(t, dbmodel.SettingKeyRequestAudit, string(raw))
	rec, c := newStreamGinFor(model)
	Handler(inbound.InboundTypeOpenAIChat, c)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, requestaudit.DefaultBlockMessage) ||
		!strings.Contains(body, "content_filter") || !strings.Contains(body, "[DONE]") ||
		strings.Contains(body, "unexpected-business-content") || first.count() != 0 || second.count() != 0 {
		t.Fatalf("race refusal: status=%d business=%d/%d body=%s", rec.Code, first.count(), second.count(), body)
	}
}

func TestTargetedAuditBindsActualIDsAndRunsAllMatchingRules(t *testing.T) {
	captureAuditRecords(t)
	var asked []string
	useAuditHookMocks(t, func(_ context.Context, _ requestaudit.SampleContext, qs []requestaudit.Question) (map[string]float64, bool, error) {
		scores := make(map[string]float64, len(qs))
		for _, q := range qs {
			asked = append(asked, q.RuleID)
			scores[q.RuleID] = 1
		}
		return scores, true, nil
	}, nil)
	rule := func(id, action string, targets *requestaudit.RuleTargets) requestaudit.Rule {
		return requestaudit.Rule{
			ID: id, Action: action, Enabled: true, Threshold: 0.8,
			Instructions: "Check fixture.", Targets: targets,
		}
	}
	cfg := &requestaudit.Config{
		Enabled: true, Scope: requestaudit.ScopeChannels, ChannelID: 71, Model: "fixture-judge",
		Rules: []requestaudit.Rule{
			rule("by-user", "warn", &requestaudit.RuleTargets{UserIDs: []int{41}}),
			rule("by-plan", "block", &requestaudit.RuleTargets{PlanIDs: []int{51}}),
			rule("by-channel", "warn", &requestaudit.RuleTargets{ChannelIDs: []int{61}}),
			rule("other-owner", "block", &requestaudit.RuleTargets{UserIDs: []int{42}}),
			rule("legacy", "block", nil),
		},
	}
	_, c := newPathTestGin(http.MethodPost, "/v1/chat/completions", "{}")
	c.Set("user_id", 41)
	c.Set(requestctx.AccessPlanResolutionContextKey, requestctx.AccessPlanResolution{APIKeyID: 17, PlanID: 51})
	p := newRequestAuditPlan(cfg, 17).bindPlan(c, &dbmodel.AccessPlan{ID: 52})
	if !p.blocksChannel(t.Context(), 61, auditSampleOf([]byte(auditHookChatBody("fixture decision")))) {
		t.Fatal("matching plan's blocking verdict must win")
	}
	if want := []string{"by-user", "by-plan", "by-channel"}; !slices.Equal(asked, want) {
		t.Fatalf("actual candidate questions = %v, want %v", asked, want)
	}
}

func TestTargetedAuditDomainIsolatesChecksAcrossRequests(t *testing.T) {
	captureAuditRecords(t)
	calls := 0
	useAuditHookMocks(t, func(_ context.Context, _ requestaudit.SampleContext, qs []requestaudit.Question) (map[string]float64, bool, error) {
		calls++
		return map[string]float64{qs[0].RuleID: 0}, true, nil
	}, nil)
	cfg := &requestaudit.Config{
		Enabled: true, Scope: requestaudit.ScopeChannels, ChannelID: 71, Model: "fixture-judge",
		Rules: []requestaudit.Rule{{
			ID: "same-rule", Enabled: true, Instructions: "Check fixture.", Action: "block", Threshold: 0.8,
			Targets: &requestaudit.RuleTargets{UserIDs: []int{41, 42}},
		}},
	}
	check := func(cfg *requestaudit.Config, user, plan, channel, wantCalls int) {
		t.Helper()
		_, c := newPathTestGin(http.MethodPost, "/v1/chat/completions", "{}")
		c.Set("user_id", user)
		p := newRequestAuditPlan(cfg, 17).bindPlan(c, &dbmodel.AccessPlan{ID: plan})
		if p.blocksChannel(t.Context(), channel, auditSampleOf([]byte(auditHookChatBody("identical input")))) || calls != wantCalls {
			t.Fatalf("target %d/%d/%d calls=%d, want pass and %d calls", user, plan, channel, calls, wantCalls)
		}
	}
	check(cfg, 41, 51, 61, 1)
	check(cfg, 41, 51, 61, 1)
	check(cfg, 42, 51, 61, 2)
	check(cfg, 42, 52, 61, 3)
	check(cfg, 42, 52, 62, 4)
	// Same admitted candidate and same question, but a different published target policy.
	next := *cfg
	next.Rules = slices.Clone(cfg.Rules)
	next.Rules[0].Targets = &requestaudit.RuleTargets{UserIDs: []int{41, 42, 43}}
	check(&next, 42, 52, 62, 5)
}

func TestTargetedAuditSnapshotDoesNotWidenScope(t *testing.T) {
	for _, mode := range []string{"", requestaudit.ScopeOff, "unknown"} {
		cfg := targetedAuditFixture(61, 62, "fixture")
		cfg.Scope = mode
		if p := newRequestAuditPlan(cfg, 17); p != nil {
			t.Errorf("scope %q unexpectedly created an audit plan", mode)
		}
	}
	cfg := targetedAuditFixture(61, 62, "fixture")
	cfg.Enabled = false
	if p := newRequestAuditPlan(cfg, 17); p != nil {
		t.Fatal("disabled audit unexpectedly created a targeted plan")
	}
	cfg.Enabled = true
	cfg.ExcludeChannelIDs = []int{62}
	p := newRequestAuditPlan(cfg, 17)
	if p == nil {
		t.Fatal("target-only channels policy was lost before selection")
	}
	read := func() requestaudit.RequestInput {
		t.Fatal("excluded or untargeted candidate read the request")
		return requestaudit.RequestInput{}
	}
	for _, id := range []int{62, 63} {
		if p.blocksChannel(t.Context(), id, read) {
			t.Fatalf("unexpected block on candidate %d", id)
		}
	}
}

func TestTargetedAuditDomainTracksEffectiveDecisionBase(t *testing.T) {
	var versions auditTargetVersionState
	source := targetedAuditFixture(61, 62, "fictional-marker")
	a := *source
	a.ChannelID, a.Model = 8, "fixture-model"
	v := versions.version(source, &a)
	b := a
	if v == 0 || versions.version(source, &b) != v {
		t.Fatal("new shallow effective copy must reuse the same nonzero version")
	}
	b.DecisionTimeout = time.Second
	if versions.version(source, &b) == v {
		t.Fatal("changed effective decision-base timeout must rotate the domain")
	}
	id := auditTargetIdentity{user: 41, plan: 51, channel: 61}
	if id.policyScope(v, false) == id.policyScope(v, true) {
		t.Fatal("the effective view with and without public moderation shared a domain")
	}
	if got := id.policyScope(0, true); got != "" {
		t.Fatalf("legacy audit acquired unexpected policy domain %q", got)
	}
}

func TestTargetedAuditPreservesModerationOutsideLegacyScope(t *testing.T) {
	rows := captureAuditRecords(t)
	calls := 0
	moderation := auditHookModeration(true)
	useAuditHookMocks(t, nil, func(ctx context.Context, id int, model string, input requestaudit.ModerationInput) (*requestaudit.ModerationResult, bool, error) {
		calls++
		return moderation(ctx, id, model, input)
	})
	rule := targetLiteralRule("by-owner", "never-in-the-fixture", 0)
	rule.Targets = &requestaudit.RuleTargets{UserIDs: []int{41}}
	legacy := requestaudit.Rule{
		ID: "public-only", Enabled: true, Action: requestaudit.ActionBlock, Threshold: 0.8,
		Literals: []string{"public-only-marker"},
	}
	cfg := &requestaudit.Config{
		Enabled: true, Scope: requestaudit.ScopeChannels, ChannelIDs: []int{61},
		ExcludeChannelIDs: []int{63},
		OpenAI:            &requestaudit.OpenAIConfig{ChannelID: 81, Model: "fixture-moderation"},
		Rules:             []requestaudit.Rule{rule, legacy},
	}
	newPlan := func(user int) *requestAuditPlan {
		_, c := newPathTestGin(http.MethodPost, "/v1/chat/completions", "{}")
		c.Set("user_id", user)
		return newRequestAuditPlan(cfg, 17).bindPlan(c, nil)
	}
	noRead := func() requestaudit.RequestInput {
		t.Fatal("unmatched or excluded candidate sampled a request")
		return requestaudit.RequestInput{}
	}
	p := newPlan(41)
	if newPlan(42).blocksChannel(t.Context(), 62, noRead) || p.blocksChannel(t.Context(), 63, noRead) || calls != 0 {
		t.Fatal("unmatched or excluded candidate reached the audit chain")
	}

	read := auditSampleOf([]byte(auditHookChatBody("public-only-marker")))
	if !p.blocksChannel(t.Context(), 62, read) || calls != 1 {
		t.Fatal("explicit target outside public scope must still run enabled moderation")
	}
	if len(rows.rows) != 2 || rows.rows[0].Method != requestaudit.MethodLocal || rows.rows[0].Verdict != "pass" ||
		rows.rows[0].RulesHit != "" || rows.rows[1].Method != requestaudit.MethodOpenAI || rows.rows[1].Verdict != "block" {
		t.Fatalf("want targeted local pass then public moderation block without public-rule leakage: %+v", rows.rows)
	}

	if !newPlan(41).blocksChannel(t.Context(), 61, read) || calls != 1 {
		t.Fatal("inside public scope, the public literal rule must still block before moderation")
	}
	if len(rows.rows) != 3 || rows.rows[2].Method != requestaudit.MethodLocal ||
		rows.rows[2].Verdict != "block" || rows.rows[2].RulesHit != "public-only" {
		t.Fatalf("want the existing public local block in scope: %+v", rows.rows)
	}
}
