package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/server/resp"
)

func TestRequestAuditRecordFilterHTTP(t *testing.T) {
	setupSettingAuthTestDB(t)
	engine := gin.New()
	engine.GET("/records", listRequestAuditRecords)
	engine.GET("/cost", requestAuditCost)
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}
	for _, query := range []string{"method=bad", "verdict=bad", "method=%20", "method=local&verdict=warning"} {
		w := get("/records?" + query)
		var result resp.ResponseStruct
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != http.StatusBadRequest || result.Message != resp.ErrInvalidParam {
			t.Errorf("%s: status=%d body=%s", query, w.Code, w.Body)
		}
	}

	now := time.Now().UTC()
	yesterday := now.AddDate(0, 0, -1)
	rows := []model.RequestAuditRecord{
		{CreatedAt: now, Method: "reply_local", Verdict: "block"},
		{CreatedAt: now, Method: "decisions", Verdict: "pass", Called: true, Cost: 0.25},
		{CreatedAt: yesterday, Method: "decisions", Verdict: "block", Called: true, Cost: 0.125},
		{CreatedAt: yesterday, Method: "reply_local", Verdict: "block"},
	}
	if err := db.GetDB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	var records struct {
		Data requestAuditRecordListResponse `json:"data"`
	}
	decodeAuditLegacyResponse(t, get("/records?method=decisions&verdict=abnormal"), &records)
	if records.Data.Total != 1 || len(records.Data.Items) != 1 || records.Data.Items[0].ID != rows[2].ID {
		t.Fatalf("filtered records: %+v", records.Data)
	}
	var costs struct {
		Data struct {
			Cards map[string]float64 `json:"cards"`
		} `json:"data"`
	}
	decodeAuditLegacyResponse(t, get("/cost?days=7"), &costs)
	if c := costs.Data.Cards; c["reply_guard_blocks"] != 2 || c["decisions_cost"] != 0.375 || c["cost"] != c["decisions_cost"] {
		t.Fatalf("cost cards: %+v", c)
	}
}
