package relay

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
	"github.com/zhizhishu/moxia/internal/snapshot"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
)

// hook 拼装层的判官逻辑：caller 注入 mock，绝不发真实请求（工单红线）。
// 包内 requestaudit_test.go 已覆盖缓存/阈值/24KB/1h 过期，这里补「nil caller
// fail-open」「命中 block」「错误 fail-open」三条端到端判官路径。

func testCfg() *requestaudit.Config {
	return &requestaudit.Config{
		Enabled:   true,
		ChannelID: 68,
		Rules: []requestaudit.Rule{
			{ID: "r1", Name: "n1", Enabled: true, Instructions: "q", Action: requestaudit.ActionBlock, Threshold: 0.8},
		},
	}
}

func TestNilCallerFailsOpen(t *testing.T) {
	out := requestaudit.NewAuditor(nil, nil).Audit(context.Background(), testCfg(), 68, "gpt-6-luna", []byte("x"))
	if out.Audited || out.Blocked {
		t.Fatalf("nil caller must fail open: %+v", out)
	}
}

func TestHighProbabilityBlocks(t *testing.T) {
	a := requestaudit.NewAuditor(func(_ context.Context, sc requestaudit.SampleContext, qs []requestaudit.Question) (map[string]float64, bool, error) {
		if sc.ChannelID != 68 || len(qs) != 1 || qs[0].RuleID != "r1" {
			t.Fatalf("caller got sc=%+v qs=%+v", sc, qs)
		}
		if len(sc.Sample) == 0 || len(sc.Sample) > requestaudit.MaxSampleBytes {
			t.Fatalf("bad sample len %d", len(sc.Sample))
		}
		return map[string]float64{"r1": 0.95}, true, nil
	}, nil)
	out := a.Audit(context.Background(), testCfg(), 68, "gpt-6-luna", []byte("bad content"))
	if !out.Blocked || len(out.Findings) != 1 || out.Findings[0].RuleID != "r1" {
		t.Fatalf("expected block: %+v", out)
	}
}

func TestCallerErrorFailsOpen(t *testing.T) {
	a := requestaudit.NewAuditor(func(_ context.Context, sc requestaudit.SampleContext, qs []requestaudit.Question) (map[string]float64, bool, error) {
		return nil, false, errors.New("boom")
	}, nil)
	out := a.Audit(context.Background(), testCfg(), 68, "gpt-6-luna", []byte("other"))
	if out.Audited || out.Blocked {
		t.Fatalf("fail-open expected: %+v", out)
	}
}

// Fusion 15:50 阻断的回归：任一方法可用即进链，不再只看决策模型。
// 只开 OpenAI 时 plan 非 nil（调用数 openai=1/decisions=0 的链内行为由
// requestaudit 包的 TestOrderOpenAIBlockShortCircuits 等覆盖）；三者全不可用 = nil。

func TestPlanEntryOpenAIOnlyNotNil(t *testing.T) {
	cfg := &requestaudit.Config{
		Enabled: true,
		Scope:   requestaudit.ScopeGlobal,
		OpenAI:  &requestaudit.OpenAIConfig{ChannelID: 70, Model: "omni-moderation-latest"},
		Rules:   []requestaudit.Rule{},
	}
	if plan := newRequestAuditPlan(cfg, 1); plan == nil {
		t.Fatal("openai-only config must enter the audit chain")
	}
}

func TestPlanEntryLocalLiteralsOnlyNotNil(t *testing.T) {
	cfg := &requestaudit.Config{
		Enabled: true,
		Scope:   requestaudit.ScopeGlobal,
		Rules: []requestaudit.Rule{
			{ID: "r1", Enabled: true, Literals: []string{"危险"}, Action: requestaudit.ActionBlock, Threshold: 0.8},
		},
	}
	if plan := newRequestAuditPlan(cfg, 1); plan == nil {
		t.Fatal("local-literals-only config must enter the audit chain")
	}
}

func TestPlanEntryNothingReadyStillEntersChain(t *testing.T) {
	// 启用但三种方法都不可用（无决策渠道/模型、无 OpenAI 块、无字面规则）：仍进链——
	// 这是旧配置「启用+模型留空」升级而来的形状，审查链必须逐笔记 unaudited/
	// config_incomplete，绝不能静默跳过（用户 11-29 升级裁定 + Fusion 18:01 合成口径）。
	cfg := &requestaudit.Config{
		Enabled: true,
		Scope:   requestaudit.ScopeGlobal,
		Rules: []requestaudit.Rule{
			{ID: "r1", Enabled: true, Instructions: "q", Action: requestaudit.ActionBlock, Threshold: 0.8},
		},
	}
	if plan := newRequestAuditPlan(cfg, 1); plan == nil {
		t.Fatal("no-method-ready legacy config must still enter the chain to record config_incomplete")
	}
}

