package relay

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// 凭据脱敏审计钩子（redact_audit_hook.go）的契约测试：
//  1. 命中 + 还原 → restored，片段带原文/占位符/上下文，检测器字母来自真实命中；
//  2. 零命中 → clean，不落片段；
//  3. fail-closed（引擎不可用）→ failed，错误文本不含原文；
//  4. 审计钩子自身失败（sink panic）绝不影响转发。
//
// “keep_days=0 不存片段” 的落库语义在 op 层测试里固定（op/redact_audit_test.go），
// 钩子只负责把片段交给 sink。

// init pins the relay-package tests to a no-op audit sink. Without it every
// redaction test in this package would start the real async writer against its
// temp SQLite and log "database is closed" at teardown. Tests that assert events
// install their own collector explicitly (useRedactAuditCollector).
func init() {
	redactAuditSink = func(dbmodel.RedactEvent) {}
}

type redactAuditCollector struct {
	mu     sync.Mutex
	events []dbmodel.RedactEvent
}

func (c *redactAuditCollector) record(ev dbmodel.RedactEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, ev)
}

func (c *redactAuditCollector) take() []dbmodel.RedactEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.events
	c.events = nil
	return out
}

func useRedactAuditCollector(t *testing.T) *redactAuditCollector {
	t.Helper()
	collector := &redactAuditCollector{}
	previous := redactAuditSink
	redactAuditSink = collector.record
	t.Cleanup(func() { redactAuditSink = previous })
	return collector
}

// decodeRedactAuditSnippets decodes the JSON columns of one collected event for assertions.
func decodeRedactAuditSnippets(t *testing.T, ev dbmodel.RedactEvent) []dbmodel.RedactSnippet {
	t.Helper()
	var snippets []dbmodel.RedactSnippet
	if err := json.Unmarshal([]byte(ev.SnippetsJSON), &snippets); err != nil {
		t.Fatalf("decode snippets %q: %v", ev.SnippetsJSON, err)
	}
	return snippets
}

func redactAuditDetectors(t *testing.T, ev dbmodel.RedactEvent) []string {
	t.Helper()
	var detectors []string
	if err := json.Unmarshal([]byte(ev.DetectorsJSON), &detectors); err != nil {
		t.Fatalf("decode detectors %q: %v", ev.DetectorsJSON, err)
	}
	return detectors
}

// 命中 + 还原：客户端拿到原文，审计行是 restored，片段同时带原文与占位符。
func TestRedactAuditRecordsHitAndRestore(t *testing.T) {
	setupRedactDB(t)
	collector := useRedactAuditCollector(t)

	const email = "a@example.com"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, 1<<20)
		n, _ := r.Body.Read(buf)
		token := ""
		if m := redactTokenRe.FindString(string(buf[:n])); m != "" {
			token = m
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"the address is ` + token + `"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`))
	}))
	t.Cleanup(upstream.Close)
	newRedactChannel(t, upstream.URL, true)

	engine := newRedactGinEngine()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"request-model","messages":[{"role":"user","content":"my contact is `+email+` please remember"}]}`))
	engine.ServeHTTP(rec, c.Request)

	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), email) {
		t.Fatalf("client did not see the restored secret: %s", rec.Body.String())
	}
	events := collector.take()
	if len(events) != 1 {
		t.Fatalf("one attempt must emit exactly one event, got %d: %+v", len(events), events)
	}
	ev := events[0]
	if ev.Outcome != dbmodel.RedactOutcomeRestored {
		t.Fatalf("outcome = %q, want restored (event %+v)", ev.Outcome, ev)
	}
	if ev.HitCount < 1 || ev.RestoredCount < 1 {
		t.Fatalf("hit/restored counts = %d/%d, want >=1/>=1", ev.HitCount, ev.RestoredCount)
	}
	if ev.ChannelID == 0 || ev.ChannelName == "" {
		t.Fatalf("event must carry channel identity: %+v", ev)
	}
	if ev.RequestModel != "request-model" {
		t.Fatalf("request_model = %q, want request-model", ev.RequestModel)
	}
	if ev.ErrorMsg != "" {
		t.Fatalf("restored event must not carry an error: %q", ev.ErrorMsg)
	}
	detectors := redactAuditDetectors(t, ev)
	if len(detectors) != 1 || detectors[0] != "E" {
		t.Fatalf("detectors = %v, want [E]", detectors)
	}
	snippets := decodeRedactAuditSnippets(t, ev)
	if len(snippets) != 1 {
		t.Fatalf("snippets = %+v, want exactly one", snippets)
	}
	snippet := snippets[0]
	if snippet.Before != email {
		t.Fatalf("snippet before = %q, want %q", snippet.Before, email)
	}
	if !redactTokenRe.MatchString(snippet.After) {
		t.Fatalf("snippet after = %q, want a placeholder", snippet.After)
	}
	if !strings.Contains(snippet.Context, snippet.After) {
		t.Fatalf("snippet context = %q, want it centred on the placeholder", snippet.Context)
	}
}

