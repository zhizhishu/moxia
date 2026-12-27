package relay

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/logimage"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

type archiveTimingWriter struct {
	mu         sync.Mutex
	header     http.Header
	body       bytes.Buffer
	code       int
	firstWrite time.Time
}

func (w *archiveTimingWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

func (w *archiveTimingWriter) WriteHeader(code int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.code == 0 {
		w.code = code
		w.firstWrite = time.Now()
	}
}

func (w *archiveTimingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.code == 0 {
		w.code = http.StatusOK
	}
	if w.firstWrite.IsZero() {
		w.firstWrite = time.Now()
	}
	return w.body.Write(p)
}

func (w *archiveTimingWriter) Flush() {}

func (w *archiveTimingWriter) firstByte() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.firstWrite
}

func archiveWaitAll(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := logimage.WaitAttachmentIdle(ctx); err != nil {
		t.Fatalf("wait attachment idle: %v", err)
	}
	logimage.WaitIdle()
}

func setupArchiveRelay(t *testing.T) context.Context {
	t.Helper()
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	dir := t.TempDir()
	t.Cleanup(logimage.SetDir(dir))
	archiveWaitAll(t)
	logimage.ResetAttachmentStatsForTest()
	t.Cleanup(func() {
		archiveWaitAll(t)
		_ = op.SettingSetString(dbmodel.SettingKeyArchiveAsyncEnabled, "false")
		_ = op.SettingSetInt(dbmodel.SettingKeyUpstreamRequestBodyLog, 0)
	})
	return ctx
}