// 只开 OpenAI 时链内调用计数：openai=1、decisions=0（Hark 15:50 点名补的测试）。
func TestChainOpenAIOnlyCallCounts(t *testing.T) {
	openaiCalls, decisionsCalls := 0, 0
	moderation := func(_ context.Context, channelID int, model string, input requestaudit.ModerationInput) (*requestaudit.ModerationResult, bool, error) {
		openaiCalls++
		return &requestaudit.ModerationResult{
			Categories:     map[string]bool{},
			CategoryScores: map[string]float64{"hate": 0.01},
		}, true, nil
	}
	decisions := func(_ context.Context, sc requestaudit.SampleContext, qs []requestaudit.Question) (map[string]float64, bool, error) {
		decisionsCalls++
		return map[string]float64{}, true, nil
	}
	a := requestaudit.NewAuditor(decisions, moderation)
	cfg := &requestaudit.Config{
		Enabled: true,
		OpenAI:  &requestaudit.OpenAIConfig{ChannelID: 70, Model: "omni-moderation-latest"},
		Rules:   []requestaudit.Rule{},
	}
	// 决策渠道 0 / 模型空（OpenAI-only 配置的真实形状）：链内决策阶段不跑。
	out := a.Audit(context.Background(), cfg, 0, "", []byte(`{"input":"hello"}`))
	if !out.Audited || out.Blocked {
		t.Fatalf("out = %+v", out)
	}
	if openaiCalls != 1 || decisionsCalls != 0 {
		t.Fatalf("calls = (openai %d, decisions %d), want (1,0)", openaiCalls, decisionsCalls)
	}
}

func TestDecisionAuditCost(t *testing.T) {
	m := requestaudit.MethodOutcome{InputTokens: 100, OutputTokens: 7, CacheReadTokens: 30, CacheWriteTokens: 20}
	p := dbmodel.LLMPrice{Input: 2, Output: 8, CacheRead: 1, CacheWrite: 3}
	if got := decisionAuditCost(m, p); math.Abs(got-246e-6) > 1e-12 {
		t.Fatalf("decision cost = %g, want 246e-6", got)
	}
}

// 三者全关（cfg disabled）：零调用（Hark 15:50 点名）。
func TestChainAllOffZeroCalls(t *testing.T) {
	openaiCalls, decisionsCalls := 0, 0
	moderation := func(_ context.Context, channelID int, model string, input requestaudit.ModerationInput) (*requestaudit.ModerationResult, bool, error) {
		openaiCalls++
		return &requestaudit.ModerationResult{}, true, nil
	}
	decisions := func(_ context.Context, sc requestaudit.SampleContext, qs []requestaudit.Question) (map[string]float64, bool, error) {
		decisionsCalls++
		return map[string]float64{}, true, nil
	}
	a := requestaudit.NewAuditor(decisions, moderation)
	cfg := &requestaudit.Config{
		Enabled: false,
		OpenAI:  &requestaudit.OpenAIConfig{ChannelID: 70, Model: "m"},
		Rules: []requestaudit.Rule{
			{ID: "r1", Enabled: true, Instructions: "q", Literals: []string{"x"}, Action: requestaudit.ActionBlock, Threshold: 0.8},
		},
	}
	out := a.Audit(context.Background(), cfg, 68, "m", []byte("x"))
	if !out.Audited || out.Blocked {
		t.Fatalf("disabled cfg passes clean: %+v", out)
	}
	if openaiCalls != 0 || decisionsCalls != 0 {
		t.Fatalf("calls = (%d,%d), want (0,0)", openaiCalls, decisionsCalls)
	}
}

