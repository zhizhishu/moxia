package relay

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func wave3S2RotateAndProtect(ctx context.Context, channelID int, modelName, nextMaterial string) (dbmodel.Channel, dbmodel.ChannelKey, error) {
	loaded, err := op.ChannelGet(channelID, ctx)
	if err != nil {
		return dbmodel.Channel{}, dbmodel.ChannelKey{}, err
	}
	rev := loaded.ConfigRevision
	rotated, err := op.ChannelUpdate(&dbmodel.ChannelUpdateRequest{
		ID: channelID, ExpectedRevision: &rev,
		KeysToUpdate: []dbmodel.ChannelKeyUpdateRequest{{ID: loaded.Keys[0].ID, ChannelKey: &nextMaterial}},
	}, ctx)
	if err != nil {
		return dbmodel.Channel{}, dbmodel.ChannelKey{}, err
	}
	newKey := rotated.Keys[0]
	up503 := newUpstreamError(503, []byte(`{"error":{"message":"temporarily busy"}}`))
	for range 10 {
		recordObservedFailureHealth(channelID, newKey, modelName, 503, time.Second, up503)
	}
	up429 := newUpstreamError(429, []byte(`{"error":{"message":"rate limited"}}`))
	recordObservedProtection(rotated, newKey.ID, 1, "s2-live", modelName, "", "", 429, up429, time.Second, newKey)
	return *rotated, newKey, nil
}

func wave3S2AssertNewGenerationProtected(t *testing.T, channelID int, key dbmodel.ChannelKey, modelName string) {
	t.Helper()
	if tripped, _ := balancer.IsTrippedScoped(channelID, key.ID, modelName, "", ""); !tripped {
		t.Fatal("late old-key success cleared new generation breaker")
	}
	if snap := balancer.SnapshotKeyRuntime(channelID, key.ID, modelName); snap.RequestFailed == 0 || snap.CooldownRemainingMs <= 0 {
		t.Fatalf("late old-key success cleared new generation runtime protection: %+v", snap)
	}
}

func TestWave3S2RecordProtectionObservedSerializesWithCredentialCommit(t *testing.T) {
	ctx := setupRelayChannelGateDB(t)
	balancer.ResetRuntimeTelemetry()
	const modelName = "wave3-s2-boundary-model"
	ch := dbmodel.Channel{
		Name: "wave3-s2-boundary", Type: outbound.OutboundTypeOpenAIChat, Enabled: true, Model: modelName,
		Keys: []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "wave3-s2-boundary-A"}},
	}
	if err := op.ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	t.Cleanup(func() {
		balancer.ResetScoped(ch.ID, 0, "")
		balancer.ResetRuntimeTelemetry()
	})
	loaded, err := op.ChannelGet(ch.ID, ctx)
	if err != nil || len(loaded.Keys) != 1 {
		t.Fatalf("load channel: %v %#v", err, loaded)
	}
	key := loaded.Keys[0]
	up429 := newUpstreamError(429, []byte(`{"error":{"message":"rate limited"}}`))

	unlock := op.LockChannelCredentialCommit()
	done := make(chan struct{})
	go func() {
		recordProtection(loaded, key.ID, 1, "s2-session", modelName, "chat", "", 429, up429, time.Second, key)
		close(done)
	}()
	select {
	case <-done:
		unlock()
		t.Fatal("observed recordProtection bypassed the credential commit boundary")
	case <-time.After(100 * time.Millisecond):
	}
	unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("watchdog: observed recordProtection did not finish")
	}
}

func TestWave3S2RaceLoserStaleKeyCannotTouchNewGenerationProtection(t *testing.T) {
	ctx := setupRelayChannelGateDB(t)
	balancer.ResetRuntimeTelemetry()
	const modelName = "wave3-s2-race-loser-model"
	ch := dbmodel.Channel{
		Name: "wave3-s2-race-loser", Type: outbound.OutboundTypeOpenAIChat, Enabled: true, Model: modelName,
		Keys: []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "wave3-s2-race-A"}},
	}
	if err := op.ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	t.Cleanup(func() {
		balancer.ResetScoped(ch.ID, 0, "")
		balancer.ResetRuntimeTelemetry()
	})
	loaded, err := op.ChannelGet(ch.ID, ctx)
	if err != nil || len(loaded.Keys) != 1 {
		t.Fatalf("load channel: %v %#v", err, loaded)
	}
	oldKey := loaded.Keys[0]
	_, newKey, err := wave3S2RotateAndProtect(ctx, ch.ID, modelName, "wave3-s2-race-B")
	if err != nil {
		t.Fatalf("rotate/protect: %v", err)
	}
	group := dbmodel.Group{
		Mode: dbmodel.GroupModeFailover,
		Items: []dbmodel.GroupItem{{
			ChannelID: ch.ID, ModelName: modelName,
		}},
	}
	iter := balancer.NewIteratorWithSession(group, 1, modelName, "s2", false)
	if !iter.Next() {
		t.Fatal("precondition: iterator has no candidate")
	}
	parentReq := &relayRequest{
		iter:             iter,
		apiKeyID:         1,
		clientSessionKey: "s2",
	}
	up503 := newUpstreamError(503, []byte(`{"error":{"message":"temporarily busy"}}`))
	results := []racerResult{{
		channel:      loaded,
		key:          oldKey,
		runtimeModel: modelName,
		statusCode:   503,
		err:          up503,
		duration:     time.Second,
	}}
	recordLoserResults(parentReq, "chat", results, nil)
	wave3S2AssertNewGenerationProtected(t, ch.ID, newKey, modelName)
}