func enableArchive(t *testing.T) {
	t.Helper()
	if err := op.SettingSetString(dbmodel.SettingKeyRelayLogKeepEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	if err := op.SettingSetString(dbmodel.SettingKeyArchiveAsyncEnabled, "true"); err != nil {
		t.Fatal(err)
	}
}

func runArchiveChat(t *testing.T, ctx context.Context, modelName, imageB64 string) (int, []byte, time.Duration) {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c1","object":"chat.completion","created":1,"model":"` + modelName + `","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`))
	}))
	t.Cleanup(upstream.Close)
	createImageBridgeGroup(t, ctx, upstream.URL, modelName, modelName, outbound.OutboundTypeOpenAIChat)

	content := `[{"type":"text","text":"go"}`
	if imageB64 != "" {
		content += `,{"type":"image_url","image_url":{"url":"data:image/png;base64,` + imageB64 + `"}}`
	}
	content += `]`
	body := `{"model":"` + modelName + `","messages":[{"role":"user","content":` + content + `}]}`
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set("api_key_id", 0)
	c.Set("user_id", 0)
	c.Set("request_ip", "127.0.0.1")
	start := time.Now()
	Handler(inbound.InboundTypeOpenAIChat, c)
	elapsed := time.Since(start)
	return rec.Code, rec.Body.Bytes(), elapsed
}

func logsByModel(t *testing.T, modelName string) []dbmodel.RelayLog {
	t.Helper()
	var logs []dbmodel.RelayLog
	if err := db.GetDB().Where("request_model_name = ?", modelName).Order("id ASC").Find(&logs).Error; err != nil {
		t.Fatalf("query logs: %v", err)
	}
	return logs
}

func TestArchiveCaptureOffZeroHookAndZeroAlloc(t *testing.T) {
	ctx := setupArchiveRelay(t)
	if err := op.SettingSetString(dbmodel.SettingKeyArchiveAsyncEnabled, "false"); err != nil {
		t.Fatal(err)
	}
	// Direct policy-load/entry hook must not allocate when off.
	if allocs := testing.AllocsPerRun(100, func() {
		m := &RelayMetrics{LogID: 12345, UserID: 1, APIKeyID: 2}
		m.beginArchiveCapture()
	}); allocs != 0 {
		t.Fatalf("off-path beginArchiveCapture allocated %v", allocs)
	}
	before := ArchiveCaptureStatsSnapshot()
	img := fakeImage(t, 2048)
	code, _, _ := runArchiveChat(t, ctx, "arch-off-model", b64(img))
	if code != http.StatusOK {
		t.Fatalf("request failed: %d", code)
	}
	archiveWaitAll(t)
	after := ArchiveCaptureStatsSnapshot()
	if after.Begins != before.Begins || after.Seen != before.Seen || after.Pending != before.Pending || after.Omitted != before.Omitted {
		t.Fatalf("off-path archive hooks ran: before=%+v after=%+v", before, after)
	}
	if after.ExtraReads != 0 {
		t.Fatalf("off-path extra reads = %d", after.ExtraReads)
	}
	if after.WorkerStarts != before.WorkerStarts {
		t.Fatalf("off-path started attachment worker: before=%d after=%d", before.WorkerStarts, after.WorkerStarts)
	}
}

func TestArchiveCaptureEnabledPendingThenSavedAndOwnership(t *testing.T) {
	ctx := setupArchiveRelay(t)
	enableArchive(t)
	if err := op.SettingSetInt(dbmodel.SettingKeyUpstreamRequestBodyLog, 1); err != nil {
		t.Fatal(err)
	}
	inImg := fakeImage(t, 6000)
	outImg := fakeImage(t, 5000)
	_, clientResp := runVisionChat(t, ctx, "arch-saved-model", b64(inImg), b64(outImg))
	if !strings.Contains(clientResp, b64(outImg)) {
		t.Fatal("client response lost image bytes")
	}
	archiveWaitAll(t)
	if err := op.RelayLogSaveDBTask(ctx); err != nil {
		t.Fatal(err)
	}
	logs := logsByModel(t, "arch-saved-model")
	if len(logs) != 1 {
		t.Fatalf("main log rows = %d, want 1", len(logs))
	}
	logID := logs[0].ID
	view, err := op.RelayLogAttachmentList(ctx, logID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Saved) != 3 || len(view.Pending) != 0 || len(view.Omitted) != 0 {
		t.Fatalf("saved attachments = %+v", view)
	}
	seenFields := map[string]bool{}
	for _, a := range view.Saved {
		seenFields[a.Field] = true
		if a.OwnerUserID != 0 || a.OwnerAPIKeyID != 0 || a.Hash == "" || a.Mime == "" {
			t.Fatalf("bad saved attachment: %+v", a)
		}
		if _, _, ok := logimage.Find(a.Hash); !ok {
			t.Fatalf("saved attachment file missing: %s", a.Hash)
		}
	}
	for _, field := range []string{"request_content", "response_content", "upstream_request_body"} {
		if !seenFields[field] {
			t.Fatalf("missing saved field %s in %+v", field, view.Saved)
		}
	}
	full, err := op.RelayLogGetByID(ctx, logID, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Compressed body must keep its honest pending marker and never be rewritten to
	// a hash/id placeholder pretending to be the original after the fact.
	if !strings.Contains(full.RequestContent, "[image pending: attachment") ||
		strings.Contains(full.RequestContent, b64(inImg)[:64]) {
		t.Fatalf("request_content not honest pending marker: %.300s", full.RequestContent)
	}
	if !strings.Contains(full.ResponseContent, "[image pending: attachment") ||
		strings.Contains(full.ResponseContent, b64(outImg)[:64]) {
		t.Fatalf("response_content not honest pending marker: %.300s", full.ResponseContent)
	}
	if !strings.Contains(full.UpstreamRequestBody, "[image pending: attachment") {
		t.Fatalf("upstream_request_body missing pending marker: %.300s", full.UpstreamRequestBody)
	}
	savedOnly, err := op.RelayLogSavedAttachments(ctx, logID, &dbmodel.RelayLogScope{UserID: 1})
	if err != nil || len(savedOnly) != 0 {
		t.Fatalf("wrong-owner saved visibility = %+v err=%v", savedOnly, err)
	}
}

func TestArchiveQueueFull129thToolTurnCompletesMainLogOnceDropPlusOne(t *testing.T) {
	ctx := setupArchiveRelay(t)
	enableArchive(t)
	resume := logimage.PauseAttachmentWorkerForTest()
	defer resume()
	for i := 0; i < logimage.AttachmentSlots; i++ {
		img := fakeImage(t, 400+i)
		if ok, reason := logimage.SubmitAttachment(b64(img), false, nil); !ok {
			t.Fatalf("fill %d rejected: %s", i, reason)
		}
	}
	beforeDrops := logimage.AttachmentStatsSnapshot().DroppedTotal
	img := fakeImage(t, 4096)
	code, body, elapsed := runArchiveChat(t, ctx, "arch-full-129", b64(img))
	if code != http.StatusOK || !strings.Contains(string(body), `"ok"`) {
		t.Fatalf("129th request failed: %d %s", code, body)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("129th request blocked behind full archive queue: %v", elapsed)
	}
	afterDrops := logimage.AttachmentStatsSnapshot().DroppedTotal
	if afterDrops != beforeDrops+1 {
		t.Fatalf("drop delta = %d, want 1", afterDrops-beforeDrops)
	}
	if err := op.RelayLogSaveDBTask(ctx); err != nil {
		t.Fatal(err)
	}
	logs := logsByModel(t, "arch-full-129")
	if len(logs) != 1 {
		t.Fatalf("main log rows = %d, want 1", len(logs))
	}
	view, err := op.RelayLogAttachmentList(ctx, logs[0].ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Saved) != 0 || len(view.Pending) != 0 || len(view.Omitted) != 1 {
		t.Fatalf("full queue attachment view = %+v", view)
	}
	if view.Omitted[0].Reason != "queue_full" {
		t.Fatalf("omitted reason = %q", view.Omitted[0].Reason)
	}
	if !strings.Contains(logs[0].RequestContent, "[image omitted:") {
		t.Fatalf("body missing omitted placeholder: %.300s", logs[0].RequestContent)
	}
	resume()
	archiveWaitAll(t)
}

func TestArchiveSynchronousWriterNegativeControlFails(t *testing.T) {
	ctx := setupArchiveRelay(t)
	enableArchive(t)
	img := fakeImage(t, 2048)
	archiveSyncWriteHookForTest = func() { time.Sleep(250 * time.Millisecond) }
	t.Cleanup(func() { archiveSyncWriteHookForTest = nil })

	done := make(chan time.Duration, 1)
	go func() {
		_, _, d := runArchiveChat(t, ctx, "arch-negative-control", b64(img))
		done <- d
	}()
	select {
	case d := <-done:
		t.Fatalf("synchronous writer negative control was not detected (finished in %v)", d)
	case <-time.After(80 * time.Millisecond):
		// Negative control fails the non-blocking budget as expected; let it finish.
	}
	select {
	case d := <-done:
		if d < 200*time.Millisecond {
			t.Fatalf("sync hook duration = %v, want blocked", d)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("negative control did not finish")
	}
	archiveSyncWriteHookForTest = nil
	code, _, elapsed := runArchiveChat(t, ctx, "arch-negative-control-async", b64(img))
	if code != http.StatusOK || elapsed >= 200*time.Millisecond {
		t.Fatalf("async path should not block: code=%d elapsed=%v", code, elapsed)
	}
	archiveWaitAll(t)
}

// fourPostResult records one real 4-POST dependent-tool sequence.
type fourPostResult struct {
	statuses     []int
	responses    [][]byte
	firstByte    []time.Duration
	terminal     []time.Duration
	localTool    []time.Duration
	finalContent string
	logTokens    [][2]int
}

func runFourPostSequence(t *testing.T, ctx context.Context, modelName string, withImage bool) fourPostResult {
	t.Helper()
	img := fakeImage(t, 1024)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Messages []map[string]any `json:"messages"`
		}
		_ = json.Unmarshal(raw, &req)
		has := func(needle string) bool {
			for _, m := range req.Messages {
				if m["role"] == "tool" {
					if s, _ := m["content"].(string); strings.Contains(s, needle) {
						return true
					}
				}
			}
			return false
		}
		hasA, hasB, hasC := has("A-result-42"), has("B-result-84"), has("C-result-126")
		var message map[string]any
		finish := "tool_calls"
		switch {
		case !hasA && !hasB && !hasC:
			message = map[string]any{
				"role": "assistant",
				"tool_calls": []map[string]any{{
					"id": "call_a", "type": "function",
					"function": map[string]any{"name": "step_a", "arguments": `{"seed":"A"}`},
				}},
			}
		case hasA && !hasB && !hasC:
			message = map[string]any{
				"role": "assistant",
				"tool_calls": []map[string]any{{
					"id": "call_b", "type": "function",
					"function": map[string]any{"name": "step_b", "arguments": `{"from_a":"A-result-42"}`},
				}},
			}
		case hasA && hasB && !hasC:
			message = map[string]any{
				"role": "assistant",
				"tool_calls": []map[string]any{{
					"id": "call_c", "type": "function",
					"function": map[string]any{"name": "step_c", "arguments": `{"from_b":"B-result-84"}`},
				}},
			}
		case hasA && hasB && hasC:
			message = map[string]any{"role": "assistant", "content": "final C-result-126"}
			finish = "stop"
		default:
			http.Error(w, "dependency chain broken", http.StatusInternalServerError)
			return
		}
		payload, _ := json.Marshal(map[string]any{
			"id": "c1", "object": "chat.completion", "created": 1, "model": modelName,
			"choices": []map[string]any{{"index": 0, "message": message, "finish_reason": finish}},
			"usage":   map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
		})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(payload)
	}))
	t.Cleanup(upstream.Close)
	createImageBridgeGroup(t, ctx, upstream.URL, modelName, modelName, outbound.OutboundTypeOpenAIChat)

	messages := []map[string]any{{"role": "user", "content": "start"}}
	if withImage {
		messages[0]["content"] = []map[string]any{
			{"type": "text", "text": "start"},
			{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64," + b64(img)}},
		}
	}
	var res fourPostResult
	for round := 0; round < 4; round++ {
		body, _ := json.Marshal(map[string]any{"model": modelName, "messages": messages})
		rec := &archiveTimingWriter{}
		c, _ := gin.CreateTestContext(rec)
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		c.Request = req
		c.Set("api_key_id", 0)
		c.Set("user_id", 0)
		c.Set("request_ip", "127.0.0.1")
		start := time.Now()
		Handler(inbound.InboundTypeOpenAIChat, c)
		end := time.Now()
		status := rec.code
		if status == 0 {
			status = http.StatusOK
		}
		res.statuses = append(res.statuses, status)
		res.responses = append(res.responses, append([]byte(nil), rec.body.Bytes()...))
		if !rec.firstByte().IsZero() {
			res.firstByte = append(res.firstByte, rec.firstByte().Sub(start))
		} else {
			res.firstByte = append(res.firstByte, end.Sub(start))
		}
		res.terminal = append(res.terminal, end.Sub(start))
		if status != http.StatusOK {
			t.Fatalf("round %d status=%d body=%s", round, status, rec.body.String())
		}
		var resp struct {
			Choices []struct {
				Message struct {
					Content   string `json:"content"`
					ToolCalls []struct {
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"message"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(rec.body.Bytes(), &resp); err != nil || len(resp.Choices) == 0 {
			t.Fatalf("round %d decode response: %v %.200s", round, err, rec.body.String())
		}
		msg := resp.Choices[0].Message
		if len(msg.ToolCalls) == 0 {
			res.finalContent = msg.Content
			break
		}
		call := msg.ToolCalls[0]
		toolStart := time.Now()
		var toolResult string
		switch call.Function.Name {
		case "step_a":
			if !strings.Contains(call.Function.Arguments, "A") {
				t.Fatalf("step_a args = %s", call.Function.Arguments)
			}
			toolResult = "A-result-42"
		case "step_b":
			if !strings.Contains(call.Function.Arguments, "A-result-42") {
				t.Fatalf("step_b did not depend on A result: %s", call.Function.Arguments)
			}
			toolResult = "B-result-84"
		case "step_c":
			if !strings.Contains(call.Function.Arguments, "B-result-84") {
				t.Fatalf("step_c did not depend on B result: %s", call.Function.Arguments)
			}
			toolResult = "C-result-126"
		default:
			t.Fatalf("unexpected tool %q", call.Function.Name)
		}
		res.localTool = append(res.localTool, time.Since(toolStart))
		assistant := map[string]any{
			"role": "assistant",
			"tool_calls": []map[string]any{{
				"id": call.ID, "type": "function",
				"function": map[string]any{"name": call.Function.Name, "arguments": call.Function.Arguments},
			}},
		}
		messages = append(messages, assistant, map[string]any{
			"role": "tool", "tool_call_id": call.ID, "content": toolResult,
		})
	}
	if res.finalContent != "final C-result-126" {
		t.Fatalf("final content = %q", res.finalContent)
	}
	if err := op.RelayLogSaveDBTask(ctx); err != nil {
		t.Fatal(err)
	}
	logs := logsByModel(t, modelName)
	if len(logs) != 4 {
		t.Fatalf("main log rows = %d, want 4 (one per POST)", len(logs))
	}
	for _, l := range logs {
		res.logTokens = append(res.logTokens, [2]int{l.InputTokens, l.OutputTokens})
	}
	return res
}

func normalizeChatResponseID(b []byte) []byte {
	return regexp.MustCompile(`"id":"chatcmpl-[^"]+"`).ReplaceAll(b, []byte(`"id":"chatcmpl-NORMALIZED"`))
}

