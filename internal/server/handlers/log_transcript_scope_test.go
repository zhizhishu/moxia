package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/middleware"
)

func TestHistoricalTranscriptViewsByRoleAndFilter(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := context.Background()
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "transcripts.db"), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := op.InitCache(); err != nil {
		t.Fatal(err)
	}
	if err := op.RelayLogClear(ctx, nil); err != nil {
		t.Fatal(err)
	}
	const owner, adminID, archivedKey = 171, 181, 9271
	const userText = "sk-SYNTHETIC-012345 AWS AKIAABCDEFGHIJKLMNOP Bearer user-fixture"
	const channelKey = "synthetic-operator-value-test-only"
	channel := model.Channel{Name: "transcript-fixture", Keys: []model.ChannelKey{{ChannelKey: channelKey}}}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = op.ChannelDel(channel.ID, ctx) })
	users := []model.User{
		{ID: owner, Username: "test-owner", Role: model.UserRoleUser, Status: model.UserStatusActive},
		{ID: adminID, Username: "test-admin", Role: model.UserRoleAdmin, Status: model.UserStatusActive},
	}
	if err := db.GetDB().Create(&users).Error; err != nil {
		t.Fatal(err)
	}
	rows := []model.RelayLog{
		{
			ID: 81001, Time: 12345, UserID: owner, APIKeyID: archivedKey,
			RequestContent:      userText + " " + channelKey,
			UpstreamRequestBody: `{"tools":[{"arguments":"` + channelKey + `"}]}`,
			ResponseContent:     "reply " + userText + " " + channelKey,
			DebugInfo: &model.RelayLogDebugInfo{Calls: []model.RelayLogDebugCall{{
				Status: 502, ErrorBody: "error document " + channelKey,
			}}},
		},
		{ID: 81002, Time: 12345, UserID: owner + 1, APIKeyID: archivedKey + 1, RequestContent: "other-user-secret", RequestModelName: "other-only-model"},
	}
	if err := db.GetDB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	call := func(h gin.HandlerFunc, who model.User, id, query string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/?"+query, nil)
		c.Params = gin.Params{{Key: "id", Value: id}}
		middleware.SetCurrentUser(c, who)
		h(c)
		return rec
	}
	const filters = "user_id=171&api_key_id=9271"
	for _, tc := range []struct {
		h     gin.HandlerFunc
		query string
		full  bool
	}{
		{listLog, filters, false}, {getLog, filters, true}, {exportLog, filters, false},
		{exportLog, filters + "&format=ndjson&include_content=1", true},
	} {
		for i, who := range users {
			r := call(tc.h, who, "81001", tc.query)
			body := r.Body.String()
			full := tc.full && i == 1
			if r.Code != 200 || !strings.Contains(body, "81001") || strings.Contains(body, "other-only-model") ||
				strings.Contains(body, channelKey) != full || strings.Contains(body, "error document "+channelKey) != full ||
				strings.Contains(body, userText) != full || strings.Contains(body, "reply "+userText) != full {
				t.Fatalf("wrong role/content for case %s/%d: status %d", tc.query, i, r.Code)
			}
		}
	}
	for _, query := range []string{"user_id=0", "api_key_id=-1", "api_key_id=abc"} {
		if call(listLog, users[1], "81001", query).Code != http.StatusBadRequest {
			t.Fatalf("invalid filter silently widened: %q", query)
		}
	}
	if call(getLog, users[0], "81002", "user_id=172&api_key_id=9272").Code != http.StatusNotFound {
		t.Fatal("user obtained another owner's detail")
	}
	if call(getLog, users[1], "81001", "user_id=171&api_key_id="+strconv.Itoa(archivedKey+1)).Code != http.StatusNotFound {
		t.Fatal("detail ignored archived key filter")
	}
	var stored model.RelayLog
	if err := db.GetDB().First(&stored, rows[0].ID).Error; err != nil || stored.ResponseContent != rows[0].ResponseContent {
		t.Fatal("a read modified historical evidence")
	}
	r := call(getLog, users[1], "81001", filters)
	var detail struct{ Data model.RelayLog }
	if err := json.Unmarshal(r.Body.Bytes(), &detail); err != nil || detail.Data.RequestContent != rows[0].RequestContent ||
		detail.Data.ResponseContent != rows[0].ResponseContent || detail.Data.UpstreamRequestBody != rows[0].UpstreamRequestBody ||
		detail.Data.DebugInfo == nil || len(detail.Data.DebugInfo.Calls) != 1 ||
		detail.Data.DebugInfo.Calls[0].ErrorBody != rows[0].DebugInfo.Calls[0].ErrorBody {
		t.Fatal("admin detail rewrote the stored transcript or failure document")
	}
}
