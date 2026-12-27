package relay

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// Task 1: a late old-key 2xx must still add its observed output tokens to the
// channel TPM window, while the generation fence keeps it from clearing the
// replacement key's health/protection state.
func TestWave3S1U2LateOldKeySuccessStillRecordsChannelTPMOutput(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	balancer.ResetRuntimeTelemetry()
	t.Cleanup(func() {
		balancer.ResetRuntimeTelemetry()
		balancer.ResetChannelGates()
	})
	key, user := seedRelayTestPrincipal(t)
	const modelName = "wave3-u2-late-old-tpm"

	arrived := make(chan struct{})
	release := make(chan struct{})
	var arrivedOnce sync.Once
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		arrivedOnce.Do(func() { close(arrived) })
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"c1","object":"chat.completion","created":1,"model":"`+modelName+`","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":7,"total_tokens":17}}`)
	}))
	t.Cleanup(upstream.Close)
	ch := createPathTestChannel(t, ctx, "wave3-u2-late-old-tpm", outbound.OutboundTypeOpenAIChat, upstream.URL, modelName, nil)
	t.Cleanup(func() { balancer.ResetScoped(ch.ID, 0, "") })
	loaded, err := op.ChannelGet(ch.ID, ctx)
	if err != nil || loaded == nil || len(loaded.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, loaded)
	}
	oldKey := loaded.Keys[0]

	headers := map[string]string{"Session-Id": "wave3-u2-late-old-tpm-session"}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- wave3P2Post(t, inbound.InboundTypeOpenAIChat, "/v1/chat/completions",
			`{"model":"`+modelName+`","messages":[{"role":"user","content":"hi"}]}`,
			headers, key.ID, user.ID)
	}()
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("request never reached upstream")
	}

	rev := loaded.ConfigRevision
	nextMaterial := "sk-wave3-u2-late-old-tpm-B"
	rotated, err := op.ChannelUpdate(&dbmodel.ChannelUpdateRequest{
		ID: ch.ID, ExpectedRevision: &rev,
		KeysToUpdate: []dbmodel.ChannelKeyUpdateRequest{{ID: oldKey.ID, ChannelKey: &nextMaterial}},
	}, ctx)
	if err != nil {
		close(release)
		t.Fatalf("rotate key: %v", err)
	}
	newKey := rotated.Keys[0]
	if newKey.CredentialGeneration == oldKey.CredentialGeneration {
		close(release)
		t.Fatalf("rotation did not advance generation: old=%+v new=%+v", oldKey, newKey)
	}
	up429 := newUpstreamError(429, []byte(`{"error":{"message":"rate limited"}}`))
	recordObservedProtection(rotated, newKey.ID, 1, "live-session", modelName, "", "", 429, up429, time.Second, newKey)
	for range 10 {
		recordObservedFailureHealth(ch.ID, newKey, modelName, 429, time.Second, up429)
	}
	if tripped, _ := balancer.IsTripped(ch.ID, newKey.ID, modelName); !tripped {
		close(release)
		t.Fatal("precondition: new generation breaker not tripped")
	}
	preSnap := balancer.SnapshotKeyRuntime(ch.ID, newKey.ID, modelName)
	if preSnap.CooldownRemainingMs <= 0 || preSnap.RequestFailed == 0 {
		close(release)
		t.Fatalf("precondition: new generation runtime protection missing: %+v", preSnap)
	}
	beforeTPM := balancer.ChannelGateCurrentTPM(ch.ID)

	close(release)
	rec := <-done
	if rec.Code != http.StatusOK {
		t.Fatalf("late old-key response failed: %d %s", rec.Code, rec.Body.String())
	}
	if got := balancer.ChannelGateCurrentTPM(ch.ID) - beforeTPM; got != 7 {
		t.Fatalf("late old-key success TPM output delta = %d, want 7", got)
	}
	if tripped, _ := balancer.IsTripped(ch.ID, newKey.ID, modelName); !tripped {
		t.Fatal("late old-key success cleared new generation breaker")
	}
	if snap := balancer.SnapshotKeyRuntime(ch.ID, newKey.ID, modelName); snap.CooldownRemainingMs <= 0 || snap.RequestFailed == 0 {
		t.Fatalf("late old-key success cleared new generation runtime protection: before=%+v after=%+v", preSnap, snap)
	}
	sessionKey := deriveClientSessionInfo(http.Header{"Session-Id": {"wave3-u2-late-old-tpm-session"}}, nil).Key
	if sticky := balancer.GetStickyWithSessionKey(key.ID, modelName, sessionKey, time.Minute); sticky != nil {
		t.Fatalf("late old-key success wrote sticky: %+v", sticky)
	}
}

// Task 2: deleting a channel must retire its old credential generation's
// breaker/runtime/protection state so a same-ID replacement starts clean and a
// late old request cannot write protection into the new entity.
func TestWave3S2U2ChannelDeleteRetiresOldCredentialHealth(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	balancer.ResetRuntimeTelemetry()
	t.Cleanup(func() {
		balancer.ResetRuntimeTelemetry()
		balancer.ResetChannelGates()
	})
	const modelName = "wave3-u2-delete-retire"
	ch := dbmodel.Channel{
		Name: "wave3-u2-delete-retire", Type: outbound.OutboundTypeOpenAIChat,
		Enabled: true, Model: modelName,
		Keys: []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "wave3-u2-delete-A"}},
	}
	if err := op.ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	loaded, err := op.ChannelGet(ch.ID, ctx)
	if err != nil || loaded == nil || len(loaded.Keys) != 1 {
		t.Fatalf("load channel: %v %#v", err, loaded)
	}
	oldKey := loaded.Keys[0]
	up503 := newUpstreamError(503, []byte(`{"error":{"message":"temporarily busy"}}`))
	for range 10 {
		recordObservedFailureHealth(ch.ID, oldKey, modelName, 503, time.Second, up503)
	}
	up429 := newUpstreamError(429, []byte(`{"error":{"message":"rate limited"}}`))
	recordObservedProtection(loaded, oldKey.ID, 1, "old-session", modelName, "chat", "", 429, up429, time.Second, oldKey)
	if tripped, _ := balancer.IsTripped(ch.ID, oldKey.ID, modelName); !tripped {
		t.Fatal("precondition: old key breaker not tripped")
	}
	if state := balancer.ProtectionState(ch.ID); state.State == dbmodel.ChannelProtectionOK {
		t.Fatalf("precondition: old channel protection missing: %+v", state)
	}

	if err := op.ChannelDel(ch.ID, ctx); err != nil {
		t.Fatalf("delete channel: %v", err)
	}
	if tripped, _ := balancer.IsTripped(ch.ID, oldKey.ID, modelName); tripped {
		t.Fatal("deleted channel's old-key breaker survived")
	}
	if tripped, _ := balancer.IsTrippedScoped(ch.ID, oldKey.ID, modelName, "chat", ""); tripped {
		t.Fatal("deleted channel's old-key scoped breaker survived")
	}
	if snap := balancer.SnapshotKeyRuntime(ch.ID, oldKey.ID, modelName); snap.RequestFailed != 0 || snap.CooldownRemainingMs != 0 {
		t.Fatalf("deleted channel's old-key runtime survived: %+v", snap)
	}
	if state := balancer.ProtectionState(ch.ID); state.State != dbmodel.ChannelProtectionOK {
		t.Fatalf("deleted channel's protection survived: %+v", state)
	}

	recreated := dbmodel.Channel{
		ID: ch.ID, Name: "wave3-u2-delete-retire-new", Type: outbound.OutboundTypeOpenAIChat,
		Enabled: true, Model: modelName,
		Keys: []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "wave3-u2-delete-B"}},
	}
	if err := op.ChannelCreate(&recreated, ctx); err != nil {
		t.Fatalf("recreate same-ID channel: %v", err)
	}
	newLoaded, err := op.ChannelGet(ch.ID, ctx)
	if err != nil || newLoaded == nil || len(newLoaded.Keys) != 1 {
		t.Fatalf("load recreated channel: %v %#v", err, newLoaded)
	}
	newKey := newLoaded.Keys[0]
	if state := balancer.ProtectionState(ch.ID); state.State != dbmodel.ChannelProtectionOK {
		t.Fatalf("old protection leaked into recreated channel: %+v", state)
	}
	recordObservedProtection(newLoaded, newKey.ID, 2, "new-session", modelName, "", "", 429, up429, time.Second, newKey)
	for range 10 {
		recordObservedFailureHealth(ch.ID, newKey, modelName, 503, time.Second, up503)
	}
	if tripped, _ := balancer.IsTripped(ch.ID, newKey.ID, modelName); !tripped {
		t.Fatal("precondition: recreated channel new key protection missing")
	}
	newProtection := balancer.ProtectionState(ch.ID)
	if newProtection.State == dbmodel.ChannelProtectionOK {
		t.Fatalf("precondition: recreated channel protection missing: %+v", newProtection)
	}
	// Late old-entity callbacks must not clear or extend the new entity's protection.
	recordObservedFailureHealth(ch.ID, oldKey, modelName, 503, time.Second, up503)
	recordObservedProtection(newLoaded, oldKey.ID, 1, "old-session", modelName, "", "", 429, up429, time.Second, oldKey)
	balancer.RecordObservedSuccess(ch.ID, oldKey.ID, modelName, "chat", "", balancer.AttemptRuntimeMetrics{
		Duration: time.Second, OutputTokens: 10, Stream: true,
	}, 1, "old-session", oldKey)
	if tripped, _ := balancer.IsTripped(ch.ID, newKey.ID, modelName); !tripped {
		t.Fatal("late old-entity callback cleared recreated channel protection")
	}
	if state := balancer.ProtectionState(ch.ID); state.State == dbmodel.ChannelProtectionOK {
		t.Fatalf("late old-entity callback cleared recreated channel protection row: %+v", state)
	}
	if snap := balancer.SnapshotKeyRuntime(ch.ID, newKey.ID, modelName); snap.RequestFailed == 0 || snap.CooldownRemainingMs <= 0 {
		t.Fatalf("late old-entity callback cleared recreated channel runtime: %+v", snap)
	}
}

// Task 3: images/raw archive attribution must use the explicit dispatch marker
// rather than guessing from the recorded error text.
func TestArchiveWave3U2ExplicitDispatchMarkerIgnoresErrorText(t *testing.T) {
	setupArchiveRelay(t)
	enableArchive(t)
	policy := op.ArchivePolicySnapshot()
	if policy == nil || !policy.Enabled {
		t.Fatal("archive policy not enabled")
	}
	t.Run("dispatched_arbitrary_error_text_keeps_attempt", func(t *testing.T) {
		l := &upstreamBodyLog{}
		l.archive = archiveCaptureMeta{
			policy: policy, snapshotted: true,
			dispatchChecked: true, dispatched: true, attempt: 2,
		}
		relayLog := &dbmodel.RelayLog{Attempts: []dbmodel.ChannelAttempt{
			{AttemptNum: 1, ChannelID: 1, Status: dbmodel.AttemptSkipped, Msg: "skipped"},
			{AttemptNum: 2, ChannelID: 1, Status: dbmodel.AttemptFailed, HTTPStatus: 500, Msg: "opaque provider failure text"},
		}}
		if got := archiveAttemptForLog(l, relayLog); got != 2 {
			t.Fatalf("dispatched attempt attribution = %d, want 2", got)
		}
	})
	t.Run("undispatched_looks_like_send_error_stays_zero", func(t *testing.T) {
		l := &upstreamBodyLog{}
		l.archive = archiveCaptureMeta{
			policy: policy, snapshotted: true,
			dispatchChecked: true, dispatched: false,
		}
		relayLog := &dbmodel.RelayLog{Attempts: []dbmodel.ChannelAttempt{
			{AttemptNum: 1, ChannelID: 1, Status: dbmodel.AttemptFailed, HTTPStatus: 0, Msg: "failed to send request: local pre-send failure"},
		}}
		if got := archiveAttemptForLog(l, relayLog); got != 0 {
			t.Fatalf("undispatched attempt attribution = %d, want 0", got)
		}
	})
}

// Task 4a: a race winner that fails after receiving real upstream content must
// attribute archive attachments to that winner attempt, not a loser attempt.
func TestArchiveWave3U2RaceWinnerFailureAttributesWinnerAttempt(t *testing.T) {
	ctx := setupArchiveRelay(t)
	enableArchive(t)
	if err := op.SettingSetInt(dbmodel.SettingKeyUpstreamRequestBodyLog, 1); err != nil {
		t.Fatal(err)
	}
	const modelName = "wave3-u2-race-winner-fail"
	// Both attempts must reach the fixture before the winner can cancel its peer.
	loserArrived := make(chan struct{})
	var once sync.Once
	winner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		select {
		case <-loserArrived:
		case <-time.After(5 * time.Second):
			t.Error("loser racer never reached upstream")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl_u2_trunc\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\""+modelName+"\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"partial\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl_u2_trunc\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\""+modelName+"\",\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5,\"total_tokens\":15}}\n\n")
	}))
	t.Cleanup(winner.Close)
	loser := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		once.Do(func() { close(loserArrived) })
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
			t.Error("winner did not cancel losing attempt")
		}
	}))
	t.Cleanup(loser.Close)

	img := fakeImage(t, 2048)
	channels := []dbmodel.Channel{
		{
			Name: "wave3-u2-race-loser", Type: outbound.OutboundTypeOpenAIChat, Enabled: true,
			BaseUrls: []dbmodel.BaseUrl{{URL: loser.URL}},
			Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "wave3-u2-race-loser-key"}},
			Model:    modelName, Priority: 1, RaceMode: true, RaceKeyConcurrency: 2,
		},
		{
			Name: "wave3-u2-race-winner", Type: outbound.OutboundTypeOpenAIChat, Enabled: true,
			BaseUrls: []dbmodel.BaseUrl{{URL: winner.URL}},
			Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "wave3-u2-race-winner-key"}},
			Model:    modelName, Priority: 1, RaceMode: true, RaceKeyConcurrency: 2,
		},
	}
	for i := range channels {
		if err := op.ChannelCreate(&channels[i], ctx); err != nil {
			t.Fatalf("create race channel: %v", err)
		}
	}
	body := `{"model":"` + modelName + `","stream":true,"messages":[{"role":"user","content":[{"type":"text","text":"go"},{"type":"image_url","image_url":{"url":"data:image/png;base64,` + b64(img) + `"}}]}]}`
	rec, c := archiveChatRequest(t, modelName, "")
	// Replace the request body with a streaming request that carries the image.
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	Handler(inbound.InboundTypeOpenAIChat, c)
	if !strings.Contains(rec.Body.String(), "moxia_upstream_stream_truncated") {
		t.Fatalf("truncated race stream missing failure frame: %d %s", rec.Code, rec.Body.String())
	}
	archiveWaitAll(t)
	if err := op.RelayLogSaveDBTask(ctx); err != nil {
		t.Fatal(err)
	}
	logs := logsByModel(t, modelName)
	if len(logs) != 1 {
		t.Fatalf("logs = %d, want 1", len(logs))
	}
	winnerAttempt := 0
	for _, a := range logs[0].Attempts {
		if a.ChannelID == channels[1].ID && a.Status == dbmodel.AttemptFailed {
			winnerAttempt = a.AttemptNum
		}
	}
	if winnerAttempt <= 0 {
		t.Fatalf("winner failure attempt missing: %+v", logs[0].Attempts)
	}
	view, err := op.RelayLogAttachmentList(ctx, logs[0].ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	all := append(append(append(append([]dbmodel.RelayLogAttachment{}, view.Saved...), view.Pending...), view.Omitted...), view.Unavailable...)
	if len(all) == 0 {
		t.Fatalf("race winner failure lost archive attachments: attempts=%+v", logs[0].Attempts)
	}
	for _, a := range all {
		if a.Attempt != winnerAttempt {
			t.Fatalf("attachment attempt=%d, want winner attempt %d: %+v attempts=%+v", a.Attempt, winnerAttempt, a, logs[0].Attempts)
		}
	}
}
