package relay

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/bodycache"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// R4-a: terminal descriptor table overflow must not leave a request's staged
// placeholder permanently pending. The minimal terminal descriptor stays bound
// to the request lifecycle, and the persisted log gets an honest omitted row.
func TestWave3R4TerminalOverflowKeepsOmittedDescriptor(t *testing.T) {
	ctx := setupArchiveRelay(t)
	enableArchive(t)
	policy := op.ArchivePolicySnapshot()
	if policy == nil || !policy.Enabled {
		t.Fatal("archive policy not enabled")
	}
	img := fakeImage(t, 1024)
	l := &upstreamBodyLog{archive: archiveCaptureMeta{
		policy: policy, logID: 994001, userID: 7, apiKeyID: 9, snapshotted: true,
	}}
	l.set([]byte(`{"model":"r4-overflow","image":"data:image/png;base64,` + b64(img) + `"}`))
	if len(l.upstreamImageHashes) != 1 {
		t.Fatalf("staged hashes = %v", l.upstreamImageHashes)
	}
	token := l.upstreamImageHashes[0]
	id, ok := parseArchiveStageToken(token)
	if !ok {
		t.Fatalf("bad token %q", token)
	}

	archiveStagingMu.Lock()
	b := archiveStagingBatches[id]
	if b == nil {
		archiveStagingMu.Unlock()
		t.Fatal("active staged batch missing")
	}
	delete(archiveStagingBatches, id)
	b.createdAt = time.Now().Add(-time.Hour)
	archiveStageMoveToTerminalLocked(id, b, archiveStagingReasonEvicted)
	if _, ok := archiveStagingTerminals[id]; !ok {
		archiveStagingMu.Unlock()
		t.Fatal("owner batch did not enter terminal table")
	}
	var dummyIDs []uint64
	for i := 0; i < archiveStagingTerminalMaxBatches+8; i++ {
		if _, still := archiveStagingTerminals[id]; !still {
			break
		}
		did := archiveStageSeq.Add(1)
		dummyIDs = append(dummyIDs, did)
		dummy := &archiveStagedBatch{
			id:        did,
			createdAt: time.Now().Add(time.Duration(i) * time.Millisecond),
			entries: []archiveStagedEntry{{
				field: "response_content", ordinal: 0, kind: "image",
				state:       dbmodel.RelayLogAttachmentStatePending,
				placeholder: "[image pending: attachment 0]",
			}},
		}
		archiveStageMoveToTerminalLocked(did, dummy, archiveStagingReasonEvicted)
	}
	_, still := archiveStagingTerminals[id]
	terminalCount := len(archiveStagingTerminals)
	archiveStagingMu.Unlock()
	t.Cleanup(func() {
		archiveStagingMu.Lock()
		for _, did := range dummyIDs {
			delete(archiveStagingTerminals, did)
		}
		archiveStagingMu.Unlock()
		releaseArchiveStagedForLog(994001)
	})
	if still {
		t.Fatal("terminal table overflow did not evict the owner descriptor")
	}
	if terminalCount > archiveStagingTerminalMaxBatches {
		t.Fatalf("terminal table size = %d, cap %d", terminalCount, archiveStagingTerminalMaxBatches)
	}

	relayLog := &dbmodel.RelayLog{ID: 994001, UserID: 7, APIKeyID: 9, Time: time.Now().Unix()}
	l.applyTo(relayLog)
	if strings.Contains(relayLog.UpstreamRequestBody, "[image pending:") ||
		!strings.Contains(relayLog.UpstreamRequestBody, "[image omitted:") ||
		!strings.Contains(relayLog.UpstreamRequestBody, archiveStagingReasonEvicted) {
		t.Fatalf("overflowed placeholder not rewritten honestly: %.300s", relayLog.UpstreamRequestBody)
	}
	if len(relayLog.PendingAttachments) != 1 {
		t.Fatalf("terminal attachment rows = %+v", relayLog.PendingAttachments)
	}
	desc := relayLog.PendingAttachments[0]
	if desc.State != dbmodel.RelayLogAttachmentStateOmitted ||
		desc.Reason != archiveStagingReasonEvicted ||
		desc.Field != "upstream_request_body" || desc.Ordinal != 0 {
		t.Fatalf("overflow descriptor = %+v", desc)
	}

	if err := op.RelayLogAdd(ctx, *relayLog); err != nil {
		t.Fatal(err)
	}
	archiveWaitAll(t)
	if err := op.RelayLogSaveDBTask(ctx); err != nil {
		t.Fatal(err)
	}
	view, err := op.RelayLogAttachmentList(ctx, relayLog.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Omitted) != 1 || len(view.Saved) != 0 || len(view.Pending) != 0 {
		t.Fatalf("persisted overflow attachment view = %+v", view)
	}
	if view.Omitted[0].Field != "upstream_request_body" || view.Omitted[0].Reason != archiveStagingReasonEvicted {
		t.Fatalf("persisted overflow row = %+v", view.Omitted[0])
	}
	if got := archiveStagingBytes.Load(); got != 0 {
		t.Fatalf("staging bytes leaked after terminal cleanup: %d", got)
	}
}

