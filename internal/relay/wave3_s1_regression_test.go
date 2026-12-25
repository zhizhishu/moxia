package relay

import (
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/price"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// Task 1: race winner truncated stream must not publish half history/turn state,
// while still billing the real delivered usage (matching the serial R2 path).
func TestWave3S1RaceWinnerTruncatedStreamDoesNotPublishHistoryButBillsUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	clearResponsesSessionCacheForTest()
	resetCodexTurnStateStoreForTest()
	t.Cleanup(func() {
		clearResponsesSessionCacheForTest()
		resetCodexTurnStateStoreForTest()
	})
	key, user := seedRelayTestPrincipal(t)
	const modelName = "wave3-s1-race-trunc"
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{Input: 10, Output: 20})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })

	upstream := wave3R2TruncatedChatUpstream(t)
	t.Cleanup(upstream.Close)
	channel := createPathTestChannel(t, ctx, "wave3-s1-race-trunc", outbound.OutboundTypeOpenAIChat, upstream.URL, modelName, func(ch *dbmodel.Channel) {
		ch.RaceMode = true
		ch.RaceKeyConcurrency = 2
		ch.Keys = []dbmodel.ChannelKey{
			{Enabled: true, ChannelKey: "sk-wave3-s1-race-trunc-a"},
			{Enabled: true, ChannelKey: "sk-wave3-s1-race-trunc-b"},
		}
	})
	reloaded, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || reloaded == nil || len(reloaded.Keys) != 2 {
		t.Fatalf("reload channel: %v %#v", err, reloaded)
	}

	headers := map[string]string{
		"Session-Id":            "wave3-s1-race-trunc-session",
		"X-Codex-Turn-Metadata": `{"turn_id":"turn-race-trunc","session_id":"wave3-s1-race-trunc-session"}`,
	}
	rec := wave3P2Post(t, inbound.InboundTypeOpenAIResponse, "/v1/responses",
		`{"model":"`+modelName+`","stream":true,"input":"hi"}`, headers, key.ID, user.ID)
	wire := rec.Body.String()
	if !strings.Contains(wire, `"type":"response.failed"`) || strings.Contains(wire, `"type":"response.completed"`) {
		t.Fatalf("truncated race stream must end in a failure terminal, got %s", wire)
	}
	responseID := wave3R2SSEResponseID(t, wire)
	if _, ok := responsesSessionOwner(responseID); ok {
		t.Fatalf("truncated race stream published session owner for %s", responseID)
	}
	if _, ok := responsesSessionTranscript(responseID, key.ID, user.ID); ok {
		t.Fatalf("truncated race stream published half transcript for %s", responseID)
	}
	codexTurnStateStore.Lock()
	turnStates := len(codexTurnStateStore.items)
	codexTurnStateStore.Unlock()
	if turnStates != 0 {
		t.Fatalf("truncated race stream committed %d turn-state entries", turnStates)
	}

	afterUser, err := op.UserGet(user.ID)
	if err != nil {
		t.Fatalf("reload user: %v", err)
	}
	const wantCost = 1000*10e-6 + 500*20e-6
	if charged := 100 - afterUser.Balance; math.Abs(charged-wantCost) > 1e-9 {
		t.Fatalf("user charged=%v want delivered authoritative usage %v", charged, wantCost)
	}
	afterChannel, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || afterChannel == nil || len(afterChannel.Keys) != 2 {
		t.Fatalf("reload channel: %v %#v", err, afterChannel)
	}
	totalCost := 0.0
	for _, k := range afterChannel.Keys {
		totalCost += k.TotalCost
	}
	if math.Abs(totalCost-wantCost) > 1e-9 {
		t.Fatalf("channel key total cost=%v want %v (keys=%+v)", totalCost, wantCost, afterChannel.Keys)
	}
}

