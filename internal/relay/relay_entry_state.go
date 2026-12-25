package relay

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// relayHandlerPhases owns the mutable locals shared by the handler phases.
// The handler frame retains every lifecycle defer; phase methods never own cleanup.
type relayHandlerPhases struct {
	c                   *gin.Context
	inboundType         inbound.InboundType
	internalRequest     *model.InternalLLMRequest
	internalTestChannel *dbmodel.Channel
	requestModel        string
	apiKeyID            int
	userID              int
	anthropicAliases    []string
	clientSession       clientSessionInfo
	clientSessionKey    string
	preferStreamRouting bool
	routeResult         routeGroupResult

	// originRoute 是请求起始那一次选路的**不可变**身份（A02）：救援重选只改 routeResult
	// （本轮候选），originRoute 永不被覆盖。撤权后的重选不得把请求降级成全站候选，
	// 也不再允许回落到全站模型池（见 selectRouteGroupScoped / shouldReturnToOriginalPool）。
	originRoute  routeGroupResult
	manualOrigin op.InterventionOrigin

	group              dbmodel.Group
	iter               *balancer.Iterator
	metrics            *RelayMetrics
	originalRequest    *http.Request
	requestState       *RequestState
	base               attemptBase
	rescueLease        *rescueEpisodeLease
	req                *relayRequest
	requestEndpoint    string
	requestAudit       *requestAuditPlan
	policyReplay       *policyReplayPlan
	promptRules        []dbmodel.PromptRule
	lastErr            error
	allAttempts        []dbmodel.ChannelAttempt
	attemptTerms       []string
	attemptSecrets     []string // 本轮实际用过渠道的 key/base URL 原文，供回下游报错精确打码
	triedReturnGroup   bool
	interventionRounds int
	fatalClientErr     error // 确定性客户端错误(上下文超长/请求体非法): 停止遍历与救援, 原样透传真实 4xx
	requestSucceeded   bool  // 重试前的 lastErr 可能仍非 nil，终态需按真实成功结果判断
	machineRescueRan   bool  // startRecovery 首次 pin 成功即置真: 预算耗尽/机器终止都据此压制同名消息

	// Routing-trace observations owned by this handler goroutine. The trace
	// itself lives in routingTraceState and is mutated under that store's lock.
	routingLastHTTPStatus int
	routingLastTryStatus  string

	// 渠道级硬限流闸门（见 balancer.AdmitChannelGate）的汇总：整轮候选全被闸门拒、
	// 一次真实发送都没有时，终态要回 429 channel_rate_limited（渠道此刻满），而不是
	// 5xx / 救援超时——调用方据此按限流节奏排队重试，而不是当上游坏了去重试。
	// gateSkipReason 只保留最近一次的维度，供日志与终态文案使用。
	gateSkippedCount int
	gateSkipReason   string
	// gateSkippedChannels 汇总第一次尝试里被闸门拒掉的渠道（含上限/排队配置），供整轮
	// 候选全拒后的排队探测用；gateRequeued 保证整轮排队最多发生一次。见收尾 requeue 块。
	gateSkippedChannels []balancer.GateCandidate
	gateRequeued        bool

	// Pure compaction_trigger capability bookkeeping: only Responses channels may
	// execute it; when every candidate is incompatible the request terminates as a
	// deterministic 400 with zero dispatch.
	pureTriggerUnsupported    bool
	pureTriggerCompatibleSeen bool

	// Intervention state lifted above runIterator to ensure exactly one pending ID,
	// one context/cancel, one keepalive goroutine, and single cleanup across the full request lifecycle.
	pendingInterventionID     string
	interventionCtx           context.Context
	interventionCancel        context.CancelFunc
	stopInterventionKeepalive func()
	interventionRegistered    bool
	sawNoBreakerChannel       bool
	operatorRescueRequested   bool

	// ONE automatic-recovery window (see rescue_window.go). recoveryStartedAt pins the
	// first rescuable failure; every later retry / branch switch (plain<->no-breaker<->
	// operator) / channel change / operator click shares it, so the cap can only be
	// tightened, never reset. rescueFired marks the cancel as a deadline (rescue_timeout)
	// rather than an operator abort (rescue_stopped). rescueExpired records that the window
	// elapsed mid-sweep, so the original-group fallback is skipped and no new attempt starts.
	recoveryStartedAt      time.Time
	rescueFired            *atomic.Bool
	rescueExpired          bool
	beginControlledAttempt func() func()
	paceRetryWait          func(context.Context) bool
	startRecovery          func(time.Time, error, time.Time) time.Time
	// 三档统一的救援调度器（见 rescue_scheduler.go）。它是本请求救援节奏的唯一决策点：
	// 绝对截止 D=min(S+窗口, 请求总截止)、名义退避（500ms→8s）、上游 Retry-After 取 max。
	rescueScheduler *rescueScheduler
	// rescueDispatchPending 标记「本轮迭代是救援循环领进来的」：只有真的发出上游请求
	// （非闸门 skip）才计一轮救援，等待/建迭代器不算（A13/C13）。
	rescueDispatchPending bool
	// adminCanceled 由实时页/内部的控制面取消置真：这种取消时客户端仍在线，必须走统一
	// 失败终态，不能当客户端断开只给心跳后 EOF（B07）。
	adminCanceled *atomic.Bool
}