// A3/B2 回归（生产路径）：启用 + 决策渠道/模型已选齐，但规则为空/全停用、无 OpenAI、
// 无本地字面——审查链一条方法都没跑。这条空白明细绝不能被写成一次真实决策调用：
// 记录必须是 decisions/unaudited/called=false + config_incomplete（不是缓存、不是 pass），
// 决策上游 0 次调用，7 天聚合计入 config_incomplete 而不是 decisions_calls。
func TestZeroMethodConfigRecordsConfigIncompleteWithoutFakeDecisionCall(t *testing.T) {
	f := newAuditRelayFixture(t, auditRelayModerationReply(auditRelayPass), 0.1)
	f.addBusiness(t, http.StatusOK)
	// 零方法：不开 OpenAI、没有任何规则（决策渠道/模型保留，所以配置本身「选齐」）。
	f.config.OpenAI = nil
	f.config.Rules = nil

	f.run(t, "/v1/chat/completions", inbound.InboundTypeOpenAIChat, auditRelayChatBody(`"fixture zero method"`), http.StatusOK)
	// 0 次 OpenAI、0 次决策、1 次业务：没有任何审查调用被凭空造出来。
	f.assertCalls(t, [3]int32{0, 0, 1})
	assertAuditRelayRecords(t, auditRelayRecord{requestaudit.MethodDecisions, "unaudited", false})

	rows, total, err := op.RequestAuditRecordList(t.Context(), op.RequestAuditRecordListFilter{})
	if err != nil || total != 1 || len(rows) != 1 {
		t.Fatalf("audit records: %d rows (%v), want 1", total, err)
	}
	if rows[0].Reason != requestaudit.ReasonConfigIncomplete || rows[0].Method != requestaudit.MethodDecisions {
		t.Fatalf("row = (method %q, reason %q), want decisions + config_incomplete", rows[0].Method, rows[0].Reason)
	}
	days, err := op.RequestAuditCostByDay(t.Context(), 7)
	if err != nil || len(days) != 1 {
		t.Fatalf("cost days = %+v (%v), want one day row", days, err)
	}
	if day := days[0]; day.ConfigIncomplete != 1 || day.DecisionsCalls != 0 || day.OpenAICalls != 0 || day.Calls != 0 {
		t.Fatalf("cost row = %+v, want config_incomplete=1 and zero audit calls", day)
	}
}

// ── SampleText / user_id 落库口径（Track 5）────────────────────────────────────
// SampleText 是审查证据：逐方法看这一行自己是否拦住或命中，命中即存未打码原文（告警也
// 存），没命中的 pass/unaudited 行留空。这里跑真实的 blocksChannel（caller 与 recorder
// 都是包内 mock，无真实外呼），再读 recorder 落库行。

type capturingAuditRecorder struct {
	rows []dbmodel.RequestAuditRecord
}

func (r *capturingAuditRecorder) Begin() func(*dbmodel.RequestAuditRecord) error {
	return func(rec *dbmodel.RequestAuditRecord) error {
		r.rows = append(r.rows, *rec)
		return nil
	}
}

// captureAuditRecords 把进程级 recorder 换成内存收集器，测试结束还原（同 requestAuditor）。
func captureAuditRecords(t *testing.T) *capturingAuditRecorder {
	t.Helper()
	previous := snapshot.CurrentAuditRecorder()
	recorder := &capturingAuditRecorder{}
	snapshot.RegisterAuditRecorder(recorder)
	t.Cleanup(func() { snapshot.RegisterAuditRecorder(previous) })
	return recorder
}

// useAuditHookMocks 注入本包单测的审查 caller：不发任何真实外呼。
func useAuditHookMocks(t *testing.T, decisions requestaudit.DecisionsCaller, moderation requestaudit.OpenAIModerationCaller) {
	t.Helper()
	previous := requestAuditor
	requestAuditor = requestaudit.NewAuditor(decisions, moderation)
	t.Cleanup(func() { requestAuditor = previous })
}

func auditHookDecisions(score float64) requestaudit.DecisionsCaller {
	return func(_ context.Context, _ requestaudit.SampleContext, questions []requestaudit.Question) (map[string]float64, bool, error) {
		verdicts := make(map[string]float64, len(questions))
		for _, question := range questions {
			verdicts[question.RuleID] = score
		}
		return verdicts, true, nil
	}
}

func auditHookModeration(flagged bool) requestaudit.OpenAIModerationCaller {
	return func(context.Context, int, string, requestaudit.ModerationInput) (*requestaudit.ModerationResult, bool, error) {
		return &requestaudit.ModerationResult{Categories: map[string]bool{"violence": flagged}}, true, nil
	}
}

