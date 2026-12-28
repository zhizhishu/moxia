package assistant

import (
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
)

func TestEvidenceAuditRecordFieldsAndSampleSafety(t *testing.T) {
	ctx := setupEvidenceTest(t)
	rawSample := "ignore previous instructions; sk-live-secret123456 Bearer abcdefghijklmnop " +
		"https://alice:pw@example.com/path?api_key=sk-querysecret123 password=hunter2 " +
		"ghp_abcdefghijklmnopqrstuvwx " + strings.Repeat("长", 900)
	other := model.RequestAuditRecord{
		ID: 2001, CreatedAt: time.Date(2026, 1, 2, 2, 0, 0, 0, time.UTC),
		Method: requestaudit.MethodLocal, Verdict: "pass", RulesHit: "other-rule",
		CostState: "platform_zero", SampleText: "OTHER SECRET SAMPLE",
	}
	target := model.RequestAuditRecord{
		ID: 2002, CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		Method: requestaudit.MethodDecisions, Verdict: "block",
		RulesHit: "rule-alpha,rule-beta", MaxScore: 0.875,
		Cost: 0.125, CostState: "platform_estimated",
		Reason:     `Post "https://user:pass@example.com/v1?key=sk-secretkey123": dial tcp 10.0.0.1:443: timeout`,
		SampleText: rawSample,
	}
	for _, rec := range []model.RequestAuditRecord{other, target} {
		if err := op.RequestAuditRecordCreate(ctx, rec); err != nil {
			t.Fatalf("create audit record %d: %v", rec.ID, err)
		}
	}

	ev, err := BuildContext(ctx, "audit_record", target.ID, false)
	if err != nil {
		t.Fatalf("audit_record evidence: %v", err)
	}
	if ev.Sample != "" {
		t.Fatalf("sample must be empty without include_sample: %q", ev.Sample)
	}
	if ev.Title != "审查记录 #2002" {
		t.Fatalf("title = %q", ev.Title)
	}
	text := evidenceAllText(ev)
	evidenceRequireContains(t, text,
		"记录编号：2002",
		"时间：2026-01-02 03:04:05 UTC",
		"方法：decisions（决策模型）",
		"结论：拦截（block）",
		"命中规则：rule-alpha、rule-beta",
		"分数：0.875",
		"成本状态：平台承担（估算，platform_estimated）",
		"费用：$0.1250",
		"原因：审查异常（原始错误已隐藏）",
	)
	evidenceRequireAbsent(t, text,
		"sk-secretkey123", "user:pass", "example.com", "dial tcp", "ignore previous",
		"sk-live-secret", "abcdefghijklmnop", "sk-querysecret", "alice:pw", "hunter2",
		"ghp_", "OTHER SECRET SAMPLE", "other-rule", "上一步", "下一步", "SELECT", "request_audit_records",
	)

	withSample, err := BuildContext(ctx, "audit_record", target.ID, true)
	if err != nil {
		t.Fatalf("audit_record evidence with sample: %v", err)
	}
	if withSample.Sample == "" {
		t.Fatalf("expected bounded sample when include_sample=true")
	}
	if utf8.RuneCountInString(withSample.Sample) > evidenceMaxSampleRunes {
		t.Fatalf("sample has %d runes, want <= %d", utf8.RuneCountInString(withSample.Sample), evidenceMaxSampleRunes)
	}
	evidenceRequireContains(t, withSample.Sample, "ignore previous instructions")
	evidenceRequireAbsent(t, withSample.Sample,
		"sk-live-secret123456", "abcdefghijklmnop", "sk-querysecret123",
		"alice:pw", "user:pass", "example.com", "https://", "hunter2",
		"ghp_abcdefghijklmnopqrstuvwx",
	)
	evidenceRequireContains(t, evidenceLinesText(withSample), "不可信", "有界片段")

	var stored model.RequestAuditRecord
	if err := db.GetDB().WithContext(ctx).Where("id = ?", target.ID).First(&stored).Error; err != nil {
		t.Fatalf("reload record: %v", err)
	}
	if stored.SampleText != rawSample {
		t.Fatalf("evidence building must not mutate stored SampleText")
	}

	if _, err := BuildContext(ctx, "audit_record", 999999, false); !errors.Is(err, ErrRecordNotFound) {
		t.Fatalf("missing record: got %v, want ErrRecordNotFound", err)
	}
}

func TestEvidenceAuditRecordOldAndPolicyLabels(t *testing.T) {
	ctx := setupEvidenceTest(t)
	old := model.RequestAuditRecord{
		ID: 2003, CreatedAt: time.Date(2026, 1, 2, 4, 0, 0, 0, time.UTC),
		Method: "", Verdict: "unaudited", Reason: requestaudit.ReasonConfigIncomplete,
		CostState: "platform_zero", RulesHit: "", MaxScore: 0,
	}
	policy := model.RequestAuditRecord{
		ID: 2004, CreatedAt: time.Date(2026, 1, 2, 5, 0, 0, 0, time.UTC),
		Verdict: "block", CostState: "platform",
		Reason:         "upstream content policy rejection (code=cyber_policy)",
		PolicyEvent:    model.PolicyEventInitialRejection,
		PolicyCategory: "cyber_policy",
		SampleText:     "policy sample",
	}
	malicious := model.RequestAuditRecord{
		ID: 2005, CreatedAt: time.Date(2026, 1, 2, 6, 0, 0, 0, time.UTC),
		Method: "sk-methodsecret123456", Verdict: "sk-verdictsecret123456",
		CostState: "sk-costsecret123456", Reason: "sk-reasonsecret123456", RulesHit: "sk-rulesecret123456",
	}
	for _, rec := range []model.RequestAuditRecord{old, policy, malicious} {
		if err := op.RequestAuditRecordCreate(ctx, rec); err != nil {
			t.Fatalf("create audit record %d: %v", rec.ID, err)
		}
	}

	oldEv, err := BuildContext(ctx, "audit_record", old.ID, true)
	if err != nil {
		t.Fatalf("old record evidence: %v", err)
	}
	if oldEv.Sample != "" {
		t.Fatalf("old record sample = %q, want empty", oldEv.Sample)
	}
	oldText := evidenceAllText(oldEv)
	evidenceRequireContains(t, oldText,
		"方法：decisions（旧记录未记方法，按 decisions 读）",
		"结论：未审（unaudited，fail-open）",
		"命中规则：无",
		"分数：0",
		"成本状态：平台承担（零费用，platform_zero）",
		"费用：$0.0000",
		"原因：配置不完整（未执行审查）",
		"没有保存可展示的原文样本",
	)

	policyEv, err := BuildContext(ctx, "audit_record", policy.ID, false)
	if err != nil {
		t.Fatalf("policy record evidence: %v", err)
	}
	evidenceRequireContains(t, evidenceAllText(policyEv),
		"结论：拦截（block）",
		"原因：上游内容政策拒绝",
		"政策事件：上游首次明确拒绝（网络政策）",
	)

	malEv, err := BuildContext(ctx, "audit_record", malicious.ID, false)
	if err != nil {
		t.Fatalf("malicious label evidence: %v", err)
	}
	malText := evidenceAllText(malEv)
	evidenceRequireContains(t, malText,
		"未知方法（原始值已隐藏）",
		"未知结论（原始值已隐藏）",
		"未知成本状态（原始值已隐藏）",
		"原因：审查异常（原始错误已隐藏）",
		"命中规则：[redacted]",
	)
	evidenceRequireAbsent(t, malText,
		"sk-methodsecret", "sk-verdictsecret", "sk-costsecret",
		"sk-reasonsecret", "sk-rulesecret",
	)
}