func TestWave3R4MissingArchiveTokenFallsBackToOmitted(t *testing.T) {
	setupArchiveRelay(t)
	enableArchive(t)
	l := &upstreamBodyLog{
		upstreamRequestBody: `{"image":"[image pending: attachment 0]"}`,
		upstreamImageHashes: []string{archiveStageToken(999999999)},
	}
	relayLog := &dbmodel.RelayLog{ID: 994002, Time: time.Now().Unix()}
	l.applyTo(relayLog)
	if strings.Contains(relayLog.UpstreamRequestBody, "[image pending:") ||
		!strings.Contains(relayLog.UpstreamRequestBody, archiveStagingReasonMissing) {
		t.Fatalf("missing token left a permanent pending placeholder: %.200s", relayLog.UpstreamRequestBody)
	}
	if len(relayLog.PendingAttachments) != 1 {
		t.Fatalf("missing token rows = %+v", relayLog.PendingAttachments)
	}
	desc := relayLog.PendingAttachments[0]
	if desc.State != dbmodel.RelayLogAttachmentStateOmitted || desc.Reason != archiveStagingReasonMissing || desc.Ordinal != 0 {
		t.Fatalf("missing token descriptor = %+v", desc)
	}
}

// R4-b: a multipart read/parse failure after an earlier image part reserved
// staging budget must abort and return every reserved byte.
func TestWave3R4MultipartAbortReleasesReservedBudget(t *testing.T) {
	setupArchiveRelay(t)
	enableArchive(t)
	if err := op.SettingSetInt(dbmodel.SettingKeyUpstreamRequestBodyLog, 1); err != nil {
		t.Fatal(err)
	}
	policy := op.ArchivePolicySnapshot()
	img := fakeImage(t, 4096)
	boundary := "r4-multipart-boundary"
	var raw bytes.Buffer
	_, _ = raw.WriteString("--" + boundary + "\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\nr4-model\r\n")
	_, _ = raw.WriteString("--" + boundary + "\r\nContent-Disposition: form-data; name=\"image\"; filename=\"a.png\"\r\nContent-Type: image/png\r\n\r\n")
	_, _ = raw.Write(img)
	_, _ = raw.WriteString("\r\n--" + boundary + "\r\nContent-Disposition: form-data; name=\"broken\"; filename=\"b.bin\"\r\nContent-Type: application/octet-stream\r\n\r\npartial-without-closing-boundary")
	bc, err := bodycache.New(io.NopCloser(bytes.NewReader(raw.Bytes())))
	if err != nil {
		t.Fatal(err)
	}
	defer bc.Close()

	sink := &upstreamBodyLog{archive: archiveCaptureMeta{
		policy: policy, logID: 995001, snapshotted: true,
	}}
	base := archiveStagingBytes.Load()
	for i := 0; i < 3; i++ {
		captureOutboundMultipartBody(sink, bc, boundary, "r4-outbound-boundary", "r4-model")
		if got := archiveStagingBytes.Load(); got != base {
			t.Fatalf("iteration %d leaked reserved staging bytes: got=%d base=%d", i, got, base)
		}
		if sink.upstreamRequestBody != "" {
			t.Fatalf("iteration %d stored a failed multipart summary: %.200s", i, sink.upstreamRequestBody)
		}
	}
}

