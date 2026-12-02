package relay

import (
	"context"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/relay/balancer"
	"github.com/zhizhishu/octopus/internal/transformer/inbound"
	"github.com/zhizhishu/octopus/internal/transformer/model"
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
	group               dbmodel.Group
	iter                *balancer.Iterator
	metrics             *RelayMetrics
	originalRequest     *http.Request
	requestState        *RequestState
	base                attemptBase
	rescueLease         *rescueEpisodeLease
	req                 *relayRequest
	requestEndpoint     string
	requestAudit        *requestAuditPlan
	policyReplay        *policyReplayPlan
	promptRules         []dbmodel.PromptRule
	lastErr             error
	retryAfterFloor     time.Duration // 距上次「已按上游 Retry-After 等待」以来见到的最大 Retry-After（0 = 上游没给）
	allAttempts         []dbmodel.ChannelAttempt
	attemptSecrets      []string // 本轮实际用过渠道的 key/base URL 原文，供回下游报错精确打码
	triedReturnGroup    bool
	interventionRounds  int
	fatalClientErr      error // 确定性客户端错误(上下文超长/请求体非法): 停止遍历与救援, 原样透传真实 4xx
	requestSucceeded    bool  // 重试前的 lastErr 可能仍非 nil，终态需按真实成功结果判断
	machineRescueRan    bool  // startRecovery 首次 pin 成功即置真: 预算耗尽/机器终止都据此压制同名消息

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
	startRecovery          func(time.Time, error) time.Time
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
	// 请求级上下文
	req := &relayRequest{
		c:                   c,
		inboundType:         inboundType,
		inAdapter:           inAdapter,
		internalRequest:     internalRequest,
		metrics:             metrics,
		apiKeyID:            apiKeyID,
		userID:              userID,
		promptIsAdmin:       apiKeyID > 0 && c.GetString("user_role") == string(dbmodel.UserRoleAdmin) && !c.GetBool(dbmodel.APIKeyGuestContextKey),
		requestModel:        requestModel,
		clientSessionKey:    clientSessionKey,
		clientSessionSource: clientSession.Source,
		stickyEnabled:       stickyEnabled,
		iter:                iter,
		requestState:        requestState,
		totalTimeoutSec:     group.TotalTimeOut,
		policyReplay:        policyReplay,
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
	}
	return h
}