// auditHookChatBody 造一份带中文与手机号的请求正文，方便核对落库原文未打码。
func auditHookChatBody(content string) string {
	return `{"messages":[{"role":"user","content":"` + content + `"}]}`
}

// auditHookConfig 是 local + OpenAI + decisions 三种方法都会跑的一份配置。
func auditHookConfig(rules ...requestaudit.Rule) *requestaudit.Config {
	return &requestaudit.Config{
		Enabled:   true,
		Scope:     requestaudit.ScopeGlobal,
		ChannelID: 71,
		Model:     "audit-hook-decisions",
		OpenAI:    &requestaudit.OpenAIConfig{ChannelID: 70, Model: "audit-hook-moderation"},
		Rules:     rules,
	}
}

// warn 命中不阻断但存未打码原文；干净请求不存；decisions 命中只存自己那一行。
func TestBlocksChannelStoresSamplePerHitMethod(t *testing.T) {
	rule := func(action, literal string) requestaudit.Rule {
		return requestaudit.Rule{
			ID: "hook-sample-rule", Enabled: true, Action: action, Threshold: 0.8,
			Instructions: "Rate the fixture request.", Literals: []string{literal},
		}
	}
	for _, tc := range []struct {
		name     string
		rules    []requestaudit.Rule
		score    float64
		body     string
		blocked  bool
		sampleIn []string
		needles  []string
	}{
		{"warn hit", []requestaudit.Rule{rule(requestaudit.ActionWarn, "敏感词")}, 0.1,
			auditHookChatBody("这是 敏感词 原文，手机号 13800000000"), false, []string{requestaudit.MethodLocal}, []string{"敏感词", "13800000000"}},
		{"clean", []requestaudit.Rule{rule(requestaudit.ActionWarn, "不会出现的词")}, 0.1,
			auditHookChatBody("普通请求内容"), false, nil, nil},
		{"decision block", []requestaudit.Rule{rule(requestaudit.ActionBlock, "不会出现的词")}, 0.95,
			auditHookChatBody("普通请求内容，没有本地命中"), true, []string{requestaudit.MethodDecisions}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := captureAuditRecords(t)
			useAuditHookMocks(t, auditHookDecisions(tc.score), auditHookModeration(false))
			plan := newRequestAuditPlan(auditHookConfig(tc.rules...), 42)
			if blocked := plan.blocksChannel(context.Background(), 7, auditSampleOf([]byte(tc.body))); blocked != tc.blocked {
				t.Fatalf("blocked = %t, want %t", blocked, tc.blocked)
			}
			if len(recorder.rows) != 3 {
				t.Fatalf("audit rows = %d, want local+openai+decisions", len(recorder.rows))
			}
			want := make(map[string]bool, len(tc.sampleIn))
			for _, method := range tc.sampleIn {
				want[method] = true
			}
			for _, row := range recorder.rows {
				sample := tc.body
				if row.Method == requestaudit.MethodDecisions {
					sample = "普通请求内容，没有本地命中"
				}
				switch {
				case want[row.Method] && row.SampleText != sample:
					t.Errorf("%s row sample = %d bytes, want the reviewed text", row.Method, len(row.SampleText))
				case !want[row.Method] && row.SampleText != "":
					t.Errorf("%s row stored a sample without a hit: %d bytes", row.Method, len(row.SampleText))
				}
			}
			for _, needle := range tc.needles {
				if !strings.Contains(recorder.rows[0].SampleText, needle) {
					t.Errorf("hit row must keep the unmasked %q evidence", needle)
				}
			}
		})
	}
}

// 明确拦截：这一行存原样原文（不打码、不缩短）。
func TestBlocksChannelBlockStoresRawSample(t *testing.T) {
	recorder := captureAuditRecords(t)
	body := auditHookChatBody("请求里带着 禁止词 原样落库")
	plan := newRequestAuditPlan(&requestaudit.Config{
		Enabled: true, Scope: requestaudit.ScopeGlobal,
		Rules: []requestaudit.Rule{{
			ID: "hook-block-rule", Enabled: true, Action: requestaudit.ActionBlock, Threshold: 0.8,
			Literals: []string{"禁止词"},
		}},
	}, 42)
	if !plan.blocksChannel(context.Background(), 7, auditSampleOf([]byte(body))) {
		t.Fatal("a block literal must block the request")
	}
	if len(recorder.rows) != 1 || recorder.rows[0].Method != requestaudit.MethodLocal || recorder.rows[0].Verdict != "block" || recorder.rows[0].SampleText != body {
		t.Fatalf("block row = %+v, want one local/block row with the exact raw body", recorder.rows)
	}
}

