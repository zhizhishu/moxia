package relay

import (
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/utils/snowflake"
)

// 落库正文的脱敏边界（2026-12 用户决定）：侧边栏「凭据脱敏」只管 octopus 发给
// 上游的内容；octopus 是中间层，下游调用日志要完整收集、不打码——管理员日志页
// 就是要看到客户端发来/收到的原文，抓滥用。所以 request_content / response_content
// 这两列（以及客户端校验、图片/原始协议/视频/异步图片等所有落库路径的客户端
// 正文）按原文存储，只做剥离内联二进制、图片占位、长度截断（capLogColumn）。
// 授权详情中的错误文档保留收到的原文；凭据保护仍适用于传输错误/URL key、
// 上游错误摘要（upstream_error.go + admin_safe_upstream.go，B01 起含 AKIA 等形状）
// 与探测/modeltest 路径的 xredact 打码不变。客户端发来的请求体/提示词是用户内容，
// 里面出现的密钥一律原样保留供管理员审查，不套上游凭据遮蔽。
// 出站请求体快照（upstream_body_log.go）本来就是原样字节，与本约定一致。

const metricsPersistTimeout = 30 * time.Second

// RelayMetrics 负责最终的日志收集与持久化
type RelayMetrics struct {
	LogID int64
	quota *relayUserQuota
	// suppressRelayLog：内部批量检测（hlwy 采样）要求不写逐请求转发日志行——
	// 一轮上百次采样会刷出上百行，日志页失去可读性（fix-1127 第 3 项）。只压
	// saveLog 的 relay_logs 落库，Stats 统计与 RPM 计数不受影响；汇总行由调用方
	// 在整轮结束时自己落一条。
	suppressRelayLog bool
	// internalTest：本请求是「渠道测试/模型检测」的内部转发（HandlerForChannelTest
	// 进程内入口，见 channel_test_entry.go）。为 true 时计费闸门整段跳过——不扣任何
	// 用户余额/额度（检测没有任何用户资产），费用仍随转发日志照记；UserRecordRelayIP
	// 也不写（127.0.0.1 的内部来源不该污染用户客户端指纹记录）。
	internalTest     bool
	testReceipt      *ChannelTestReceipt
	APIKeyID         int
	UserID           int
	RequestIP        string
	RequestUserAgent string
	RequestModel     string
	RequestEndpoint  string
	RequestPath      string
	StartTime        time.Time

	// EndTime 是本次请求「上游交互结束」的时刻，也是 use_time / wait_time 的计时终点。
	// 打点两处，都在真上游工作结束的那一刻：
	//   - 普通链：relayAttempt.attempt() 在 forward() 返回后打点（成功/失败同一处）；
	//   - 竞速：race.go 在赢家的 executeWinnerResponse 返回后打点（同一个结束时刻同时用作
	//     attempt.Duration）。
	// 计时必须在那里收口：后面的本地工作（collectResponse 的同步会话写库、渠道记账、
	// 故障转移决策）不是这次上游请求的耗时。
	// 零值 = 没打过点（图片/视频/异步等不走 attempt() 的路径），Save 退回墙钟。
	EndTime time.Time

	// 首 Token 时间
	FirstTokenTime time.Time

	// 诊断(仅 diagnostic_mode 消费): 发出上游请求 / 收到上游响应头 的时刻(仅最终尝试)。
	// ResponseHeaderTime-RequestSentTime = "等响应头"(首包)耗时——现有 metrics 缺这段,
	// 首包卡死(上游连上却不发头)时只有它能把"卡在哪一层"照出来。
	RequestSentTime    time.Time
	ResponseHeaderTime time.Time

	// attemptDispatchAt 是本次尝试「真的把请求发往上游」的时刻，渠道等待时间的记账
	// 起点。AttemptSpan 从 StartAttempt 就起表，那时还在做本地准备（适配器转换、
	// 序列化、建 HTTP 客户端、硬限流闸门）——那段没有等上游，不属于渠道 wait_time。
	// 打点位置只有一个：底层发包出口 relayAttempt.dispatchUpstream（普通链 forward 与
	// 竞速 contender 共用，见 race.go），上层不再自己记时刻。
	// 每次 attempt 开始时清空（resetAttemptDispatch），同一次尝试里换适配器重发
	// 只认第一次（markAttemptDispatch 幂等）。零值 = 这次尝试没发出过请求。
	attemptDispatchAt time.Time
	// attemptEndAt 是这次尝试「上游交互结束」的时刻（forward() 返回处由
	// markUpstreamEnd 捕获），attempt.Duration 的终点。它和 attemptDispatchAt 成对：
	// 两者都非零才有可记账的渠道等待时间。每次 attempt 入口与 dispatch 一起清空。
	attemptEndAt time.Time
	// attemptDispatchUnobserved 为真时，这次尝试的发包不在本层的观测范围里
	// （chat→images 桥自己发请求，见 image_generation_bridge.go），此时不重算等待时间，
	// 保留 span 自己的计时——宁可不收紧，也不能把一次真实上游调用记成 0ms。
	attemptDispatchUnobserved bool

	// 请求和响应内容
	InternalRequest  *transformerModel.InternalLLMRequest
	InternalResponse *transformerModel.InternalLLMResponse
	// Already accepted typed messages, frozen before routing rewrites the shared request.
	submittedMessages  []byte
	submittedTruncated bool
	// archive 是入口一次 Load 的不可变归档策略快照（关闭时零值/零分配）。
	archive archiveCaptureMeta
	// 真实出站请求体快照（TransformRequest + param_override 之后的字节，按用户决定
	// 原样记录、不脱敏）。字段与写入规则见 upstream_body_log.go；空 = 未采集。
	upstreamBodyLog

	// 统计指标
	ActualModel   string
	Stats         model.StatsMetrics
	SessionKey    string
	SessionSource string

	// UpstreamDeclaredModel is the model name the winning attempt's upstream
	// declared. Captured before the client-visible projection. Only that attempt
	// commits it (CommitUpstreamDeclaredModel); a failed attempt's value is not
	// kept on the request.
	UpstreamDeclaredModel string

	// UpstreamSystemFingerprint / UpstreamServiceTier are the winning attempt's
	// original identity fields. The client projection clears SystemFingerprint on
	// the copy the inbound adapter stores, so saveLog must not read them back from
	// InternalResponse once an attempt has committed its own observation.
	UpstreamSystemFingerprint string
	UpstreamServiceTier       string
	RequestServiceTier        string
	// upstreamIdentityCaptured is set by CommitUpstreamIdentity. Until then,
	// SetInternalResponse may copy fingerprint and service tier from a response
	// that was never projected (legacy and image callers). After a commit, even an
	// empty observation wins: the projected aggregate must not refill it.
	upstreamIdentityCaptured bool

	// UpstreamEnvelope 是「产出最终响应的那次尝试」收回复时抄下的标识位（响应头
	// 家族 / 响应 id / 首个 tool call id / 签名形态 / 流内换模型），只在内存里
	// 传给被动来源计算（op/log_passive_source.go），不落库、不出 API。
	// 归属规则同 UpstreamDeclaredModel：只记赢家（见 CommitUpstreamEnvelope）。
	UpstreamEnvelope model.RelayLogUpstreamEnvelope

	// usageEstimated is true when Stats' token/cost figures were counted locally
	// because the upstream omitted usage (see SetInternalResponse). saveLog surfaces
	// this as usage_source=local_estimate so the numbers read as an estimate.
	usageEstimated bool

	// usageDelivered 标记"本次请求已经向下游交付了实质内容", 即使最终终态是失败。
	// 见 MarkUsageDelivered 与 Save 里的计费闸门。
	usageDelivered bool

	// heartbeatInbandError 标记本次终态是「救援心跳已提交 200，随后只能写流内错误帧」。
	// 只影响管理员日志里的 error_strategy 标记，不改状态码、错误内容、用量或计费。
	heartbeatInbandError bool
	// heartbeatInbandWriteFailed 标记「已保活，但终帧没写出去」（连接已断/写错误）：
	// 与「已发流内错误」必须分开，日志不能说客户端收到了它没收到的终帧（B10）。
	heartbeatInbandWriteFailed bool
	// publicErrorStatus/publicErrorCode 是**下发给客户端的那一份**错误投影（普通用户可见）。
	// 由收尾路径在写日志前钉住，保证日志里的 public_* 标记与 wire 上的状态/码永远一致
	// （例如渠道限流闸门的 429 不该在用户日志里变成 503）。0 = 还没投影。
	publicErrorStatus int
	publicErrorCode   string

	// ChannelKeyRemark 记录最终(成功/已提交)尝试所用渠道 Key 的备注, 仅供日志展示。
	// 重试会切换 Key, 因此由 relay 在成功/已写出下游的那一刻回填最终 Key 的备注。
	ChannelKeyRemark string

	// 参数覆盖
	ParamOverride   string
	AccessPlan      *model.AccessPlan
	AccessRouteRule *model.AccessRouteRule
	AccessRouteUsed bool
	BillingSnapshot model.AccessPlanBillingSnapshot
	PromptSnapshot  promptOverrideSnapshot

	// debug 只在「日志模式 = 调试」时非空（见 debug_capture.go）。竞速的 metrics
	// 副本共享同一个指针，记录器内部自己加锁。
	debug          *debugRecorder
	failureSecrets []string

	// burnedKeys 是本请求内已判「额度永久耗尽」的 Key 集合（A03，见 burned_keys.go）。
	// 放在 metrics 上而不是 handler 上：竞速失败结论由 recordLoserResults 在 handler
	// goroutine 上汇总，那里只有 parentReq.metrics；metrics 副本浅拷贝共享同一个 map，
	// 只写方永远是 handler goroutine，不存在并发写。
	burnedKeys map[int]struct{}
	authSweep  authSweep
}

