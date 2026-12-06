package relay

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
)

// 出站缓存断点摘要提取：尾部断点抓得到（正文仍截断）、解析失败不阻塞不留残影、
// 非 Anthropic 形态优雅降级、落库 JSON 形态可控。

// >128KiB 的合成 Anthropic body：断点在 system[0] / tools[0] / messages[1].content[1]
// （最后那个是尾部的 tool_result）。正文照旧 128KiB 截断，摘要必须抓到被截掉的尾部路径。
func TestOutboundCacheSummaryCapturesTailBreakpointPastLogTruncation(t *testing.T) {
	pad := strings.Repeat("p", upstreamRequestBodyLogLimit+1024)
	body := []byte(`{"model":"claude-x","system":[{"type":"text","text":"sys",` +
		`"cache_control":{"type":"ephemeral"}}],"tools":[{"name":"t0",` +
		`"cache_control":{"type":"ephemeral","ttl":"1h"}}],"messages":[` +
		`{"role":"user","content":[{"type":"text","text":"` + pad + `"}]},` +
		`{"role":"user","content":[{"type":"text","text":"go on"},` +
		`{"type":"tool_result","tool_use_id":"toolu_1","content":"done",` +
		`"cache_control":{"type":"ephemeral"}}]}]}`)

	m := NewRelayMetrics(0, 0, "", "claude-x", nil)
	m.SetUpstreamRequestBody(body)

	// 落库正文尾部已经被截断（这正是不加摘要就看不到断点的原因）。
	if !strings.Contains(m.upstreamRequestBody, "truncated") {
		t.Fatalf("expected the stored body to be truncated, got %d bytes", len(m.upstreamRequestBody))
	}
	if strings.Contains(m.upstreamRequestBody, "tool_result") {
		t.Fatal("the tail tool_result block must be past the storage truncation point")
	}

	summary := outboundCacheSummaryFor(body, nil)
	if summary == nil {
		t.Fatal("truncated log body must not cost us the tail breakpoints")
	}
	if summary.Status != dbmodel.OutboundCacheSummaryStatusOK {
		t.Fatalf("status = %q", summary.Status)
	}
	if summary.BodyBytes != len(body) {
		t.Fatalf("BodyBytes = %d, want the full outbound size %d", summary.BodyBytes, len(body))
	}
	if summary.Total != 3 || summary.Truncated {
		t.Fatalf("Total = %d Truncated = %t, want 3/false", summary.Total, summary.Truncated)
	}
	wantPaths := map[string]string{
		"system[0]":              "text",
		"tools[0]":               "tool",
		"messages[1].content[1]": "tool_result",
	}
	got := map[string]dbmodel.OutboundCacheSlot{}
	for _, slot := range summary.Slots {
		got[slot.Path] = slot
	}
	for path, blockType := range wantPaths {
		slot, ok := got[path]
		if !ok {
			t.Fatalf("missing breakpoint %s in %#v", path, summary.Slots)
		}
		if slot.BlockType != blockType {
			t.Fatalf("%s block type = %q, want %q", path, slot.BlockType, blockType)
		}
	}
	if got["tools[0]"].TTL != "1h" {
		t.Fatalf("tools[0] ttl = %q, want 1h", got["tools[0]"].TTL)
	}
	if got["messages[1].content[1]"].CacheType != "ephemeral" {
		t.Fatalf("tool_result cache type = %q", got["messages[1].content[1]"].CacheType)
	}
}

// Slots 最多 8 个，Total 必须还是真实总数，超出置 Truncated。
func TestOutboundCacheSummaryCapsSlotsButKeepsRealTotal(t *testing.T) {
	var tools []string
	for i := 0; i < dbmodel.OutboundCacheSummaryMaxSlots+3; i++ {
		tools = append(tools, `{"name":"t","cache_control":{"type":"ephemeral"}}`)
	}
	body := []byte(`{"tools":[` + strings.Join(tools, ",") + `]}`)
	summary := outboundCacheSummaryFor(body, nil)
	if summary == nil {
		t.Fatal("tools-only Anthropic shape must still be summarised")
	}
	if summary.Total != dbmodel.OutboundCacheSummaryMaxSlots+3 {
		t.Fatalf("Total = %d, want %d", summary.Total, dbmodel.OutboundCacheSummaryMaxSlots+3)
	}
	if len(summary.Slots) != dbmodel.OutboundCacheSummaryMaxSlots {
		t.Fatalf("len(Slots) = %d, want %d", len(summary.Slots), dbmodel.OutboundCacheSummaryMaxSlots)
	}
	if !summary.Truncated {
		t.Fatal("slots beyond the cap must be flagged as truncated")
	}
}