// R4-c: requests that never reached upstream (local 400 or all candidates
// skipped) must record request-level attachments at attempt 0, never fake 1.
func TestWave3R4NoDispatchArchiveUsesRequestLevelAttempt(t *testing.T) {
	t.Run("local_400", func(t *testing.T) {
		ctx := setupArchiveRelay(t)
		enableArchive(t)
		key, user := seedRelayTestPrincipal(t)
		override := `{"temperature":0.5}`
		modelName := "r4-local-400-model"
		createPathTestChannel(t, ctx, "r4-local-400", outbound.OutboundTypeAnthropic, "http://127.0.0.1:1", modelName, func(ch *dbmodel.Channel) {
			ch.ParamOverride = &override
			ch.Cloak = dbmodel.ChannelCloak{Mode: "never"}
		})
		img := fakeImage(t, 2048)
		body := `{"model":"` + modelName + `","max_tokens":16,"messages":[{"role":"user","content":[{"type":"text","text":"hi"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + b64(img) + `"}}]}]}`
		rec := wave3P2Post(t, inbound.InboundTypeAnthropic, "/v1/messages", body,
			map[string]string{"Anthropic-Version": "2026-10-21"}, key.ID, user.ID)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("local 400 status=%d body=%s", rec.Code, rec.Body.String())
		}
		archiveWaitAll(t)
		if err := op.RelayLogSaveDBTask(ctx); err != nil {
			t.Fatal(err)
		}
		logs := logsByModel(t, modelName)
		if len(logs) != 1 {
			t.Fatalf("logs = %d, want 1", len(logs))
		}
		view, err := op.RelayLogAttachmentList(ctx, logs[0].ID, nil)
		if err != nil {
			t.Fatal(err)
		}
		all := append(append(append(append([]dbmodel.RelayLogAttachment{}, view.Saved...), view.Pending...), view.Omitted...), view.Unavailable...)
		if len(all) == 0 {
			t.Fatalf("local 400 request lost archive attachment rows: %+v log attempts=%+v", view, logs[0].Attempts)
		}
		for _, a := range all {
			if a.Attempt != 0 {
				t.Fatalf("local 400 attachment was bound to an upstream attempt: %+v attempts=%+v", a, logs[0].Attempts)
			}
		}
	})

	t.Run("all_skipped", func(t *testing.T) {
		ctx := setupArchiveRelay(t)
		enableArchive(t)
		modelName := "r4-no-dispatch-model"
		ch := dbmodel.Channel{
			Name: "r4-no-dispatch", Type: outbound.OutboundTypeOpenAIChat, Enabled: true,
			BaseUrls: []dbmodel.BaseUrl{{URL: "http://127.0.0.1:1"}},
			Keys:     []dbmodel.ChannelKey{{Enabled: false, ChannelKey: "r4-disabled-key"}},
			Model:    modelName, Priority: 1,
		}
		if err := op.ChannelCreate(&ch, ctx); err != nil {
			t.Fatal(err)
		}
		img := fakeImage(t, 2048)
		rec, c := archiveChatRequest(t, modelName, b64(img))
		Handler(inbound.InboundTypeOpenAIChat, c)
		if rec.Code == http.StatusOK {
			t.Fatalf("no-dispatch request unexpectedly succeeded: %s", rec.Body.String())
		}
		archiveWaitAll(t)
		if err := op.RelayLogSaveDBTask(ctx); err != nil {
			t.Fatal(err)
		}
		logs := logsByModel(t, modelName)
		if len(logs) != 1 {
			t.Fatalf("logs = %d, want 1", len(logs))
		}
		view, err := op.RelayLogAttachmentList(ctx, logs[0].ID, nil)
		if err != nil {
			t.Fatal(err)
		}
		all := append(append(append(append([]dbmodel.RelayLogAttachment{}, view.Saved...), view.Pending...), view.Omitted...), view.Unavailable...)
		if len(all) == 0 {
			t.Fatalf("no-dispatch request lost archive attachment rows: %+v attempts=%+v", view, logs[0].Attempts)
		}
		for _, a := range all {
			if a.Attempt != 0 {
				t.Fatalf("no-dispatch attachment fell back to attempt=1: %+v attempts=%+v", a, logs[0].Attempts)
			}
		}
	})

	t.Run("images_local_400", func(t *testing.T) {
		ctx := setupArchiveRelay(t)
		enableArchive(t)
		var hits atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			_, _ = io.ReadAll(r.Body)
			http.Error(w, `{"error":{"message":"should-not-run"}}`, http.StatusInternalServerError)
		}))
		t.Cleanup(upstream.Close)
		modelName := "r4-images-local-400"
		createPathTestChannel(t, ctx, "r4-images-local-400", outbound.OutboundTypeGemini, upstream.URL, modelName, nil)
		img := fakeImage(t, 2048)
		body, _ := json.Marshal(map[string]any{
			"model": modelName,
			"image": "data:image/png;base64," + b64(img),
		})
		rec, c := newPathTestGin(http.MethodPost, "/v1/images/generations", string(body))
		ImagesHandler("/images/generations", c)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("images local 400 status=%d body=%s", rec.Code, rec.Body.String())
		}
		if got := hits.Load(); got != 0 {
			t.Fatalf("local 400 reached upstream: hits=%d", got)
		}
		archiveWaitAll(t)
		if err := op.RelayLogSaveDBTask(ctx); err != nil {
			t.Fatal(err)
		}
		logs := logsByModel(t, modelName)
		if len(logs) != 1 {
			t.Fatalf("logs = %d, want 1", len(logs))
		}
		view, err := op.RelayLogAttachmentList(ctx, logs[0].ID, nil)
		if err != nil {
			t.Fatal(err)
		}
		assertArchiveAttachmentAttempt(t, view, 0, sha(img))
	})
}

