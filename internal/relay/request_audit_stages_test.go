package relay

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
)

func TestAuditAndDecisionSnapshotsPreserveHealthyValues(t *testing.T) {
	var settings auditSnapshot
	c := settings.resolve(`{"enabled":true,"scope":"global","channel_id":5,"model":"legacy"}`, nil)
	if c == nil || !c.Enabled || c != settings.resolve("{", nil) || c != settings.resolve("null", nil) || c != settings.resolve("", errors.New("read")) {
		t.Fatal("invalid config disabled audit")
	}
	var bases decisionBaseSnapshot
	if withDecisionBase(c, bases.resolve("", nil)) != c {
		t.Fatal("missing base must fall back to request_audit")
	}
	base := bases.resolve(`{"channel_id":8,"model":"shared","timeout_seconds":7}`, nil)
	if bases.resolve("{", nil) != base || bases.resolve("", errors.New("read")) != base {
		t.Fatal("invalid decision base replaced healthy value")
	}
	bound := withDecisionBase(c, base)
	if bound.ChannelID != 8 || bound.Model != "shared" || bound.DecisionTimeout != 7*time.Second || c.ChannelID != 5 || c.Model != "legacy" {
		t.Fatalf("base not applied immutably: %+v", bound)
	}
	if withDecisionBase(c, bases.resolve("", nil)) != c || settings.resolve(`{"enabled":false}`, nil).Enabled {
		t.Fatal("explicit reset ignored")
	}
}

func TestLocalRuleSnapshotReload(t *testing.T) {
	const first = `{"enabled":true,"rules":[{"id":"r","name":"first","action":"warn","literals":["old"]}]}`
	const second = `{"enabled":true,"rules":[{"id":"r","name":"second","action":"block","literals":["new"]}]}`
	var s auditSnapshot
	old := s.resolve(first, nil)
	if old != s.resolve(first, nil) {
		t.Fatal("identical config replaced the snapshot")
	}
	current := s.resolve(second, nil)
	if current == old || s.resolve("{", nil) != current || s.resolve("", errors.New("read")) != current {
		t.Fatal("snapshot replacement or retention failed")
	}
	a := requestaudit.NewAuditor(nil, nil)
	check := func(cfg *requestaudit.Config, sample, name string, blocked bool) {
		t.Helper()
		out := a.Audit(t.Context(), cfg, 0, "", []byte(sample))
		if out.Blocked != blocked || name == "" && len(out.Findings) != 0 ||
			name != "" && (len(out.Findings) != 1 || out.Findings[0].Name != name) {
			t.Fatalf("%q: got %+v, want %q/%t", sample, out, name, blocked)
		}
	}
	check(old, "OLD", "first", false)
	check(old, "NEW", "", false)
	check(current, "OLD", "", false)
	check(current, "NEW", "second", true)
}

func TestObservedStagesStoreTheirOwnSample(t *testing.T) {
	recorder := captureAuditRecords(t)
	useAuditHookMocks(t, auditHookDecisions(.95), auditHookModeration(true))
	cfg := auditHookConfig(requestaudit.Rule{ID: "fixture", Enabled: true, Instructions: "Rate fixture.", Action: "block", Threshold: .8, Literals: []string{"current"}})
	cfg.Local.Mode, cfg.OpenAI.Mode = "observe", "observe"
	p := newRequestAuditPlan(cfg, 42)
	m := &RelayMetrics{LogID: 51}
	m.bindAuditLogs(p, nil)
	const body = `{"messages":[{"role":"system","content":"context"},{"role":"user","content":"earlier"},{"role":"user","content":"current"}]}`
	if !p.blocksChannel(t.Context(), 7, auditSampleOf([]byte(body))) || len(recorder.rows) != 3 {
		t.Fatalf("records: %+v", recorder.rows)
	}
	for i, want := range []string{body, "current", "earlier\n\ncurrent"} {
		row := recorder.rows[i]
		if row.RelayLogID != 51 || row.SampleText != want || i < 2 && row.Verdict != "observe" || i == 2 && row.Verdict != "block" {
			t.Fatalf("stage %d: %+v", i, row)
		}
	}
}

