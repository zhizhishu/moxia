// 生成中途实时刹停（reply guard，方案 B1）的 relay 接线：激活、配置快照、命中记账，
// 以及非流式（whole）整段响应的文本匹配与替换体（同属 writer 收尾口径；放在本文件只为
// 守住单文件 ≤450 行，纯函数、无副作用）。
//
// 与 request_audit_hook.go 的发送前审查同族但互不依赖：那边问「用户输入该不该拦」，
// 这里只看模型已经吐到下游的文本，纯本地匹配（不调上游/审查模型），命中就地收尾再
// cancel 掐断上游。整条链路只包 forward() 派生的那一次尝试：
//   - 未启用 / 范围外 / 内部测试流量：attachReplyGuard 原样返回 ctx 与 nil，零包裹零分配；
//   - 启用：只在 ctx 上派生一个可取消子 ctx，并把 c.Writer 换成 replyGuardWriter（一次）。
//
// 竞速赢家路径（race_results.go executeWinnerResponse）目前绕过 forward()，本工单不接线；
// installReplyGuard 单独留出，是为了让那条路径以后能用 body.Close 当 cancel 接上。
package relay

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
	"github.com/zhizhishu/moxia/internal/snapshot"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// replyGuardMeta 是命中记录要用的请求身份（业务渠道，不是审查/决策渠道）。
type replyGuardMeta struct {
	apiKeyID     int
	userID       int
	channelID    int
	requestModel string
}

// attachReplyGuard 给这次尝试派生可取消 ctx 并装上 writer；没启用就原样返回。
func (ra *relayAttempt) attachReplyGuard(ctx context.Context) (context.Context, *replyGuardWriter) {
	guard := ra.activeReplyGuard()
	if guard == nil {
		return ctx, nil
	}
	guardCtx, cancel := context.WithCancel(ctx)
	return guardCtx, ra.installReplyGuard(guard, cancel)
}

// installReplyGuard 换掉下游 writer 并返回它：cancel 必须非阻塞（命中/收尾都直接调）。
func (ra *relayAttempt) installReplyGuard(guard *requestaudit.CompiledReplyGuard, cancel func()) *replyGuardWriter {
	w := newReplyGuardWriter(ra.c, guard, ra.inboundType, cancel)
	w.meta = replyGuardMeta{
		apiKeyID:     ra.apiKeyID,
		userID:       ra.userID,
		channelID:    ra.channel.ID,
		requestModel: ra.requestModel,
	}
	ra.c.Writer = w
	return w
}

// activeReplyGuard 判定这次尝试要不要挂护栏：
//   - 入站只认三种有文本协议（chat / responses / anthropic）；其它协议不解析、不挂；
//   - 内部测试流量不挂（判据 relay_entry.go 的 metrics.internalTest：渠道测试/模型检测
//     的进程内入口把它置 true，检测题目要求模型自报身份，绝不能被刹）；
//   - 方案维度：先看请求已解析的 accessPlanID，缺省再按鉴权出口的解析结果取一次；
//   - 口径＝既有审查范围：审查总开关 + 范围命中（AuditsTarget）+ 本护栏开关。
func (ra *relayAttempt) activeReplyGuard() *requestaudit.CompiledReplyGuard {
	if ra == nil || ra.relayRequest == nil || ra.c == nil || ra.channel == nil {
		return nil
	}
	switch ra.inboundType {
	case inbound.InboundTypeOpenAIChat, inbound.InboundTypeOpenAIResponse, inbound.InboundTypeAnthropic:
	default:
		return nil
	}
	if ra.metrics != nil && ra.metrics.internalTest {
		return nil
	}
	planID := ra.accessPlanID
	if planID == 0 {
		planID = requestAuditPlanID(ra.c, ra.apiKeyID, nil)
	}
	return replyGuardFor(currentReplyGuardConfig(), planID, ra.channel.ID)
}

// replyGuardFor 是纯函数判据（单测直测）：nil/审查关/范围关/护栏关/范围外一律不激活。
func replyGuardFor(cfg *requestaudit.Config, planID, channelID int) *requestaudit.CompiledReplyGuard {
	if cfg == nil || !cfg.Enabled || cfg.AuditScope() == requestaudit.ScopeOff {
		return nil
	}
	if cfg.ReplyGuard == nil || !cfg.ReplyGuard.Enabled {
		return nil
	}
	compiled := cfg.ReplyGuard.Compiled()
	if compiled == nil {
		return nil
	}
	if !cfg.AuditsTarget(planID, channelID) {
		return nil
	}
	return compiled
}

// replyGuardSettingSnapshot 按设置原文缓存解析结果：热路上只做一次字符串比较。
type replyGuardSettingSnapshot struct {
	raw string
	cfg *requestaudit.Config
}