func assertArchiveAttachmentAttempt(t *testing.T, view dbmodel.RelayLogAttachmentView, wantAttempt int, wantHash string) {
	t.Helper()
	all := append(append(append(append([]dbmodel.RelayLogAttachment{}, view.Saved...), view.Pending...), view.Omitted...), view.Unavailable...)
	if len(all) == 0 {
		t.Fatalf("expected attachment rows, got empty view: %+v", view)
	}
	foundHash := false
	for _, a := range all {
		if a.Attempt != wantAttempt {
			t.Fatalf("attachment attempt = %d, want %d: %+v (view=%+v)", a.Attempt, wantAttempt, a, view)
		}
		if a.Hash == wantHash {
			foundHash = true
		}
	}
	if !foundHash {
		t.Fatalf("attachment hash %s missing: %+v", wantHash, view)
	}
}

// R4-c/R4-f: a single real upstream dispatch that fails (500) must keep its
// real attempt number for images/raw attachments, while local no-dispatch
// requests stay at request-level attempt 0.
func TestWave3R4SingleDispatchedFailureKeepsAttemptNumber(t *testing.T) {
	t.Run("images", func(t *testing.T) {
		ctx := setupArchiveRelay(t)
		enableArchive(t)
		if err := op.SettingSetInt(dbmodel.SettingKeyUpstreamRequestBodyLog, 1); err != nil {
			t.Fatal(err)
		}
		var hits atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			_, _ = io.ReadAll(r.Body)
			http.Error(w, `{"error":{"message":"boom"}}`, http.StatusInternalServerError)
		}))
		t.Cleanup(upstream.Close)
		modelName := "r4-images-single-fail"
		createPathTestChannel(t, ctx, "r4-images-single-fail", outbound.OutboundTypeOpenAIChat, upstream.URL, modelName, nil)
		img := fakeImage(t, 2048)
		body, _ := json.Marshal(map[string]any{
			"model": modelName, "prompt": "edit this",
			"image": "data:image/png;base64," + b64(img),
		})
		rec, c := newPathTestGin(http.MethodPost, "/v1/images/edits", string(body))
		ImagesHandler("/images/edits", c)
		if rec.Code == http.StatusOK {
			t.Fatalf("images failure unexpectedly succeeded: %s", rec.Body.String())
		}
		if got := hits.Load(); got != 1 {
			t.Fatalf("images upstream hits = %d, want 1", got)
		}
		archiveWaitAll(t)
		if err := op.RelayLogSaveDBTask(ctx); err != nil {
			t.Fatal(err)
		}
		logs := logsByModel(t, modelName)
		if len(logs) != 1 {
			t.Fatalf("logs = %d, want 1", len(logs))
		}
		if len(logs[0].Attempts) != 1 || logs[0].Attempts[0].AttemptNum != 1 || logs[0].Attempts[0].Status != dbmodel.AttemptFailed {
			t.Fatalf("images attempts = %+v", logs[0].Attempts)
		}
		view, err := op.RelayLogAttachmentList(ctx, logs[0].ID, nil)
		if err != nil {
			t.Fatal(err)
		}
		assertArchiveAttachmentAttempt(t, view, 1, sha(img))
	})

	t.Run("raw", func(t *testing.T) {
		ctx := setupArchiveRelay(t)
		enableArchive(t)
		if err := op.SettingSetInt(dbmodel.SettingKeyUpstreamRequestBodyLog, 1); err != nil {
			t.Fatal(err)
		}
		var hits atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			_, _ = io.ReadAll(r.Body)
			http.Error(w, `{"error":{"message":"boom"}}`, http.StatusInternalServerError)
		}))
		t.Cleanup(upstream.Close)
		modelName := "r4-raw-single-fail"
		createRawProtocolGroup(t, ctx, upstream.URL, modelName, modelName, "r4-raw-key")
		img := fakeImage(t, 2048)
		body := `{"model":"` + modelName + `","image":"data:image/png;base64,` + b64(img) + `"}`
		rec, c := newPathTestGin(http.MethodPost, "/v1/rerank", body)
		RawProtocolHandler(RawProtocolOptions{Endpoint: "/rerank", Name: "rerank"}, c)
		if rec.Code == http.StatusOK {
			t.Fatalf("raw failure unexpectedly succeeded: %s", rec.Body.String())
		}
		if got := hits.Load(); got != 1 {
			t.Fatalf("raw upstream hits = %d, want 1", got)
		}
		archiveWaitAll(t)
		if err := op.RelayLogSaveDBTask(ctx); err != nil {
			t.Fatal(err)
		}
		logs := logsByModel(t, modelName)
		if len(logs) != 1 {
			t.Fatalf("logs = %d, want 1", len(logs))
		}
		if len(logs[0].Attempts) != 1 || logs[0].Attempts[0].AttemptNum != 1 || logs[0].Attempts[0].Status != dbmodel.AttemptFailed {
			t.Fatalf("raw attempts = %+v", logs[0].Attempts)
		}
		view, err := op.RelayLogAttachmentList(ctx, logs[0].ID, nil)
		if err != nil {
			t.Fatal(err)
		}
		assertArchiveAttachmentAttempt(t, view, 1, sha(img))
	})
}

