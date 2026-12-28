package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/price"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
	"github.com/zhizhishu/moxia/internal/snapshot"
)

func TestAuditResolvedConfig(t *testing.T) {
	const channelID = 93
	ch := dbmodel.Channel{
		ID: channelID, Enabled: true, SelectedModels: []string{"b", "alt"},
		ModelMapping:          map[string]string{"A": " B ", "B": "C", "Name": "B", "name": "alt", "empty": " "},
		ModelMappingAliasOnly: []string{"A"},
	}
	for name, want := range map[string]string{
		"A": "B", "a": "B", "name": "alt", "NAME": "B", " direct/probe ": "direct/probe", "empty": "empty",
	} {
		if got, ok := ResolveAuditModel(&ch, name); !ok || got != want {
			t.Fatalf("%q -> %q (%v), want %q", name, got, ok, want)
		}
	}
	ch.Model, ch.SelectedModels = "B,other", nil
	if got, ok := ResolveAuditModel(&ch, "A"); !ok || got != "B" {
		t.Fatalf("legacy selection: %q (%v)", got, ok)
	}
	previous, exists := snapshot.Channels.Get(channelID)
	t.Cleanup(func() {
		if exists {
			snapshot.Channels.Set(channelID, previous)
		} else {
			snapshot.Channels.Del(channelID)
		}
	})
	snapshot.Channels.Set(channelID, ch)
	resolve := newChannelAuditor().ResolveModel
	if resolve == nil {
		t.Fatal("missing production resolver")
	}
	if got, err := resolve(channelID, "A"); err != nil || got != "B" {
		t.Fatalf("production resolver: %q (%v)", got, err)
	}
	// An incomplete alias must not even acquire the channel's sender or gate.
	calls := 0
	guard := func(context.Context, int, int64, func(string, string, *http.Client, requestaudit.AdmitAuditCall) (int, error)) error {
		calls++
		return nil
	}
	a := requestaudit.NewAuditor(requestaudit.NewChannelDecisionsCaller(guard), requestaudit.NewChannelModerationCaller(guard))
	a.ResolveModel = resolve
	cfg := auditHookConfig(requestaudit.Rule{ID: "review", Enabled: true, Instructions: "question", Threshold: .8})
	cfg.ChannelID, cfg.Model = channelID, "A"
	cfg.OpenAI.ChannelID, cfg.OpenAI.Model = channelID, "A"
	ch.Model, ch.DiscoveredModels = "", []string{"B"}
	body := []byte(`{"input":"ping"}`)
	for _, selected := range [][]string{{"A"}, {"C"}, nil} {
		ch.SelectedModels = selected
		snapshot.Channels.Set(channelID, ch)
		out := a.Audit(t.Context(), cfg, channelID, "A", body)
		if calls != 0 || out.Audited || out.Blocked || len(out.Methods) != 2 {
			t.Fatalf("invalid mapping: %+v calls=%d", out, calls)
		}
		for _, m := range out.Methods {
			if m.Called || m.InputTokens != 0 || m.OutputTokens != 0 || m.Reason != requestaudit.ReasonConfigIncomplete ||
				m.Model != "A" || m.UpstreamModel != "" || m.ChannelID != channelID {
				t.Fatalf("invalid method: %+v", m)
			}
		}
	}
	a = requestaudit.NewAuditor(auditHookDecisions(.1), auditHookModeration(false))
	a.ResolveModel = resolve
	out := a.Audit(t.Context(), cfg, channelID, "direct", body)
	if !out.Audited || out.Methods[0].Called || !out.Methods[1].Called || out.Methods[1].UpstreamModel != "direct" {
		t.Fatalf("unavailable moderation blocked the remaining stage: %+v", out)
	}
	ch.Enabled = false
	snapshot.Channels.Set(channelID, ch)
	if got, err := resolve(channelID, "direct"); err == nil || got != "" {
		t.Fatal("disabled channel resolved")
	}
}