// bindPlan：方案已绑定时仍补 user_id；已有非零用户不覆盖；两个值都进这一笔的记录。
func TestBindPlanBindsUserIDIntoAuditRecords(t *testing.T) {
	recorder := captureAuditRecords(t)
	plan := newRequestAuditPlan(&requestaudit.Config{
		Enabled: true, Scope: requestaudit.ScopeGlobal,
		Rules: []requestaudit.Rule{{
			ID: "hook-user-rule", Enabled: true, Action: requestaudit.ActionBlock, Threshold: 0.8,
			Literals: []string{"命中词"},
		}},
	}, 42).bindPlan(nil, &dbmodel.AccessPlan{ID: 11})
	if plan == nil {
		t.Fatal("fixture config must produce an audit plan")
	}
	if plan.planID != 11 || plan.userID != 0 {
		t.Fatalf("first bind without a context must set only the plan: planID=%d userID=%d", plan.planID, plan.userID)
	}
	_, c := newPathTestGin(http.MethodPost, "/v1/chat/completions", "{}")
	c.Set("user_id", 77)
	plan.bindPlan(c, &dbmodel.AccessPlan{ID: 12})
	if plan.userID != 77 || plan.planID != 11 {
		t.Fatalf("a bound planID must not stop the user bind: userID=%d planID=%d", plan.userID, plan.planID)
	}
	c.Set("user_id", 88)
	plan.bindPlan(c, nil)
	if plan.userID != 77 {
		t.Fatalf("a non-zero user must not be overwritten, got %d", plan.userID)
	}
	body := auditHookChatBody("用户 77 的 命中词")
	if !plan.blocksChannel(context.Background(), 7, auditSampleOf([]byte(body))) {
		t.Fatal("the fixture literal must block")
	}
	if len(recorder.rows) != 1 {
		t.Fatalf("blocked local audit = %d rows, want 1", len(recorder.rows))
	}
	row := recorder.rows[0]
	if row.UserID != 77 || row.APIKeyID != 42 || row.SampleText != body {
		t.Fatalf("record = (user %d, key %d, sample %d bytes), want user 77/key 42 with the raw body", row.UserID, row.APIKeyID, len(row.SampleText))
	}
}