func TestArchiveFourPostDependentToolsTerminalBillingBytesIdentical(t *testing.T) {
	var off fourPostResult
	t.Run("off", func(t *testing.T) {
		ctx := setupArchiveRelay(t)
		_ = op.SettingSetString(dbmodel.SettingKeyArchiveAsyncEnabled, "false")
		off = runFourPostSequence(t, ctx, "arch-4post-model", true)
		archiveWaitAll(t)
	})
	t.Run("on", func(t *testing.T) {
		ctx := setupArchiveRelay(t)
		enableArchive(t)
		on := runFourPostSequence(t, ctx, "arch-4post-model", true)
		archiveWaitAll(t)
		if err := op.RelayLogSaveDBTask(ctx); err != nil {
			t.Fatal(err)
		}
		for i := range off.responses {
			if !bytes.Equal(normalizeChatResponseID(off.responses[i]), normalizeChatResponseID(on.responses[i])) {
				t.Fatalf("round %d returned bytes differ with archive on/off: off=%s on=%s", i, off.responses[i], on.responses[i])
			}
			if off.statuses[i] != on.statuses[i] || off.logTokens[i] != on.logTokens[i] {
				t.Fatalf("round %d terminal/billing differ: off=%d/%v on=%d/%v", i, off.statuses[i], off.logTokens[i], on.statuses[i], on.logTokens[i])
			}
		}
		logs := logsByModel(t, "arch-4post-model")
		if len(logs) != 4 {
			t.Fatalf("on logs = %d", len(logs))
		}
		for _, l := range logs {
			view, err := op.RelayLogAttachmentList(ctx, l.ID, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(view.Saved) == 0 {
				t.Fatalf("log %d has no saved attachments: %+v", l.ID, view)
			}
			if !strings.Contains(l.RequestContent, "[image pending: attachment") {
				t.Fatalf("log %d request content not honest pending marker", l.ID)
			}
		}
	})
}

func TestArchiveAttachmentSizeBoundaryAndLargeIconOmitted(t *testing.T) {
	ctx := setupArchiveRelay(t)
	enableArchive(t)
	imgA := fakeImage(t, 49151)
	imgB := fakeImage(t, 49152)
	encA := base64.RawStdEncoding.EncodeToString(imgA)
	encB := base64.StdEncoding.EncodeToString(imgB)
	if len(encA) != 65535 || len(encB) != 65536 {
		t.Fatalf("fixture lengths: %d %d", len(encA), len(encB))
	}
	code, _, _ := runArchiveChat(t, ctx, "arch-boundary-65535", encA)
	if code != http.StatusOK {
		t.Fatalf("65535 status %d", code)
	}
	code, _, _ = runArchiveChat(t, ctx, "arch-boundary-65536", encB)
	if code != http.StatusOK {
		t.Fatalf("65536 status %d", code)
	}
	code, _, _ = runArchiveChat(t, ctx, "arch-boundary-65537", encB+"A")
	if code != http.StatusOK {
		t.Fatalf("65537 status %d", code)
	}
	archiveWaitAll(t)
	if err := op.RelayLogSaveDBTask(ctx); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		model string
		hash  string
	}{
		{"arch-boundary-65535", sha(imgA)},
		{"arch-boundary-65536", sha(imgB)},
	} {
		logs := logsByModel(t, tc.model)
		if len(logs) != 1 {
			t.Fatalf("%s logs=%d", tc.model, len(logs))
		}
		view, err := op.RelayLogAttachmentList(ctx, logs[0].ID, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(view.Saved) != 1 || view.Saved[0].Hash != tc.hash {
			t.Fatalf("%s saved=%+v", tc.model, view)
		}
	}
	logs := logsByModel(t, "arch-boundary-65537")
	if len(logs) != 1 {
		t.Fatalf("65537 logs=%d", len(logs))
	}
	view, err := op.RelayLogAttachmentList(ctx, logs[0].ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Omitted) != 1 || len(view.Saved) != 0 {
		t.Fatalf("65537 view=%+v", view)
	}
	if !strings.Contains(logs[0].RequestContent, "[image omitted:") ||
		!strings.Contains(logs[0].RequestContent, "exceeds 64KiB attachment budget") {
		t.Fatalf("65537 body not honestly omitted: %.300s", logs[0].RequestContent)
	}
}

func TestArchiveOffStatsAndAllocsNoDelta(t *testing.T) {
	ctx := setupArchiveRelay(t)
	_ = op.SettingSetString(dbmodel.SettingKeyArchiveAsyncEnabled, "false")
	before := ArchiveCaptureStatsSnapshot()
	img := fakeImage(t, 1500)
	for i := 0; i < 2; i++ {
		code, _, _ := runArchiveChat(t, ctx, fmt.Sprintf("arch-off-alloc-%d", i), b64(img))
		if code != http.StatusOK {
			t.Fatalf("off request status %d", code)
		}
	}
	archiveWaitAll(t)
	after := ArchiveCaptureStatsSnapshot()
	if after.Begins != before.Begins || after.ExtraReads != before.ExtraReads || after.WorkerStarts != before.WorkerStarts {
		t.Fatalf("off path hooks/reads/starts changed: %+v -> %+v", before, after)
	}
	m := &RelayMetrics{LogID: 999, UserID: 1, APIKeyID: 2}
	if c := newLogImageCaptureFor("request_content", &m.upstreamBodyLog.archive); c != nil && c.archive != nil {
		t.Fatal("archive capture unexpectedly active when off")
	}
	if allocs := testing.AllocsPerRun(100, func() {
		m := &RelayMetrics{LogID: 999, UserID: 1, APIKeyID: 2}
		m.beginArchiveCapture()
		m.setArchiveAttempt(3)
	}); allocs != 0 {
		t.Fatalf("off-path archive entry allocated %v", allocs)
	}
	var sink *imageCapture
	got := testing.AllocsPerRun(100, func() {
		var m RelayMetrics
		m.LogID = 999
		m.beginArchiveCapture()
		sink = newLogImageCaptureFor("request_content", &m.upstreamBodyLog.archive)
	})
	want := testing.AllocsPerRun(100, func() {
		sink = newLogImageCapture()
	})
	_ = sink
	if got != want {
		t.Fatalf("off-path capture factory alloc delta = %v (got %v want %v)", got-want, got, want)
	}

}

func archiveCreateChannel(t *testing.T, ctx context.Context, name, modelName, baseURL string, priority int, raceMode bool) {
	t.Helper()
	ch := dbmodel.Channel{
		Name: name, Type: outbound.OutboundTypeOpenAIChat, Enabled: true,
		BaseUrls: []dbmodel.BaseUrl{{URL: baseURL}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: name + "-key"}},
		Model:    modelName, Priority: priority, RaceMode: raceMode, RaceKeyConcurrency: 2,
	}
	if err := op.ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel %s: %v", name, err)
	}
}