// R4-g: OFF archive must not copy the hash slice or touch staging storage for
// historical SHA hashes (keep-enabled legacy image capture).
func TestWave3R4ArchiveOffSkipsStagingLockAndCopy(t *testing.T) {
	ctx := setupArchiveRelay(t)
	if err := op.SettingSetString(dbmodel.SettingKeyRelayLogKeepEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	if err := op.SettingSetString(dbmodel.SettingKeyArchiveAsyncEnabled, "false"); err != nil {
		t.Fatal(err)
	}
	img := fakeImage(t, 2048)
	before := ArchiveCaptureStatsSnapshot()

	in := []string{sha(img), strings.Repeat("a", 64)}
	out := releaseArchiveTokensForField(in, "request_content", nil)
	if len(out) != len(in) || &out[0] != &in[0] {
		t.Fatalf("OFF release copied hash slice: in=%p out=%p", &in[0], &out[0])
	}
	for i := range in {
		if out[i] != in[i] {
			t.Fatalf("OFF release changed hash[%d]: %q != %q", i, out[i], in[i])
		}
	}

	l := &upstreamBodyLog{}
	l.archive = archiveCaptureMeta{snapshotted: true}
	orig := []string{sha(img), strings.Repeat("b", 64)}
	l.contentImageHashes = orig
	if got := l.contentWithImagesField("request_content", func(c *imageCapture) string { return `{"text":"no image"}` }); got != `{"text":"no image"}` {
		t.Fatalf("content changed: %s", got)
	}
	if len(l.contentImageHashes) != len(orig) || &l.contentImageHashes[0] != &orig[0] {
		t.Fatalf("OFF contentWithImagesField copied hash slice: orig=%p got=%p", &orig[0], &l.contentImageHashes[0])
	}
	if st := ArchiveCaptureStatsSnapshot(); st.StagingBatches != before.StagingBatches || st.StagingBytes != before.StagingBytes {
		t.Fatalf("OFF staging state changed: before=%+v after=%+v", before, st)
	}

	code, _, _ := runArchiveChat(t, ctx, "r4-off-fast-path", b64(img))
	if code != http.StatusOK {
		t.Fatalf("OFF request failed: %d", code)
	}
	archiveWaitAll(t)
	if err := op.RelayLogSaveDBTask(ctx); err != nil {
		t.Fatal(err)
	}
	logs := logsByModel(t, "r4-off-fast-path")
	if len(logs) != 1 {
		t.Fatalf("logs = %d, want 1", len(logs))
	}
	if strings.Contains(logs[0].RequestContent, "[image pending:") {
		t.Fatalf("OFF request used archive placeholder: %.200s", logs[0].RequestContent)
	}
	if !strings.Contains(logs[0].RequestContent, sha(img)) {
		t.Fatalf("OFF legacy SHA missing from request content: %.300s", logs[0].RequestContent)
	}
	after := ArchiveCaptureStatsSnapshot()
	if after.StagingBatches != before.StagingBatches || after.StagingBytes != before.StagingBytes || after.Seen != before.Seen {
		t.Fatalf("OFF request entered archive staging: before=%+v after=%+v", before, after)
	}
}

// R4-h: chat→images bridge local early return (Gemini mask rejected before
// http.Client.Do) never dispatched, so attachments must stay at attempt 0.
func TestWave3R4ChatImagesBridgeNoDispatchUsesRequestLevelAttempt(t *testing.T) {
	ctx := setupArchiveRelay(t)
	enableArchive(t)
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.ReadAll(r.Body)
		http.Error(w, `{"error":{"message":"should-not-run"}}`, http.StatusInternalServerError)
	}))
	t.Cleanup(upstream.Close)
	modelName := "r4-bridge-mask"
	createImageBridgeGroup(t, ctx, upstream.URL, modelName, "gemini-2.5-flash-image", outbound.OutboundTypeGemini)
	img := fakeImage(t, 2048)
	body := `{"model":"` + modelName + `","input":[{"role":"user","content":[{"type":"input_text","text":"edit"},{"type":"input_image","image_url":"data:image/png;base64,` + b64(img) + `"}]}],"tools":[{"type":"image_generation","input_image_mask":{"file_id":"mask_1"}}]}`
	rec := wave3P2Post(t, inbound.InboundTypeOpenAIResponse, "/v1/responses", body, nil, 0, 0)
	if rec.Code == http.StatusOK {
		t.Fatalf("bridge local early return unexpectedly succeeded: %s", rec.Body.String())
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("bridge local early return reached upstream: hits=%d", got)
	}
	archiveWaitAll(t)
	if err := op.RelayLogSaveDBTask(ctx); err != nil {
		t.Fatal(err)
	}
	logs := logsByModel(t, modelName)
	if len(logs) != 1 {
		t.Fatalf("logs = %d, want 1", len(logs))
	}
	view, err := op.RelayLogAttachmentList(ctx, logs[0].ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertArchiveAttachmentAttempt(t, view, 0, sha(img))
}