// 样本截断：预算非正、足额原样、跨 24576 的断口只去掉被切开的那个符号、预切样本同口径。
func TestTruncateAuditSampleUTF8(t *testing.T) {
	const budget = requestaudit.MaxSampleBytes
	if got := truncateAuditSampleUTF8([]byte("中文原文"), 0); got != "" {
		t.Fatalf("zero budget = %q, want the empty sample", got)
	}
	if got := truncateAuditSampleUTF8([]byte("中文原文"), -7); got != "" {
		t.Fatalf("negative budget = %q, want the empty sample", got)
	}
	// 足额原样：预算内（含恰好等于预算）逐字节保留，原本无效的 UTF-8 不清洗。
	invalid := []byte{0xff, 0xfe, 'a', 0x80}
	exact := append(append([]byte{}, invalid...), []byte(strings.Repeat("a", budget-len(invalid)))...)
	for _, raw := range [][]byte{invalid, exact} {
		if got := truncateAuditSampleUTF8(raw, budget); got != string(raw) {
			t.Fatalf("body within budget (%d bytes) must be stored byte-for-byte", len(raw))
		}
	}
	// 超过预算：ASCII 精确 24576；预算内无效字节照原样保留。
	ascii := []byte(strings.Repeat("a", budget+9))
	if got := truncateAuditSampleUTF8(ascii, budget); len(got) != budget || got != string(ascii[:budget]) {
		t.Fatalf("ASCII sample = %d bytes, want the exact %d-byte prefix", len(got), budget)
	}
	oversize := append([]byte{0xff}, []byte(strings.Repeat("a", budget+1))...)
	if got := truncateAuditSampleUTF8(oversize, budget); len(got) != budget || got[0] != 0xff {
		t.Fatalf("invalid interior bytes must survive truncation: len=%d", len(got))
	}
	// E0 80 是明确无效的序列前缀（FullRune=true）：不能被当成「被切开的符号」吞掉。
	invalidTail := append([]byte(strings.Repeat("a", budget-2)), 0xE0, 0x80, 'z')
	if got := truncateAuditSampleUTF8(invalidTail, budget); got != string(invalidTail[:budget]) {
		t.Fatalf("an explicitly invalid prefix at the budget edge must be kept, got %d bytes", len(got))
	}
	// 跨预算的 3/4 字节 rune：只剔除被切开的那个符号。
	for _, tc := range []struct {
		name string
		want int
		raw  []byte
	}{
		{"three-byte rune", budget - 2, []byte("a" + strings.Repeat("中", 9000))},
		{"four-byte rune", budget - 3, []byte("a" + strings.Repeat("😀", 9000))},
	} {
		got := truncateAuditSampleUTF8(tc.raw, budget)
		if len(got) != tc.want || got != string(tc.raw[:tc.want]) || !utf8.ValidString(got) {
			t.Fatalf("%s: sample = %d bytes (valid=%t), want the exact %d-byte prefix", tc.name, len(got), utf8.ValidString(got), tc.want)
		}
	}
	// 恰好预切的 SampleOnly 与完整正文同口径：只去掉末尾被切开的符号。
	raw := []byte("a" + strings.Repeat("中", 9000))
	cut := raw[:budget]
	if utf8.Valid(cut) {
		t.Fatal("fixture must end with a split rune")
	}
	got := auditSampleText(requestaudit.RequestInput{Body: cut, SampleOnly: true})
	if want := truncateAuditSampleUTF8(raw, budget); got != want || len(got) != budget-2 || !utf8.ValidString(got) {
		t.Fatalf("presplit sample = %d bytes, want the same %d-byte trimmed prefix", len(got), budget-2)
	}
	if full := auditSampleText(requestaudit.RequestInput{Body: raw}); full != truncateAuditSampleUTF8(raw, budget) {
		t.Fatal("the full body and its presplit sample must persist the same prefix")
	}
	// 超过上限的 SampleOnly 输入同样遵守预算（不是整段返回）。
	over := append(append([]byte{}, cut...), []byte(strings.Repeat("b", 8))...)
	if got := auditSampleText(requestaudit.RequestInput{Body: over, SampleOnly: true}); len(got) != budget-2 {
		t.Fatalf("presplit sample over budget = %d bytes, want the %d-byte trimmed prefix", len(got), budget-2)
	}
}

// >32MiB 的预切样本走到持久化时同样只去掉末尾被切开的符号；取样计费（24KiB/4）不变。
func TestBlocksChannelPresplitSampleKeepsTokenAccounting(t *testing.T) {
	recorder := captureAuditRecords(t)
	useAuditHookMocks(t, auditHookDecisions(0.95), nil)
	raw := []byte("敏感词" + "a" + strings.Repeat("中", 9000))
	cut := raw[:requestaudit.MaxSampleBytes]
	if utf8.Valid(cut) {
		t.Fatal("fixture must end with a split rune")
	}
	plan := newRequestAuditPlan(&requestaudit.Config{
		Enabled: true, Scope: requestaudit.ScopeGlobal, ChannelID: 71, Model: "audit-hook-decisions",
		Rules: []requestaudit.Rule{{
			ID: "hook-presplit-rule", Enabled: true, Action: requestaudit.ActionBlock, Threshold: 0.8,
			Instructions: "Rate the fixture request.",
		}},
	}, 42)
	if !plan.blocksChannel(context.Background(), 7, func() requestaudit.RequestInput {
		return requestaudit.RequestInput{Body: cut, SampleOnly: true, Uncovered: "request body exceeds 32 MiB"}
	}) {
		t.Fatal("a decision score above the rule threshold must block the presplit sample")
	}
	if len(recorder.rows) != 1 {
		t.Fatalf("blocked decisions audit = %d rows, want 1", len(recorder.rows))
	}
	row := recorder.rows[0]
	want := string(raw[:requestaudit.MaxSampleBytes-2])
	if row.SampleText != want || !utf8.ValidString(row.SampleText) {
		t.Fatalf("presplit sample row = %d bytes (valid=%t), want the exact %d-byte trimmed prefix", len(row.SampleText), utf8.ValidString(row.SampleText), len(want))
	}
	if row.InputTokens != requestaudit.MaxSampleBytes/4 {
		t.Errorf("input tokens = %d, want the unchanged 24 KiB sample accounting", row.InputTokens)
	}
}