func newHandlerRelayPhases(
	c *gin.Context,
	inboundType inbound.InboundType,
	inAdapter model.Inbound,
	internalRequest *model.InternalLLMRequest,
	metrics *RelayMetrics,
	apiKeyID int,
	userID int,
	requestModel string,
	clientSessionKey string,
	clientSession clientSessionInfo,
	stickyEnabled bool,
	iter *balancer.Iterator,
	requestState *RequestState,
	group dbmodel.Group,
	policyReplay *policyReplayPlan,
	internalTestChannel *dbmodel.Channel,
	anthropicAliases []string,
	preferStreamRouting bool,
	routeResult routeGroupResult,
	originalRequest *http.Request,
	base attemptBase,
	rescueLease *rescueEpisodeLease,
	requestEndpoint string,
	requestAudit *requestAuditPlan,
	promptRules []dbmodel.PromptRule,
) *relayHandlerPhases {
	metrics.bindAuditLogs(requestAudit, policyReplay)
	// 请求级上下文
	req := &relayRequest{
		c:                   c,
		inboundType:         inboundType,
		inAdapter:           inAdapter,
		internalRequest:     internalRequest,
		metrics:             metrics,
		apiKeyID:            apiKeyID,
		userID:              userID,
		accessPlanID:        promptScopePlanID(routeResult.AccessPlan),
		promptIsAdmin:       apiKeyID > 0 && c.GetString("user_role") == string(dbmodel.UserRoleAdmin) && !c.GetBool(dbmodel.APIKeyGuestContextKey),
		requestModel:        requestModel,
		clientSessionKey:    clientSessionKey,
		clientSessionSource: clientSession.Source,
		stickyEnabled:       stickyEnabled,
		iter:                iter,
		requestState:        requestState,
		totalTimeoutSec:     group.TotalTimeOut,
		policyReplay:        policyReplay,
		requestAudit:        requestAudit,
	}
	// 第三道钟（见 request_total_timeout.go）：整次请求的绝对时长上限。死线在此刻钉死——
	// 之后任何事件、换家、救援回合都只能消耗剩下的部分，无法重置或延长它。
	if budget := resolvedRequestTotalBudget(req.totalTimeoutSec); budget > 0 {
		req.totalBudget = budget
		req.totalDeadline = time.Now().Add(budget)
		// Allocate the clock with the deadline, never lazily: the ceiling's timer callbacks
		// and the streaming loop read content progress through it from different goroutines,
		// so a nil-to-value transition at first cut would be a race.
		req.totalClock = &relayTotalClock{}
	}

	h := &relayHandlerPhases{
		c:                   c,
		inboundType:         inboundType,
		internalRequest:     internalRequest,
		internalTestChannel: internalTestChannel,
		requestModel:        requestModel,
		apiKeyID:            apiKeyID,
		userID:              userID,
		anthropicAliases:    anthropicAliases,
		clientSession:       clientSession,
		clientSessionKey:    clientSessionKey,
		preferStreamRouting: preferStreamRouting,
		routeResult:         routeResult,
		originRoute:         routeResult,
		group:               group,
		iter:                iter,
		metrics:             metrics,
		originalRequest:     originalRequest,
		requestState:        requestState,
		base:                base,
		rescueLease:         rescueLease,
		req:                 req,
		requestEndpoint:     requestEndpoint,
		requestAudit:        requestAudit,
		policyReplay:        policyReplay,
		promptRules:         promptRules,
		rescueFired:         &atomic.Bool{},
		rescueScheduler:     newRescueScheduler(req.totalDeadline),
	}
	h.manualOrigin = h.freezeManualOrigin()
	return h
}