func TestAuditAliasRecordAndTier(t *testing.T) {
	ctx := setupRelayErrorDB(t)
	const alias, wire = "test-audit-alias", "test-audit-wire"
	base := dbmodel.LLMPrice{Input: 2, Output: 8, CacheRead: 1, CacheWrite: 3}
	base.ContextRates = dbmodel.EncodeContextRates([]dbmodel.ContextRate{{Over: 272000, FullRequest: true,
		LLMPrice: dbmodel.LLMPrice{Input: 4, Output: 12, CacheRead: 2, CacheWrite: 6}}})
	if err := op.LLMApplyLibraryPrices(ctx, []op.LLMLibraryChange{{Name: wire, Next: base}}); err != nil {
		t.Fatal(err)
	}
	price.SetLLMPrice(alias, dbmodel.LLMPrice{Input: 1})
	t.Cleanup(func() { price.SetLLMPrice(alias, dbmodel.LLMPrice{}) })
	useAuditHookMocks(t, func(_ context.Context, sc requestaudit.SampleContext, questions []requestaudit.Question) (map[string]float64, bool, error) {
		if sc.Model != wire {
			t.Fatalf("wire model %q", sc.Model)
		}
		sc.Usage.InputTokens, sc.Usage.OutputTokens = 272001, 7
		sc.Usage.Details.CachedTokens, sc.Usage.CacheWriteTokens = 30, 20
		return map[string]float64{questions[0].RuleID: .01}, true, nil
	}, nil)
	requestAuditor.ResolveModel = func(_ int, _ string) (string, error) { return wire, nil }
	cfg := auditHookConfig(requestaudit.Rule{ID: "rule", Enabled: true, Instructions: "question", Threshold: .8})
	cfg.Model, cfg.OpenAI = alias, nil
	plan := newRequestAuditPlan(cfg, 0)
	for _, id := range []int{12, 13} {
		if plan.blocksChannel(ctx, id, auditSampleOf([]byte(`{"input":"ping"}`))) {
			t.Fatal("clean request blocked")
		}
	}
	raw, err := json.Marshal(plan.outcome)
	if err != nil || bytes.Contains(raw, []byte(wire)) || !bytes.Contains(raw, []byte(alias)) {
		t.Fatalf("wire name exposed or alias missing: %s %v", raw, err)
	}
	rows, total, err := op.RequestAuditRecordList(ctx, op.RequestAuditRecordListFilter{})
	want := (271951*4 + 7*12 + 30*2 + 20*6) * 1e-6
	if err != nil || total != 1 || len(rows) != 1 || rows[0].AuditModel != alias || rows[0].ChannelID != cfg.ChannelID ||
		rows[0].CostState != "platform" || math.Abs(rows[0].Cost-want) > 1e-10 {
		t.Fatalf("record: %+v %v", rows, err)
	}
	days, err := op.RequestAuditCostByDay(ctx, 7)
	if err != nil || len(days) != 1 || days[0].Calls != 1 || math.Abs(days[0].Cost-want) > 1e-10 {
		t.Fatalf("aggregate: %+v %v", days, err)
	}
	capture := captureAuditRecords(t)
	m := plan.outcome.Methods[0]
	check := func(state string, expected float64) {
		t.Helper()
		recordAuditRecord(0, 0, 0, cfg.ChannelID, alias, requestaudit.RequestInput{},
			requestaudit.Outcome{Audited: true, Methods: []requestaudit.MethodOutcome{m}}, 0)
		row := capture.rows[len(capture.rows)-1]
		if row.CostState != state || row.AuditModel != alias || math.Abs(row.Cost-expected) > 1e-10 {
			t.Fatalf("cost: %+v, want %s %g", row, state, expected)
		}
	}
	m.InputTokens = 272000
	check("platform", (271950*2+7*8+30+20*3)*1e-6)
	m.InputTokens, m.Estimated = 272001, true
	check("platform_estimated", (271951*2+7*8+30+20*3)*1e-6)
	m.Estimated, m.UpstreamModel = false, "test-audit-missing"
	check("platform", 271951e-6)
	price.SetLLMPrice(alias, dbmodel.LLMPrice{})
	check("platform_unpriced", 0)
	m.Called = false
	check("platform_zero", 0)
	// OpenAI 审查现在也按实报 usage 计价；这条 mock 行没有可查价格，
	// 必须落 platform_unpriced，不能再说成免费。
	m.Method, m.Called = requestaudit.MethodOpenAI, true
	check("platform_unpriced", 0)
}