func r4FoldBase64(s string, width int) string {
	var b strings.Builder
	for i := 0; i < len(s); i += width {
		end := i + width
		if end > len(s) {
			end = len(s)
		}
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(s[i:end])
	}
	return b.String()
}

// R4-d: folded base64 larger than the attachment slot must be rejected by a
// non-allocating length check before any compact copy or budget reservation.
func TestWave3R4ImagesLiveFoldedBase64RejectedBeforeCopy(t *testing.T) {
	setupArchiveRelay(t)
	enableArchive(t)
	policy := op.ArchivePolicySnapshot()
	compact := strings.Repeat("A", 70000)
	folded := r4FoldBase64(compact, 76)
	bodyCompact := `{"data":[{"b64_json":"` + compact + `"}],"usage":{"total_tokens":8}}`
	bodyFolded := `{"data":[{"b64_json":"` + folded + `"}],"usage":{"total_tokens":8}}`

	run := func(body string) string {
		m := &imagesRelayMetrics{}
		m.upstreamBodyLog.archive = archiveCaptureMeta{policy: policy, logID: 996001, snapshotted: true}
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", nil)
		c.Set(imagesResponseLogKey, m)
		captureImagesResponse(c, []byte(body), nil)
		return m.ResponseContent
	}
	base := archiveStagingBytes.Load()
	for _, tc := range []struct{ name, body string }{{"folded", bodyFolded}, {"compact", bodyCompact}} {
		out := run(tc.body)
		if !strings.Contains(out, "[image omitted: "+omitReasonAttachmentTooLarge+"]") {
			t.Fatalf("%s oversized payload not honestly omitted: %s", tc.name, out)
		}
		if strings.Contains(out, compact[:64]) {
			t.Fatalf("%s oversized base64 leaked into response log: %.200s", tc.name, out)
		}
	}
	if got := archiveStagingBytes.Load(); got != base {
		t.Fatalf("rejected oversized payload reserved staging bytes: got=%d base=%d", got, base)
	}

	// The end-to-end path above crosses httptest, Gin and encoding/json pools,
	// whose allocation counts vary with payload length independent of the budget
	// check. Measure the rejection seam directly: both payloads must be refused
	// with the attachment-too-large reason and strictly zero allocations, so an
	// early compact copy (or any pre-budget clone) of the folded payload fails.
	reject := &archiveImageCapture{
		meta:  archiveCaptureMeta{policy: policy, logID: 996002, snapshotted: true},
		field: "response_content",
	}
	for _, tc := range []struct{ name, payload string }{{"folded", folded}, {"compact", compact}} {
		var inner, reason string
		allocs := testing.AllocsPerRun(20, func() {
			inner, reason = reject.captureBase64Payload(tc.payload, "image", "unknown", 0)
		})
		if inner != "" || reason != omitReasonAttachmentTooLarge {
			t.Fatalf("%s oversized payload rejection = %q, %q; want %q", tc.name, inner, reason, omitReasonAttachmentTooLarge)
		}
		if allocs != 0 {
			t.Fatalf("%s oversized payload allocated %v times before the budget check rejected it", tc.name, allocs)
		}
	}
	if len(reject.entries) != 0 || reject.nextOrdinal != 0 || reject.total != 0 {
		t.Fatalf("rejected oversized payload mutated capture state: entries=%d ordinal=%d total=%d", len(reject.entries), reject.nextOrdinal, reject.total)
	}
	if got := archiveStagingBytes.Load(); got != base {
		t.Fatalf("rejected oversized payload reserved staging bytes: got=%d base=%d", got, base)
	}
}

