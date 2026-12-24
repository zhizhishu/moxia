package relay

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/redact"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// raceWaveGlobalCap is the maximum contenders launched in one race wave.
const raceWaveGlobalCap = 5

// The wave stop is a dispatch fence, not the lifetime of an admitted response.
type raceDispatchKey struct{}

type raceDispatchPermit struct {
	wave   context.Context
	ticket *balancer.GateAdmission
}

var errRaceDispatchStopped = errors.New("race wave closed before dispatch")

func withRaceDispatchPermit(parent, wave context.Context, ticket *balancer.GateAdmission) context.Context {
	return context.WithValue(parent, raceDispatchKey{}, raceDispatchPermit{wave: wave, ticket: ticket})
}

// Called at the wire handoff after local preparation and authorization. The
// synchronous wave check is the admission point: a prior stop wins; a later
// stop doesn't cancel an already-admitted transfer. No lock spans network I/O.
func admitRaceDispatch(req *http.Request) error {
	if req == nil {
		return nil
	}
	permit, racing := req.Context().Value(raceDispatchKey{}).(raceDispatchPermit)
	if !racing {
		return nil
	}
	if permit.wave.Err() != nil {
		return errRaceDispatchStopped
	}
	if err := req.Context().Err(); err != nil {
		return err
	}
	permit.ticket.Seal()
	return nil
}

// raceContender is one (channel, key) participant in a race wave. Its internalRequest is
// the flat per-channel template (Model set to the item's name, prompt overrides already
// applied on the main goroutine); each racer clones it so racer-local mutation never
// touches the shared template.
type raceContender struct {
	channel         *dbmodel.Channel
	key             dbmodel.ChannelKey
	internalRequest *model.InternalLLMRequest
	promptSnapshot  promptOverrideSnapshot
	delay           time.Duration
	runtimeModel    string
	capabilityKey   string
	// promptOverridesApplied marks a contender whose template went through the
	// cross-channel prompt pipeline (applyPromptOverrides). The single-channel race path
	// leaves it false so the caller's own prompt snapshot is never clobbered.
	promptOverridesApplied bool
	upstreamResolved       bool
}

// raceWinner carries the real winner facts back to the caller (relay) so telemetry,
// sticky, and metrics can be attributed to the channel that actually won.
type raceWinner struct {
	channel                *dbmodel.Channel
	key                    dbmodel.ChannelKey
	runtimeModel           string
	capabilityKey          string
	promptSnapshot         promptOverrideSnapshot
	promptOverridesApplied bool
}

// racerResult captures the race outcome from a single contender goroutine.
type racerResult struct {
	keyIndex       int
	channel        *dbmodel.Channel
	key            dbmodel.ChannelKey
	response       *http.Response
	outAdapter     model.Outbound
	preparedReq    *model.InternalLLMRequest
	promptSnapshot promptOverrideSnapshot
	runtimeModel   string
	capabilityKey  string
	statusCode     int
	err            error
	upstreamPaths  []string
	startTime      time.Time
	duration       time.Duration
	canceled       bool // true if active loser canceled due to another winner
	finishAttempt  func()
	racerCancel    context.CancelFunc
	// preparedAttempt is the winner's OWN relayAttempt. The winner branch reuses this exact
	// object (swapping only relayRequest -> parentReq) instead of building a fresh winnerRA,
	// so the total-timeout clock the racer armed keeps pointing at the same object and the
	// shared totalClock pointer is preserved (a fresh object would re-arm and mis-fire).
	preparedAttempt        *relayAttempt
	promptOverridesApplied bool
	// 凭据脱敏: 赢家 racer 的 attempt 级 session + 是否真改了 body。赢家响应由挂在
	// parentReq 上的 winnerRA 处理, session 挂在 racer 自己的 relayAttempt 上 — 不带到
	// winnerRA 的话还原全跳过, 占位符直接漏给客户端 (审计 2026-09-25 抓出的 race 泄漏)。
	redactSession *redact.Session
	redactApplied bool

	// gateSkipped / gateReason：这个 racer 被渠道级硬限流闸门（balancer.AdmitChannelGate）
	// 拦住了，一个字节都没发往上游。它不是失败（不计熔断/健康分/渠道失败统计），主线程
	// 只记一条 AttemptSkipped 审计；一整波全是这种结果时，竞速整体返回 Skipped。
	gateSkipped bool
	gateReason  string
}

type atomicBool struct {
	val int32
}

func (b *atomicBool) get() bool {
	return atomic.LoadInt32(&b.val) != 0
}

func (b *atomicBool) compareAndSwap(oldVal, newVal bool) bool {
	var o, n int32
	if oldVal {
		o = 1
	}
	if newVal {
		n = 1
	}
	return atomic.CompareAndSwapInt32(&b.val, o, n)
}