var replyGuardSetting atomic.Pointer[replyGuardSettingSnapshot]

// currentReplyGuardConfig 读内存缓存的 request_audit 设置并解析；坏配置只记一次日志
// （不带原文）并缓存 cfg=nil，直到原文变化再重试。
func currentReplyGuardConfig() *requestaudit.Config {
	raw, err := op.SettingGetString(dbmodel.SettingKeyRequestAudit)
	if err != nil || strings.TrimSpace(raw) == "" {
		return nil
	}
	if snap := replyGuardSetting.Load(); snap != nil && snap.raw == raw {
		return snap.cfg
	}
	cfg, parseErr := requestaudit.ParseConfig(raw)
	if parseErr != nil {
		log.Warnf("reply guard setting is invalid, reply guard disabled: %v", parseErr)
		cfg = nil
	}
	replyGuardSetting.Store(&replyGuardSettingSnapshot{raw: raw, cfg: cfg})
	return cfg
}

// recordReplyGuardStop 记一条命中：日志不带任何生成文本；记录失败不影响请求结论。
func recordReplyGuardStop(meta replyGuardMeta, hit replyGuardHit) {
	log.Warnf("reply guard stopped reply: channel_id=%d key_id=%d rule=%s kind=%s stream=%v", meta.channelID, meta.apiKeyID, hit.ruleID, hit.kind, hit.stream)
	recorder := snapshot.CurrentAuditRecorder()
	if recorder == nil {
		return
	}
	insert := recorder.Begin()
	if insert == nil {
		return
	}
	err := insert(&dbmodel.RequestAuditRecord{
		APIKeyID:    meta.apiKeyID,
		UserID:      meta.userID,
		ChannelID:   meta.channelID,
		Method:      requestaudit.MethodReplyLocal,
		Verdict:     "block",
		RulesHit:    hit.ruleID,
		MaxScore:    1,
		SampleText:  hit.sample,
		CostState:   "platform_zero",
		Called:      false,
		InputTokens: 0,
		Reason:      "reply guard: " + hit.ruleName,
	})
	if err != nil {
		log.Warnf("reply guard audit record insert failed: %v", err)
	}
}

// —— 非流式（whole）整段匹配：writer 的收尾口径，纯函数 ——
//
// matchReplyGuardWhole 解析非流式响应体并返回替换体；未命中/解析失败 = 不拦（原样写出）。
func matchReplyGuardWhole(protocol inbound.InboundType, body []byte, guard *requestaudit.CompiledReplyGuard) ([]byte, *replyGuardHit) {
	switch protocol {
	case inbound.InboundTypeOpenAIResponse:
		return matchReplyGuardResponsesWhole(body, guard)
	case inbound.InboundTypeAnthropic:
		return matchReplyGuardAnthropicWhole(body, guard)
	default:
		return matchReplyGuardChatWhole(body, guard)
	}
}