type r4FlipBody struct {
	r    io.Reader
	once sync.Once
	flip func()
}

func (b *r4FlipBody) Read(p []byte) (int, error) {
	b.once.Do(b.flip)
	return b.r.Read(p)
}

func (b *r4FlipBody) Close() error { return nil }

// R4-e: ON/OFF is snapshotted at the request entry before body read/routing.
// Flip during body upload must not retrofit an OFF request or disable an ON one.
func TestWave3R4ArchivePolicySnapshottedBeforeBodyRead(t *testing.T) {
	t.Run("off_to_on", func(t *testing.T) {
		ctx := setupArchiveRelay(t)
		if err := op.SettingSetString(dbmodel.SettingKeyRelayLogKeepEnabled, "true"); err != nil {
			t.Fatal(err)
		}
		if err := op.SettingSetString(dbmodel.SettingKeyArchiveAsyncEnabled, "false"); err != nil {
			t.Fatal(err)
		}
		modelName := "r4-off-to-on"
		outImg := fakeImage(t, 3000)
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"c1","object":"chat.completion","created":1,"model":"` + modelName + `","choices":[{"index":0,"message":{"role":"assistant","content":"here","images":[{"type":"image_url","image_url":{"url":"data:image/png;base64,` + b64(outImg) + `"}}]},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
		}))
		t.Cleanup(upstream.Close)
		createImageBridgeGroup(t, ctx, upstream.URL, modelName, modelName, outbound.OutboundTypeOpenAIChat)
		body := `{"model":"` + modelName + `","messages":[{"role":"user","content":"hi"}]}`
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", &r4FlipBody{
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
		Handler(inbound.InboundTypeOpenAIChat, c)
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
		if strings.Contains(logs[0].ResponseContent, "[image pending: attachment") {
			t.Fatalf("OFF-at-entry request was retrofitted with archive capture: %.300s", logs[0].ResponseContent)
		}
		view, err := op.RelayLogAttachmentList(ctx, logs[0].ID, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(view.Saved)+len(view.Pending)+len(view.Omitted)+len(view.Unavailable) != 0 {
			t.Fatalf("OFF-at-entry request created archive rows after mid-body enable: %+v", view)
		}
	})

	t.Run("on_to_off", func(t *testing.T) {
		ctx := setupArchiveRelay(t)
		enableArchive(t)
		modelName := "r4-on-to-off"
		outImg := fakeImage(t, 3000)
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"c1","object":"chat.completion","created":1,"model":"` + modelName + `","choices":[{"index":0,"message":{"role":"assistant","content":"here","images":[{"type":"image_url","image_url":{"url":"data:image/png;base64,` + b64(outImg) + `"}}]},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
		}))
		t.Cleanup(upstream.Close)
		createImageBridgeGroup(t, ctx, upstream.URL, modelName, modelName, outbound.OutboundTypeOpenAIChat)
		body := `{"model":"` + modelName + `","messages":[{"role":"user","content":"hi"}]}`
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", &r4FlipBody{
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
		Handler(inbound.InboundTypeOpenAIChat, c)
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
		if !strings.Contains(logs[0].ResponseContent, "[image pending: attachment") {
			t.Fatalf("ON-at-entry request lost archive capture after mid-body disable: %.300s", logs[0].ResponseContent)
		}
		view, err := op.RelayLogAttachmentList(ctx, logs[0].ID, nil)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, rows := range [][]dbmodel.RelayLogAttachment{view.Saved, view.Pending, view.Omitted, view.Unavailable} {
			for _, a := range rows {
				if a.Field == "response_content" && a.Hash == sha(outImg) {
					found = true
				}
			}
		}
		if !found {
			t.Fatalf("ON-at-entry request lost response attachment after mid-body disable: %+v", view)
		}
	})
}