func TestWave3S2VideosLateOldKeySuccessCannotClearNewGenerationProtection(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	balancer.ResetRuntimeTelemetry()
	const modelName = "wave3-s2-videos-model"
	protectDone := make(chan error, 1)
	var channelID int
	var once sync.Once
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() {
			_, _, err := wave3S2RotateAndProtect(ctx, channelID, modelName, "wave3-s2-videos-B")
			protectDone <- err
		})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"vid_s2_1","status":"queued"}`))
	}))
	t.Cleanup(upstream.Close)

	ch := dbmodel.Channel{
		Name: "wave3-s2-videos", Type: outbound.OutboundTypeOpenAIChat, Enabled: true, Model: modelName,
		BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "wave3-s2-videos-A"}},
	}
	if err := op.ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	channelID = ch.ID
	t.Cleanup(func() {
		balancer.ResetScoped(ch.ID, 0, "")
		balancer.ResetRuntimeTelemetry()
	})

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/videos", strings.NewReader(`{"model":"`+modelName+`","prompt":"x"}`))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set("api_key_id", 0)
	c.Set("user_id", videoTestOwnerUserID)
	c.Set("request_ip", "127.0.0.1")
	VideosHandler(c)
	if rec.Code != http.StatusOK {
		t.Fatalf("video create status=%d body=%s", rec.Code, rec.Body.String())
	}
	if err := <-protectDone; err != nil {
		t.Fatalf("rotate/protect: %v", err)
	}
	rotated, err := op.ChannelGet(ch.ID, ctx)
	if err != nil || len(rotated.Keys) != 1 {
		t.Fatalf("load rotated channel: %v %#v", err, rotated)
	}
	wave3S2AssertNewGenerationProtected(t, ch.ID, rotated.Keys[0], modelName)
}

func TestWave3S2MidjourneyLateOldKeySuccessCannotClearNewGenerationProtection(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	balancer.ResetRuntimeTelemetry()
	resetMJMemory(t)
	const modelName = "mj_imagine"
	protectDone := make(chan error, 1)
	var channelID int
	var once sync.Once
	up := newFakeMJ(t, func(w http.ResponseWriter, r *http.Request, call mjCall) {
		once.Do(func() {
			_, _, err := wave3S2RotateAndProtect(ctx, channelID, modelName, "wave3-s2-mj-B")
			protectDone <- err
		})
		_, _ = w.Write([]byte(`{"code":1,"description":"提交成功","result":"s2-mj-1","properties":{"discordInstanceId":"x"}}`))
	})
	ch := createMJChannel(t, ctx, "wave3-s2-mj", up.srv.URL, []string{"wave3-s2-mj-A"}, modelName, 1, outbound.OutboundTypeOpenAIChat)
	channelID = ch.ID
	t.Cleanup(func() {
		balancer.ResetScoped(ch.ID, 0, "")
		balancer.ResetRuntimeTelemetry()
	})
	rec := mjSubmit(MidjourneyModeImagine, `{"prompt":"x"}`, 0, 0)
	if rec.Code != http.StatusOK {
		t.Fatalf("mj submit status=%d body=%s", rec.Code, rec.Body.String())
	}
	if err := <-protectDone; err != nil {
		t.Fatalf("rotate/protect: %v", err)
	}
	rotated, err := op.ChannelGet(ch.ID, ctx)
	if err != nil || len(rotated.Keys) != 1 {
		t.Fatalf("load rotated channel: %v %#v", err, rotated)
	}
	wave3S2AssertNewGenerationProtected(t, ch.ID, rotated.Keys[0], modelName)
}

func TestWave3S2GrokRealtimeLateOldKeySuccessCannotClearNewGenerationProtection(t *testing.T) {
	ctx := setupRelayErrorDB(t)
	balancer.ResetRuntimeTelemetry()
	const modelName = "grok-voice-latest"
	rtLogs := newRealtimeLogWatcher(t, ctx)
	t.Cleanup(func() { _ = op.RelayLogClear(context.Background(), nil) })
	protectDone := make(chan error, 1)
	var channelID int
	var once sync.Once
	upstream := newFakeRealtimeUpstream(t, 0,
		func(conn *websocket.Conn) {
			once.Do(func() {
				_, _, err := wave3S2RotateAndProtect(ctx, channelID, modelName, "wave3-s2-rt-B")
				protectDone <- err
			})
			_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"session.created","session":{"id":"s2"}}`))
		}, nil)
	ch := createRawProtocolGroup(t, ctx, upstream.srv.URL, modelName, modelName, "wave3-s2-rt-A")
	channelID = ch.ID
	t.Cleanup(func() {
		balancer.ResetScoped(ch.ID, 0, "")
		balancer.ResetRuntimeTelemetry()
	})
	gw := newRealtimeGateway(t, 0)
	dialer := websocket.Dialer{Subprotocols: []string{"realtime"}}
	client, resp, err := dialer.Dial(realtimeWSURL(gw, ""), nil)
	if err != nil {
		t.Fatalf("dial gateway: %v (resp=%v)", err, resp)
	}
	_ = client.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, _, err := client.ReadMessage(); err != nil {
		_ = client.Close()
		t.Fatalf("read session.created: %v", err)
	}
	if err := <-protectDone; err != nil {
		_ = client.Close()
		t.Fatalf("rotate/protect: %v", err)
	}
	_ = client.Close()
	rtLogs.next(t)
	rotated, err := op.ChannelGet(ch.ID, ctx)
	if err != nil || len(rotated.Keys) != 1 {
		t.Fatalf("load rotated channel: %v %#v", err, rotated)
	}
	wave3S2AssertNewGenerationProtected(t, ch.ID, rotated.Keys[0], modelName)
}