func archiveChatRequest(t *testing.T, modelName, imageB64 string) (*httptest.ResponseRecorder, *gin.Context) {
	t.Helper()
	content := `[{"type":"text","text":"go"}`
	if imageB64 != "" {
		content += `,{"type":"image_url","image_url":{"url":"data:image/png;base64,` + imageB64 + `"}}`
	}
	content += `]`
	body := `{"model":"` + modelName + `","messages":[{"role":"user","content":` + content + `}]}`
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set("api_key_id", 0)
	c.Set("user_id", 0)
	c.Set("request_ip", "127.0.0.1")
	return rec, c
}

func TestArchiveRetryAttachmentsUseRealAttemptNumber(t *testing.T) {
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
	okUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c1","object":"chat.completion","created":1,"model":"arch-retry-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`))
	}))
	t.Cleanup(okUpstream.Close)
	archiveCreateChannel(t, ctx, "retry-fail", "arch-retry-model", failUpstream.URL, 1, false)
	archiveCreateChannel(t, ctx, "retry-ok", "arch-retry-model", okUpstream.URL, 2, false)

	img := fakeImage(t, 2048)
	rec, c := archiveChatRequest(t, "arch-retry-model", b64(img))
	Handler(inbound.InboundTypeOpenAIChat, c)
	if rec.Code != http.StatusOK {
		t.Fatalf("retry request failed: %d %s", rec.Code, rec.Body.String())
	}
	archiveWaitAll(t)
	if err := op.RelayLogSaveDBTask(ctx); err != nil {
		t.Fatal(err)
	}
	logs := logsByModel(t, "arch-retry-model")
	if len(logs) != 1 {
		t.Fatalf("logs = %d", len(logs))
	}
	if len(logs[0].Attempts) < 2 {
		t.Fatalf("expected retry attempts, got %+v", logs[0].Attempts)
	}
	view, err := op.RelayLogAttachmentList(ctx, logs[0].ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Saved) == 0 {
		t.Fatalf("no saved retry attachments: %+v", view)
	}
	fields := map[string]bool{}
	for _, a := range view.Saved {
		if a.Attempt != 2 {
			t.Fatalf("retry attachment used wrong attempt: %+v", a)
		}
		fields[a.Field] = true
	}
	if !fields["request_content"] || !fields["upstream_request_body"] {
		t.Fatalf("saved retry fields = %+v", view.Saved)
	}
	var attempt1Rows int64
	if err := db.GetDB().Model(&dbmodel.RelayLogAttachment{}).
		Where("log_id = ? AND attempt = 1", logs[0].ID).Count(&attempt1Rows).Error; err != nil {
		t.Fatal(err)
	}
	if attempt1Rows != 0 {
		t.Fatalf("stale attempt=1 attachment rows = %d", attempt1Rows)
	}
	full, err := op.RelayLogGetByID(ctx, logs[0].ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if full.Attachments == nil || len(full.Attachments.Saved) != len(view.Saved) {
		t.Fatalf("detail attachments not returned: %+v", full.Attachments)
	}
}

func TestArchiveRaceWinnerAttachmentsRetained(t *testing.T) {
	ctx := setupArchiveRelay(t)
	enableArchive(t)
	if err := op.SettingSetInt(dbmodel.SettingKeyUpstreamRequestBodyLog, 1); err != nil {
		t.Fatal(err)
	}
	loserImg := fakeImage(t, 2048)
	winnerImg := fakeImage(t, 3072)
	loserArrived := make(chan struct{})
	winnerArrived := make(chan struct{})
	var loserOnce, winnerOnce sync.Once
	signalArrival := func(ch chan struct{}, once *sync.Once) {
		once.Do(func() { close(ch) })
	}
	waitBoth := func(r *http.Request, side string) bool {
		select {
		case <-loserArrived:
		case <-r.Context().Done():
			t.Errorf("race %s canceled before loser endpoint arrived", side)
			return false
		case <-time.After(10 * time.Second):
			t.Errorf("race %s timed out waiting for loser endpoint", side)
			return false
		}
		select {
		case <-winnerArrived:
		case <-r.Context().Done():
			t.Errorf("race %s canceled before winner endpoint arrived", side)
			return false
		case <-time.After(10 * time.Second):
			t.Errorf("race %s timed out waiting for winner endpoint", side)
			return false
		}
		return true
	}
	loser := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		signalArrival(loserArrived, &loserOnce)
		if !waitBoth(r, "loser") {
			return
		}
		time.Sleep(120 * time.Millisecond)
		http.Error(w, `{"error":{"message":"lose"}}`, http.StatusInternalServerError)
	}))
	t.Cleanup(loser.Close)
	winner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		signalArrival(winnerArrived, &winnerOnce)
		if !waitBoth(r, "winner") {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c1","object":"chat.completion","created":1,"model":"arch-race-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`))
	}))
	t.Cleanup(winner.Close)
	overrideFor := func(img []byte) *string {
		v := `{"messages":[{"role":"user","content":[{"type":"text","text":"go"},{"type":"image_url","image_url":{"url":"data:image/png;base64,` + b64(img) + `"}}]}]}`
		return &v
	}
	loserCh := dbmodel.Channel{
		Name: "race-loser", Type: outbound.OutboundTypeOpenAIChat, Enabled: true,
		BaseUrls: []dbmodel.BaseUrl{{URL: loser.URL}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "race-loser-key"}},
		Model:    "arch-race-model", Priority: 1, RaceMode: true, RaceKeyConcurrency: 2,
		ParamOverride: overrideFor(loserImg),
	}
	winnerCh := dbmodel.Channel{
		Name: "race-winner", Type: outbound.OutboundTypeOpenAIChat, Enabled: true,
		BaseUrls: []dbmodel.BaseUrl{{URL: winner.URL}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "race-winner-key"}},
		Model:    "arch-race-model", Priority: 1, RaceMode: true, RaceKeyConcurrency: 2,
		ParamOverride: overrideFor(winnerImg),
	}
	for _, ch := range []*dbmodel.Channel{&loserCh, &winnerCh} {
		if err := op.ChannelCreate(ch, ctx); err != nil {
			t.Fatalf("create race channel %s: %v", ch.Name, err)
		}
	}

	rec, c := archiveChatRequest(t, "arch-race-model", b64(winnerImg))
	Handler(inbound.InboundTypeOpenAIChat, c)
	if rec.Code != http.StatusOK {
		t.Fatalf("race request failed: %d %s", rec.Code, rec.Body.String())
	}
	select {
	case <-loserArrived:
	default:
		t.Fatal("race loser endpoint never arrived")
	}
	select {
	case <-winnerArrived:
	default:
		t.Fatal("race winner endpoint never arrived")
	}
	archiveWaitAll(t)
	if err := op.RelayLogSaveDBTask(ctx); err != nil {
		t.Fatal(err)
	}
	logs := logsByModel(t, "arch-race-model")
	if len(logs) != 1 {
		t.Fatalf("logs = %d", len(logs))
	}
	if len(logs[0].Attempts) < 2 {
		t.Fatalf("expected winner and loser attempts, got %+v", logs[0].Attempts)
	}
	winnerAttempt := 0
	for _, a := range logs[0].Attempts {
		if a.Status == dbmodel.AttemptSuccess && a.ChannelID == winnerCh.ID {
			winnerAttempt = a.AttemptNum
		}
	}
	if winnerAttempt <= 0 {
		t.Fatalf("winner attempt missing: %+v", logs[0].Attempts)
	}
	view, err := op.RelayLogAttachmentList(ctx, logs[0].ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Saved) != 2 || len(view.Pending) != 0 || len(view.Omitted) != 0 || len(view.Unavailable) != 0 {
		t.Fatalf("race winner attachment view = %+v", view)
	}
	seen := map[string]bool{}
	for _, a := range view.Saved {
		if a.Attempt != winnerAttempt {
			t.Fatalf("attachment attempt = %d, want winner attempt %d: %+v", a.Attempt, winnerAttempt, a)
		}
		if a.Hash == sha(loserImg) {
			t.Fatalf("loser attachment leaked: %+v", a)
		}
		if a.Hash != sha(winnerImg) {
			t.Fatalf("winner attachment has wrong image: %+v", a)
		}
		seen[a.Field] = true
	}
	if !seen["request_content"] || !seen["upstream_request_body"] {
		t.Fatalf("winner attachment fields = %+v", seen)
	}
	for _, hash := range logs[0].ImageHashes {
		if hash == sha(loserImg) {
			t.Fatalf("loser image hash leaked into parent log: %v", logs[0].ImageHashes)
		}
	}
	if st := ArchiveCaptureStatsSnapshot(); st.StagingBatches != 0 || st.StagingBytes != 0 {
		t.Fatalf("staged race batches leaked: %+v", st)
	}
}