func TestLocalAndPolicyBlocksLinkExactlyOneLogAndReturnSuccessSlot(t *testing.T) {
	f := newAuditRelayFixture(t, auditRelayModerationReply(auditRelayPass), 0.1)
	f.addBusiness(t, http.StatusOK)
	ctx := t.Context()
	user := seedRequestLimitUser(t, ctx)
	key := seedRequestLimitKey(t, ctx, user.ID, "sk-moxia-audit-fixture")
	setReservationLimit(t, 1)
	raw, err := json.Marshal(f.config)
	if err != nil {
		t.Fatal(err)
	}
	setIdleSetting(t, dbmodel.SettingKeyRequestAudit, string(raw))
	setIdleSetting(t, dbmodel.SettingKeyRelayLogKeepEnabled, "true")
	if err := op.RelayLogClear(ctx, nil); err != nil {
		t.Fatal(err)
	}
	const path = "/v1/chat/completions"
	router := newReservationRouter(path, inbound.InboundTypeOpenAIChat)
	local := auditRelayChatBody(`"fixture-local-marker"`)
	replay := auditRelayChatBody(`"policy fixture"`)
	plan := loadPolicyReplayPlan(user.ID, key.ID, "application/json", []byte(replay))
	if plan == nil {
		t.Fatal("missing digest")
	}
	requestaudit.PolicyReplay.Mark(user.ID, plan.digest, "content_policy", key.ID, http.StatusForbidden)

	// 第二笔能进来说明第一笔的友好 200 没有消耗唯一的成功名额。
	for i, body := range []string{local, replay} {
		rec := runReservationRequest(router, ctx, path, key.APIKey, "", body)
		if rec.Code != []int{http.StatusOK, http.StatusForbidden}[i] {
			t.Fatalf("request %d: %d %s", i, rec.Code, rec.Body)
		}
		logs, err := op.RelayLogList(ctx, nil, nil, 1, 10, nil)
		if err != nil || len(logs) != i+1 {
			t.Fatalf("logs %d: %v", len(logs), err)
		}
		rows, total, err := op.RequestAuditRecordList(ctx, op.RequestAuditRecordListFilter{})
		if err != nil || total != int64(i+1) || len(rows) != i+1 {
			t.Fatalf("rows: %+v %v", rows, err)
		}
		row := rows[0]
		if row.RelayLogID == 0 || i == 1 && row.PolicyEvent != dbmodel.PolicyEventReplayBlocked {
			t.Fatalf("audit row: %+v", row)
		}
		log, err := op.RelayLogGetByID(ctx, row.RelayLogID, nil)
		if err != nil || log == nil || log.ID != row.RelayLogID || log.ChannelId != 0 || log.TotalAttempts != 0 || log.Cost != 0 || len(log.Attempts) != 0 || log.ErrorCode != dbmodel.RelayLogErrorCodeRequestAuditBlocked {
			t.Fatalf("log: %+v %v", log, err)
		}
		reason := "local:" + f.config.Rules[0].ID
		if i == 1 {
			reason = "policy:replay"
		}
		if log.ErrorStrategy != "local_request_audit;reason="+reason+";upstream_forwarded=false" {
			t.Fatalf("strategy: %s", log.ErrorStrategy)
		}
		summary, err := json.Marshal(op.RelayLogUserSummary(*log))
		if err != nil || strings.Contains(string(summary), reason) || strings.Contains(string(summary), f.config.Rules[0].ID) {
			t.Fatalf("public summary: %s", summary)
		}
	}
	f.assertCalls(t, [3]int32{})
	found := 0
	for _, s := range GetRequestStateSnapshotForUser(user.ID, false) {
		if s.Model == auditRelayBusinessModel && s.Status == "blocked" {
			found++
		}
	}
	if found < 2 {
		t.Fatalf("blocked traces: %d", found)
	}
}

func TestStandaloneReplyGuardRespectsScope(t *testing.T) {
	var settings auditSnapshot
	cfg := settings.resolve(`{"enabled":false,"scope":"channels","plan_ids":[2],"exclude_channel_ids":[8],
		"reply_guard":{"enabled":true,"standalone":true,"rules":[{"id":"test","enabled":true,"keywords":["guard"],"skip_models":["safe-*"]}]}}`, nil)
	if cfg == nil || cfg.AuditsTarget(2, 7) || replyGuardFor(cfg, 2, 7) == nil ||
		replyGuardFor(cfg, 3, 7) != nil || replyGuardFor(cfg, 2, 8) != nil {
		t.Fatal("standalone must only bypass the master switch")
	}
	guard := replyGuardFor(cfg, 2, 7)
	for kind, body := range map[string]string{
		"application/json":  `{"model":"other","choices":[{"message":{"content":"guard"}}]}`,
		"text/event-stream": replyGuardChatEvent("gu") + replyGuardChatFinalEvent("ard"),
	} {
		w, _, rec, _ := replyGuardTestWriter(t, inbound.InboundTypeOpenAIChat, kind, 200, guard)
		w.meta.requestModel = "SAFE-test"
		replyGuardWrite(t, w, body)
		if _, err := w.finish(200, nil); err != nil || rec.Body.String() != body {
			t.Fatalf("skip_models did not use the request model: %q, %v", rec.Body.String(), err)
		}
	}
	off := *cfg
	off.Scope = requestaudit.ScopeOff
	if replyGuardFor(&off, 2, 7) != nil {
		t.Fatal("standalone bypassed disabled scope")
	}
	if replyGuardFor(settings.resolve(`{"enabled":false,"scope":"global","reply_guard":{"enabled":true,"rules":[{"id":"x","keywords":["hit"],"enabled":true}]}}`, nil), 2, 7) != nil {
		t.Fatal("legacy guard ignored disabled master switch")
	}
}