func TestWave3S2ImageTaskLateOldKeySuccessCannotClearNewGenerationProtection(t *testing.T) {
	ctx := setupRelayErrorDB(t)
	balancer.ResetRuntimeTelemetry()
	t.Cleanup(func() { _ = op.RelayLogClear(context.Background(), nil) })
	const modelName = "wave3-s2-async-image-model"
	ch := dbmodel.Channel{
		Name: "wave3-s2-async-image", Type: outbound.OutboundTypeOpenAIChat, Enabled: true, Model: modelName,
		Keys: []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "wave3-s2-async-A"}},
	}
	if err := op.ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	t.Cleanup(func() {
		balancer.ResetScoped(ch.ID, 0, "")
		balancer.ResetRuntimeTelemetry()
	})
	oldChannel, err := op.ChannelGet(ch.ID, ctx)
	if err != nil || len(oldChannel.Keys) != 1 {
		t.Fatalf("load channel: %v %#v", err, oldChannel)
	}
	task := dbmodel.ImageTask{
		TaskID: "s2-async-task", OwnerUserID: 0, OwnerTokenID: 0,
		ChannelID: ch.ID, ChannelKeyID: oldChannel.Keys[0].ID,
		Model: modelName, RequestModel: modelName,
		Endpoint:    dbmodel.ImageTaskEndpointGenerations,
		RequestBody: `{"model":"` + modelName + `","prompt":"x"}`,
	}
	oldTaskLog := NewImageTaskLog(task)
	oldTaskLog.SetChannel(oldChannel)
	oldTaskLog.BeginUpstream()
	oldTaskLog.BeginDispatch()
	oldTaskLog.EndUpstream()

	rotated, newKey, err := wave3S2RotateAndProtect(ctx, ch.ID, modelName, "wave3-s2-async-B")
	if err != nil {
		t.Fatalf("rotate/protect: %v", err)
	}
	stop := balancer.ProtectionState(ch.ID)
	if stop.State != dbmodel.ChannelProtectionRiskStop {
		t.Fatal("fixture did not install a channel risk stop")
	}
	oldTaskLog.Finish(true, http.StatusOK, `{"data":[{"url":"https://example.invalid/a.png"}]}`, "")
	wave3S2AssertNewGenerationProtected(t, ch.ID, newKey, modelName)

	liveTaskLog := NewImageTaskLog(task)
	liveTaskLog.SetChannel(&rotated)
	liveTaskLog.BeginUpstream()
	liveTaskLog.BeginDispatch()
	liveTaskLog.EndUpstream()
	liveTaskLog.Finish(true, http.StatusOK, `{"data":[{"url":"https://example.invalid/a.png"}]}`, "")
	if tripped, _ := balancer.IsTrippedScoped(ch.ID, newKey.ID, modelName, "", ""); tripped {
		t.Fatal("live generation success did not clear breaker")
	}
	if got := balancer.ProtectionState(ch.ID); got.State != stop.State || got.UntilMs != stop.UntilMs || got.Failures != stop.Failures {
		t.Fatal("image completion changed channel risk stop")
	}
	if snap := balancer.SnapshotKeyRuntime(ch.ID, newKey.ID, modelName); snap.CooldownRemainingMs != 0 {
		t.Fatalf("live generation success did not clear cooldown: %+v", snap)
	}
}
