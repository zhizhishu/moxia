package relay

// policy_replay_hook.go — 同用户同内容重发本地拦截的 relay 接线（next-1130 第 2 件）。
//
// 口径（用户 2026-11-30 16:15 拍板）：
//   - 身份 = APIKeyAuth 的 owner.ID（同用户两把 Key 共用一条拦截，Key ID 只供日志）；
//   - 指纹 = 用户 × 完整有序内容 SHA-256（见 requestaudit.PolicyReplayDigest）；
//   - 一笔明确的**结构化上游政策拒绝**（errorjudge.StructuredPolicyDenial）落表 10 分钟，
//     从首次拒绝起算，本地命中不续期；
//   - 命中在「入站内容已读完、选路审查/占渠道闸/第一次业务发送之前」直接返回本地 403 +
//     稳定政策码：业务上游与决策模型各 0 次调用，不换渠道、不换 Key、不救援；
//   - 原请求（第一次被上游拒绝的那次）照旧走既有救援裁判与安全出口，本文件不参与它的
//     终态构造。
//
// 与 request_audit_hook.go 的分工：那份是「发上游前的决策模型审查」，本文件是
// 「上游已经明确拒绝过同样内容，所以别再发」。两者共用同一张 request_audit_records
// 表做管理员视图，但判定互相独立——审查关闭时重发拦截照样生效。

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/zhizhishu/moxia/internal/db"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/bodycache"
	"github.com/zhizhishu/moxia/internal/relay/errorjudge"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// 本地拦截的固定响应标识：稳定政策码 + 固定文案（文案统一经
// clientSafeUpstreamMessage 出口，绝不带任何上游身份/内容）。
const (
	policyReplayBlockedType   = "invalid_request_error"
	policyReplayBlockedCode   = "content_policy"
	policyReplayBlockedStatus = http.StatusForbidden
)

// policyReplayBlockedMessage 是固定文案（不含动态内容/上游身份），经唯一出口
// clientSafeUpstreamMessage 过一道。
const policyReplayBlockedMessage = "identical request content was refused by upstream content policy; " +
	"identical resends stay blocked until the block expires or an administrator releases it"

// policyReplayPlan 是一个请求的重发拦截快照：用户 + 完整有序内容摘要。
//
// nil / !ready 表示「拿不到完整内容或没有用户身份」——所有方法对 nil 都安全，调用点
// 不必层层判空，行为与改动前完全一致（沿原路径，不写短截指纹）。
type policyReplayPlan struct {
	logID    int64
	userID   int
	apiKeyID int
	digest   [32]byte
	ready    bool
}

// loadPolicyReplayPlan 用已经在内存里的正文造快照（主链、MJ 这类入口）。
func loadPolicyReplayPlan(userID, apiKeyID int, contentType string, body []byte) *policyReplayPlan {
	if userID <= 0 || len(body) == 0 {
		return nil
	}
	digest, ok := requestaudit.PolicyReplayDigest(contentType, body)
	if !ok {
		return nil
	}
	return &policyReplayPlan{userID: userID, apiKeyID: apiKeyID, digest: digest, ready: true}
}

// loadPolicyReplayPlanFromBodyCache 与 loadPolicyReplayPlan 同一口径，正文取自可重读的
// bodycache（图片/raw/视频这些要多次重放的入口）。读失败 = 没有完整内容 = 不出指纹，
// 返回 nil 让调用点沿用原路径。
func loadPolicyReplayPlanFromBodyCache(userID, apiKeyID int, contentType string, bc *bodycache.BodyCache) *policyReplayPlan {
	if userID <= 0 || bc == nil {
		return nil
	}
	reader, err := bc.NewReader()
	if err != nil {
		return nil
	}
	defer func() { _ = reader.Close() }()
	digest, ok := requestaudit.PolicyReplayDigestReader(contentType, reader)
	if !ok {
		return nil
	}
	return &policyReplayPlan{userID: userID, apiKeyID: apiKeyID, digest: digest, ready: true}
}

// entry 查一次短期表：命中说明这份内容还在拦截期内。
func (p *policyReplayPlan) entry() (requestaudit.PolicyReplayEntry, bool) {
	if p == nil || !p.ready {
		return requestaudit.PolicyReplayEntry{}, false
	}
	return requestaudit.PolicyReplay.Lookup(p.userID, p.digest)
}