// 解析失败不阻塞（只留 parse_error），下一次采集整体覆盖，采不到就清空——绝不留残影。
func TestOutboundCacheSummaryParseErrorThenOverwriteThenClear(t *testing.T) {
	broken := []byte(`{"model":"claude-x","messages":[{"content":[`)
	bad := outboundCacheSummaryFor(broken, nil)
	if bad == nil || bad.Status != dbmodel.OutboundCacheSummaryStatusParseError {
		t.Fatalf("a malformed Anthropic body must be recorded as parse_error, got %#v", bad)
	}
	if bad.BodyBytes != len(broken) || bad.Total != 0 || len(bad.Slots) != 0 {
		t.Fatalf("parse_error must only carry the size, got %#v", bad)
	}

	// 重发：解析函数按本次 body 给出结果，好的一次直接替掉上面那次失败。
	good := outboundCacheSummaryFor([]byte(`{"messages":[{"content":[{"type":"text","text":"x",`+
		`"cache_control":{"type":"ephemeral"}}]}]}`), nil)
	if good == nil || good.Status != dbmodel.OutboundCacheSummaryStatusOK {
		t.Fatalf("a successful resend must produce a clean summary, got %#v", good)
	}
	if good.Total != 1 || len(good.Slots) != 1 || good.Slots[0].Path != "messages[0].content[0]" {
		t.Fatalf("resend summary = %#v", good)
	}
	// 重发这次没采到东西（空 body）：结果必须是 nil，调用方据此清掉上一轮的数字。
	if again := outboundCacheSummaryFor(nil, nil); again != nil {
		t.Fatalf("an empty resend must yield nil, got %#v", again)
	}
}

// 只对 Anthropic 渠道（type 2）或真正像 Anthropic 的 body 提取；其它一律 nil（优雅降级）。
func TestOutboundCacheSummaryOnlyForAnthropicShapes(t *testing.T) {
	openai := &dbmodel.Channel{Type: 0}
	anthropic := &dbmodel.Channel{Type: 2}

	if s := outboundCacheSummaryFor([]byte(`{"model":"gpt","input":[{"role":"user","content":"hi"}]}`), openai); s != nil {
		t.Fatalf("a non-Anthropic JSON object must stay unsummarised, got %#v", s)
	}
	// 🔴 OpenAI chat 的 body 也带 messages / tools：两个键都不算 Anthropic 形状。
	if s := outboundCacheSummaryFor([]byte(`{"model":"gpt-4","messages":[{"role":"user","content":"hi"}],`+
		`"tools":[{"type":"function","function":{"name":"f","parameters":{}}}]}`), openai); s != nil {
		t.Fatalf("an OpenAI chat body must not be summarised, got %#v", s)
	}
	if s := outboundCacheSummaryFor([]byte("----multipart\r\nnot json"), openai); s != nil {
		t.Fatalf("a non-JSON body must degrade to nil, got %#v", s)
	}
	if s := outboundCacheSummaryFor([]byte(`{"model":"claude-x"}`), anthropic); s == nil || s.Status != dbmodel.OutboundCacheSummaryStatusOK {
		t.Fatalf("a type-2 channel must be summarised even without messages/system/tools, got %#v", s)
	}
	// Anthropic 专有标记（顶层 system）在，即使一个断点都没有也照实记 0。
	if s := outboundCacheSummaryFor([]byte(`{"model":"x","system":"be brief","messages":[]}`), openai); s == nil || s.Total != 0 {
		t.Fatalf("an Anthropic-shaped body must yield ok with zero breakpoints, got %#v", s)
	}
}

