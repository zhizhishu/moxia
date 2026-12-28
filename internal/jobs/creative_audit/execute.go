package creative_audit

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/modeltest"
	"github.com/zhizhishu/moxia/internal/modelverify"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// A row with RetryCount > 0 already had an earlier attempt sent in this generation;
// an unsent follow-up attempt must not erase that paid history.
func creativeUnsentReason(row *model.ModelAuditCreative, reason string) string {
	if row.RetryCount > 0 {
		return reason + "（此前尝试已发出，可能已计费）"
	}
	return reason
}

func creativePanicSummary(v any) string {
	s := strings.TrimSpace(fmt.Sprint(v))
	if s == "" {
		s = "unknown"
	}
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200]) + "…"
	}
	return s
}

// ExecuteClaimed executes one already-CAS-claimed running row. It never claims
// or resends a row itself, and Finish retains its running-only persistence CAS.
func (s *Service) ExecuteClaimed(ctx context.Context, row *model.ModelAuditCreative) {
	started := time.Now()
	k := workID{row.ID, row.EffectiveGeneration()}
	ctx, unregister := s.register(ctx, k, row.RoundID)
	defer unregister()
	finish := func(out op.CreativeOutcome) {
		combineUsage(row, &out)
		out.DurationMs = time.Since(started).Milliseconds()
		c, stop := cleanupContext(ctx)
		defer stop()
		if _, err := op.ModelAuditCreativeFinishGen(c, k.item, k.generation, out, time.Now()); err != nil {
			log.Warnf("creative %d settlement failed: %v", row.ID, err)
		}
	}
	fail := func(reason string) { finish(op.CreativeOutcome{Status: model.CreativeFailed, Error: reason}) }
	defer func() {
		if r := recover(); r != nil {
			log.Errorf("creative %d panicked\n%s", row.ID, debug.Stack())
			fail("执行中断；无法确认是否已计费，不自动重发")
		}
	}()
	interrupted := func() bool {
		if ctx.Err() == nil {
			return false
		}
		if errors.Is(context.Cause(ctx), errCreativeCanceled) {
			finish(op.CreativeOutcome{Status: model.CreativeCanceled, Error: "已请求停止；不会自动重发"})
		} else {
			fail("服务停止；不自动重发")
		}
		return true
	}
	if interrupted() {
		return
	}
	if s.acquireSlot == nil || row.AttemptDeadline == nil {
		fail("缺少共享槽或持久截止时间，不发送")
		return
	}
	effort := string(row.ReasoningEffort)
	if effort == "" {
		effort = "high"
	}
	budget := creativeTimeoutForEffort(effort)
	first := row.AttemptDeadline.Add(-creativeClaimWindow)
	slotLimit := first.Add(creativeSlotWait)
	until := slotLimit.Add(budget)
	prior, have := s.retryRoute(k, started)
	if row.RetryCount > 0 {
		if !have {
			fail("固定路由证据已失效；为避免重复收费不自动重发")
			return
		}
		until = prior.until
	}
	if !until.After(started) || (row.RetryCount == 0 && !slotLimit.After(started)) {
		fail(creativeUnsentReason(row, "已超过排队期限；本次未发"))
		return
	}
	channel, err := op.ChannelGet(row.ChannelID, ctx)
	if interrupted() {
		return
	}
	if err != nil || channel == nil || !channel.Enabled {
		fail(creativeUnsentReason(row, "渠道不可用，本次未发"))
		return
	}
	authorized, err := modeltest.CreativeChannelSnapshot(*channel)
	if err != nil {
		fail(creativeUnsentReason(row, "渠道配置无法验证，本次未发"))
		return
	}
	upstreamModel := row.Model
	if mapped, ok := model.ModelMappingLookup(channel.ModelMapping, row.Model); ok {
		upstreamModel = mapped
	}
	selected := false
	for _, name := range model.ChannelSelectedModelNames(*channel) {
		if strings.EqualFold(name, row.Model) {
			selected = true
			break
		}
	}
	if !selected {
		fail(creativeUnsentReason(row, "模型已不在渠道启用清单，本次未发"))
		return
	}
	sender, err := modeltest.NewRelaySender(*channel, row.Model, op.AuditEndpointForChannel(*channel))
	if err != nil {
		fail("渠道端点不可用于本次生成")
		return
	}
	sender.SetCreativeThinkingEffort(effort)
	deferSlot := func() {
		if interrupted() {
			return
		}
		limit := until.Add(-creativeMinWindow)
		if row.RetryCount == 0 {
			limit = slotLimit
		}
		if !limit.After(time.Now()) {
			fail(creativeUnsentReason(row, "等候共享槽或渠道名额已到上限，本次未发"))
			return
		}
		next := time.Now().Add(time.Second)
		if next.After(limit) {
			next = limit
		}
		c, cancel := cleanupContext(ctx)
		defer cancel()
		if err := op.ModelAuditCreativeDeferSlot(c, k.item, k.generation, next); err != nil {
			log.Warnf("creative %d defer failed: %v", k.item, err)
		}
	}
	release, ok := s.acquireSlot(channel.ID, upstreamModel)
	if !ok {
		deferSlot()
		return
	}
	release = sync.OnceFunc(release)
	defer release()
	if interrupted() {
		return
	}
	if row.RetryCount == 0 {
		d := time.Now().Add(budget)
		if d.Before(until) {
			until = d
		}
	}
	if until.Sub(time.Now()) < creativeMinWindow {
		fail(creativeUnsentReason(row, "剩余执行时间不足，本次未发"))
		return
	}
	runCtx, cancel := context.WithDeadline(ctx, until)
	defer cancel()
	res, facts, err := sender.AskCreative(runCtx, modelverify.Ask{Prompt: row.Prompt}, upstreamModel, prior.route, func(c context.Context) (bool, error) {
		if c.Err() != nil {
			return false, c.Err()
		}
		live, err := op.ChannelGet(row.ChannelID, c)
		if err != nil || live == nil {
			return false, err
		}
		snapshot, err := modeltest.CreativeChannelSnapshot(*live)
		if err != nil || snapshot != authorized {
			return false, err
		}
		return op.ModelAuditCreativeMarkDispatched(c, k.item, k.generation, time.Now())
	})
	release()
	if !facts.Sent && modeltest.IsChannelGateBusy(err) {
		deferSlot()
		return
	}
	out := creativeResponseOutcome(res, err, sender.LastCreativeEffectiveEffort(), ctx.Err(), runCtx.Err(), budget)
	if err != nil && !facts.Sent && ctx.Err() == nil && runCtx.Err() == nil {
		out.Error = creativeUnsentReason(row, "固定渠道或传输条件不可用；本次未发")
	}
	if facts.Denied {
		out.Error = creativeUnsentReason(row, "未获派发许可，本次未发")
	}
	if err != nil && errors.Is(context.Cause(ctx), errCreativeCanceled) {
		out.Status = model.CreativeCanceled
		out.Error = "已请求停止；可能已计费，用量以上游已报告数据为准"
	}
	if facts.Reason != "" {
		out.WaitReason = facts.Reason
	}
	if runCtx.Err() == nil {
		next, reason, retry := retryWhen(row, facts, out, time.Now(), until)
		if retry {
			s.retainRoute(k, savedRoute{facts.Route, until})
			combineUsage(row, &out)
			c, stop := cleanupContext(ctx)
			defer stop()
			if e := op.ModelAuditCreativeScheduleRetry(c, k.item, k.generation, row.RetryCount+1, next, reason, out.Error, out, time.Now()); e != nil {
				log.Warnf("creative %d retry scheduling failed: %v", row.ID, e)
			}
			s.Wake()
			return
		}
		if facts.Floor > 30*time.Second {
			out.Error = "上游要求的等待时间超出自动补试上限；未再发起请求"
		}
	}
	finish(out)
}