// noteDenial 在「这次尝试被上游按结构化政策拒绝」时把 (用户, 完整内容摘要) 写进短期表。
//
// 判定复用 errorjudge.StructuredPolicyDenial：只有解析出来的 HTTP/SSE 错误 envelope 里
// code/type **精确等于**内置政策码才算。普通 403/429、正文里带政策词、客户端中断、
// octopus 自己的规则命中都不写。
//
// 同指纹只有第一代：本地命中与并行的同类拒绝都不新建代、不延 TTL（Mark 内部保证）。
// sample 是给管理员视图看的取样（前 24 KB），**不是**拒绝指纹；指纹永远是完整内容摘要。
func (p *policyReplayPlan) noteDenial(err error, statusCode, channelID int, requestModel string, sample func() []byte) {
	p.noteDenialAt(err, statusCode, channelID, requestModel, sample, time.Time{})
}

func (p *policyReplayPlan) noteDenialAt(err error, statusCode, channelID int, requestModel string, sample func() []byte, observedAt time.Time) {
	if p == nil || !p.ready || err == nil {
		return
	}
	ev := failureEvidenceFromError(err, statusCode, false, false)
	p.noteEvidence(ev, statusCode, channelID, requestModel, sample, observedAt)
}

// policyReplaySample 把审查取样器（next-1130-3 改成返回 requestaudit.RequestInput）
// 适配成重放台账要的原始字节取样——拦截记录只存原始正文节选，指纹在建 plan 时已算好。
func policyReplaySample(sample func() requestaudit.RequestInput) func() []byte {
	if sample == nil {
		return nil
	}
	return func() []byte {
		input := sample()
		return input.Body
	}
}

// noteDenialAtTentative 竞速版（round 4）：与 noteDenialAt 同口径但写暂定项，
// 返回是否真的新建了一代暂定项（竞速波次据此决定结束后撤销/转正的对象）。
func (p *policyReplayPlan) noteDenialAtTentative(err error, statusCode, channelID int, requestModel string, sample func() []byte, observedAt time.Time) (string, bool) {
	if p == nil || !p.ready || err == nil {
		return "", false
	}
	ev := failureEvidenceFromError(err, statusCode, false, false)
	return p.noteEvidenceTentative(ev, statusCode, channelID, requestModel, sample, observedAt)
}

func (p *policyReplayPlan) noteEvidence(ev errorjudge.Evidence, statusCode, channelID int, requestModel string, sample func() []byte, observedAt time.Time) bool {
	if p == nil || !p.ready {
		return false
	}
	category, ok := errorjudge.StructuredPolicyDenial(ev)
	if !ok {
		return false
	}
	receipt, created := markPolicyReplayDenial(p, category, statusCode, observedAt, false)
	if !created {
		return false
	}
	log.Infof("policy replay: upstream policy rejection recorded user_id=%d key_id=%d block=%s category=%s status=%d",
		p.userID, p.apiKeyID, receipt.BlockID, receipt.Category, statusCode)
	expires := receipt.ExpiresAt
	record := dbmodel.RequestAuditRecord{
		RelayLogID:      p.logID,
		UserID:          p.userID,
		APIKeyID:        p.apiKeyID,
		ChannelID:       channelID,
		AuditModel:      requestModel,
		Verdict:         "block",
		CostState:       "platform",
		Reason:          "upstream content policy rejection (code=" + category + ")",
		PolicyEvent:     dbmodel.PolicyEventInitialRejection,
		PolicyBlockID:   receipt.BlockID,
		PolicyExpiresAt: &expires,
		PolicyCategory:  category,
	}
	if sample != nil {
		if body := sample(); len(body) > 0 {
			record.SampleText = string(requestaudit.Sample(body))
		}
	}
	recordPolicyReplayEvent(record)
	return true
}

// markPolicyReplayDenial 是 MarkAt/MarkTentativeAt 的分发口：竞速路径写暂定项、其余照旧。
func markPolicyReplayDenial(p *policyReplayPlan, category string, statusCode int, observedAt time.Time, tentative bool) (requestaudit.PolicyReplayEntry, bool) {
	if tentative {
		return requestaudit.PolicyReplay.MarkTentativeAt(p.userID, p.digest, category, p.apiKeyID, statusCode, observedAt)
	}
	return requestaudit.PolicyReplay.MarkAt(p.userID, p.digest, category, p.apiKeyID, statusCode, observedAt)
}