func NewRelayMetrics(apiKeyID int, userID int, requestIP string, requestModel string, req *transformerModel.InternalLLMRequest) *RelayMetrics {
	return &RelayMetrics{
		LogID:           snowflake.GenerateID(),
		APIKeyID:        apiKeyID,
		UserID:          userID,
		RequestIP:       requestIP,
		RequestModel:    requestModel,
		StartTime:       time.Now(),
		InternalRequest: req,
	}
}

func (m *RelayMetrics) SetFirstTokenTime(t time.Time) {
	m.FirstTokenTime = t
}

// setPublicError 记下本次请求对客户端可见的 (status, code)，供日志标记使用。
func (m *RelayMetrics) setPublicError(status int, code string) {
	if m == nil || status <= 0 {
		return
	}
	m.publicErrorStatus, m.publicErrorCode = status, code
}

// markHeartbeatInbandError 记下「已保活后流内报错」的终态（见 buildRelayLog 的日志标记）。
func (m *RelayMetrics) markHeartbeatInbandError() {
	if m == nil {
		return
	}
	m.heartbeatInbandError = true
}

// markUpstreamEnd 记下这次尝试「上游交互结束」的时刻：既作为本次 attempt.Duration 的
// 终点（endAttemptSpan 用它，不再在函数调用时重算），也作为请求级 use_time / wait_time
// 的计时终点（Save 只读到那里）。两个时刻必须是同一个：一次尝试只有一个上游结束点。
// 每次 attempt 入口会清空 attemptEndAt（见 resetAttemptDispatch），所以本地准备就失败、
// 根本没发包的尝试拿不到上一次尝试的结束时刻。
func (m *RelayMetrics) markUpstreamEnd(at time.Time) {
	if m == nil || at.IsZero() {
		return
	}
	m.attemptEndAt = at
	m.EndTime = at
}