// Task 2: an earlier dispatched failed attempt must keep archive attribution even
// when a later attempt is a local 400 that never reaches upstream.
func TestWave3S1ArchiveKeepsEarlierDispatchedAttemptAfterLocal400(t *testing.T) {
	ctx := setupArchiveRelay(t)
	enableArchive(t)
	key, user := seedRelayTestPrincipal(t)
	const modelName = "wave3-s1-archive-earlier-dispatched"

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"api_error","message":"boom"}}`)
	}))
	t.Cleanup(upstream.Close)
	createPathTestChannel(t, ctx, "wave3-s1-archive-first", outbound.OutboundTypeAnthropic, upstream.URL, modelName, nil)
	override := `{"temperature":0.5}`
	createPathTestChannel(t, ctx, "wave3-s1-archive-local400", outbound.OutboundTypeAnthropic, "http://127.0.0.1:1", modelName, func(ch *dbmodel.Channel) {
		ch.ParamOverride = &override
		ch.Cloak = dbmodel.ChannelCloak{Mode: "never"}
		ch.Priority = 2
	})

	img := fakeImage(t, 2048)
	body := `{"model":"` + modelName + `","max_tokens":16,"messages":[{"role":"user","content":[{"type":"text","text":"hi"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + b64(img) + `"}}]}]}`
	rec := wave3P2Post(t, inbound.InboundTypeAnthropic, "/v1/messages", body,
		map[string]string{"Anthropic-Version": "2026-10-21"}, key.ID, user.ID)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("local 400 final status=%d body=%s", rec.Code, rec.Body.String())
	}
	archiveWaitAll(t)
	if err := op.RelayLogSaveDBTask(ctx); err != nil {
		t.Fatal(err)
	}
	logs := logsByModel(t, modelName)
	if len(logs) != 1 {
		t.Fatalf("logs = %d, want 1", len(logs))
	}
	if len(logs[0].Attempts) < 2 {
		t.Fatalf("expected dispatched failure + local 400 attempts, got %+v", logs[0].Attempts)
	}
	firstAttempt := logs[0].Attempts[0].AttemptNum
	lastAttempt := logs[0].Attempts[len(logs[0].Attempts)-1].AttemptNum
	if firstAttempt <= 0 || lastAttempt == firstAttempt {
		t.Fatalf("unexpected attempts: %+v", logs[0].Attempts)
	}
	view, err := op.RelayLogAttachmentList(ctx, logs[0].ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	all := append(append(append(append([]dbmodel.RelayLogAttachment{}, view.Saved...), view.Pending...), view.Omitted...), view.Unavailable...)
	if len(all) == 0 {
		t.Fatalf("request lost archive attachments: %+v attempts=%+v", view, logs[0].Attempts)
	}
	for _, a := range all {
		if a.Attempt != firstAttempt {
			t.Fatalf("attachment attempt=%d want earlier dispatched attempt=%d (local attempt=%d): %+v attempts=%+v",
				a.Attempt, firstAttempt, lastAttempt, a, logs[0].Attempts)
		}
	}
}

// Task 3: images entry snapshots archive ON/OFF before body read/routing.
func TestWave3S1ImagesArchivePolicySnapshottedAtEntry(t *testing.T) {
	t.Run("off_to_on", func(t *testing.T) {
		ctx := setupArchiveRelay(t)
		if err := op.SettingSetString(dbmodel.SettingKeyRelayLogKeepEnabled, "true"); err != nil {
			t.Fatal(err)
		}
		if err := op.SettingSetString(dbmodel.SettingKeyArchiveAsyncEnabled, "false"); err != nil {
			t.Fatal(err)
		}
		const modelName = "wave3-s1-images-off-to-on"
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"created":1,"data":[{"url":"https://upstream.example/a.png"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`)
		}))
		t.Cleanup(upstream.Close)
		createPathTestChannel(t, ctx, "wave3-s1-images-off-to-on", outbound.OutboundTypeOpenAIChat, upstream.URL, modelName, nil)
		img := fakeImage(t, 2048)
		body := `{"model":"` + modelName + `","prompt":"hi","image":"data:image/png;base64,` + b64(img) + `"}`
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		req := httptest.NewRequest(http.MethodPost, "/v1/images/edits", &r4FlipBody{
			r: strings.NewReader(body),
			flip: func() {
				_ = op.SettingSetString(dbmodel.SettingKeyArchiveAsyncEnabled, "true")
			},
		})
		req.Header.Set("Content-Type", "application/json")
		c.Request = req
		c.Set("api_key_id", 0)
		c.Set("user_id", 0)
		c.Set("request_ip", "127.0.0.1")
		ImagesHandler("/images/edits", c)
		if rec.Code != http.StatusOK {
			t.Fatalf("request failed: %d %s", rec.Code, rec.Body.String())
		}
		archiveWaitAll(t)
		if err := op.RelayLogSaveDBTask(ctx); err != nil {
			t.Fatal(err)
		}
		logs := logsByModel(t, modelName)
		if len(logs) != 1 {
			t.Fatalf("logs = %d", len(logs))
		}
		if strings.Contains(logs[0].RequestContent, "[image pending: attachment") {
			t.Fatalf("OFF-at-entry images request was retrofitted: %.300s", logs[0].RequestContent)
		}
		view, err := op.RelayLogAttachmentList(ctx, logs[0].ID, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(view.Saved)+len(view.Pending)+len(view.Omitted)+len(view.Unavailable) != 0 {
			t.Fatalf("OFF-at-entry images request created archive rows: %+v", view)
		}
	})

	t.Run("on_to_off", func(t *testing.T) {
		ctx := setupArchiveRelay(t)
		enableArchive(t)
		const modelName = "wave3-s1-images-on-to-off"
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"created":1,"data":[{"url":"https://upstream.example/a.png"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`)
		}))
		t.Cleanup(upstream.Close)
		createPathTestChannel(t, ctx, "wave3-s1-images-on-to-off", outbound.OutboundTypeOpenAIChat, upstream.URL, modelName, nil)
		img := fakeImage(t, 2048)
		body := `{"model":"` + modelName + `","prompt":"hi","image":"data:image/png;base64,` + b64(img) + `"}`
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		req := httptest.NewRequest(http.MethodPost, "/v1/images/edits", &r4FlipBody{
			r: strings.NewReader(body),
			flip: func() {
				_ = op.SettingSetString(dbmodel.SettingKeyArchiveAsyncEnabled, "false")
			},
		})
		req.Header.Set("Content-Type", "application/json")
		c.Request = req
		c.Set("api_key_id", 0)
		c.Set("user_id", 0)
		c.Set("request_ip", "127.0.0.1")
		ImagesHandler("/images/edits", c)
		if rec.Code != http.StatusOK {
			t.Fatalf("request failed: %d %s", rec.Code, rec.Body.String())
		}
		archiveWaitAll(t)
		if err := op.RelayLogSaveDBTask(ctx); err != nil {
			t.Fatal(err)
		}
		logs := logsByModel(t, modelName)
		if len(logs) != 1 {
			t.Fatalf("logs = %d", len(logs))
		}
		if !strings.Contains(logs[0].RequestContent, "[image pending: attachment") {
			t.Fatalf("ON-at-entry images request lost archive capture: %.300s", logs[0].RequestContent)
		}
		view, err := op.RelayLogAttachmentList(ctx, logs[0].ID, nil)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, rows := range [][]dbmodel.RelayLogAttachment{view.Saved, view.Pending, view.Omitted, view.Unavailable} {
			for _, a := range rows {
				if a.Field == "request_content" && a.Hash == sha(img) {
					found = true
				}
			}
		}
		if !found {
			t.Fatalf("ON-at-entry images request lost request attachment: %+v", view)
		}
	})
}

// Task 3: raw protocol entry snapshots archive ON/OFF before body read/routing.
func TestWave3S1RawProtocolArchivePolicySnapshottedAtEntry(t *testing.T) {
	t.Run("off_to_on", func(t *testing.T) {
		ctx := setupArchiveRelay(t)
		if err := op.SettingSetString(dbmodel.SettingKeyRelayLogKeepEnabled, "true"); err != nil {
			t.Fatal(err)
		}
		if err := op.SettingSetString(dbmodel.SettingKeyArchiveAsyncEnabled, "false"); err != nil {
			t.Fatal(err)
		}
		const modelName = "wave3-s1-raw-off-to-on"
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"results":[],"usage":{"prompt_tokens":1,"total_tokens":1}}`)
		}))
		t.Cleanup(upstream.Close)
		createRawProtocolGroup(t, ctx, upstream.URL, modelName, modelName, "wave3-s1-raw-off-to-on-key")
		img := fakeImage(t, 1500)
		body := `{"model":"` + modelName + `","image":"data:image/png;base64,` + b64(img) + `"}`
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		req := httptest.NewRequest(http.MethodPost, "/v1/rerank", &r4FlipBody{
			r: strings.NewReader(body),
			flip: func() {
				_ = op.SettingSetString(dbmodel.SettingKeyArchiveAsyncEnabled, "true")
			},
		})
		req.Header.Set("Content-Type", "application/json")
		c.Request = req
		c.Set("api_key_id", 0)
		c.Set("user_id", 0)
		c.Set("request_ip", "127.0.0.1")
		RawProtocolHandler(RawProtocolOptions{Endpoint: "/rerank", Name: "rerank"}, c)
		if rec.Code != http.StatusOK {
			t.Fatalf("request failed: %d %s", rec.Code, rec.Body.String())
		}
		archiveWaitAll(t)
		if err := op.RelayLogSaveDBTask(ctx); err != nil {
			t.Fatal(err)
		}
		logs := logsByModel(t, modelName)
		if len(logs) != 1 {
			t.Fatalf("logs = %d", len(logs))
		}
		if strings.Contains(logs[0].RequestContent, "[image pending: attachment") {
			t.Fatalf("OFF-at-entry raw request was retrofitted: %.300s", logs[0].RequestContent)
		}
		view, err := op.RelayLogAttachmentList(ctx, logs[0].ID, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(view.Saved)+len(view.Pending)+len(view.Omitted)+len(view.Unavailable) != 0 {
			t.Fatalf("OFF-at-entry raw request created archive rows: %+v", view)
		}
	})

	t.Run("on_to_off", func(t *testing.T) {
		ctx := setupArchiveRelay(t)
		enableArchive(t)
		const modelName = "wave3-s1-raw-on-to-off"
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"results":[],"usage":{"prompt_tokens":1,"total_tokens":1}}`)
		}))
		t.Cleanup(upstream.Close)
		createRawProtocolGroup(t, ctx, upstream.URL, modelName, modelName, "wave3-s1-raw-on-to-off-key")
		img := fakeImage(t, 1500)
		body := `{"model":"` + modelName + `","image":"data:image/png;base64,` + b64(img) + `"}`
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		req := httptest.NewRequest(http.MethodPost, "/v1/rerank", &r4FlipBody{
			r: strings.NewReader(body),
			flip: func() {
				_ = op.SettingSetString(dbmodel.SettingKeyArchiveAsyncEnabled, "false")
			},
		})
		req.Header.Set("Content-Type", "application/json")
		c.Request = req
		c.Set("api_key_id", 0)
		c.Set("user_id", 0)
		c.Set("request_ip", "127.0.0.1")
		RawProtocolHandler(RawProtocolOptions{Endpoint: "/rerank", Name: "rerank"}, c)
		if rec.Code != http.StatusOK {
			t.Fatalf("request failed: %d %s", rec.Code, rec.Body.String())
		}
		archiveWaitAll(t)
		if err := op.RelayLogSaveDBTask(ctx); err != nil {
			t.Fatal(err)
		}
		logs := logsByModel(t, modelName)
		if len(logs) != 1 {
			t.Fatalf("logs = %d", len(logs))
		}
		if !strings.Contains(logs[0].RequestContent, "[image pending: attachment") {
			t.Fatalf("ON-at-entry raw request lost archive capture: %.300s", logs[0].RequestContent)
		}
		view, err := op.RelayLogAttachmentList(ctx, logs[0].ID, nil)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, rows := range [][]dbmodel.RelayLogAttachment{view.Saved, view.Pending, view.Omitted, view.Unavailable} {
			for _, a := range rows {
				if a.Field == "request_content" && a.Hash == sha(img) {
					found = true
				}
			}
		}
		if !found {
			t.Fatalf("ON-at-entry raw request lost request attachment: %+v", view)
		}
	})
}

