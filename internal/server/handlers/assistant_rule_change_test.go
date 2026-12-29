package handlers

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	adminsetting "github.com/zhizhishu/moxia/internal/admin/setting"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/middleware"
)

const auditFixture = `{"enabled":false,"scope":"global","future_field":{"count":9007199254740993},"rules":[{"id":"one","instructions":"old instruction","action":"warn","threshold":0.85,"targets":{"user_ids":[23]},"extra":[9]},{"id":"second","instructions":"leave alone","enabled":false},{"id":"local","literals":["word"]}]}`

func TestAssistantRuleConfirmationAndNativeVersion(t *testing.T) {
	e := setupUserAdminEnv(t)
	middleware.ResetAuthLimitersForTest()
	t.Cleanup(middleware.ResetAuthLimitersForTest)
	const rules = "/api/v1/assistant/rules"
	const apply = "/api/v1/assistant/rule/apply"
	const history = "/api/v1/request-audit/changes"
	const set = "/api/v1/setting/set"
	const list = "/api/v1/setting/list"
	standard := jwtBearer(t, e.newUser(t, "normal-audit", 0))
	for _, path := range []string{rules, history, apply} {
		method := http.MethodGet
		if path == apply {
			method = http.MethodPost
		}
		for _, who := range []string{"", standard} {
			rec, _ := e.do(t, method, path, who, nil)
			if rec.Code != http.StatusForbidden && rec.Code != http.StatusUnauthorized {
				t.Fatalf("access %s %d", path, rec.Code)
			}
		}
	}
	snapshot := func() op.AuditSettingSnapshot {
		t.Helper()
		rec, raw := e.do(t, "GET", list, e.token, nil)
		var rows []op.AuditSettingSnapshot
		if rec.Code != 200 || json.Unmarshal(raw, &rows) != nil {
			t.Fatalf("list %d", rec.Code)
		}
		for _, s := range rows {
			if s.Key == model.SettingKeyRequestAudit && s.Revision != "" {
				return s
			}
		}
		t.Fatal("no version")
		return op.AuditSettingSnapshot{}
	}
	start := snapshot()
	native := gin.H{"key": "request_audit", "value": auditFixture}
	if rec, _ := e.do(t, "POST", set, e.token, native); rec.Code != 428 {
		t.Fatalf("missing revision %d: %s", rec.Code, rec.Body)
	}
	native["expected_revision"] = start.Revision
	if rec, _ := e.do(t, "POST", set, e.token, native); rec.Code != 200 {
		t.Fatalf("native %d: %s", rec.Code, rec.Body)
	}
	readChoices := func() adminsetting.RuleOptions {
		t.Helper()
		r, data := e.do(t, "GET", rules, e.token, nil)
		var v adminsetting.RuleOptions
		if r.Code != 200 || json.Unmarshal(data, &v) != nil || len(v.Rules) != 2 || !strings.Contains(v.Rules[0].Scope, "23") {
			t.Fatalf("options %d: %s", r.Code, r.Body)
		}
		return v
	}
	prev := readChoices()
	if prev.Revision == start.Revision || prev.Revision != snapshot().Revision {
		t.Fatal("revision inconsistent")
	}
	proposal := func() gin.H {
		return gin.H{"rule_id": "one", "instructions": "new instruction", "password": "password", "revision": prev.Revision, "confirm": true}
	}
	for _, tc := range []struct {
		field string
		value any
		code  int
	}{{"password", "definitely-wrong", 403}, {"confirm", false, 400}, {"action", "block", 400}, {"rule_id", "local", 400}, {"instructions", "  ", 400}, {"revision", start.Revision, 409}} {
		v := proposal()
		v[tc.field] = tc.value
		got, _ := e.do(t, "POST", apply, e.token, v)
		if got.Code != tc.code || strings.Contains(got.Body.String(), "definitely-wrong") {
			t.Fatalf("%s %d", tc.field, got.Code)
		}
	}
	if snapshot().Value != auditFixture {
		t.Fatal("rejected proposal modified original")
	}
	resp, raw := e.do(t, "POST", apply, e.token, proposal())
	var change struct {
		Revision string `json:"revision"`
		ChangeID int    `json:"change_id"`
	}
	if resp.Code != 200 || json.Unmarshal(raw, &change) != nil || change.ChangeID == 0 || change.Revision == prev.Revision || strings.Contains(string(raw), "instruction") {
		t.Fatalf("bad receipt status %d", resp.Code)
	}
	cur := snapshot()
	if cur.Revision != change.Revision {
		t.Fatal("wrong committed version")
	}
	for _, part := range []string{"9007199254740993", `"extra":[9]`, `"threshold":0.85`, `"action":"warn"`, `"user_ids":[23]`, "leave alone", "new instruction"} {
		if !strings.Contains(cur.Value, part) {
			t.Errorf("lost %s", part)
		}
	}
	var changeRow model.AuditSettingChange
	if err := db.GetDB().First(&changeRow, change.ChangeID).Error; err != nil {
		t.Fatal(err)
	}
	changedAt := changeRow.CreatedAt.Add(-time.Hour)
	if err := db.GetDB().Model(&changeRow).Update("created_at", changedAt).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.GetDB().Exec("UPDATE audit_setting_changes SET created_at = ? WHERE id < ?", changeRow.CreatedAt.Add(-2*time.Hour), change.ChangeID).Error; err != nil {
		t.Fatal(err)
	}
	for _, entry := range []struct {
		method, hit, verdict string
		offset               int
	}{{"decisions", "one_two", "pass", -5}, {"decisions", "one,other", "block", 1}, {"openai", "one", "block", 2}, {"decisions", "", "unaudited", 3}} {
		if err := db.GetDB().Create(&model.RequestAuditRecord{Method: entry.method, RulesHit: entry.hit, Verdict: entry.verdict, CreatedAt: changedAt.Add(time.Duration(entry.offset) * time.Second)}).Error; err != nil {
			t.Fatal(err)
		}
	}
	trend, err := op.ObserveAuditChange(e.ctx, uint64(change.ChangeID), time.Now())
	if err != nil || trend.Before.Reviewed != 1 || trend.Before.Hits != 0 || trend.After.Hits != 1 || trend.After.Reviewed != 1 || trend.After.Unaudited != 1 {
		t.Fatalf("trend=%+v err=%v", trend, err)
	}
	if readChoices().Rules[0].Previous != "old instruction" {
		t.Fatal("no undo source")
	}
	if rec, _ := e.do(t, "POST", apply, e.token, proposal()); rec.Code != 409 {
		t.Fatalf("replay status %d", rec.Code)
	}
	if rec, _ := e.do(t, "POST", set, e.token, native); rec.Code != 409 {
		t.Fatalf("stale native status %d", rec.Code)
	}
	undo := proposal()
	undo["revision"] = cur.Revision
	undo["instructions"] = "old instruction"
	if rec, _ := e.do(t, "POST", apply, e.token, undo); rec.Code != 200 {
		t.Fatalf("restore %d", rec.Code)
	}
	if snapshot().Revision == prev.Revision {
		t.Fatal("rollback replayed old version")
	}
	if got, _ := e.do(t, "POST", apply, e.token, proposal()); got.Code != 409 {
		t.Fatalf("ABA status %d", got.Code)
	}
	var rows []model.AuditSettingChange
	if err := db.GetDB().Order("id").Find(&rows).Error; err != nil || len(rows) != 3 || rows[1].PreviousInstructions != "" || rows[2].AdminID != e.admin.ID {
		t.Fatalf("history %d: %v", len(rows), err)
	}
	if res, data := e.do(t, "GET", history, e.token, nil); res.Code != 200 || strings.Contains(string(data), "instruction") || !strings.Contains(string(data), "assistant") {
		t.Fatal("unexpected history")
	}
}

func TestAssistantRuleRejectsTokenOnlyAuth(t *testing.T) {
	e := setupUserAdminEnv(t)
	for _, fn := range []gin.HandlerFunc{assistantEditableRules, assistantApplyRule, auditSettingHistory} {
		g := gin.New()
		g.POST("/check", func(c *gin.Context) {
			middleware.SetCurrentUser(c, e.admin)
			c.Set("auth_method", "admin_token")
			fn(c)
		})
		if rec := assistantRequest(g, "POST", "/check", "", "{}"); rec.Code != 403 {
			t.Fatalf("automation token accepted: %d", rec.Code)
		}
	}
}
