package relay

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
)

func TestMediaWireModelScope(t *testing.T) {
	ctx := setupRelayChannelGateDB(t)
	const wire = "media-B"
	var images, videos, polls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/v1/videos/vid_alias_fixture" {
			polls.Add(1)
			_, _ = w.Write([]byte(`{"id":"vid_alias_fixture","status":"completed"}`))
			return
		}
		var req struct{ Model, Prompt string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Model != wire || req.Prompt != "a lake" {
			t.Errorf("wrong wire request: %+v %v", req, err)
		}
		switch r.URL.Path {
		case "/v1/images/generations":
			images.Add(1)
			_, _ = w.Write([]byte(`{"created":123,"data":[{"url":"https://upstream.example/image.png"}],"usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7}}`))
		case "/v1/videos":
			videos.Add(1)
			_, _ = w.Write([]byte(`{"id":"vid_alias_fixture","status":"queued"}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	ch := createRawProtocolChannelWithModel(t, ctx, "media-alias", server.URL, []string{"media-key"},
		"media-B,media-C", map[string]string{"Media-A": wire, wire: "media-C"})
	t.Cleanup(func() { balancer.ResetChannel(ch.ID) })
	const body = `{"model":"media-a","prompt":"a lake"}`
	rec, c := mappingTestRequest("/v1/images/generations", body)
	ImagesHandler("/images/generations", c)
	if rec.Code != 200 || images.Load() != 1 {
		t.Fatalf("images %d: %s", rec.Code, rec.Body.String())
	}
	rec, c = mappingTestRequest("/v1/videos", body)
	c.Set("user_id", videoTestOwnerUserID)
	VideosHandler(c)
	if rec.Code != 200 || videos.Load() != 1 {
		t.Fatalf("video %d: %s", rec.Code, rec.Body.String())
	}
	entry, ok := videoTaskOwner("vid_alias_fixture")
	if !ok || entry.model != wire || entry.channelID != ch.ID {
		t.Fatal("video lost its creation-time model")
	}
	rec = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(rec)
	c.Params = gin.Params{{Key: "id", Value: "vid_alias_fixture"}}
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/videos/vid_alias_fixture", nil)
	c.Set("user_id", videoTestOwnerUserID)
	VideoPollHandler(c)
	if rec.Code != 200 || polls.Load() != 1 {
		t.Fatalf("poll %d: %s", rec.Code, rec.Body.String())
	}

	group, err := op.GroupGetEnabledMap("media-a", ctx)
	if err != nil || len(group.Items) != 1 || !group.Items[0].UpstreamResolved {
		t.Fatal("expected one frozen media candidate", err)
	}
	// Rebuilding a one-item retry iterator must never feed B back as a new alias.
	candidate := group.Items[0]
	for range 2 {
		it := balancer.NewIterator(dbmodel.Group{Items: []dbmodel.GroupItem{candidate}}, 0, "media-a")
		_, _, got, found, _ := pickImageTaskChannel(it, ctx)
		if !found || got != wire || it.Item().ModelName != wire {
			t.Fatal("async replay scope", got)
		}
	}
	for range 12 {
		balancer.RecordFailureWithStatus(ch.ID, ch.Keys[0].ID, wire, http.StatusServiceUnavailable)
	}
	for _, item := range []dbmodel.GroupItem{candidate, {ChannelID: ch.ID, ModelName: "media-a"}} {
		it := balancer.NewIterator(dbmodel.Group{Items: []dbmodel.GroupItem{item}}, 0, "media-a")
		_, _, _, found, _ := pickImageTaskChannel(it, ctx)
		if found || len(it.Attempts()) != 1 || it.Attempts()[0].ModelName != wire || it.Attempts()[0].Status != dbmodel.AttemptCircuitBreak {
			t.Fatal("async selection missed the B-only breaker", it.Attempts())
		}
	}
	target, err := grokRealtimeTargetURL(&ch, wireModelForItem(&ch, candidate), url.Values{"model": {"media-a"}, "conversation_id": {"fixture"}})
	u, parseErr := url.Parse(target)
	if err != nil || parseErr != nil || u.Query().Get("model") != wire || u.Query().Get("conversation_id") != "fixture" {
		t.Fatal("realtime query", target, err, parseErr)
	}
}

func TestMappingMidjourneyPinnedAction(t *testing.T) {
	ctx := setupRelayChannelGateDB(t)
	resetMJMemory(t)
	owner := newFakeMJ(t, func(w http.ResponseWriter, r *http.Request, call mjCall) {
		if call.path == "/mj/submit/imagine" {
			_, _ = w.Write([]byte(`{"code":1,"result":"alias-origin"}`))
		} else {
			_, _ = w.Write([]byte(`{"code":1,"result":"alias-child"}`))
		}
	})
	ch := createRawProtocolChannelWithModel(t, ctx, "mj-mapped", owner.srv.URL, []string{"owner-key"},
		"imagine-B,upscale-B,wrong-C", map[string]string{
			"MJ_IMAGINE": "imagine-B", "imagine-B": "wrong-C",
			"MJ_UPSCALE": "upscale-B", "upscale-B": "wrong-C",
		})
	if rec := mjSubmit(MidjourneyModeImagine, `{"prompt":"a lake"}`, 0, 3); rec.Code != 200 {
		t.Fatal(rec.Body.String())
	}
	if rec := mjSubmit(MidjourneyModeChange, `{"taskId":"alias-origin","action":"UPSCALE","index":1}`, 0, 3); rec.Code != 200 {
		t.Fatal(rec.Body.String())
	}
	for id, want := range map[string]string{"alias-origin": "imagine-B", "alias-child": "upscale-B"} {
		got, ok := midjourneyTaskOwner(ctx, id)
		if !ok || got.model != want || got.channelID != ch.ID {
			t.Fatalf("owner %s: model=%s channel=%d", id, got.model, got.channelID)
		}
	}
}