// initRoutingTrace publishes the request's candidate order before the first
// upstream attempt. It only observes selection and runtime state: channel
// snapshots come from the same cache the relay reads, and cooldowns/breakers
// come from the non-mutating runtime snapshot (never from a probe transition).
func (h *relayHandlerPhases) initRoutingTrace() {
	if h == nil || h.requestState == nil {
		return
	}
	requestState := h.requestState
	trace := &RoutingTrace{
		ID:              requestState.ID,
		StartedAt:       formatRoutingTime(requestState.StartedAt),
		Status:          "running",
		UserID:          requestState.UserID,
		UserName:        requestState.UserName,
		APIKeyID:        requestState.APIKeyID,
		APIKeyName:      requestState.APIKeyName,
		ClientLabel:     ParseClientLabel(h.routingUserAgent()),
		SessionKey:      RoutingSessionKey(h.clientSessionKey, h.clientSession.Source),
		ClientIP:        h.routingClientIP(),
		Endpoint:        requestState.Endpoint,
		Model:           requestState.Model,
		ReasoningEffort: h.routingReasoningEffort(),
		GroupName:       h.group.Name,
		RouteMode:       routingRouteModeName(h.group.Mode),
		StickyEnabled:   h.req != nil && h.req.stickyEnabled,
		Candidates:      []RoutingCandidate{},
		Tries:           []RoutingTry{},
		Prompt:          BuildRoutingPrompt(h.internalRequest, requestState.Model),
	}
	if h.routeResult.AccessPlan != nil {
		trace.AccessPlanName = h.routeResult.AccessPlan.DisplayName
	}
	if h.iter != nil {
		trace.Candidates = routingCandidatesFromItems(h.iter.CandidatesSnapshot(), h.iter.StickyIndex(), h.resolveRoutingChannel)
		trace.StickyHit = h.iter.StickyIndex() == 0
	}
	routingTraceState.insert(trace)
}

func (h *relayHandlerPhases) routingUserAgent() string {
	if h.metrics != nil && h.metrics.RequestUserAgent != "" {
		return h.metrics.RequestUserAgent
	}
	if h.c != nil && h.c.Request != nil {
		return h.c.Request.UserAgent()
	}
	return ""
}

func (h *relayHandlerPhases) routingClientIP() string {
	if h.metrics != nil && h.metrics.RequestIP != "" {
		return h.metrics.RequestIP
	}
	if h.c != nil {
		return h.c.GetString("request_ip")
	}
	return ""
}

func (h *relayHandlerPhases) routingReasoningEffort() string {
	if h.internalRequest == nil {
		return ""
	}
	return strings.TrimSpace(h.internalRequest.ReasoningEffort)
}

// resolveRoutingChannel mirrors the relay's channel lookup for trace display:
// an internal channel test observes the unsaved channel value it was given,
// while HTTP traffic reads the same cache entry the attempt will use.
func (h *relayHandlerPhases) resolveRoutingChannel(channelID int) *dbmodel.Channel {
	if h.internalTestChannel != nil && h.internalTestChannel.ID == channelID {
		return h.internalTestChannel
	}
	ctx := context.Background()
	if h.c != nil && h.c.Request != nil {
		ctx = h.c.Request.Context()
	}
	channel, err := op.ChannelGet(channelID, ctx)
	if err != nil {
		return nil
	}
	return channel
}

