package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/middleware"
)

// Cancel after replay starts, not on the initial SSE heartbeat.
type logSourceRecorder struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
}

func (r logSourceRecorder) SetWriteDeadline(time.Time) error { return nil }

func (r logSourceRecorder) Flush() {
	r.ResponseRecorder.Flush()
	if strings.Contains(r.Body.String(), "data: ") {
		r.cancel()
	}
}

func TestLogRequestSourceHandlers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	if err := db.InitDB("sqlite", t.TempDir()+"/scope.db", false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := op.InitCache(); err != nil {
		t.Fatal(err)
	}
	if err := op.RelayLogClear(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if err := db.GetDB().Create(&model.User{ID: 7, Username: "stream-filter-user", Role: model.UserRoleUser, Status: model.UserStatusActive}).Error; err != nil {
		t.Fatal(err)
	}
	source := "mcp"
	rows := []model.RelayLog{
		{ID: 9001, Time: 9001, UserID: 7, RequestModelName: "rest-only"},
		{ID: 9002, Time: 9002, UserID: 7, RequestModelName: "mcp-only", RequestSource: &source},
		{ID: 9003, Time: 9003, UserID: 8, RequestModelName: "other-owner", RequestSource: &source},
	}
	if err := db.GetDB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	call := func(h gin.HandlerFunc, query string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/log/test?user_id=8&"+query, nil)
		middleware.SetCurrentUser(c, model.User{ID: 7, Role: model.UserRoleUser})
		h(c)
		if rec.Code != http.StatusOK {
			t.Fatalf("query=%q status=%d body=%s", query, rec.Code, rec.Body)
		}
		return rec.Body.String()
	}
	for _, tc := range []struct {
		query string
		count int64
	}{
		{"request_source=%20McP%20", 1},
		{"request_source=bad", 0},
		{"request_source=", 2},
	} {
		for _, fn := range []gin.HandlerFunc{listLog, listLogModelFacets, exportLog} {
			body := call(fn, tc.query)
			if strings.Contains(body, "other-owner") || strings.Contains(body, "rest-only") != (tc.count == 2) ||
				strings.Contains(body, "mcp-only") != (tc.count > 0) {
				t.Fatalf("query=%q unexpected rows: %s", tc.query, body)
			}
		}
		var count struct{ Data model.RelayLogSeverityCounts }
		body := call(countLog, tc.query)
		if err := json.Unmarshal([]byte(body), &count); err != nil || count.Data.Total != tc.count {
			t.Fatalf("query=%q counts=%s (%v)", tc.query, body, err)
		}
	}
	if body := call(exportLog, "request_source=mcp&format=ndjson"); !strings.Contains(body, "mcp-only") || strings.Contains(body, "rest-only") || strings.Contains(body, "other-owner") {
		t.Fatalf("NDJSON: %s", body)
	}
	for _, onToken := range []bool{true, false} {
		tokenQuery, streamQuery := "", "&request_source=mcp"
		if onToken {
			tokenQuery, streamQuery = "request_source=%20MCP%20", ""
		}
		var minted struct{ Data struct{ Token string } }
		if err := json.Unmarshal([]byte(call(getStreamToken, tokenQuery)), &minted); err != nil {
			t.Fatal(err)
		}
		token := minted.Data.Token
		scope, ok := op.RelayLogStreamTokenVerify(token)
		if !ok || scope.UserID != 7 || (scope.RequestSource == "mcp") != onToken {
			t.Fatalf("wrong stream scope: %+v", scope)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		rec := logSourceRecorder{httptest.NewRecorder(), cancel}
		c, _ := gin.CreateTestContext(rec)
		path := "/api/v1/log/stream?since_id=9000&token=" + token + streamQuery
		c.Request = httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx)
		streamLog(c)
		cancel()
		if body := rec.Body.String(); strings.Count(body, "data: ") != 1 || !strings.Contains(body, "mcp-only") {
			t.Fatalf("token filter=%v replay=%s", onToken, body)
		}
	}
}
