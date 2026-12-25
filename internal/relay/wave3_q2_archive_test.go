package relay

import (
	"context"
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
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func TestImagesResponseCaptureArchiveUsesResponseContentAndDistinctInputOutput(t *testing.T) {
	ctx := setupArchiveRelay(t)
	enableArchive(t)
	policy := op.ArchivePolicySnapshot()
	if policy == nil || !policy.Enabled {
		t.Fatal("archive policy not enabled")
	}
	inImg := fakeImage(t, 3000)
	outImg := fakeImage(t, 4000)
	m := &imagesRelayMetrics{}
	m.upstreamBodyLog.archive = archiveCaptureMeta{
		policy: policy, logID: 777001, snapshotted: true,
	}
	payload := map[string]any{
		"model":  "q2-images",
		"prompt": "edit this",
		"image":  "data:image/png;base64," + b64(inImg),
	}
	m.RequestContent = m.upstreamBodyLog.contentWithImagesField("request_content", func(c *imageCapture) string {
		return buildImagesRequestContentForLogWith(false, nil, payload, c)
	})
	if !strings.Contains(m.RequestContent, "[image pending: attachment 0]") {
		t.Fatalf("request content missing pending placeholder: %.300s", m.RequestContent)
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/edits", nil)
	c.Set(imagesResponseLogKey, m)
	body := `{"data":[{"b64_json":"` + b64(outImg) + `"}],"usage":{"total_tokens":8}}`
	captureImagesResponse(c, []byte(body), nil)
	if !strings.Contains(m.ResponseContent, "[image pending: attachment 0]") || strings.Contains(m.ResponseContent, b64(outImg)[:64]) {
		t.Fatalf("response content not archived as pending: %.300s", m.ResponseContent)
	}
	row := dbmodel.RelayLog{
		ID:              777001,
		Time:            time.Now().Unix(),
		RequestContent:  m.RequestContent,
		ResponseContent: m.ResponseContent,
	}
	m.upstreamBodyLog.applyTo(&row)
	if err := op.RelayLogAdd(ctx, row); err != nil {
		t.Fatal(err)
	}
	archiveWaitAll(t)
	if err := op.RelayLogSaveDBTask(ctx); err != nil {
		t.Fatal(err)
	}
	view, err := op.RelayLogAttachmentList(ctx, row.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Saved) != 2 || len(view.Pending) != 0 || len(view.Omitted) != 0 {
		t.Fatalf("saved attachments = %+v", view)
	}
	byField := map[string]dbmodel.RelayLogAttachment{}
	for _, a := range view.Saved {
		byField[a.Field] = a
	}
	in, okIn := byField["request_content"]
	out, okOut := byField["response_content"]
	if !okIn || !okOut {
		t.Fatalf("input/output fields not separated: %+v", view.Saved)
	}
	if in.Hash != sha(inImg) || out.Hash != sha(outImg) || in.Hash == out.Hash {
		t.Fatalf("wrong attachment hashes: request=%s response=%s", in.Hash, out.Hash)
	}
}

func TestArchiveRetrySkipAttachmentUsesRealDispatchAttempt(t *testing.T) {
	ctx := setupArchiveRelay(t)
	enableArchive(t)
	if err := op.SettingSetInt(dbmodel.SettingKeyUpstreamRequestBodyLog, 1); err != nil {
		t.Fatal(err)
	}
	failUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		http.Error(w, `{"error":{"message":"boom"}}`, http.StatusInternalServerError)
	}))
	t.Cleanup(failUpstream.Close)
	archiveCreateChannel(t, ctx, "q2-skip-fail", "q2-skip-model", failUpstream.URL, 1, false)
	skipCh := dbmodel.Channel{
		Name: "q2-skip-no-key", Type: outbound.OutboundTypeOpenAIChat, Enabled: true,
		BaseUrls: []dbmodel.BaseUrl{{URL: "http://127.0.0.1:1"}},
		Keys:     []dbmodel.ChannelKey{{Enabled: false, ChannelKey: "q2-skip-disabled-key"}},
		Model:    "q2-skip-model", Priority: 2,
	}
	if err := op.ChannelCreate(&skipCh, ctx); err != nil {
		t.Fatalf("create skipped candidate: %v", err)
	}
	img := fakeImage(t, 2048)
	rec, c := archiveChatRequest(t, "q2-skip-model", b64(img))
	Handler(inbound.InboundTypeOpenAIChat, c)
	if rec.Code == http.StatusOK {
		t.Fatalf("request should fail after first dispatch and second skip")
	}
	archiveWaitAll(t)
	if err := op.RelayLogSaveDBTask(ctx); err != nil {
		t.Fatal(err)
	}
	logs := logsByModel(t, "q2-skip-model")
	if len(logs) != 1 {
		t.Fatalf("logs = %d", len(logs))
	}
	if len(logs[0].Attempts) < 2 {
		t.Fatalf("expected failed dispatch + skipped candidate, got %+v", logs[0].Attempts)
	}
	last := logs[0].Attempts[len(logs[0].Attempts)-1]
	if last.Status != dbmodel.AttemptSkipped {
		t.Fatalf("second candidate was not skipped: %+v", logs[0].Attempts)
	}
	view, err := op.RelayLogAttachmentList(ctx, logs[0].ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	all := append(append(append(append([]dbmodel.RelayLogAttachment{}, view.Saved...), view.Pending...), view.Omitted...), view.Unavailable...)
	if len(all) == 0 {
		t.Fatal("missing attachments for failed real dispatch")
	}
	for _, a := range all {
		if a.Attempt != 1 {
			t.Fatalf("attachment used skipped candidate attempt: %+v attempts=%+v", a, logs[0].Attempts)
		}
	}
}