// 真正入口链路：snapshot → 暂存 → 真发包晋升 → 收尾取走。用真实 *http.Request 的
// >128KiB body（尾部 tool_result 断点），断言正文仍可完整读出（采集不影响发包）。
func TestOutboundCacheSummaryRealCaptureEntryKeepsBodyIntact(t *testing.T) {
	pad := strings.Repeat("p", upstreamRequestBodyLogLimit+4096)
	body := []byte(`{"model":"claude-x","messages":[{"role":"user","content":[{"type":"text","text":"` + pad + `"}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":"ok",` +
		`"cache_control":{"type":"ephemeral","ttl":"1h"}}]}]}`)
	req, err := http.NewRequest(http.MethodPost, "http://upstream.example/v1/messages", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	m := NewRelayMetrics(0, 0, "", "claude-x", nil)
	snapshot, err := snapshotOutboundRequestBody(req)
	if err != nil || len(snapshot) != len(body) {
		t.Fatalf("snapshot: %v (len %d, want %d)", err, len(snapshot), len(body))
	}
	m.SetUpstreamRequestBody(snapshot)
	// 采集入口（outbound_request.go 的那一行）。
	m.stageOutboundCacheSummary(outboundCacheSummaryFor(snapshot, &dbmodel.Channel{Type: 2}))
	m.commitOutboundCacheSummary()
	summary := m.takeOutboundCacheSummary()

	if summary == nil || summary.Total != 1 || summary.Slots[0].Path != "messages[1].content[0]" {
		t.Fatalf("the tail breakpoint must survive the 128KiB storage truncation: %#v", summary)
	}
	if summary.BodyBytes != len(body) {
		t.Fatalf("BodyBytes = %d, want %d", summary.BodyBytes, len(body))
	}
	sent, readErr := io.ReadAll(req.Body)
	if readErr != nil || !bytes.Equal(sent, body) {
		t.Fatalf("capturing must not touch the outbound body: err=%v len=%d", readErr, len(sent))
	}
}

// 没真发包（本地准备失败）不得挂上未发出的摘要；上一发真实摘要也不能被抹掉。
func TestOutboundCacheSummaryOnlyLandsOnRealDispatch(t *testing.T) {
	m := NewRelayMetrics(0, 0, "", "m", nil)
	m.clearOutboundCacheSummary()
	m.stageOutboundCacheSummary(&dbmodel.OutboundCacheSummary{Status: dbmodel.OutboundCacheSummaryStatusOK, Total: 1, BodyBytes: 10})
	if got := m.takeOutboundCacheSummary(); got != nil {
		t.Fatalf("a staged-but-unsent summary must not be attributed, got %#v", got)
	}

	// 同一次尝试重发：第一发真发了，第二发本地就失败 → 保留第一发的事实。
	first := &dbmodel.OutboundCacheSummary{Status: dbmodel.OutboundCacheSummaryStatusOK, Total: 2, BodyBytes: 20}
	m.stageOutboundCacheSummary(first)
	m.commitOutboundCacheSummary()
	m.stageOutboundCacheSummary(&dbmodel.OutboundCacheSummary{Status: dbmodel.OutboundCacheSummaryStatusOK, Total: 9, BodyBytes: 90})
	if got := m.takeOutboundCacheSummary(); got != first {
		t.Fatalf("an unsent resend must keep the last real send, got %#v", got)
	}
}

// 同一逻辑 attempt 内部重发：真发了就以最后一发为准；采不到东西（nil/parse_error）就清旧。
func TestOutboundCacheSummaryResendOverwritesWithinAttempt(t *testing.T) {
	m := NewRelayMetrics(0, 0, "", "m", nil)
	quiet := outboundCacheSummaryFor([]byte(`{"model":"x","system":"s","messages":[{"role":"user","content":[{"type":"text","text":"x",`+
		`"cache_control":{"type":"ephemeral"}}]}]}`), nil)
	m.stageOutboundCacheSummary(quiet)
	m.commitOutboundCacheSummary()
	later := outboundCacheSummaryFor([]byte(`{"model":"x","system":"s","messages":[]}`), nil)
	m.stageOutboundCacheSummary(later)
	m.commitOutboundCacheSummary()
	got := m.takeOutboundCacheSummary()
	if got != later || got.Total != 0 {
		t.Fatalf("the last real send must win, got %#v", got)
	}

	// 最后一发解析失败：旧的正数不能留着。
	m.stageOutboundCacheSummary(quiet)
	m.commitOutboundCacheSummary()
	m.stageOutboundCacheSummary(outboundCacheSummaryFor([]byte(`{"messages":[`), nil))
	m.commitOutboundCacheSummary()
	if got := m.takeOutboundCacheSummary(); got == nil || got.Status != dbmodel.OutboundCacheSummaryStatusParseError {
		t.Fatalf("a parse failure must replace the stale numbers, got %#v", got)
	}
}

// 串行两次普通尝试：前一次的摘要必须钉在前一条 attempt 上，不被后一次覆盖。
func TestOutboundCacheSummarySerialAttemptsKeepTheirOwn(t *testing.T) {
	group := dbmodel.Group{Items: []dbmodel.GroupItem{
		{ChannelID: 1, ModelName: "m", Priority: 0},
		{ChannelID: 2, ModelName: "m", Priority: 0},
	}}
	it := balancer.NewIteratorWithSessionKey(group, 1, "m", "")
	m := NewRelayMetrics(0, 0, "", "m", nil)
	first := &dbmodel.OutboundCacheSummary{Status: dbmodel.OutboundCacheSummaryStatusOK, Total: 3, BodyBytes: 30}
	second := &dbmodel.OutboundCacheSummary{Status: dbmodel.OutboundCacheSummaryStatusOK, Total: 5, BodyBytes: 50}

	for _, want := range []*dbmodel.OutboundCacheSummary{first, second} {
		if !it.Next() {
			t.Fatal("expected a candidate")
		}
		span := it.StartAttempt(1, 1, "ch")
		m.clearOutboundCacheSummary()
		m.stageOutboundCacheSummary(want)
		m.commitOutboundCacheSummary()
		span.SetCacheSummary(m.takeOutboundCacheSummary())
		span.End(dbmodel.AttemptSuccess, 200, "")
	}
	attempts := it.Attempts()
	if len(attempts) != 2 {
		t.Fatalf("attempts = %d", len(attempts))
	}
	if attempts[0].CacheSummary != first || attempts[1].CacheSummary != second {
		t.Fatalf("each attempt must keep its own summary: %#v / %#v", attempts[0].CacheSummary, attempts[1].CacheSummary)
	}
}

// 竞速隔离：每个 racer 拿到的 metrics 是父 metrics 的值拷贝（race_prepare.go），
// 各自 stage/commit/take 自己的摘要，互不可见、也写不回父请求。
func TestOutboundCacheSummaryRacerCopiesAreIsolated(t *testing.T) {
	parent := NewRelayMetrics(0, 0, "", "m", nil)
	parent.clearOutboundCacheSummary()
	winnerMetrics := *parent
	loserMetrics := *parent

	winnerMetrics.stageOutboundCacheSummary(&dbmodel.OutboundCacheSummary{Status: dbmodel.OutboundCacheSummaryStatusOK, Total: 2, BodyBytes: 20})
	winnerMetrics.commitOutboundCacheSummary()
	loserMetrics.stageOutboundCacheSummary(&dbmodel.OutboundCacheSummary{Status: dbmodel.OutboundCacheSummaryStatusOK, Total: 7, BodyBytes: 70})
	loserMetrics.commitOutboundCacheSummary()

	if got := winnerMetrics.takeOutboundCacheSummary(); got == nil || got.Total != 2 {
		t.Fatalf("winner summary = %#v", got)
	}
	if got := loserMetrics.takeOutboundCacheSummary(); got == nil || got.Total != 7 {
		t.Fatalf("loser summary = %#v", got)
	}
	if got := parent.takeOutboundCacheSummary(); got != nil {
		t.Fatalf("racers must not write back to the parent metrics, got %#v", got)
	}
}

// 落库形态：cache_summary 随 attempts 一起序列化，只在有摘要时出现，TTL 空时省掉；
// 不挂 debug_info.calls（那是调试开关的产物，本功能不依赖它）。
func TestOutboundCacheSummaryAttemptJSONShape(t *testing.T) {
	plain, err := json.Marshal(dbmodel.ChannelAttempt{ChannelID: 1, Status: dbmodel.AttemptSuccess})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain), "cache_summary") {
		t.Fatalf("a nil summary must not add a key: %s", plain)
	}

	body, err := json.Marshal(dbmodel.ChannelAttempt{
		ChannelID: 1,
		Status:    dbmodel.AttemptSuccess,
		CacheSummary: &dbmodel.OutboundCacheSummary{
			Status:    dbmodel.OutboundCacheSummaryStatusOK,
			Total:     1,
			BodyBytes: 512,
			Slots:     []dbmodel.OutboundCacheSlot{{Path: "system[0]", BlockType: "text", CacheType: "ephemeral"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	for _, want := range []string{`"cache_summary":{`, `"status":"ok"`, `"total":1`, `"body_bytes":512`, `"path":"system[0]"`, `"cache_type":"ephemeral"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %s in %s", want, text)
		}
	}
	if strings.Contains(text, `"ttl"`) {
		t.Fatalf("an empty ttl must be omitted: %s", text)
	}
}
