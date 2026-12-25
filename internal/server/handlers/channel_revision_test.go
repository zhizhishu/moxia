package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

func channelRevisionEnvelope(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v body=%s", err, rec.Body.String())
	}
	return body
}

func doChannelPost(t *testing.T, path string, handler gin.HandlerFunc, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.POST(path, handler)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	return rec
}

func TestChannelUpdateRequiresExpectedRevisionAndRejectsStale(t *testing.T) {
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "channel_revision.db"), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeChannelTestDB)
	ch := model.Channel{
		Name: "revision-channel", Type: 0, Enabled: true,
		BaseUrls: []model.BaseUrl{{URL: "http://127.0.0.1:9"}},
		Keys:     []model.ChannelKey{{ChannelKey: "sk-revision", Enabled: true}},
		Model:    "revision-model",
	}
	if err := op.ChannelCreate(&ch, context.Background()); err != nil {
		t.Fatal(err)
	}
	if ch.ConfigRevision != 1 {
		t.Fatalf("new channel revision = %d, want 1", ch.ConfigRevision)
	}

	rec := postChannelUpdate(t, map[string]any{"id": ch.ID, "name": "no-revision"})
	if rec.Code != http.StatusPreconditionRequired {
		t.Fatalf("missing expected_revision = %d body=%s, want 428", rec.Code, rec.Body.String())
	}
	body := channelRevisionEnvelope(t, rec)
	if body["error_code"] != "channel_revision_required" {
		t.Fatalf("missing revision error_code = %v", body["error_code"])
	}

	rec = postChannelUpdate(t, map[string]any{"id": ch.ID, "expected_revision": 1, "name": "revision-channel-2"})
	if rec.Code != http.StatusOK {
		t.Fatalf("valid update = %d body=%s", rec.Code, rec.Body.String())
	}
	okBody := channelRevisionEnvelope(t, rec)
	data, _ := okBody["data"].(map[string]any)
	if data == nil || data["config_revision"] != float64(2) {
		t.Fatalf("success response missing config_revision=2: %v", okBody)
	}

	rec = postChannelUpdate(t, map[string]any{"id": ch.ID, "expected_revision": 1, "name": "stale-overwrite"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale revision = %d body=%s, want 409", rec.Code, rec.Body.String())
	}
	conflictBody := channelRevisionEnvelope(t, rec)
	if conflictBody["error_code"] != "channel_revision_conflict" {
		t.Fatalf("conflict error_code = %v", conflictBody["error_code"])
	}
	stored, err := op.ChannelGet(ch.ID, context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stored.Name != "revision-channel-2" || stored.ConfigRevision != 2 {
		t.Fatalf("stale update changed stored channel: %+v", stored)
	}
}

func TestChannelUpdateConcurrentHTTPRequestsOnlyOneWins(t *testing.T) {
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "channel_revision_race.db"), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeChannelTestDB)
	ch := model.Channel{
		Name: "revision-race", Type: 0, Enabled: true,
		BaseUrls: []model.BaseUrl{{URL: "http://127.0.0.1:9"}},
		Keys:     []model.ChannelKey{{ChannelKey: "sk-race", Enabled: true}},
		Model:    "revision-race-model",
	}
	if err := op.ChannelCreate(&ch, context.Background()); err != nil {
		t.Fatal(err)
	}
	rev := ch.ConfigRevision
	type result struct {
		code int
		body string
	}
	results := make(chan result, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, name := range []string{"revision-race-a", "revision-race-b"} {
		name := name
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			rec := postChannelUpdate(t, map[string]any{"id": ch.ID, "expected_revision": rev, "name": name})
			results <- result{code: rec.Code, body: rec.Body.String()}
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	okCount, conflictCount := 0, 0
	for res := range results {
		switch res.code {
		case http.StatusOK:
			okCount++
		case http.StatusConflict:
			conflictCount++
		default:
			t.Fatalf("unexpected concurrent status %d body=%s", res.code, res.body)
		}
	}
	if okCount != 1 || conflictCount != 1 {
		t.Fatalf("concurrent HTTP updates: ok=%d conflict=%d, want 1/1", okCount, conflictCount)
	}
	stored, err := op.ChannelGet(ch.ID, context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stored.ConfigRevision != 2 {
		t.Fatalf("revision after race = %d, want 2", stored.ConfigRevision)
	}
}

func TestChannelEnableRequiresAndHonorsExpectedRevision(t *testing.T) {
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "channel_enable_revision.db"), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeChannelTestDB)
	ch := model.Channel{
		Name: "enable-revision", Type: 0, Enabled: true,
		BaseUrls: []model.BaseUrl{{URL: "http://127.0.0.1:9"}},
		Keys:     []model.ChannelKey{{ChannelKey: "sk-enable", Enabled: true}},
		Model:    "enable-revision-model",
	}
	if err := op.ChannelCreate(&ch, context.Background()); err != nil {
		t.Fatal(err)
	}
	rec := doChannelPost(t, "/api/v1/channel/enable", enableChannel, map[string]any{"id": ch.ID, "enabled": false})
	if rec.Code != http.StatusPreconditionRequired {
		t.Fatalf("enable without revision = %d body=%s, want 428", rec.Code, rec.Body.String())
	}
	rec = doChannelPost(t, "/api/v1/channel/enable", enableChannel, map[string]any{
		"id": ch.ID, "enabled": false, "expected_revision": ch.ConfigRevision,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("valid enable = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = doChannelPost(t, "/api/v1/channel/enable", enableChannel, map[string]any{
		"id": ch.ID, "enabled": true, "expected_revision": ch.ConfigRevision,
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale enable = %d body=%s, want 409", rec.Code, rec.Body.String())
	}
	body := channelRevisionEnvelope(t, rec)
	if body["error_code"] != "channel_revision_conflict" {
		t.Fatalf("stale enable error_code = %v", body["error_code"])
	}
}