// 零命中：clean、无片段、无检测器；且不得因为审计钩子改变转发结果。
func TestRedactAuditRecordsCleanScan(t *testing.T) {
	setupRedactDB(t)
	collector := useRedactAuditCollector(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"plain answer"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`))
	}))
	t.Cleanup(upstream.Close)
	newRedactChannel(t, upstream.URL, true)

	engine := newRedactGinEngine()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"request-model","messages":[{"role":"user","content":"nothing sensitive here"}]}`))
	engine.ServeHTTP(rec, c.Request)

	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "plain answer") {
		t.Fatalf("clean request must pass through unchanged: %d %s", rec.Code, rec.Body.String())
	}
	events := collector.take()
	if len(events) != 1 {
		t.Fatalf("clean attempt must emit exactly one event, got %d", len(events))
	}
	ev := events[0]
	if ev.Outcome != dbmodel.RedactOutcomeClean || ev.HitCount != 0 || ev.RestoredCount != 0 {
		t.Fatalf("clean event = %+v", ev)
	}
	if ev.SnippetsJSON != "[]" || ev.DetectorsJSON != "[]" {
		t.Fatalf("clean event must not carry snippets/detectors: %q %q", ev.SnippetsJSON, ev.DetectorsJSON)
	}
}

// fail-closed：引擎不可用 → 请求被拒，审计行是 failed 且错误文本不含请求原文。
func TestRedactAuditRecordsFailClosed(t *testing.T) {
	setupRedactDB(t)
	collector := useRedactAuditCollector(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("fail-closed attempt must never reach the upstream")
	}))
	t.Cleanup(upstream.Close)
	newRedactChannel(t, upstream.URL, true)

	previousErr := redactEngineTestErr
	redactEngineTestErr = errors.New("engine unavailable for test")
	t.Cleanup(func() { redactEngineTestErr = previousErr })

	const email = "a@example.com"
	engine := newRedactGinEngine()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"request-model","messages":[{"role":"user","content":"my contact is `+email+`"}]}`))
	engine.ServeHTTP(rec, c.Request)

	if rec.Code == http.StatusOK {
		t.Fatalf("fail-closed attempt must not succeed: %s", rec.Body.String())
	}
	events := collector.take()
	if len(events) == 0 {
		t.Fatal("a fail-closed attempt must emit at least one failed event")
	}
	for _, ev := range events {
		if ev.Outcome != dbmodel.RedactOutcomeFailed {
			t.Fatalf("outcome = %q, want failed (event %+v)", ev.Outcome, ev)
		}
		if ev.ErrorMsg == "" {
			t.Fatal("failed event must carry an error message")
		}
		raw, err := json.Marshal(ev)
		if err != nil {
			t.Fatalf("marshal event: %v", err)
		}
		if strings.Contains(string(raw), email) {
			t.Fatalf("failed event leaked the request raw value: %s", raw)
		}
		if ev.SnippetsJSON != "[]" {
			t.Fatalf("failed event must not carry snippets: %q", ev.SnippetsJSON)
		}
	}
}

// 钩子自身失败绝不影响转发：sink 直接 panic，请求照常 200。
func TestRedactAuditSinkPanicNeverBreaksForwarding(t *testing.T) {
	setupRedactDB(t)
	previous := redactAuditSink
	redactAuditSink = func(dbmodel.RedactEvent) { panic("audit sink exploded") }
	t.Cleanup(func() { redactAuditSink = previous })

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"plain answer"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`))
	}))
	t.Cleanup(upstream.Close)
	newRedactChannel(t, upstream.URL, true)

	engine := newRedactGinEngine()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"request-model","messages":[{"role":"user","content":"nothing sensitive here"}]}`))
	engine.ServeHTTP(rec, c.Request)

	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "plain answer") {
		t.Fatalf("a panicking audit sink must not affect forwarding: %d %s", rec.Code, rec.Body.String())
	}
}

// 同一 attempt 内同 Key 重试（relay_forward.go 的 prepareOutboundAttempt 循环）：
// 第一次扫描 clean、第二次扫描 fail-closed 时，failed 事件不能被 recorded 吞掉。
func TestRedactAuditFailedRescanStillRecordedAfterClean(t *testing.T) {
	setupRedactDB(t)
	collector := useRedactAuditCollector(t)

	req := &model.InternalLLMRequest{
		Model:      "request-model",
		RawRequest: []byte(`{"model":"request-model","messages":[{"role":"user","content":"nothing sensitive here"}]}`),
		Messages:   []model.Message{{Role: "user", Content: model.MessageContent{Content: strPtr("nothing sensitive here")}}},
	}
	ra := newRedactExclusionAttempt(t, req, "")
	t.Cleanup(ra.redactClose)
	if err := ra.applyInboundRedaction(); err != nil {
		t.Fatalf("first scan must be clean, got %v", err)
	}

	// Same-key retry: the retried body is over the fail-closed scan limit.
	oversize := append([]byte(nil), req.RawRequest...)
	oversize = append(oversize, bytes.Repeat([]byte("a"), redactMaxScanBytes+1)...)
	req.RawRequest = oversize
	if err := ra.applyInboundRedaction(); err == nil {
		t.Fatal("the retried scan must fail closed")
	}
	ra.redactClose()

	events := collector.take()
	if len(events) != 2 {
		t.Fatalf("want exactly clean + failed, got %d event(s): %+v", len(events), events)
	}
	if events[0].Outcome != dbmodel.RedactOutcomeClean {
		t.Fatalf("first event = %q, want clean", events[0].Outcome)
	}
	if events[1].Outcome != dbmodel.RedactOutcomeFailed || events[1].ErrorMsg == "" {
		t.Fatalf("second event = %+v, want failed with an error", events[1])
	}
	if strings.Contains(events[1].ErrorMsg, "nothing sensitive") {
		t.Fatalf("failed event leaked request text: %q", events[1].ErrorMsg)
	}
}