func TestArchiveImagesMultipartUsesRawBytesEntry(t *testing.T) {
	ctx := setupArchiveRelay(t)
	enableArchive(t)
	if err := op.SettingSetInt(dbmodel.SettingKeyUpstreamRequestBodyLog, 1); err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"created":1,"data":[{"url":"https://img.example/a.png"}],"usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	t.Cleanup(upstream.Close)
	archiveCreateChannel(t, ctx, "img-multipart", "arch-images-multipart", upstream.URL, 1, false)

	img := fakeImage(t, 2048)
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("model", "arch-images-multipart")
	_ = mw.WriteField("prompt", "edit this")
	part, err := mw.CreateFormFile("image", "reference.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(img); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/images/edits", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	c.Request = req
	c.Set("api_key_id", 0)
	c.Set("user_id", 0)
	c.Set("request_ip", "127.0.0.1")
	ImagesHandler("/images/edits", c)
	if rec.Code != http.StatusOK {
		t.Fatalf("images multipart failed: %d %s", rec.Code, rec.Body.String())
	}
	archiveWaitAll(t)
	if err := op.RelayLogSaveDBTask(ctx); err != nil {
		t.Fatal(err)
	}
	logs := logsByModel(t, "arch-images-multipart")
	if len(logs) != 1 {
		t.Fatalf("logs = %d", len(logs))
	}
	view, err := op.RelayLogAttachmentList(ctx, logs[0].ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Saved) != 1 || view.Saved[0].Hash != sha(img) || view.Saved[0].Field != "upstream_request_body" {
		t.Fatalf("multipart raw attachment not saved: %+v", view)
	}
	if len(view.Unavailable) != 0 {
		t.Fatalf("multipart raw attachment unavailable: %+v", view.Unavailable)
	}
}

func TestArchiveRawProtocolEntryUsesAsyncArchive(t *testing.T) {
	ctx := setupArchiveRelay(t)
	enableArchive(t)
	if err := op.SettingSetInt(dbmodel.SettingKeyUpstreamRequestBodyLog, 1); err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[],"usage":{"prompt_tokens":1,"total_tokens":1}}`))
	}))
	t.Cleanup(upstream.Close)
	createRawProtocolGroup(t, ctx, upstream.URL, "arch-raw-model", "arch-raw-model", "raw-key")
	img := fakeImage(t, 1500)
	body := `{"model":"arch-raw-model","image":"data:image/png;base64,` + b64(img) + `"}`
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/rerank", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set("api_key_id", 0)
	c.Set("user_id", 0)
	c.Set("request_ip", "127.0.0.1")
	RawProtocolHandler(RawProtocolOptions{Endpoint: "/rerank", Name: "rerank"}, c)
	if rec.Code != http.StatusOK {
		t.Fatalf("raw protocol failed: %d %s", rec.Code, rec.Body.String())
	}
	archiveWaitAll(t)
	if err := op.RelayLogSaveDBTask(ctx); err != nil {
		t.Fatal(err)
	}
	logs := logsByModel(t, "arch-raw-model")
	if len(logs) != 1 {
		t.Fatalf("logs = %d", len(logs))
	}
	view, err := op.RelayLogAttachmentList(ctx, logs[0].ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	fields := map[string]bool{}
	for _, a := range view.Saved {
		if a.Hash == sha(img) {
			fields[a.Field] = true
		}
	}
	if !fields["request_content"] || !fields["upstream_request_body"] {
		t.Fatalf("raw archive fields = %+v saved=%+v", fields, view.Saved)
	}
}

func TestArchiveDataURLBudgetBeforeSerialization(t *testing.T) {
	ctx := setupArchiveRelay(t)
	enableArchive(t)
	policy := op.ArchivePolicySnapshot()
	if policy == nil || !policy.Enabled {
		t.Fatal("archive policy not enabled")
	}
	cap := &archiveImageCapture{meta: archiveCaptureMeta{policy: policy, logID: 1}, field: "response_content"}
	huge := "data:image/png;base64," + strings.Repeat("A", 70000)
	if inner := cap.captureDataURLString(huge); inner != "" {
		t.Fatalf("over-budget data URL accepted: %s", inner)
	}
	if len(cap.omitted) != 1 || cap.omitted[0].reason != omitReasonAttachmentTooLarge {
		t.Fatalf("over-budget omission = %+v", cap.omitted)
	}
	_ = ctx
}

func TestArchiveDetailJSONIncludesAttachmentsForCacheHit(t *testing.T) {
	ctx := setupArchiveRelay(t)
	enableArchive(t)
	if err := op.SettingSetInt(dbmodel.SettingKeyUpstreamRequestBodyLog, 1); err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c1","object":"chat.completion","created":1,"model":"arch-detail-cache","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`))
	}))
	t.Cleanup(upstream.Close)
	archiveCreateChannel(t, ctx, "detail-cache", "arch-detail-cache", upstream.URL, 1, false)
	img := fakeImage(t, 2048)
	rec, c := archiveChatRequest(t, "arch-detail-cache", b64(img))
	Handler(inbound.InboundTypeOpenAIChat, c)
	if rec.Code != http.StatusOK {
		t.Fatalf("request failed: %d %s", rec.Code, rec.Body.String())
	}
	archiveWaitAll(t)
	// The pending ring is process-wide, even when each test opens its own DB.
	// Check this request's ID, not the number of unrelated rows still in the ring.
	id := relayRequestLogID(c)
	if id == 0 {
		t.Fatal("request did not receive a log ID")
	}
	var stored int64
	if err := db.GetDB().Model(&dbmodel.RelayLog{}).Where("id = ?", id).Count(&stored).Error; err != nil || stored != 0 {
		t.Fatalf("expected an unflushed log, stored=%d err=%v", stored, err)
	}
	full, err := op.RelayLogGetByID(ctx, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Attachments *dbmodel.RelayLogAttachmentView `json:"attachments"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if body.Attachments == nil || len(body.Attachments.Saved) == 0 {
		t.Fatal("detail JSON missing cached attachments")
	}
	for _, a := range body.Attachments.Saved {
		if a.LogID != id || a.Hash != sha(img) {
			t.Fatal("detail JSON returned another request's attachment")
		}
	}
}