// Creative（鹈鹕）总超时分三档：max 给 creativeTimeoutMax，xhigh 给 creativeTimeoutLong，
// 其余档（off/low/medium/high/空值）用 creativeTimeoutShort。
//
// 这是「一张图」的硬上限，也是传给 relay 的有界 context：Creative 绕过内部渠道测试的
// 全局首字超时后，整张图就由这道钟兜底，所以它不是可选的。
const (
	creativeTimeoutShort = 240 * time.Second
	creativeTimeoutLong  = 360 * time.Second
	creativeTimeoutMax   = 600 * time.Second
)

// creativeTimeoutForEffort 给出这个档位下一张图的总超时。档位未知/空值一律算短档
// （与 SetCreativeThinkingEffort 的「缺省 = high」同口径）。
func creativeTimeoutForEffort(effort string) time.Duration {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "max":
		return creativeTimeoutMax
	case "xhigh":
		return creativeTimeoutLong
	default:
		return creativeTimeoutShort
	}
}

// creativeRunContext 是本次出图真正用的 context：在调用方 context 上按时长封顶。
// 父死线更早时（服务停机、上层取消）以父为准——WithTimeout 取二者较早者，
// 所以这道钟只是上限，永远不会把有界的调用方 context 变成无界。
func creativeRunContext(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, timeout)
}

