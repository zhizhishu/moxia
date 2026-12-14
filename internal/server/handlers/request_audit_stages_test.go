package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func TestReviewGuardSaveRejectsInvalidPattern(t *testing.T) {
	setupSettingAuthTestDB(t)
	r := gin.New()
	r.POST("/set", setSetting)
	raw := `{"reply_guard":{"rules":[{"id":"ok","keywords":["sample"]},{"id":"bad","regexes":["(?=x)"]}]}}`
	body, err := json.Marshal(model.Setting{Key: model.SettingKeyRequestAudit, Value: raw})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/set", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "reply_guard.rules[1].pattern") {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
}

func TestAuditLinkedRowsCostStagesAndDecisionCache(t *testing.T) {
	setupSettingAuthTestDB(t)
	r := gin.New()
	r.GET("/records", listRequestAuditRecords)
	r.GET("/cost", requestAuditCost)
	r.DELETE("/decision-cache", clearDecisionCache)
	request := func(method, path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, nil))
		return w
	}
	now := time.Now().UTC()
	rows := []model.RequestAuditRecord{
		{CreatedAt: now, Method: "local", Verdict: "observe", RulesHit: "fixture", RelayLogID: 41},
		{CreatedAt: now, Method: "openai", Verdict: "block", RelayLogID: 41},
		{CreatedAt: now.AddDate(0, 0, -1), Method: "decisions", Verdict: "block", RulesHit: "fixture", RelayLogID: 42},
		{CreatedAt: now.AddDate(0, 0, -8), Method: "local", Verdict: "block", RulesHit: "old", RelayLogID: 43},
		{CreatedAt: now, Method: "reply_local", Verdict: "block"},
		{CreatedAt: now, PolicyEvent: model.PolicyEventReplayBlocked, Verdict: "block"},
	}
	if err := db.GetDB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"-5", "abc", "0"} {
		if w := request("GET", "/records?relay_log_id="+id); w.Code != 400 {
			t.Fatalf("bad id %q: %d", id, w.Code)
		}
	}
	var rec struct {
		Data requestAuditRecordListResponse
	}
	decodeAuditLegacyResponse(t, request("GET", "/records?relay_log_id=41&verdict=observe"), &rec)
	if rec.Data.Total != 1 || len(rec.Data.Items) != 1 || rec.Data.Items[0].RelayLogID != 41 {
		t.Fatalf("linked: %+v", rec.Data)
	}
	var cost struct {
		Data struct {
			Stages map[string]int `json:"blocks_by_stage"`
			Hits   []struct {
				RuleID       string `json:"rule_id"`
				Hits, Blocks int
				Last         time.Time `json:"last_at"`
			} `json:"rule_hits"`
		}
	}
	decodeAuditLegacyResponse(t, request("GET", "/cost?days=30"), &cost)
	for _, name := range []string{"local", "openai", "decisions", "reply", "policy"} {
		if cost.Data.Stages[name] != 1 {
			t.Errorf("%s: %+v", name, cost.Data.Stages)
		}
	}
	hits := cost.Data.Hits
	if len(hits) != 1 || hits[0].RuleID != "fixture" || hits[0].Hits != 2 || hits[0].Blocks != 1 || hits[0].Last.IsZero() {
		t.Fatalf("7-day hits: %+v", hits)
	}
	var cleared struct{ Data struct{ Cleared *int } }
	decodeAuditLegacyResponse(t, request("DELETE", "/decision-cache"), &cleared)
	if cleared.Data.Cleared == nil {
		t.Fatal("missing cleared")
	}
}