// elapsed 返回这次请求的耗时：有 EndTime 就用到上游交互结束为止，没有再退回墙钟
// （图片/异步等不打点的路径保持原口径）。两个时刻都是同一进程的 time.Now()，
// 带单调读，相减不会是负数，不需要额外夹逼。
func (m *RelayMetrics) elapsed() time.Duration {
	if m == nil {
		return 0
	}
	end := m.EndTime
	if end.IsZero() {
		end = time.Now()
	}
	return end.Sub(m.StartTime)
}

// markAttemptDispatch 记下这次尝试真正发包的时刻（第一次为准，重复调用是空操作）。
// 渠道等待时间从这一刻起算：此前的本地准备不是「在等渠道」。
func (m *RelayMetrics) markAttemptDispatch(at time.Time) {
	if m == nil || !m.attemptDispatchAt.IsZero() {
		return
	}
	m.attemptDispatchAt = at
}

// markAttemptDispatchUnobserved 声明本次尝试的发包由别的路径完成（chat→images 桥），
// 记账时不按这里观测到的发包时刻重算。
func (m *RelayMetrics) markAttemptDispatchUnobserved() {
	if m == nil {
		return
	}
	m.attemptDispatchUnobserved = true
}

// resetAttemptDispatch 清掉上一次尝试的发包/结束观测，由每次 attempt 入口调用。
func (m *RelayMetrics) resetAttemptDispatch() {
	if m == nil {
		return
	}
	m.attemptDispatchAt = time.Time{}
	m.attemptEndAt = time.Time{}
	m.attemptDispatchUnobserved = false
}

