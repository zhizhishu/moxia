package relay

import (
	"fmt"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/prompt"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// dedicatedEndpointSkipReason names the only endpoint a dedicated-protocol channel
// type serves. An empty result means the channel may take chat/embedding/responses
// traffic. Types 7/8/9 are excluded from both serial routing and race contenders.
func dedicatedEndpointSkipReason(channelType outbound.OutboundType) string {
	switch channelType {
	case outbound.OutboundTypeSystemOne:
		return "systemone channels only serve /v1/systemone"
	case outbound.OutboundTypeOpenAIDecisions:
		return "openai_decisions channels only serve /v1/decisions"
	case outbound.OutboundTypeOpenAIModeration:
		return "openai_moderations channels only serve /v1/moderations"
	}
	return ""
}

// runCandidateSweep returns true only for an original handler-return exit.
func (h *relayHandlerPhases) runCandidateSweep() bool {
	h.req.iter = h.iter
	hostedImage := h.requestedResponsesHostedImage()
attemptChannels:
	for h.iter.Next() {
		if clientGone, stopErr := relayStop(h.originalRequest.Context(), h.c.Request.Context(), h.interventionCtx, h.rescueFired); clientGone {
			if h.clientGoneTerminal() {
				log.Infof("client request context canceled, stopping retry")
				h.metrics.Save(h.originalRequest.Context(), false, h.originalRequest.Context().Err(), append(h.allAttempts, h.iter.Attempts()...))
				return true
			}
			break attemptChannels
		} else if stopErr != nil {
			h.lastErr = stopErr
			break attemptChannels
		}
		if rescueDeadlineExpired(h.recoveryStartedAt, time.Now()) {
			// The single automatic-recovery window already elapsed: start no further attempt.
			// Flow on to the hold block, which opens an immediately-expired window and
			// terminates cleanly with moxia_rescue_timeout.
			h.rescueExpired = true
			break attemptChannels
		}

		item := h.iter.Item()

		// 获取通道。内部测试请求直接用被测渠道值——「测试接口」下拉会派生出
		// 改了 Type 的副本、前端也可能提交未保存的草稿渠道，按 ID 回缓存会把
		// 它们换成库里那份，测的就不是操作者选的东西了。
		var channel *dbmodel.Channel
		if h.internalTestChannel != nil {
			channel = h.internalTestChannel
		} else {
			var getErr error
			channel, getErr = op.ChannelGet(item.ChannelID, h.c.Request.Context())
			if getErr != nil {
				log.Warnf("failed to get channel %d: %v", item.ChannelID, getErr)
				h.iter.Skip(item.ChannelID, 0, fmt.Sprintf("channel_%d", item.ChannelID), fmt.Sprintf("channel not found: %v", getErr))
				h.lastErr = getErr
				continue
			}
			if !channel.Enabled {
				h.iter.Skip(channel.ID, 0, channel.Name, "channel disabled")
				continue
			}
		}
		if hostedImage && !isResponsesHostedImageCandidateCompatible(channel, item) {
			h.iter.Skip(channel.ID, 0, channel.Name, responsesHostedImageUnsupportedReason)
			continue
		}
		if h.protectionSkip(channel) {
			continue
		}
		if channel.DisableCircuitBreaker {
			h.sawNoBreakerChannel = true
		}
		if h.internalRequest.IsImageGenerationRequest() && !isImageGenerationRequestCompatibleChannelType(channel.Type) {
			h.iter.Skip(channel.ID, 0, channel.Name, fmt.Sprintf("channel type not compatible with image generation request: %d", channel.Type))
			continue
		}
		if h.internalRequest.IsPureResponsesCompactionTrigger() {
			if channel.Type != outbound.OutboundTypeOpenAIResponse {
				h.pureTriggerUnsupported = true
				h.iter.Skip(channel.ID, 0, channel.Name, "channel type not compatible with pure compaction_trigger request")
				continue
			}
			h.pureTriggerCompatibleSeen = true
		}

		// A DisableCircuitBreaker channel forwards every request like a direct client:
		// take ALL enabled keys ignoring cooldown/quarantine so a key that just returned
		// 429/5xx/401 is never benched — the client keeps its retry claw on the upstream.
		var availableKeys []dbmodel.ChannelKey
		if h.req.interventionKeyID > 0 || h.internalTestChannel != nil {
			// Manual intervention is an explicit operator choice: try that enabled key even
			// if the automatic health filters would still keep it cooling down.
			availableKeys = channel.GetAllEnabledChannelKeys()
		} else {
			availableKeys = automaticChannelKeys(channel)
		}
		if h.req.interventionKeyID > 0 {
			selectedKeys := make([]dbmodel.ChannelKey, 0, 1)
			for _, candidateKey := range availableKeys {
				if candidateKey.ID == h.req.interventionKeyID {
					selectedKeys = append(selectedKeys, candidateKey)
					break
				}
			}
			availableKeys = selectedKeys
		}
		// A03：本请求内已判「额度永久耗尽」的 Key 不再重打（自动救援重复选中也算）。
		// 换别的 Key / 别的渠道照旧——这里只排除这一把。
		availableKeys = h.metrics.dropBurnedKeys(availableKeys)
		if len(availableKeys) == 0 {
			// On the final candidate channel there is no peer left to spill over to, so a
			// hot-path throttle that held back a briefly-cooling key would black the route
			// out — a synthetic "no available channel" that breaks a CLI's retry loop where
			// hitting the upstream directly would just return a retryable 429. Fall back to
			// the unthrottled key set so the request still reaches the upstream and the
			// client sees the real 429/200. The circuit breaker stays the backstop.
			// (A DisableCircuitBreaker channel already took every enabled key above, so it
			// only lands here with genuinely no usable key — nothing left to fall back to.)
			if h.req.interventionKeyID == 0 && !channel.DisableCircuitBreaker && h.iter.Index() == h.iter.Len()-1 {
				// 最后一跳回落同样不许把刚判死的 Key 放回候选。
				availableKeys = h.metrics.dropBurnedKeys(channel.GetAvailableChannelKeysLastResort())
			}
			if len(availableKeys) == 0 {
				if h.req.interventionKeyID > 0 && h.metrics.keyBurned(h.req.interventionKeyID) {
					// 操作员指定的正是本请求已判永久耗尽的 Key：不静默改打别的 Key/渠道，
					// 也不偷偷重打它——按统一错误收尾，让人看到真实原因（A03）。
					h.lastErr = errManualRescueKeyQuotaExhausted
					h.fatalClientErr = h.lastErr
					log.Infof("manual rescue key %d exhausted for model %s; stopping rescue", h.req.interventionKeyID, h.requestModel)
					break attemptChannels
				}
				h.iter.Skip(channel.ID, 0, channel.Name, "no available key")
				continue
			}
		}
		// Item is a value copy. Freeze it too, so a race or another key
		// cannot run the already resolved name back through the mapping.
		item.ModelName = wireModelForItem(channel, item)
		item.UpstreamResolved = true
		preferredKeyID := 0
		if ownerKeyID := previousResponsesOwnerKeyForChannelOwned(h.c.Request.Context(), h.internalRequest, channel.ID, h.apiKeyID, h.userID); ownerKeyID > 0 {
			preferredKeyID = ownerKeyID
		} else if stickyKeyID := h.iter.StickyKeyIDForCurrentChannel(channel.ID); stickyKeyID > 0 {
			preferredKeyID = stickyKeyID
		}
		availableKeys = balancer.PrioritizeChannelKeysByHealth(availableKeys, channel.ID, item.ModelName, preferredKeyID)

		// 专用协议渠道只服务自己的端点。聊天、嵌入、responses 都走这里，
		// 必须在取出站适配器之前丢掉，避免以后有人给它们注册适配器后被选中。
		if reason := dedicatedEndpointSkipReason(channel.Type); reason != "" {
			h.iter.Skip(channel.ID, 0, channel.Name, reason)
			continue
		}

		// 出站适配器
		outAdapter := outboundAdapterFor(h.internalRequest, channel.Type)
		if outAdapter == nil {
			h.iter.Skip(channel.ID, 0, channel.Name, fmt.Sprintf("unsupported channel type: %d", channel.Type))
			continue
		}

		// 类型兼容性检查
		// 嵌入流量按「渠道能力位」判定（SupportsCapability）：空 Capabilities 的
		// 存量渠道退回按渠道类型判定，行为与改动前完全一致。
		if h.internalRequest.IsEmbeddingRequest() && channel.Type == outbound.OutboundTypeCustomOpenAIChat {
			if _, ok := customChannelAbsoluteURL(channel.OpenAIEmbeddingsPath); !ok {
				h.iter.Skip(channel.ID, 0, channel.Name, CustomChannelNoFullURLReason)
				continue
			}
		}
		if h.internalRequest.IsImageGenerationRequest() && channel.Type == outbound.OutboundTypeCustomOpenAIChat {
			if _, ok := customChannelAbsoluteURL(channel.OpenAIImagesPath); !ok {
				h.iter.Skip(channel.ID, 0, channel.Name, CustomChannelNoFullURLReason)
				continue
			}
		}
		if h.internalRequest.IsEmbeddingRequest() && !channel.SupportsCapability(dbmodel.CapabilityEmbeddings) {
			h.iter.Skip(channel.ID, 0, channel.Name, "channel type not compatible with embedding request")
			continue
		}
		if h.internalRequest.IsChatRequest() && !outbound.IsChatChannelType(channel.Type) {
			h.iter.Skip(channel.ID, 0, channel.Name, "channel type not compatible with chat request")
			continue
		}

		h.internalRequest.Model = item.ModelName
		h.iter.RemapCurrentModel(item.ModelName)

		// Racing is opt-in and confined to contiguous peers in the current hard tier.
		// Restore the untouched inbound template first; every channel applies its own
		// prompt/model preparation on an independent copy, before goroutines start.
		//
		// 内部 Creative 检测（标记请求，首字死线已归零）不竞速：竞速赢家的内容探测用
		// raceContentBudget，它在首字超时为 0 时会兜到出厂默认 120s——那等于把刚绕过的
		// 全局首字死线从后门又装回来。被测渠道只有一个，串行就是生产内核那条路。
		if channel.RaceMode && h.req.interventionKeyID == 0 && !isVideoRequest(h.req) &&
			!h.internalRequest.IsEmbeddingRequest() && !h.internalRequest.IsImageGenerationRequest() &&
			!internalTestFirstTokenBypass(h.c, h.internalTestChannel) {
			h.base.restore(h.internalRequest, item.ModelName)
			h.req.internalRequest = h.internalRequest
			contenders, peers := buildGroupRaceContenders(h.c.Request.Context(), h.req, item, channel, availableKeys, h.routeResult, h.requestEndpoint, h.promptRules)
			if len(contenders) == 0 {
				goto serialChannel
			}
			for _, contender := range contenders {
				h.attemptSecrets = append(h.attemptSecrets, attemptSecretValues(contender.channel, contender.key.ChannelKey)...)
				h.metrics.failureSecrets = append(h.metrics.failureSecrets, attemptAuditSecrets(contender.channel, contender.key.ChannelKey)...)
				h.attemptTerms = appendAttemptTerms(h.attemptTerms, contender.channel, h.requestModel, contender.internalRequest.Model)
				if contender.channel.DisableCircuitBreaker {
					h.sawNoBreakerChannel = true
				}
				if h.req.redactRequired || (redactGlobalEnabled() && op.RedactScopeMatch(h.req.accessPlanID, contender.channel.ID, contender.channel.RedactEnabled)) {
					h.req.redactRequired = true
				}
			}

			// 同用户同内容重发（next-1130 第 2 件）：这份内容 10 分钟内已被上游明确按政策
			// 拒绝过，本地直接收尾。放在决策审查之前——命中时业务上游与决策模型都是 0 次调用，
			// 竞速一路也不许先发。
			if h.policyReplay.blockPolicyReplay(h.c, h.inboundType, h.requestModel) {
				return h.finishPolicyReplayBlock()
			}

			// 竞速一波发包前统一判一次风控审查：任一参赛渠道在范围内即审（同一请求只问一次
			// 决策模型），命中 block 则整轮终止、零业务发包——绝不能让另一路先发出去。
			// 与串行路径同一时机：候选确定之后、闸门占位/封口与发包之前。
			if h.requestAudit.blocksAnyChannel(h.c.Request.Context(), contenders, auditSampleOf(h.internalRequest.RawRequest)) {
				return h.finishAuditBlock()
			}

			raceStartedAt := time.Now()
			h.requestState.startRound(channel.Name, item.ModelName)
			h.recordRoutingTryStart(channel.ID, channel.Name, int(channel.Type), item.ModelName, true, h.iter.IsStickyChannel(channel.ID))
			endAttempt := h.beginControlledAttempt()
			result, _ := runGroupRace(h.req, contenders, h.requestEndpoint, h.group.FirstTokenTimeOut)
			endAttempt()
			if h.stopDeniedDispatch(result) {
				break attemptChannels
			}
			// 真正发出过上游请求才计一轮救援（竞速被闸门全拒 = 零发送）。
			if !result.Skipped {
				h.noteRescueDispatch()
			}
			h.iter.ConsumeTierItems(peers)
			// The winner may have replaced the parent's request for response conversion.
			// A pre-content failure must restore the original local pointer before retry.
			if !result.Success {
				h.req.internalRequest = h.internalRequest
			}
			// 渠道级硬限流闸门：这一波竞速的所有 contender 都被闸门拒了（一次真实发送都没有）。
			// 这不是失败：不 pin 救援窗口、不释放救援死线、不留 lastErr、不计错误统计，
			// 直接换下一个候选。operator 的救援点不会被吞：requestState.rescueRequested
			// 是 latch 标志，这里不 consume，下一轮照旧读到（连续换候选本就是它要的）。
			// 每个 contender 自己的 skipped 审计由 race 主线程记在各自渠道上。
			if result.Skipped {
				h.gateSkippedCount++
				h.gateSkipReason = result.SkipReason
				h.gateSkippedChannels = appendGateCandidates(h.gateSkippedChannels, result.GateSkippedChannels)
				skipMs := time.Since(raceStartedAt).Milliseconds()
				h.requestState.finishRound(result.SkipReason, skipMs)
				h.recordRoutingTryEnd("skipped", 0, result.SkipReason, skipMs, 0)
				continue
			}
			if !isDeterministicClientRejection(result.Err) && h.requestState.consumeRescueRequest() && !result.Success && !result.Written {
				h.operatorRescueRequested = true
				h.lastErr = errRunningRequestRescue
				rescueMs := time.Since(raceStartedAt).Milliseconds()
				h.requestState.finishRound(loggedFailureMessage(h.lastErr, h.metrics.failureSecrets), rescueMs)
				h.recordRoutingTryEnd("error", result.StatusCode, loggedFailureMessage(h.lastErr, h.metrics.failureSecrets), rescueMs, int(result.RetryAfter.Seconds()))
				break attemptChannels
			}
			terminal := terminalCandidateResult(result)
			if !terminal {
				// 首个可救失败由唯一 owner 钉住救援起点 S：竞速只交回「最早一次失败发生在何时」
				// 这个事实，不让各个 racer 自己钉钟（A12）。
				h.recoveryStartedAt = h.startRecovery(h.recoveryStartedAt, result.Err, result.FirstFailureAt)
			}
			if result.Err == nil {
				h.req.releaseRescueDeadline()
			}
			raceLatency := time.Since(raceStartedAt).Milliseconds()
			if result.Success {
				h.requestState.finishRound("", raceLatency)
				h.recordRoutingTryEnd("success", result.StatusCode, "", raceLatency, 0)
			} else if result.Err != nil {
				h.requestState.finishRound(loggedFailureMessage(result.Err, h.metrics.failureSecrets), raceLatency)
				h.recordRoutingTryEnd("error", result.StatusCode, loggedFailureMessage(result.Err, h.metrics.failureSecrets), raceLatency, int(result.RetryAfter.Seconds()))
			} else {
				h.requestState.finishRound("unknown error", raceLatency)
				h.recordRoutingTryEnd("error", result.StatusCode, "unknown error", raceLatency, int(result.RetryAfter.Seconds()))
			}

			if result.Success {
				h.requestSucceeded = true
				h.metrics.Save(h.c.Request.Context(), true, nil, append(h.allAttempts, h.iter.Attempts()...))
				return true
			}
			if result.Written {
				h.req.wroteBusinessData = true
				h.metrics.MarkUsageDelivered()
				h.metrics.Save(h.c.Request.Context(), false, result.Err, append(h.allAttempts, h.iter.Attempts()...))
				return true
			}
			h.lastErr = result.Err
			h.noteUpstreamRetryAfter(result.RetryAfter)
			if terminal {
				h.fatalClientErr = result.Err
				break attemptChannels
			}
			// Every eligible key in the grouped peers was exhausted by the waves.
			continue
		}

	serialChannel:
		for keyIndex, usedKey := range availableKeys {
			if clientGone, stopErr := relayStop(h.originalRequest.Context(), h.c.Request.Context(), h.interventionCtx, h.rescueFired); clientGone {
				if h.clientGoneTerminal() {
					log.Infof("client request context canceled, stopping retry")
					h.metrics.Save(h.originalRequest.Context(), false, h.originalRequest.Context().Err(), append(h.allAttempts, h.iter.Attempts()...))
					return true
				}
				break attemptChannels
			} else if stopErr != nil {
				h.lastErr = stopErr
				break attemptChannels
			}
			if rescueDeadlineExpired(h.recoveryStartedAt, time.Now()) {
				h.rescueExpired = true
				break attemptChannels
			}
			// Restore a clean template for each key, with this candidate's frozen wire name.
			h.base.restore(h.internalRequest, item.ModelName)
			// 用本请求已读好的规则快照注入（每请求一次读取），每个候选都在 restore 后重算，
			// 所以多次候选不会累积。
			// 规则按客户端所发模型名匹配，不做别名换算（用户 11-26 定）。
			promptSnapshot := applyPromptRulesForAudience(h.internalRequest, h.promptRules, prompt.Scope{
				PlanID:       promptScopePlanID(h.routeResult.AccessPlan),
				RequestModel: h.requestModel,
				ChannelID:    channel.ID,
				IsAdmin:      h.req.promptIsAdmin,
			})
			if len(promptSnapshot.Sources) > 0 {
				clearResponsesRawPromptShape(h.internalRequest)
			}
			h.metrics.SetPromptOverrideSnapshot(promptSnapshot)

			// 熔断检查
			// 无熔断渠道跳过短路: 每个请求都照常尝试转发上游(像直连一样)，永不被 503 circuit_open 挡回。
			capabilityKey := routingCapabilityKey(h.internalRequest, channel)
			if !channel.DisableCircuitBreaker && h.iter.SkipCircuitBreakScoped(channel.ID, usedKey.ID, channel.Name, h.requestEndpoint, capabilityKey) {
				continue
			}

			// 同用户同内容重发（next-1130 第 2 件）：与竞速路径同一时机——候选已确定、
			// 还没占渠道闸/发任何业务字节，且排在决策审查之前（命中时两边都是 0 次调用）。
			if h.policyReplay.blockPolicyReplay(h.c, h.inboundType, h.requestModel) {
				return h.finishPolicyReplayBlock()
			}

			// 风控审查（next-1129b）：候选业务渠道已确定、还没发包（渠道闸门预占/封口、
			// 熔断与失败记账全在 attempt() 里）之前判一次。范围外零开销；同一请求复用同一份
			// 结论，所以换 Key / 换渠道 / 救援换家都不会再问一次决策模型。命中 block 直接
			// 结束请求：不换渠道、不再发任何业务字节。
			if h.requestAudit.blocksChannel(h.c.Request.Context(), channel.ID, auditSampleOf(h.internalRequest.RawRequest)) {
				return h.finishAuditBlock()
			}

			log.Infof("request model %s, mode: %d, forwarding to channel: %s model: %s (attempt %d/%d, key %d/%d, sticky=%t)",
				h.requestModel, h.group.Mode, channel.Name, item.ModelName,
				h.iter.Index()+1, h.iter.Len(), keyIndex+1, len(availableKeys), h.iter.IsSticky())

			// 记录本轮开始尝试（推送实时状态）
			attemptStartTime := time.Now()
			h.requestState.startRound(channel.Name, item.ModelName)
			h.recordRoutingTryStart(channel.ID, channel.Name, int(channel.Type), item.ModelName, false, h.iter.IsStickyChannel(channel.ID))

			ra := &relayAttempt{
				relayRequest:         h.req,
				outAdapter:           outAdapter,
				channel:              channel,
				usedKey:              usedKey,
				wireModel:            item.ModelName,
				firstTokenTimeOutSec: h.group.FirstTokenTimeOut,
			}
			h.attemptSecrets = append(h.attemptSecrets, attemptSecretValues(channel, usedKey.ChannelKey)...)
			h.metrics.failureSecrets = append(h.metrics.failureSecrets, attemptAuditSecrets(channel, usedKey.ChannelKey)...)
			h.attemptTerms = appendAttemptTerms(h.attemptTerms, channel, h.requestModel, item.ModelName)

			endAttempt := h.beginControlledAttempt()
			result := ra.attempt()
			endAttempt()
			if h.stopDeniedDispatch(result) {
				break attemptChannels
			}
			// 真正发出过上游请求才计一轮救援（被闸门拒/本地准入拦下 = 零发送）。
			if !result.Skipped {
				h.noteRescueDispatch()
			}
			// A03：本发把 Key 打到「额度永久耗尽」按渠道熔断档位记账（direct 不记），本请求内跳过它。
			if result.KeyQuotaExhausted {
				h.metrics.burnKey(channel, usedKey.ID)
			}
			// 渠道级硬限流闸门拒绝：不是失败，是「此刻发不出去」。
			// 不进入任何失败分支：不 pin 救援窗口、不释放救援死线、不计 lastErr、
			// 不碰熔断器/健康分/渠道失败统计（attempt() 里什么都没记）。这里只补一条
			// skipped 审计（AttemptSkipped + 具体维度），然后换下一个候选渠道。
			// 闸门只按渠道计数，所以同渠道剩下的 key 命中的是同一道闸——再等一轮没有意义。
			if result.Skipped {
				h.iter.Skip(channel.ID, 0, channel.Name, result.SkipReason)
				h.gateSkippedCount++
				h.gateSkipReason = result.SkipReason
				h.gateSkippedChannels = appendGateCandidates(h.gateSkippedChannels, result.GateSkippedChannels)
				skipMs := time.Since(attemptStartTime).Milliseconds()
				h.requestState.finishRound(result.SkipReason, skipMs)
				h.recordRoutingTryEnd("skipped", 0, result.SkipReason, skipMs, 0)
				break
			}
			if !isDeterministicClientRejection(result.Err) && h.requestState.consumeRescueRequest() && !result.Success && !result.Written {
				h.operatorRescueRequested = true
				h.lastErr = errRunningRequestRescue
				rescueMs := time.Since(attemptStartTime).Milliseconds()
				h.requestState.finishRound(loggedFailureMessage(h.lastErr, h.metrics.failureSecrets), rescueMs)
				h.recordRoutingTryEnd("error", result.StatusCode, loggedFailureMessage(h.lastErr, h.metrics.failureSecrets), rescueMs, int(result.RetryAfter.Seconds()))
				break attemptChannels
			}
			terminal := terminalCandidateResult(result)
			if !terminal {
				h.recoveryStartedAt = h.startRecovery(h.recoveryStartedAt, result.Err, time.Time{})
			}
			if result.Err == nil {
				h.req.releaseRescueDeadline()
			}
			if stopErr := rescueStopError(h.interventionCtx, h.originalRequest.Context(), h.rescueFired); !terminal && stopErr != nil {
				result.Err = stopErr
				result.Retryable = false
				terminal = true
			}
			attemptLatency := time.Since(attemptStartTime).Milliseconds()

			// 记录本轮结束（推送状态更新）
			if result.Success {
				h.requestState.finishRound("", attemptLatency)
				h.recordRoutingTryEnd("success", result.StatusCode, "", attemptLatency, 0)
			} else if result.Err != nil {
				h.requestState.finishRound(loggedFailureMessage(result.Err, h.metrics.failureSecrets), attemptLatency)
				h.recordRoutingTryEnd("error", result.StatusCode, loggedFailureMessage(result.Err, h.metrics.failureSecrets), attemptLatency, int(result.RetryAfter.Seconds()))
			} else {
				h.requestState.finishRound("unknown error", attemptLatency)
				h.recordRoutingTryEnd("error", result.StatusCode, "unknown error", attemptLatency, int(result.RetryAfter.Seconds()))
			}
			// Empty responses do not trigger duplicate immediate dispatches. Eligible
			// turns re-enter the fixed-interval rescue loop under the shared deadline.
			if result.Success {
				h.requestSucceeded = true
				// 成功的这一次尝试所用的 Key 即最终 Key, 回填其备注供日志展示。
				h.metrics.ChannelKeyRemark = usedKey.Remark
				h.metrics.Save(h.c.Request.Context(), true, nil, append(h.allAttempts, h.iter.Attempts()...))
				return true
			}
			if result.Written {
				h.req.wroteBusinessData = true
				h.metrics.MarkUsageDelivered()
				// 已向下游提交(不可再故障转移), 记录已提交这次尝试所用 Key 的备注。
				h.metrics.ChannelKeyRemark = usedKey.Remark
				h.metrics.Save(h.c.Request.Context(), false, result.Err, append(h.allAttempts, h.iter.Attempts()...))
				return true
			}
			h.lastErr = result.Err
			h.noteUpstreamRetryAfter(result.RetryAfter)
			if terminal {
				// The fallback and automatic/manual rescue gates consume this same latch.
				h.fatalClientErr = result.Err
				break attemptChannels
			}
			if !result.Retryable && !shouldTryNextChannelKey(result.StatusCode) {
				break
			}
		}
	}
	h.classifyHostedImageExhaustion(hostedImage)
	if h.internalRequest != nil && h.internalRequest.IsPureResponsesCompactionTrigger() &&
		h.pureTriggerUnsupported && !h.pureTriggerCompatibleSeen && h.lastErr == nil {
		h.lastErr = pureCompactionTriggerUnsupportedError()
		h.fatalClientErr = h.lastErr
	}
	return false
}