func TestArchiveStagingEvictionRewritesTerminalOmitted(t *testing.T) {
	setupArchiveRelay(t)
	enableArchive(t)
	policy := op.ArchivePolicySnapshot()
	img := fakeImage(t, 2048)

	t.Run("ttl_expired", func(t *testing.T) {
		l := &upstreamBodyLog{archive: archiveCaptureMeta{policy: policy, logID: 888001, snapshotted: true}}
		body := []byte(`{"model":"q2-expire","image":"data:image/png;base64,` + b64(img) + `"}`)
		l.set(body)
		if len(l.upstreamImageHashes) != 1 {
			t.Fatalf("staged hashes = %v", l.upstreamImageHashes)
		}
		id, ok := parseArchiveStageToken(l.upstreamImageHashes[0])
		if !ok {
			t.Fatalf("bad token %q", l.upstreamImageHashes[0])
		}
		archiveStagingMu.Lock()
		if b := archiveStagingBatches[id]; b != nil {
			b.createdAt = time.Now().Add(-archiveStagingBatchTTL - time.Minute)
		}
		archiveStagingMu.Unlock()
		relayLog := &dbmodel.RelayLog{ID: 888001, Time: time.Now().Unix()}
		l.applyTo(relayLog)
		if strings.Contains(relayLog.UpstreamRequestBody, "[image pending:") || !strings.Contains(relayLog.UpstreamRequestBody, "[image omitted:") {
			t.Fatalf("expired placeholder not rewritten: %.300s", relayLog.UpstreamRequestBody)
		}
		if len(relayLog.PendingAttachments) != 1 {
			t.Fatalf("terminal attachment rows = %+v", relayLog.PendingAttachments)
		}
		desc := relayLog.PendingAttachments[0]
		if desc.State != dbmodel.RelayLogAttachmentStateOmitted || desc.Reason != archiveStagingReasonExpired {
			t.Fatalf("expired descriptor = %+v", desc)
		}
		if st := ArchiveCaptureStatsSnapshot(); st.StagingBatches != 0 || st.StagingBytes != 0 {
			t.Fatalf("staging leaked after expiry: %+v", st)
		}
		releaseArchiveStagedForLog(888001)
	})

	t.Run("capacity_evicted", func(t *testing.T) {
		base := archiveStagingBytes.Load()
		meta := archiveCaptureMeta{policy: policy, logID: 888002, snapshotted: true}
		first := &archiveImageCapture{meta: meta, field: "response_content"}
		raw := b64(img)
		ph, reason := first.captureBase64Payload(raw, "image", "image/png", 0)
		if ph == "" || reason != "" {
			t.Fatalf("capture failed: inner=%q reason=%q", ph, reason)
		}
		_, firstTokens := first.commit(ph)
		if len(firstTokens) != 1 {
			t.Fatalf("first tokens = %v", firstTokens)
		}
		if id, ok := parseArchiveStageToken(firstTokens[0]); ok {
			archiveStagingMu.Lock()
			if b := archiveStagingBatches[id]; b != nil {
				b.createdAt = time.Now().Add(-time.Minute)
			}
			archiveStagingMu.Unlock()
		}
		allTokens := append([]string(nil), firstTokens...)
		for i := 1; i < archiveStagingMaxBatches; i++ {
			cap := &archiveImageCapture{meta: meta, field: "response_content"}
			p, r := cap.captureBase64Payload(raw, "image", "image/png", 0)
			if p == "" || r != "" {
				t.Fatalf("capture %d failed: %q %q", i, p, r)
			}
			_, toks := cap.commit(p)
			allTokens = append(allTokens, toks...)
		}
		// One more batch evicts the oldest active batch into bounded terminal state.
		extra := &archiveImageCapture{meta: meta, field: "response_content"}
		p, r := extra.captureBase64Payload(raw, "image", "image/png", 0)
		if p == "" || r != "" {
			t.Fatalf("extra capture failed: %q %q", p, r)
		}
		_, extraTokens := extra.commit(p)
		allTokens = append(allTokens, extraTokens...)
		t.Cleanup(func() { releaseArchiveTokens(allTokens) })
		batch, ok := takeArchiveStagedBatch(firstTokens[0])
		if !ok || batch == nil || len(batch.entries) != 1 {
			t.Fatalf("evicted batch terminal missing: %+v ok=%v", batch, ok)
		}
		if batch.entries[0].state != dbmodel.RelayLogAttachmentStateOmitted || batch.entries[0].reason != archiveStagingReasonEvicted || batch.entries[0].payload != "" {
			t.Fatalf("evicted terminal entry = %+v", batch.entries[0])
		}
		releaseArchiveTokens(allTokens)
		if got := archiveStagingBytes.Load(); got != base {
			t.Fatalf("staging bytes leaked after eviction cleanup: got=%d base=%d", got, base)
		}
	})
}