func matchReplyGuardChatWhole(body []byte, guard *requestaudit.CompiledReplyGuard) ([]byte, *replyGuardHit) {
	var doc struct {
		ID      json.RawMessage `json:"id"`
		Created json.RawMessage `json:"created"`
		Model   json.RawMessage `json:"model"`
		Usage   json.RawMessage `json:"usage"`
		Choices []struct {
			Message struct {
				Content          json.RawMessage `json:"content"`
				ReasoningContent json.RawMessage `json:"reasoning_content"`
				Reasoning        json.RawMessage `json:"reasoning"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(body, &doc) != nil {
		return nil, nil
	}
	texts := make([]string, 0, len(doc.Choices))
	for _, choice := range doc.Choices {
		if text, ok := replyGuardJSONString(choice.Message.Content); ok {
			texts = append(texts, text)
		}
	}
	hit := matchReplyGuardTexts(guard, texts, replyGuardContent)
	if hit == nil && guard.ChecksReasoning() {
		texts = texts[:0]
		for _, choice := range doc.Choices {
			text, ok := replyGuardJSONString(choice.Message.ReasoningContent)
			if !ok {
				text, ok = replyGuardJSONString(choice.Message.Reasoning)
			}
			if ok {
				texts = append(texts, text)
			}
		}
		hit = matchReplyGuardTexts(guard, texts, replyGuardReasoning)
	}
	if hit == nil {
		return nil, nil
	}
	replacement := map[string]any{
		"id":      doc.ID,
		"object":  "chat.completion",
		"created": doc.Created,
		"model":   doc.Model,
		"choices": []any{map[string]any{
			"index":         0,
			"message":       map[string]any{"role": "assistant", "content": guard.Message()},
			"finish_reason": "content_filter",
		}},
	}
	if len(doc.Usage) > 0 && rawJSONPresentRelay(doc.Usage) {
		replacement["usage"] = doc.Usage
	}
	return encodeReplyGuardJSON(replacement), hit
}

func matchReplyGuardResponsesWhole(body []byte, guard *requestaudit.CompiledReplyGuard) ([]byte, *replyGuardHit) {
	type textPart struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	var doc struct {
		ID        json.RawMessage `json:"id"`
		CreatedAt json.RawMessage `json:"created_at"`
		Model     json.RawMessage `json:"model"`
		Usage     json.RawMessage `json:"usage"`
		Output    []struct {
			ID      string     `json:"id"`
			Type    string     `json:"type"`
			Content []textPart `json:"content"`
			Summary []textPart `json:"summary"`
		} `json:"output"`
	}
	if json.Unmarshal(body, &doc) != nil {
		return nil, nil
	}
	itemID := ""
	var hit *replyGuardHit
	for _, item := range doc.Output {
		if item.Type == "reasoning" && guard.ChecksReasoning() {
			var texts []string
			for _, part := range item.Summary {
				if part.Type == "summary_text" {
					texts = append(texts, part.Text)
				}
			}
			for _, part := range item.Content {
				if part.Type == "reasoning_text" {
					texts = append(texts, part.Text)
				}
			}
			if hit = matchReplyGuardTexts(guard, texts, replyGuardReasoning); hit != nil {
				break
			}
		}
		if item.Type != "message" {
			continue
		}
		for _, part := range item.Content {
			if part.Type != "output_text" || part.Text == "" {
				continue
			}
			if matched, ruleID, ruleName, start := guard.Match(part.Text, false); matched {
				hit = &replyGuardHit{ruleID: ruleID, ruleName: ruleName, kind: replyGuardContent, sample: replyGuardSample(part.Text, start)}
				itemID = item.ID
				break
			}
		}
		if hit != nil {
			break
		}
	}
	if hit == nil {
		return nil, nil
	}
	if itemID == "" {
		itemID = "msg_reply_guard"
	}
	part := map[string]any{"type": "output_text", "text": guard.Message(), "annotations": []any{}}
	item := map[string]any{"type": "message", "id": itemID, "status": "incomplete", "role": "assistant", "content": []any{part}}
	replacement := map[string]any{
		"id":                 doc.ID,
		"object":             "response",
		"created_at":         doc.CreatedAt,
		"status":             "incomplete",
		"incomplete_details": map[string]any{"reason": "content_filter"},
		"model":              doc.Model,
		"output":             []any{item},
		"usage":              doc.Usage,
	}
	return encodeReplyGuardJSON(replacement), hit
}

func matchReplyGuardAnthropicWhole(body []byte, guard *requestaudit.CompiledReplyGuard) ([]byte, *replyGuardHit) {
	var doc struct {
		ID      json.RawMessage `json:"id"`
		Model   json.RawMessage `json:"model"`
		Usage   json.RawMessage `json:"usage"`
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Thinking string `json:"thinking"`
		} `json:"content"`
	}
	if json.Unmarshal(body, &doc) != nil {
		return nil, nil
	}
	texts := make([]string, 0, len(doc.Content))
	for _, block := range doc.Content {
		if block.Type == "text" {
			texts = append(texts, block.Text)
		}
	}
	hit := matchReplyGuardTexts(guard, texts, replyGuardContent)
	if hit == nil && guard.ChecksReasoning() {
		texts = texts[:0]
		for _, block := range doc.Content {
			if block.Type == "thinking" {
				texts = append(texts, block.Thinking)
			}
		}
		hit = matchReplyGuardTexts(guard, texts, replyGuardReasoning)
	}
	if hit == nil {
		return nil, nil
	}
	replacement := map[string]any{
		"id":            doc.ID,
		"type":          "message",
		"role":          "assistant",
		"model":         doc.Model,
		"content":       []any{map[string]any{"type": "text", "text": guard.Message()}},
		"stop_reason":   "refusal",
		"stop_sequence": nil,
		"usage":         doc.Usage,
	}
	return encodeReplyGuardJSON(replacement), hit
}

// matchReplyGuardTexts 逐段单扫（不做跨字段拼接）：第一段命中即返回。
func matchReplyGuardTexts(guard *requestaudit.CompiledReplyGuard, texts []string, kind replyGuardTextKind) *replyGuardHit {
	for _, text := range texts {
		if text == "" {
			continue
		}
		if matched, ruleID, ruleName, start := guard.Match(text, kind == replyGuardReasoning); matched {
			return &replyGuardHit{ruleID: ruleID, ruleName: ruleName, kind: kind, sample: replyGuardSample(text, start)}
		}
	}
	return nil
}
