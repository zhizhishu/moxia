package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func TestMediaTaskRelayImageVisibility(t *testing.T) {
	setupVideoTaskHandlerTestDB(t)
	hash := strings.Repeat("a", 64)
	placeholder := "[image: image/png, 7KB, id=" + hash + "]"
	logs := []model.RelayLog{
		{ID: 41, UserID: 7, Time: 410, ImageCount: 2, ResponseContent: placeholder},
		{ID: 42, UserID: 7, Time: 420, ImageCount: 1, ResponseContent: `{"images":["` + placeholder + `","https://cdn.example/a.png?a=1\u0026b=2"]}`},
		{ID: 43, UserID: 7, Time: 430, ImageCount: 1, Error: "failed", ResponseContent: placeholder},
		{ID: 44, UserID: 8, Time: 440, ImageCount: 1, ResponseContent: "![other](https://cdn.example/other.jpg)"},
	}
	if err := db.GetDB().Create(&logs).Error; err != nil {
		t.Fatal(err)
	}
	list := func(role model.UserRole, query string) []mediaTaskListItem {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/media-task/list?type=image"+query, nil)
		c.Set("user_id", 7)
		c.Set("user", model.User{Role: role})
		listMediaTasks(c)
		var result struct {
			Data mediaTaskListResponse `json:"data"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatalf("status=%d body=%s", w.Code, w.Body)
		}
		if role != model.UserRoleAdmin && strings.Contains(w.Body.String(), hash) {
			t.Fatal("administrator image hash leaked")
		}
		return result.Data.Items
	}
	member := list(model.UserRoleUser, "&user_id=8")
	if len(member) != 3 || member[0].ResultURL != "" || member[1].ResultURL != "https://cdn.example/a.png?a=1&b=2" || member[2].ResultURL != "" {
		t.Fatalf("member: %#v", member)
	}
	admin := list(model.UserRoleAdmin, "&user_id=7")
	if len(admin) != 3 || admin[0].ResultURL != "" || admin[1].ResultURL != member[1].ResultURL {
		t.Fatalf("admin: %#v", admin)
	}
	row := admin[2]
	if row.Source != "relay_log" || row.RelayLogID != 41 || row.TaskID != "log-41" || row.ImageCount != 2 || row.ResultURL != "/api/v1/log/image/"+hash {
		t.Fatalf("admin preview: %#v", row)
	}
	all := list(model.UserRoleAdmin, "")
	if len(all) != 4 || all[0].ResultURL != "https://cdn.example/other.jpg" {
		t.Fatalf("all users: %#v", all)
	}
}

func TestRelayImagePreviewPrefersImageSlotsOverDocs(t *testing.T) {
	for content, want := range map[string]string{
		`{"help":"https://docs.example/help","data":[{"url":"https://cdn.example/t?sig=1"}]}`:  "https://cdn.example/t?sig=1",
		`{"choices":[{"delta":{"content":[{"image_url":{"url":"https://cdn.example/f"}}]}}]}`:  "https://cdn.example/f",
		"see https://docs.example/help ![preview](https://cdn.example/signed)":                 "https://cdn.example/signed",
		"see https://docs.example/help https://cdn.example/a.webp?v=1":                         "https://cdn.example/a.webp?v=1",
		`{"images":["https://user:pass@cdn.example/1.png","https://host/api/v1/log/image/2"]}`: "",
	} {
		if got := relayImageResultURL(content, false); got != want {
			t.Errorf("%q: got %q want %q", content, got, want)
		}
	}
}