// truncateUserAgentForLog caps the stored client User-Agent at 512 runes (the
// column width). Rune-safe so a multi-byte UA never splits mid-character, and
// no suffix marker is appended — the frontend parses the raw UA for client
// identification, so the stored value stays clean.
func truncateUserAgentForLog(ua string) string {
	ua = strings.TrimSpace(ua)
	if ua == "" {
		return ""
	}
	if r := []rune(ua); len(r) > 512 {
		return string(r[:512])
	}
	return ua
}

// truncateRunes 按 rune 截断到 max 个字符，不追加任何标记。
//
// 与 truncateString 的区别：那个按字节切并加 "...(truncated)" 后缀，
// 用在这里会污染观测值——system_fingerprint 是要跨行做等值比较的，
// 加了后缀就把"同一个值"变成"看起来不同的值"。超长本身就是异常，
// 截断只为保护列宽，不该改变语义。
func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > max {
		return string(r[:max])
	}
	return s
}

func (m *RelayMetrics) SetAccessPlan(plan *model.AccessPlan, rule *model.AccessRouteRule, routeUsed bool) {
	m.AccessPlan = plan
	m.AccessRouteRule = rule
	m.AccessRouteUsed = routeUsed
}

func (m *RelayMetrics) SetRequestEndpoint(endpoint string, path string) {
	m.RequestEndpoint = cleanRelayEndpointName(endpoint)
	m.RequestPath = strings.TrimSpace(path)
}

// CommitUpstreamDeclaredModel 把「产出本次最终响应的尝试」的自报型号写进请求级观测。
//
// 调用时机是硬要求: 必须在 relay 的"客户端可见名还原"之前完成捕获(见
// relayAttempt.captureUpstreamDeclaredModel), 开启 model_mapping 时 relay 会把
// internalResponse.Model 覆盖成 ra.requestModel(防止上游身份外泄给客户端),
// 覆盖之后上游真名就没了。
//
// 无条件覆盖: "首个非空"的判定在尝试层(流式分片重复回显同一型号), 请求级只
// 反映赢家——失败尝试的声明留在尝试级不落日志, 赢家不自报就是未知(空), 不
// 沿用先前失败尝试的声明(F10)。纯观测——不参与、不改变任何转发字节。
func (m *RelayMetrics) CommitUpstreamDeclaredModel(name string) {
	if m == nil {
		return
	}
	m.UpstreamDeclaredModel = strings.TrimSpace(name)
}

// CommitUpstreamIdentity stores the winning attempt's original fingerprint and
// service tier. Unconditional overwrite: a winner that declared neither leaves
// both empty instead of keeping a failed attempt's values. Observation only.
func (m *RelayMetrics) CommitUpstreamIdentity(fingerprint, serviceTier string) {
	if m == nil {
		return
	}
	m.UpstreamSystemFingerprint = strings.TrimSpace(fingerprint)
	m.UpstreamServiceTier = strings.TrimSpace(serviceTier)
	m.upstreamIdentityCaptured = true
}

// CommitUpstreamEnvelope 把「产出最终响应的那次尝试」抄下的标识位写进请求级观测。
//
// 调用时机与 CommitUpstreamDeclaredModel 完全一致（collectResponse 里并排），
// 因为两者都是「赢家才有资格上报」的尝试级事实：失败尝试的观测不落日志。
// 无条件覆盖：赢家没拿到任何标识位就是空，不沿用先前失败尝试的那份。
// 纯观测——不参与、不改变任何转发字节。
func (m *RelayMetrics) CommitUpstreamEnvelope(e model.RelayLogUpstreamEnvelope) {
	if m == nil {
		return
	}
	m.UpstreamEnvelope = e
}

// upstreamModelMismatch 三态比对"上游自报的模型名"与"我们发出去的模型名"。
//
// 返回 nil 表示无法判定: 上游没声明模型名(很多中转不回这个字段), 或我们不知道发出去的
// 是哪个名字。两种"没数据"都不该被读成"有问题"。
//
// 返回 false/true 才是有观测的结论。刻意偏离 sub2api 一处: 它在 sentModel 为空时判 true,
// 而 octopus 的失败/本地校验路径经常没有出站模型名, 照搬会把"没请求过"记成"不一致"。