func TestArchiveCaptureReservesBeforeCopy(t *testing.T) {
	setupArchiveRelay(t)
	enableArchive(t)
	policy := op.ArchivePolicySnapshot()
	meta := archiveCaptureMeta{policy: policy, logID: 889001, snapshotted: true}
	base := archiveStagingBytes.Load()
	raw := b64(fakeImage(t, 2048))
	cap := &archiveImageCapture{meta: meta, field: "response_content"}
	inner, reason := cap.captureBase64Payload(raw, "image", "image/png", 0)
	if inner == "" || reason != "" {
		t.Fatalf("capture failed: inner=%q reason=%q", inner, reason)
	}
	if got := archiveStagingBytes.Load() - base; got != int64(len(raw)) {
		t.Fatalf("bytes were not reserved before copy: delta=%d want=%d", got, len(raw))
	}
	logged, tokens := cap.commit(inner)
	if !strings.Contains(logged, inner) || len(tokens) != 1 {
		t.Fatalf("commit = %q tokens=%v", logged, tokens)
	}
	if _, ok := takeArchiveStagedBatch(tokens[0]); !ok {
		t.Fatal("staged batch missing")
	}
	if got := archiveStagingBytes.Load() - base; got != 0 {
		t.Fatalf("reserved bytes not released after take: delta=%d", got)
	}

	// Near-full budget: rejection happens before copying the payload.
	cur := archiveStagingBytes.Load()
	fill := archiveStagingMaxBytes - cur - 4
	if fill > 0 {
		if !archiveStagingReserve(fill) {
			t.Fatalf("failed to fill staging budget: cur=%d fill=%d", cur, fill)
		}
		defer archiveStagingRelease(fill)
	}
	before := archiveStagingBytes.Load()
	full := &archiveImageCapture{meta: meta, field: "response_content"}
	if inner2, reason2 := full.captureBase64Payload(raw, "image", "image/png", 0); inner2 != "" || reason2 != omitReasonStorageBusy {
		t.Fatalf("over-budget capture = %q %q", inner2, reason2)
	}
	if len(full.entries) != 0 || archiveStagingBytes.Load() != before {
		t.Fatalf("over-budget capture copied/reserved: entries=%d bytes=%d before=%d", len(full.entries), archiveStagingBytes.Load(), before)
	}
}

func TestArchiveOffRequestNotRetrofittedWhenEnabledMidFlight(t *testing.T) {
	ctx := setupArchiveRelay(t)
	if err := op.SettingSetString(dbmodel.SettingKeyRelayLogKeepEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	if err := op.SettingSetString(dbmodel.SettingKeyArchiveAsyncEnabled, "false"); err != nil {
		t.Fatal(err)
	}
	outImg := fakeImage(t, 3000)
	var once sync.Once
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		once.Do(func() {
			_ = op.SettingSetString(dbmodel.SettingKeyArchiveAsyncEnabled, "true")
		})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c1","object":"chat.completion","created":1,"model":"q2-off-midflight","choices":[{"index":0,"message":{"role":"assistant","content":"here","images":[{"type":"image_url","image_url":{"url":"data:image/png;base64,` + b64(outImg) + `"}}]},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	t.Cleanup(upstream.Close)
	createImageBridgeGroup(t, ctx, upstream.URL, "q2-off-midflight", "q2-off-midflight", outbound.OutboundTypeOpenAIChat)

	body := `{"model":"q2-off-midflight","messages":[{"role":"user","content":"hi"}]}`
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set("api_key_id", 0)
	c.Set("user_id", 0)
	c.Set("request_ip", "127.0.0.1")
	Handler(inbound.InboundTypeOpenAIChat, c)
	if rec.Code != http.StatusOK {
		t.Fatalf("request failed: %d %s", rec.Code, rec.Body.String())
	}
	archiveWaitAll(t)
	if err := op.RelayLogSaveDBTask(ctx); err != nil {
		t.Fatal(err)
	}
	logs := logsByModel(t, "q2-off-midflight")
	if len(logs) != 1 {
		t.Fatalf("logs = %d", len(logs))
	}
	if strings.Contains(logs[0].ResponseContent, "[image pending: attachment") {
		t.Fatalf("OFF request was retrofitted with archive placeholder: %.300s", logs[0].ResponseContent)
	}
	view, err := op.RelayLogAttachmentList(ctx, logs[0].ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Saved)+len(view.Pending)+len(view.Omitted)+len(view.Unavailable) != 0 {
		t.Fatalf("OFF request created archive attachments after mid-flight switch: %+v", view)
	}
	_ = context.Background()
}