// recordRoutingTryStart appends a real attempt (serial, race wave, or skipped)
// to the live trace and broadcasts it. It never gates or reorders selection.
func (h *relayHandlerPhases) recordRoutingTryStart(channelID int, channelName string, channelType int, upstreamModel string, raceMode bool, sticky bool) {
	if h == nil || h.requestState == nil {
		return
	}
	try := RoutingTry{
		ChannelID:     channelID,
		ChannelName:   channelName,
		ChannelType:   channelType,
		UpstreamModel: upstreamModel,
		StartedAt:     formatRoutingTime(time.Now()),
		Status:        "trying",
		RaceMode:      raceMode,
		Sticky:        sticky,
	}
	s := routingTraceState
	s.mu.Lock()
	defer s.mu.Unlock()
	trace := s.traces[h.requestState.ID]
	if trace == nil {
		return
	}
	try.Round = len(trace.Tries) + 1
	trace.Tries = append(trace.Tries, try)
	if sticky {
		trace.StickyHit = true
	}
	trace.RefreshRoutingWindow()
	s.publishLocked(trace)
}

// recordRoutingTryEnd closes the most recent open attempt with its truthful
// outcome and sanitized error summary. cooldownSec <= 0 falls back to the
// non-mutating runtime snapshot so the displayed backoff matches routing.
func (h *relayHandlerPhases) recordRoutingTryEnd(status string, httpStatus int, errMsg string, latencyMs int64, cooldownSec int) {
	if h == nil || h.requestState == nil {
		return
	}
	status = normalizeRoutingTryStatus(status)
	msg := h.sanitizeRoutingError(errMsg)
	finishedAt := formatRoutingTime(time.Now())
	s := routingTraceState
	s.mu.Lock()
	trace := s.traces[h.requestState.ID]
	if trace == nil {
		s.mu.Unlock()
		return
	}
	tryIndex := -1
	for i := len(trace.Tries) - 1; i >= 0; i-- {
		if !trace.Tries[i].Done {
			tryIndex = i
			break
		}
	}
	if tryIndex < 0 {
		s.mu.Unlock()
		return
	}
	try := &trace.Tries[tryIndex]
	try.Done = true
	try.Status = status
	try.HTTPStatus = httpStatus
	try.ErrorMsg = msg
	try.FinishedAt = finishedAt
	try.LatencyMs = latencyMs
	if h.metrics != nil && !h.metrics.FirstTokenTime.IsZero() {
		if started, err := time.Parse(time.RFC3339Nano, try.StartedAt); err == nil && h.metrics.FirstTokenTime.After(started) {
			try.TTFTMs = h.metrics.FirstTokenTime.Sub(started).Milliseconds()
		}
	}
	if cooldownSec <= 0 {
		runtime := balancer.SnapshotKeyRuntime(try.ChannelID, 0, try.UpstreamModel)
		remaining := runtime.CooldownRemainingMs
		if runtime.CircuitRemainingMs > remaining {
			remaining = runtime.CircuitRemainingMs
		}
		if remaining > 0 {
			cooldownSec = int((remaining + 999) / 1000)
		}
	}
	try.CooldownSec = cooldownSec
	if status == "skipped" && msg != "" {
		for i := range trace.Candidates {
			if trace.Candidates[i].ChannelID == try.ChannelID && trace.Candidates[i].SkipReason == "" {
				trace.Candidates[i].SkipReason = msg
				break
			}
		}
	}
	h.routingLastHTTPStatus = httpStatus
	h.routingLastTryStatus = status
	trace.RefreshRoutingWindow()
	s.publishLocked(trace)
	s.mu.Unlock()
}