func creativeTimeoutMessage(timeout time.Duration) string {
	return "超时（" + strconv.Itoa(int(timeout.Seconds())) + " 秒没出完）"
}

// Capture paid response evidence before classifying errors. A successful Ask is
// still a completed response when shutdown races its return; cancellation must
// not replace it with an evidence-free interruption or cause another send.
func creativeResponseOutcome(res modelverify.Response, err error, effort string, callerErr, runErr error, timeout time.Duration) op.CreativeOutcome {
	out := op.CreativeOutcome{
		EffectiveReasoningEffort: effort,
		Raw:                      responseVisibility(res),
		FinishReason:             safeFinishReason(res.FinishReason),
		RawStorageTruncated:      len(responseVisibility(res)) > model.CreativeMaxContentBytes,
		InputTokens:              res.Usage.Input,
		OutputTokens:             res.Usage.Completion,
	}
	if out.InputTokens == 0 {
		out.InputTokens = res.Usage.Prompt
	}
	if res.Usage.ReasoningReported {
		out.ReasoningTokens = &res.Usage.Reasoning
	}
	if err != nil {
		out.Status = model.CreativeFailed
		out.Error = "转发未完成；可能已计费，用量以上游已报告数据为准"
		if callerErr != nil {
			out.Error = "执行中断（服务停止），可能已经发过请求；为避免重复花钱不自动重发：" + out.Error
		} else if errors.Is(runErr, context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
			out.Status = model.CreativeTimeout
			// 文案里的秒数取本次实际用的档位总超时（240 / 360 / 600），不是写死的常量。
			out.Error = creativeTimeoutMessage(timeout)
		}
		return out
	}
	if out.FinishReason == "content_filter" {
		out.Status = model.CreativeFailed
		out.Error = "内容策略中止，不重试"
		return out
	}
	format, content, okExtract, reason := op.ExtractCreative(out.Raw)
	if out.FinishReason == "length" && (!okExtract || !completeLengthArtifact(out.Raw, content, format)) {
		out.Status = model.CreativeInvalid
		out.Error = "达到长度上限，最终作品不完整"
		out.ArtifactTruncated = true
		out.WaitReason = "truncated_output"
		return out
	}
	// A committed stream cut by our own tier deadline can return a partial
	// response without an error. It is a timeout, never a finished fragment.
	if callerErr == nil && errors.Is(runErr, context.DeadlineExceeded) && (!okExtract || !completeTailArtifact(out.Raw, content)) {
		out.Status = model.CreativeTimeout
		out.Error = creativeTimeoutMessage(timeout)
		out.WaitReason = "deadline_exceeded"
		return out
	}
	if !okExtract {
		out.Status = model.CreativeInvalid
		out.Error = reason
		out.WaitReason = "invalid_output"
		return out
	}
	out.Status = model.CreativeDone
	out.Format = format
	out.Content = content
	return out
}