// R4-e: replacing an images request_content field must release the previous
// candidate's staged batch instead of attaching its image to the winner.
func TestWave3R4ImagesRetryReleasesSupersededContentTokens(t *testing.T) {
	ctx := setupArchiveRelay(t)
	enableArchive(t)
	if err := op.SettingSetInt(dbmodel.SettingKeyUpstreamRequestBodyLog, 1); err != nil {
		t.Fatal(err)
	}
	inImg := fakeImage(t, 2048)
	outImg := fakeImage(t, 3000)
	var firstHits, secondHits atomic.Int32
	failUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		firstHits.Add(1)
		_, _ = io.ReadAll(r.Body)
		http.Error(w, `{"error":{"message":"boom"}}`, http.StatusInternalServerError)
	}))
	t.Cleanup(failUpstream.Close)
	geminiUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secondHits.Add(1)
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"inlineData":{"mimeType":"image/png","data":"` + base64.StdEncoding.EncodeToString(outImg) + `"}}]},"finishReason":"STOP"}]}`))
	}))
	t.Cleanup(geminiUpstream.Close)
	modelName := "r4-images-retry"
	first := dbmodel.Channel{
		Name: "r4-images-first", Type: outbound.OutboundTypeOpenAIChat, Enabled: true,
		BaseUrls: []dbmodel.BaseUrl{{URL: failUpstream.URL}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "r4-first-key"}},
		Model:    modelName, Priority: 1,
	}
	second := dbmodel.Channel{
		Name: "r4-images-second", Type: outbound.OutboundTypeGemini, Enabled: true,
		BaseUrls: []dbmodel.BaseUrl{{URL: geminiUpstream.URL}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "r4-second-key"}},
		Model:    modelName, Priority: 2,
	}
	for _, ch := range []*dbmodel.Channel{&first, &second} {
		if err := op.ChannelCreate(ch, ctx); err != nil {
			t.Fatalf("create channel %s: %v", ch.Name, err)
		}
	}
	body, _ := json.Marshal(map[string]any{
		"model": modelName, "prompt": "edit this",
		"image": "data:image/png;base64," + b64(inImg),
	})
	rec, c := newPathTestGin(http.MethodPost, "/v1/images/edits", string(body))
	ImagesHandler("/images/edits", c)
	if rec.Code != http.StatusOK {
		t.Fatalf("images retry failed: %d %s", rec.Code, rec.Body.String())
	}
	archiveWaitAll(t)
	if err := op.RelayLogSaveDBTask(ctx); err != nil {
		t.Fatal(err)
	}
	logs := logsByModel(t, modelName)
	if len(logs) != 1 {
		t.Fatalf("logs = %d, want 1", len(logs))
	}
	if firstHits.Load() != 1 || secondHits.Load() != 1 {
		t.Fatalf("both retry candidates must really run: first=%d second=%d", firstHits.Load(), secondHits.Load())
	}
	if len(logs[0].Attempts) < 2 {
		t.Fatalf("expected failed then successful attempts, got %+v", logs[0].Attempts)
	}
	winnerAttempt := 0
	for _, a := range logs[0].Attempts {
		if a.Status == dbmodel.AttemptSuccess {
			winnerAttempt = a.AttemptNum
		}
	}
	if winnerAttempt <= 1 {
		t.Fatalf("winner attempt = %d, want retry attempt >= 2: %+v", winnerAttempt, logs[0].Attempts)
	}
	view, err := op.RelayLogAttachmentList(ctx, logs[0].ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	all := append(append(append(append([]dbmodel.RelayLogAttachment{}, view.Saved...), view.Pending...), view.Omitted...), view.Unavailable...)
	if len(all) == 0 || len(view.Saved) == 0 {
		t.Fatalf("winner saved no non-empty attachments: %+v", view)
	}
	if len(view.Pending) != 0 || len(view.Omitted) != 0 || len(view.Unavailable) != 0 {
		t.Fatalf("winner attachment view has non-saved rows: %+v", view)
	}
	winnerHashes := map[string]string{}
	for _, a := range all {
		if a.Attempt != winnerAttempt {
			t.Fatalf("winner attachment attempt = %d, want %d: %+v", a.Attempt, winnerAttempt, a)
		}
		if a.Hash != sha(inImg) && a.Hash != sha(outImg) {
			t.Fatalf("winner attachment has unexpected hash: %+v", a)
		}
		winnerHashes[a.Field] = a.Hash
	}
	if winnerHashes["upstream_request_body"] != sha(inImg) || winnerHashes["response_content"] != sha(outImg) {
		t.Fatalf("winner attachments = %+v", view)
	}
	for _, rows := range [][]dbmodel.RelayLogAttachment{view.Saved, view.Pending, view.Omitted, view.Unavailable} {
		for _, a := range rows {
			if a.Field == "request_content" && a.Hash == sha(inImg) {
				t.Fatalf("superseded first-candidate image attached to winner request_content: %+v", view)
			}
		}
	}
	if st := ArchiveCaptureStatsSnapshot(); st.StagingBatches != 0 || st.StagingBytes != 0 {
		t.Fatalf("superseded staged batch leaked bytes: %+v", st)
	}
}
