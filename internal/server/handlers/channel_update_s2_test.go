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
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"gorm.io/gorm"
)

func TestWave3S2ChannelUpdateDoesNotClearNewGenerationProtection(t *testing.T) {
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "channel_update_s2.db"), false); err != nil {
		t.Fatalf("init db: %v", err)
	}
	t.Cleanup(closeChannelTestDB)
	if err := op.InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	ctx := context.Background()
	const modelName = "wave3-s2-handler-model"
	ch := model.Channel{
		Name: "wave3-s2-handler", Enabled: true, Model: modelName,
		BaseUrls: []model.BaseUrl{{URL: "http://127.0.0.1:9"}},
		Keys:     []model.ChannelKey{{Enabled: true, ChannelKey: "wave3-s2-handler-A"}},
	}
	if err := op.ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	loaded, err := op.ChannelGet(ch.ID, ctx)
	if err != nil || len(loaded.Keys) != 1 {
		t.Fatalf("load channel: %v %#v", err, loaded)
	}
	oldKey := loaded.Keys[0]

	parked := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var releaseOnce sync.Once
	openRelease := func() { releaseOnce.Do(func() { close(release) }) }
	var mu sync.Mutex
	seen := 0
	cbName := "test:s2_handler_update_query_gate"
	err = db.GetDB().Callback().Query().After("gorm:query").Register(cbName, func(tx *gorm.DB) {
		if tx.Statement == nil || tx.Statement.Table != "access_plan_channels" {
			return
		}
		mu.Lock()
		seen++
		n := seen
		mu.Unlock()
		// Query #1 is the handler's pre-update ChannelGet. Query #2 is the
		// post-publication ChannelAccessPlanIDs call inside op.ChannelUpdate.
		if n != 2 {
			return
		}
		once.Do(func() {
			close(parked)
			<-release
		})
	})
	if err != nil {
		t.Fatalf("register query gate: %v", err)
	}
	t.Cleanup(func() {
		openRelease()
		channelBackgroundJobs.Wait()
		_ = db.GetDB().Callback().Query().Remove(cbName)
		balancer.ResetChannel(ch.ID)
	})

	raw, err := json.Marshal(map[string]any{
		"id":                ch.ID,
		"expected_revision": loaded.ConfigRevision,
		"keys_to_update": []map[string]any{{
			"id": oldKey.ID, "channel_key": "wave3-s2-handler-B",
		}},
	})
	if err != nil {
		t.Fatalf("marshal update: %v", err)
	}
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.POST("/api/v1/channel/update", updateChannel)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/channel/update", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		engine.ServeHTTP(rec, req)
		close(done)
	}()

	select {
	case <-parked:
	case <-time.After(5 * time.Second):
		openRelease()
		t.Fatal("watchdog: channel update never reached post-publication query")
	}
	rotated, err := op.ChannelGet(ch.ID, ctx)
	if err != nil || len(rotated.Keys) != 1 {
		openRelease()
		t.Fatalf("load rotated channel: %v %#v", err, rotated)
	}
	newKey := rotated.Keys[0]
	if newKey.ChannelKey != "wave3-s2-handler-B" || newKey.CredentialGeneration == oldKey.CredentialGeneration {
		openRelease()
		t.Fatalf("update did not publish new generation: old=%+v new=%+v", oldKey, newKey)
	}
	balancer.ApplyHold(ch.ID, newKey.ID, modelName, model.CircuitRuleScopeModel, time.Hour, "s2-new-gen-hold")
	if tripped, _ := balancer.IsTrippedScoped(ch.ID, newKey.ID, modelName, "", ""); !tripped {
		openRelease()
		t.Fatal("precondition: new generation hold not installed")
	}
	openRelease()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("watchdog: channel update did not finish")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("channel update status=%d body=%s", rec.Code, rec.Body.String())
	}
	if tripped, _ := balancer.IsTrippedScoped(ch.ID, newKey.ID, modelName, "", ""); !tripped {
		t.Fatal("post-publish handler reset cleared new generation protection")
	}
}