// finishRoutingTrace seals the trace exactly once. The caller supplies the
// request-level terminal status after markSuccess/markFailed/markCanceled has
// run, and real usage/timing is copied from the same metrics the relay log uses.
func (h *relayHandlerPhases) finishRoutingTrace(status string, errMsg string) {
	if h == nil || h.requestState == nil {
		return
	}
	traceStatus := normalizeRoutingTraceStatus(status)
	msg := h.sanitizeRoutingError(errMsg)
	finishedAt := formatRoutingTime(time.Now())
	s := routingTraceState
	s.mu.Lock()
	defer s.mu.Unlock()
	trace := s.traces[h.requestState.ID]
	if trace == nil || trace.Done {
		return
	}
	for i := range trace.Tries {
		if trace.Tries[i].Done {
			continue
		}
		trace.Tries[i].Done = true
		trace.Tries[i].Status = "error"
		trace.Tries[i].FinishedAt = finishedAt
		trace.Tries[i].ErrorMsg = msg
	}
	trace.FinishedAt = finishedAt
	trace.Done = true
	trace.Status = traceStatus
	trace.Error = msg
	if traceStatus == "success" {
		trace.Error = ""
	}
	if h.routingLastHTTPStatus > 0 {
		trace.HTTPStatus = h.routingLastHTTPStatus
	}
	if h.metrics != nil {
		trace.InputTokens = int(h.metrics.Stats.InputToken)
		trace.PromptTokens = int(h.metrics.Stats.CacheInputToken)
		trace.OutputTokens = int(h.metrics.Stats.OutputToken)
		trace.CacheReadTokens = int(h.metrics.Stats.CacheHitToken)
		trace.CacheWriteTokens = int(h.metrics.Stats.CacheWriteToken)
		trace.Cost = h.metrics.Stats.InputCost + h.metrics.Stats.OutputCost
		trace.TotalMs = h.metrics.elapsed().Milliseconds()
		if !h.metrics.FirstTokenTime.IsZero() && !h.metrics.StartTime.IsZero() {
			trace.TTFTMs = h.metrics.FirstTokenTime.Sub(h.metrics.StartTime).Milliseconds()
		}
		if !h.metrics.EndTime.IsZero() && !h.metrics.RequestSentTime.IsZero() {
			trace.UpstreamMs = h.metrics.EndTime.Sub(h.metrics.RequestSentTime).Milliseconds()
			if trace.TotalMs > trace.UpstreamMs {
				trace.GatewayMs = trace.TotalMs - trace.UpstreamMs
			}
		}
		trace.ServedModel = h.metrics.ActualModel
		if trace.ServedModel == "" {
			trace.ServedModel = h.metrics.UpstreamDeclaredModel
		}
	}
	trace.RefreshRoutingWindow()
	trace.Prompt.UsageEstimated = h.metrics != nil && h.metrics.promptEstimated()
	s.publishLocked(trace)
	s.evictLocked()
}

// finishRoutingTraceOnExit is deferred BEFORE the handler's lifecycle defer, so
// LIFO ordering guarantees markSuccess/markFailed/markCanceled already ran.
func (h *relayHandlerPhases) finishRoutingTraceOnExit() {
	if h == nil || h.requestState == nil {
		return
	}
	status, errText := h.requestState.routingTerminal()
	if errText == "" && h.lastErr != nil {
		errText = h.lastErr.Error()
	}
	h.finishRoutingTrace(status, errText)
}

func (s *RequestState) routingTerminal() (string, string) {
	if s == nil {
		return "failed", ""
	}
	stateMu.RLock()
	defer stateMu.RUnlock()
	return s.Status, s.Error
}

func (h *relayHandlerPhases) sanitizeRoutingError(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	return truncateUTF8(clientSafeUpstreamMessage(text, h.attemptSecrets...), 512)
}

func normalizeRoutingTryStatus(status string) string {
	switch status {
	case "trying", "success", "error", "skipped", "circuit_open", "resting", "risk_stop":
		return status
	default:
		return "error"
	}
}

func normalizeRoutingTraceStatus(status string) string {
	switch status {
	case "success", "failed", "canceled", "blocked":
		return status
	default:
		return "failed"
	}
}