// Task 4: images success must use the credential-generation-fenced success
// commit, and sticky writes must be gated by the same verdict.
func TestWave3S1ImagesSuccessRespectsCredentialGeneration(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	balancer.ResetRuntimeTelemetry()
	const modelName = "wave3-s1-images-gen"
	arrived := make(chan struct{})
	release := make(chan struct{})
	var arrivedOnce sync.Once
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		arrivedOnce.Do(func() { close(arrived) })
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"created":1,"data":[{"url":"https://upstream.example/a.png"}],"usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7}}`)
	}))
	t.Cleanup(upstream.Close)
	ch := createPathTestChannel(t, ctx, "wave3-s1-images-gen", outbound.OutboundTypeOpenAIChat, upstream.URL, modelName, nil)
	t.Cleanup(func() { balancer.ResetScoped(ch.ID, 0, ""); balancer.ResetRuntimeTelemetry() })
	loaded, err := op.ChannelGet(ch.ID, ctx)
	if err != nil || loaded == nil || len(loaded.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, loaded)
	}
	oldKey := loaded.Keys[0]

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations",
		strings.NewReader(`{"model":"`+modelName+`","prompt":"hi","n":1,"response_format":"url"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Session-Id", "wave3-s1-images-gen-session")
	c.Request = req
	c.Set("api_key_id", 0)
	c.Set("user_id", 0)
	c.Set("request_ip", "127.0.0.1")
	done := make(chan struct{})
	go func() {
		defer close(done)
		ImagesHandler("/images/generations", c)
	}()
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("images request never reached upstream")
	}

	rev := loaded.ConfigRevision
	nextMaterial := "sk-wave3-s1-images-gen-B"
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

	close(release)
	<-done
	if rec.Code != http.StatusOK {
		t.Fatalf("images request failed: %d %s", rec.Code, rec.Body.String())
	}
	if tripped, _ := balancer.IsTripped(ch.ID, newKey.ID, modelName); !tripped {
		t.Fatal("late old-key images 2xx cleared new generation breaker")
	}
	if snap := balancer.SnapshotKeyRuntime(ch.ID, newKey.ID, modelName); snap.CooldownRemainingMs <= 0 || snap.RequestFailed == 0 {
		t.Fatalf("late old-key images 2xx cleared new generation cooldown: before=%+v after=%+v", preSnap, snap)
	}
	sessionKey := deriveClientSessionInfo(req.Header, nil).Key
	if sticky := balancer.GetStickyWithSessionKey(0, modelName, sessionKey, time.Minute); sticky != nil {
		t.Fatalf("late old-key images 2xx wrote sticky: %+v", sticky)
	}
}

// Task 4: raw protocol success must use the credential-generation-fenced success
// commit, and sticky writes must be gated by the same verdict.
func TestWave3S1RawProtocolSuccessRespectsCredentialGeneration(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	balancer.ResetRuntimeTelemetry()
	const modelName = "wave3-s1-raw-gen"
	arrived := make(chan struct{})
	release := make(chan struct{})
	var arrivedOnce sync.Once
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		arrivedOnce.Do(func() { close(arrived) })
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"results":[],"usage":{"prompt_tokens":1,"total_tokens":1}}`)
	}))
	t.Cleanup(upstream.Close)
	ch := createRawProtocolGroup(t, ctx, upstream.URL, modelName, modelName, "sk-wave3-s1-raw-gen-A")
	t.Cleanup(func() { balancer.ResetScoped(ch.ID, 0, ""); balancer.ResetRuntimeTelemetry() })
	loaded, err := op.ChannelGet(ch.ID, ctx)
	if err != nil || loaded == nil || len(loaded.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, loaded)
	}
	oldKey := loaded.Keys[0]

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/rerank",
		strings.NewReader(`{"model":"`+modelName+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Session-Id", "wave3-s1-raw-gen-session")
	c.Request = req
	c.Set("api_key_id", 0)
	c.Set("user_id", 0)
	c.Set("request_ip", "127.0.0.1")
	done := make(chan struct{})
	go func() {
		defer close(done)
		RawProtocolHandler(RawProtocolOptions{Endpoint: "/rerank", Name: "rerank"}, c)
	}()
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("raw request never reached upstream")
	}

	rev := loaded.ConfigRevision
	nextMaterial := "sk-wave3-s1-raw-gen-B"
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

	close(release)
	<-done
	if rec.Code != http.StatusOK {
		t.Fatalf("raw request failed: %d %s", rec.Code, rec.Body.String())
	}
	if tripped, _ := balancer.IsTripped(ch.ID, newKey.ID, modelName); !tripped {
		t.Fatal("late old-key raw 2xx cleared new generation breaker")
	}
	if snap := balancer.SnapshotKeyRuntime(ch.ID, newKey.ID, modelName); snap.CooldownRemainingMs <= 0 || snap.RequestFailed == 0 {
		t.Fatalf("late old-key raw 2xx cleared new generation cooldown: before=%+v after=%+v", preSnap, snap)
	}
	sessionKey := deriveClientSessionInfo(req.Header, nil).Key
	if sticky := balancer.GetStickyWithSessionKey(0, modelName, sessionKey, time.Minute); sticky != nil {
		t.Fatalf("late old-key raw 2xx wrote sticky: %+v", sticky)
	}
}