// noteEvidenceTentative 竞速版记账（round 4）：写暂定项（立即生效拦同内容新请求），
// 竞速结束后由主流程决定撤销（有人成功交付）或转正（全败）。其余口径与 noteEvidence 一致。
func (p *policyReplayPlan) noteEvidenceTentative(ev errorjudge.Evidence, statusCode, channelID int, requestModel string, sample func() []byte, observedAt time.Time) (string, bool) {
	if p == nil || !p.ready {
		return "", false
	}
	category, ok := errorjudge.StructuredPolicyDenial(ev)
	if !ok {
		return "", false
	}
	receipt, created := markPolicyReplayDenial(p, category, statusCode, observedAt, true)
	if !created {
		return "", false
	}
	log.Infof("policy replay: tentative race refusal recorded user_id=%d key_id=%d block=%s category=%s status=%d",
		p.userID, p.apiKeyID, receipt.BlockID, receipt.Category, statusCode)
	expires := receipt.ExpiresAt
	record := dbmodel.RequestAuditRecord{
		RelayLogID:      p.logID,
		UserID:          p.userID,
		APIKeyID:        p.apiKeyID,
		ChannelID:       channelID,
		AuditModel:      requestModel,
		Verdict:         "block",
		CostState:       "platform",
		Reason:          "upstream content policy rejection (code=" + category + ")",
		PolicyEvent:     dbmodel.PolicyEventInitialRejection,
		PolicyBlockID:   receipt.BlockID,
		PolicyExpiresAt: &expires,
		PolicyCategory:  category,
	}
	if sample != nil {
		if body := sample(); len(body) > 0 {
			record.SampleText = string(requestaudit.Sample(body))
		}
	}
	recordPolicyReplayEvent(record)
	return receipt.BlockID, true
}

// blockPolicyReplay 是主链的检查点：命中就在写任何业务字节之前收尾。
// 返回 true = 本请求已由本地拦截结案，调用方必须立刻 return。
func (p *policyReplayPlan) blockPolicyReplay(c *gin.Context, inboundType inbound.InboundType, requestModel string) bool {
	receipt, hit := p.entry()
	if !hit {
		return false
	}
	writePolicyReplayBlocked(c, inboundType, requestModel, receipt)
	p.recordReplayBlock(receipt)
	return true
}

// blockPolicyReplayPlain 是独立转发入口（图片 / raw / 视频 / MJ / 异步）共用的检查点。
func (p *policyReplayPlan) blockPolicyReplayPlain(c *gin.Context) bool {
	receipt, hit := p.entry()
	if !hit {
		return false
	}
	writePolicyReplayBlockedPlain(c, receipt)
	p.recordReplayBlock(receipt)
	return true
}

// recordReplayBlock 留一条「重发拦截」记录：沿用原拒绝记录那一代（同 block ID、同失效
// 时间），上游调用 0、不复制原文——正文原样只在第一次拒绝时存过一份。
func (p *policyReplayPlan) recordReplayBlock(receipt requestaudit.PolicyReplayEntry) {
	expires := receipt.ExpiresAt
	record := dbmodel.RequestAuditRecord{
		RelayLogID:      p.logID,
		UserID:          p.userID,
		APIKeyID:        p.apiKeyID,
		Verdict:         "block",
		CostState:       "platform",
		Reason:          "identical content replay blocked locally (block=" + receipt.BlockID + ", category=" + receipt.Category + ")",
		PolicyEvent:     dbmodel.PolicyEventReplayBlocked,
		PolicyBlockID:   receipt.BlockID,
		PolicyExpiresAt: &expires,
		PolicyCategory:  receipt.Category,
	}
	recordPolicyReplayEvent(record)
}

// recordPolicyReplayEvent 把一条政策拒绝事件写进既有的 request_audit_records（管理员
// 视图沿用这张表，不另开一张）。落库失败不改变拦截结论，只记日志。
func recordPolicyReplayEvent(record dbmodel.RequestAuditRecord) {
	if db.GetDB() == nil {
		return
	}
	if err := op.RequestAuditRecordCreate(context.Background(), record); err != nil {
		log.Warnf("policy replay record insert failed: %v", err)
	}
}

// policyReplayResponse 是本地拦截的 (status, code, message)。
// code 用这次拒绝的规范化政策码（第一次拒绝时这些码本来就回过客户端），空则用固定码；
// 文案固定、经唯一出口 clientSafeUpstreamMessage。
func policyReplayResponse(receipt requestaudit.PolicyReplayEntry) (int, string, string) {
	code := strings.TrimSpace(receipt.Category)
	if code == "" {
		code = policyReplayBlockedCode
	}
	return policyReplayBlockedStatus, code, clientSafeUpstreamMessage(policyReplayBlockedMessage)
}

// writePolicyReplayBlocked 写主链的本地拦截终态（知道入站协议，能用对应协议的终态帧）。
func writePolicyReplayBlocked(c *gin.Context, inboundType inbound.InboundType, requestModel string, receipt requestaudit.PolicyReplayEntry) {
	if c == nil {
		return
	}
	status, code, message := policyReplayResponse(receipt)
	if !c.Writer.Written() {
		c.AbortWithStatusJSON(status, gin.H{
			"error": gin.H{
				"type":    policyReplayBlockedType,
				"code":    code,
				"message": message,
			},
		})
		return
	}
	// 状态行已被前面的心跳/前导字节锁死：按入站协议写带内错误帧，绝不把 JSON 拼进流里。
	switch inboundType {
	case inbound.InboundTypeOpenAIResponse:
		writeResponsesFailedSSE(c, requestModel, code, message)
	case inbound.InboundTypeAnthropic:
		writeAnthropicErrorSSE(c, policyReplayBlockedType, message)
	default:
		writeChatErrorSSE(c, code, message)
	}
}

// writePolicyReplayBlockedPlain 是独立转发入口的本地拦截终态：头部未提交时 403 JSON；
// 已经提交过 SSE 心跳时退化成带内错误帧（Content-Type 不是 SSE 就什么也不补）。
func writePolicyReplayBlockedPlain(c *gin.Context, receipt requestaudit.PolicyReplayEntry) {
	if c == nil {
		return
	}
	status, code, message := policyReplayResponse(receipt)
	if !c.Writer.Written() {
		c.AbortWithStatusJSON(status, gin.H{
			"error": gin.H{
				"type":    policyReplayBlockedType,
				"code":    code,
				"message": message,
			},
		})
		return
	}
	if strings.Contains(strings.ToLower(c.Writer.Header().Get("Content-Type")), "text/event-stream") {
		writeChatErrorSSE(c, code, message)
	}
}

// notePolicyReplayDenial 是 relay 失败分支的落表入口（主链 attempt / 图片 / raw / 视频 /
// MJ 共用）。请求没有快照（没有用户身份或拿不到完整内容）时是零开销空操作。
func notePolicyReplayDenial(req *relayRequest, err error, statusCode, channelID int) {
	if req == nil || req.policyReplay == nil {
		return
	}
	var sample func() []byte
	if req.internalRequest != nil {
		sample = policyReplaySample(auditSampleOf(req.internalRequest.RawRequest))
	}
	req.policyReplay.noteDenial(err, statusCode, channelID, req.requestModel, sample)
}

// NoteImageTaskPolicyDenial 是异步图片任务（后台执行器）的落表入口：任务入队时上游还没
// 给结论，拒绝是在后台这一发才拿到的，所以由执行器把结论交回来。
//
// requestBody 是任务行里保存的原始提交正文（与提交时同一份字节），responseBody 是上游
// 这次的错误回包；只有解析出来 code/type 精确等于内置政策码才算政策拒绝。返回 true 表示
// 这次真的新建了一代（上游第一次明确拒绝这份内容）。
func NoteImageTaskPolicyDenial(userID, apiKeyID, channelID, statusCode int, modelName string, requestBody, responseBody []byte) bool {
	code, typ := upstreamErrorFields(responseBody)
	ev := errorjudge.Evidence{StatusCode: statusCode, Code: code, Type: typ}
	if _, ok := errorjudge.StructuredPolicyDenial(ev); !ok {
		return false
	}
	return loadPolicyReplayPlan(userID, apiKeyID, "application/json", requestBody).
		noteEvidence(ev, statusCode, channelID, modelName, nil, time.Time{})
}

// CheckImageTaskPolicyReplay rechecks queued image content before an executor
// can dispatch it. The caller uses its ordinary failed-task settlement path.
func CheckImageTaskPolicyReplay(userID, apiKeyID int, requestBody []byte) (status int, code, message string, hit bool) {
	p := loadPolicyReplayPlan(userID, apiKeyID, "application/json", requestBody)
	return p.replayRejection()
}

// CheckPolicyReplayDigest checks a digest reconstructed by a non-HTTP worker.
func CheckPolicyReplayDigest(userID, apiKeyID int, digest [32]byte) (status int, code, message string, hit bool) {
	p := policyReplayPlan{userID: userID, apiKeyID: apiKeyID, digest: digest, ready: true}
	return p.replayRejection()
}

func (p *policyReplayPlan) replayRejection() (status int, code, message string, hit bool) {
	receipt, hit := p.entry()
	if !hit {
		return 0, "", "", false
	}
	p.recordReplayBlock(receipt)
	status, code, message = policyReplayResponse(receipt)
	return status, code, message, true
}

// NotePolicyReplayHTTPDenial records structured HTTP evidence for a worker's
// complete request, without storing its potentially sensitive body.
func NotePolicyReplayHTTPDenial(userID, apiKeyID, channelID, statusCode int, modelName string, digest [32]byte, responseBody []byte) {
	code, typ := upstreamErrorFields(responseBody)
	p := policyReplayPlan{userID: userID, apiKeyID: apiKeyID, digest: digest, ready: true}
	p.noteEvidence(errorjudge.Evidence{StatusCode: statusCode, Code: code, Type: typ}, statusCode, channelID, modelName, nil, time.Time{})
}
