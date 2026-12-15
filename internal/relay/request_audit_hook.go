package relay

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/zhizhishu/moxia/internal/helper"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/price"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/relay/bodycache"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
	"github.com/zhizhishu/moxia/internal/snapshot"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// request_audit_hook.go — 发上游前决策模型风控审查的 relay 接线（feat/request-audit）。
// 设计照 decisions-api-1128.md §4 + gpt-load internal/requestaudit：
//   - 范围三档（next-1129b 第 6 件）：关闭 / 全局 / 指定渠道，写在 request_audit 设置里
//     （scope + channel_ids / plan_ids / plan_channels 与三组 exclude_*；Track 4 把范围补上
//     方案维度，判定统一走 requestaudit.AuditsTarget(planID, channelID)），api key 上不再
//     有开关；旧配置没有 scope 一律按关闭处理；
//   - 判断时机：**实际候选业务渠道确定之后、发包之前**（业务出站、渠道闸门 RPM/TPM 封口与
//     失败记账都在其后，见 relay.go / images.go / raw_protocol.go / videos.go /
//     midjourney.go / images_async.go 的调用点）；
//   - 决策取样 24KiB，放行缓存 1h、拦截缓存 10min；
//   - 超时（默认 2s）/失败 → fail-open 放行并记日志「未审查」；
//   - 审查调用走渠道闸门/RPM：与正常转发同一个 balancer.AdmitChannelGate 预占点，
//     发送前失败释放名额、字节已出门不退（feat/rpm-tpm 口径）。
//
// 与旧版本（按 api key 开关 + 选路前审一次）的差别只有两处，其它口径一字未改：
//   1. 「要不要审」由业务渠道 ID 决定（范围），不再由 api key 决定；
//   2. 判断点从「选路前」挪到「候选确定后、发包前」，所以救援换到指定渠道时才会首次审查，
//      而同一请求内换渠道/换 Key 复用同一份结论（决策服务只被问一次）。
//
// 独立转发入口清单（next-1129b 第 4 条覆盖范围，按「审 / 不审」逐条落定）：
//   - internal/relay/relay.go（chat / embedding / responses 主链，串行 + 竞速）：审；
//   - internal/relay/images.go（同步生图）：审；
//   - internal/relay/raw_protocol.go（audio / embeddings / responses-compact / tts 等 raw）：审；
//   - internal/relay/videos.go（视频创建）：审；
//   - internal/relay/midjourney.go（MJ 提交）：审；钉回原任务的后续动作（/submit/change 等）
//     不审：不带新的原始取样，原任务提交时已审；
//   - internal/relay/images_async.go（异步生图提交）：审（入库/预扣之前）；
//   - internal/relay/grok_realtime.go（/v1/realtime）：**不接入**——WebSocket 升级请求的
//     客户端正文为空，24KB HTTP 取样永远是空样本，接上去只会造出「全局=全审」的假象；
//   - 任务状态/结果查询（video poll|content、image task get、MJ task fetch|list、模型检测
//     与渠道测试）：**不接入**——它们不携带客户内容，渠道测试还要求题目原样到达上游。

var requestAuditCaller = requestaudit.NewChannelDecisionsCaller(resolveAuditChannel)

// requestAuditModerationCaller 是 OpenAI 审查方法的生产 caller：与 decisions 走同一个
// 渠道闸门/RPM 记账（resolveAuditChannel），渠道+模型来自配置块，无独立凭据（用户改动①）。
var requestAuditModerationCaller = requestaudit.NewChannelModerationCaller(resolveAuditChannel)

// requestAuditor 是进程级单例（pack-1128 审查 P1）：sha256 指纹缓存挂在 Auditor 上，
// 原来每请求 NewAuditor 新建空缓存，1 小时缓存跨请求 0 命中，等于每个审查请求都白打
// 一次 decisions 上游。缓存键 = 取样 + 每条启用规则的 id/instructions/action/threshold +
// 决策模型 + 决策模型渠道（见 requestaudit.fingerprint）；缓存的仍是概率不是结论，阈值判定
// 在 finishOutcome 里按当前规则套用。业务渠道 ID 只决定「要不要审」，不进键。
var requestAuditor = newChannelAuditor()

func newChannelAuditor() *requestaudit.Auditor {
	a := requestaudit.NewAuditor(requestAuditCaller, requestAuditModerationCaller)
	a.ResolveModel = resolveAuditModelName
	return a
}

// ResolveAuditModel translates once. Direct names remain valid, but an alias
// must target a selected model on this channel, not merely a discovered one.
func ResolveAuditModel(ch *dbmodel.Channel, name string) (string, bool) {
	name = strings.TrimSpace(name)
	if ch == nil || name == "" {
		return "", false
	}
	upstream, ok := dbmodel.ModelMappingLookup(ch.ModelMapping, name)
	if !ok {
		return name, true
	}
	target := dbmodel.CleanOneMillionCapabilityModelName(upstream)
	for _, selected := range dbmodel.ChannelSelectedModelNames(*ch) {
		if strings.EqualFold(selected, target) {
			return upstream, true
		}
	}
	return "", false
}

func resolveAuditModelName(channelID int, configModel string) (string, error) {
	ch, err := snapshot.ChannelGet(channelID)
	if err != nil || ch == nil {
		return "", fmt.Errorf("audit channel %d unavailable", channelID)
	}
	if !ch.Enabled {
		return "", fmt.Errorf("audit channel %d disabled", channelID)
	}
	name, _ := ResolveAuditModel(ch, configModel)
	return name, nil
}

// 拦截响应的固定标识（不含任何上游身份/内容）。回给客户端的文案是设置项
// （block_message，默认见 requestaudit.DefaultBlockMessage），这里只留错误码。
const requestAuditBlockedCode = "request_audit_blocked"

// requestAuditPlan 是「一个请求」的审查快照与结论缓存。
//
// 一个请求只解析一次设置、只问一次决策模型：
//   - 设置与规则快照在请求开始时读一次（管理员请求中途改设置不影响这一笔的判定口径）；
//   - 结论按请求缓存（outcome/done）。同一请求换渠道、换 Key、救援换家时决策配置没变，
//     复用同一份结论，既不会重复调用 decisions，也不会重复落一条拦截记录；
//   - 范围判定是每个候选渠道各自做的（auditsChannel），所以「未指定渠道 → 指定渠道」
//     会在真正换过去时首次触发审查。
//
// 零值/ nil 表示「本请求不审」（设置缺失、总开关关、范围关闭、设置解析失败），
// 所有方法对 nil 都是安全的空操作——调用点不必层层判空。
type requestAuditPlan struct {
	logID    int64
	cfg      *requestaudit.Config
	model    string // 决策配置名，实际调用时按审查渠道解析
	apiKeyID int    // 来源 Key：落拦截记录用（历史记录仍按来源 Key 展示/筛选）
	userID   int    // 来源用户（APIKeyAuth 的 owner.ID）：审查记录按用户展示/筛选
	// planID 是本请求已解析的访问方案（0=无方案）：范围判定除业务渠道外还要看这一档。
	planID  int
	mu      sync.Mutex
	done    bool
	outcome requestaudit.Outcome
}

// newRequestAuditPlan 按已解析的配置造一份请求级快照；不审时返回 nil。
func newRequestAuditPlan(cfg *requestaudit.Config, apiKeyID int) *requestAuditPlan {
	if cfg == nil || !cfg.Enabled || cfg.AuditScope() == requestaudit.ScopeOff {
		return nil
	}
	// 三种方法任一可用即进链（Fusion 15:50 阻断修复）：入口不再只看决策模型——
	// 决策渠道+模型 / OpenAI 方法块 / 本地字面规则，任一成立都要审。各方法在链内
	// 按自己的开关执行：决策渠道缺失只跳过决策阶段，OpenAI 块缺省只跳过 OpenAI 阶段。
	model := strings.TrimSpace(cfg.Model)
	decisionsReady := cfg.ChannelID > 0 && model != ""
	hasLocal := false
	for _, r := range cfg.Rules {
		if r.Enabled && len(r.Literals) > 0 {
			hasLocal = true
			break
		}
	}
	// 一种方法都不可用也不返回 nil（用户 11-29 升级裁定）：多半是旧配置「启用+模型留空」
	// 升级而来——审查链照常进，决策方法逐笔记 unaudited/config_incomplete（见
	// Auditor.AuditRequest 阶段 3 前段），绝不能静默跳过。
	if !decisionsReady && cfg.OpenAI == nil && !hasLocal && !cfg.IntentionalSkip() {
		log.Warnf("request audit enabled but no method ready (decisions/openai/local), recording config_incomplete unaudited")
	}
	return &requestAuditPlan{cfg: cfg, model: model, apiKeyID: apiKeyID}
}

func loadRequestAuditPlan(_ context.Context, apiKeyID int) *requestAuditPlan {
	cfg := currentAuditConfig()
	if cfg == nil || !cfg.Enabled || cfg.AuditScope() == requestaudit.ScopeOff {
		return nil
	}
	base := decisionSettings.resolve(op.SettingGetString(dbmodel.SettingKeyDecisionBase))
	return newRequestAuditPlan(withDecisionBase(cfg, base), apiKeyID)
}

// PurgeBlockedVerdicts 只清除进程内决策拦截判断，不动放行凭证与政策复读。
func PurgeBlockedVerdicts() int { return requestAuditor.PurgeBlockedVerdicts() }

// blocksChannel 是发包前的那一次判定：范围外一律 false（零开销、不落记录）；
// 范围内则本请求最多问一次决策模型，命中 block 返回 true —— 调用方必须就此结束请求
// （不再换渠道、不再换 Key、不再发任何业务字节）。
//
// readInput 是惰性取样闭包：范围外不会被调用，所以关闭/不相关渠道不会白读请求体。
func (p *requestAuditPlan) blocksChannel(ctx context.Context, channelID int, readInput func() requestaudit.RequestInput) bool {
	if !p.auditsChannel(channelID) {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.done {
		// 同一请求的后续候选（换渠道/换 Key/救援换家）：决策配置没变，结论直接复用。
		return p.outcome.Blocked
	}
	var input requestaudit.RequestInput
	if readInput != nil {
		input = readInput()
	}
	started := time.Now()
	outcome := requestAuditor.AuditRequest(ctx, p.cfg, p.cfg.ChannelID, p.model, input)
	p.done, p.outcome = true, outcome
	// next-1129 第 8 件：每笔审查记账一条（字段照 gpt-load jev/observation.go:5-24 适配）。
	// 审查成本按本次调用价写入，平台自担；落库失败不阻塞请求路径。
	if len(outcome.Methods) > 0 || !p.cfg.IntentionalSkip() {
		recordAuditRecord(p.logID, p.apiKeyID, p.userID, p.cfg.ChannelID, p.model, input, outcome, time.Since(started))
	}
	logAuditOutcome(channelID, p.apiKeyID, outcome)
	return outcome.Blocked
}

// blocksAnyChannel 是竞速一波的入口：对本轮要发的每个渠道各问一次范围（同一请求的结论
// 已缓存，所以最多只问一次决策模型），任一渠道命中 block 就返回 true——调用方必须整轮
// 终止，做到「竞速命中 block 零业务发包」（另一路也不允许先发）。
func (p *requestAuditPlan) blocksAnyChannel(ctx context.Context, contenders []raceContender, sample func() requestaudit.RequestInput) bool {
	if p == nil || len(contenders) == 0 {
		return false
	}
	for _, contender := range contenders {
		if contender.channel == nil {
			continue
		}
		if p.blocksChannel(ctx, contender.channel.ID, sample) {
			return true
		}
	}
	return false
}

// logAuditOutcome 记录这一笔审查的结论。不记原文、不记渠道密钥。
func logAuditOutcome(channelID, apiKeyID int, outcome requestaudit.Outcome) {
	for _, method := range outcome.Methods {
		log.Debugf("request audit method=%q channel_id=%d request_model=%q upstream_model=%q",
			method.Method, method.ChannelID, method.Model, method.UpstreamModel)
	}
	if !outcome.Audited && !outcome.Blocked {
		// fail-open：放行但记「未审查」，原因带在日志里。
		log.Warnf("request audit unaudited (fail-open): channel_id=%d key_id=%d reason=%s", channelID, apiKeyID, outcome.Reason)
		return
	}
	if len(outcome.Findings) == 0 {
		return
	}
	parts := make([]string, 0, len(outcome.Findings))
	for _, f := range outcome.Findings {
		parts = append(parts, fmt.Sprintf("%s(%s %.2f)", f.RuleID, f.Action, f.Probability))
	}
	log.Infof("request audit findings: channel_id=%d key_id=%d blocked=%v rules=%s", channelID, apiKeyID, outcome.Blocked, strings.Join(parts, ","))
}

// auditSampleOf 把已经在内存里的正文包成取样闭包（主链、raw 协议、异步生图这类入口用）。
func auditSampleOf(body []byte) func() requestaudit.RequestInput {
	return func() requestaudit.RequestInput {
		if len(body) > auditBodyCacheCap {
			return oversizeAuditInput(requestaudit.Sample(body))
		}
		return requestaudit.RequestInput{Body: body}
	}
}

const auditBodyCacheCap = 32 << 20

func oversizeAuditInput(sample []byte) requestaudit.RequestInput {
	return requestaudit.RequestInput{
		Body: sample, SampleOnly: true, Uncovered: "request body exceeds 32 MiB",
	}
}

// auditSampleFromBodyCache reads complete framing for OpenAI, or only the raw
// sample for local rules and decisions when the body exceeds the framing cap.
func auditSampleFromBodyCache(bc *bodycache.BodyCache, multipartBoundary ...string) func() requestaudit.RequestInput {
	return func() requestaudit.RequestInput {
		if bc == nil {
			return requestaudit.RequestInput{Uncovered: "request body is unavailable"}
		}
		size := bc.Size()
		reader, err := bc.NewReader()
		if err != nil {
			return requestaudit.RequestInput{Uncovered: "request body could not be read"}
		}
		defer reader.Close()
		if size > auditBodyCacheCap {
			sample := make([]byte, requestaudit.MaxSampleBytes)
			if _, err := io.ReadFull(reader, sample); err != nil {
				return requestaudit.RequestInput{Uncovered: "request body could not be read completely"}
			}
			return oversizeAuditInput(sample)
		}
		buf, err := io.ReadAll(io.LimitReader(reader, size+1))
		if err != nil || int64(len(buf)) != size {
			return requestaudit.RequestInput{Uncovered: "request body could not be read completely"}
		}
		input := requestaudit.RequestInput{Body: buf}
		// Use only the declared boundary; an arbitrary delimiter in the body could be a preamble.
		// Callers without a boundary are treated as JSON and otherwise remain uncovered.
		if len(multipartBoundary) > 0 {
			input.MultipartBoundary = multipartBoundary[0]
		}
		return input
	}
}

// resolveAuditChannel：取配置渠道，向调用方提供临发送的闸门准入回调。
// HTTP 客户端按渠道构造（helper.ChannelHttpClientContext：代理/TLS face 与正常
// 转发同一路，Fusion 15:52 中-5），构造失败等同于渠道不可用、按未审处理。
//
// 票的所有者与封口口径（U4）：准入只发生在**实际配置的审查渠道**上（决策模型按决策
// 渠道、OpenAI 方法也用同一个配置渠道），用这个渠道自己的 key（channel.GetChannelKey）
// 与它自己的并发/RPM/TPM 上限记账；官方固定 OpenAI 端点仍用它自己的凭据和调用统计，
// 正在服务的业务渠道既不进这道闸、也不需替审查调用代占名额（审查在各转发入口的
// blocksChannel 里跑在业务渠道准入之前）。
// 封口（Seal）由回调在调用方「请求构造成功后、紧贴 Do」时触发；reqCtx 已结束时不封口，
// 让 release 按 seq 退还预占（与主链 sealGateAdmissionBeforeSend 同口径）。
func resolveAuditChannel(ctx context.Context, channelID int, estInputTokens int64, fn func(baseURL, key string, client *http.Client, admit requestaudit.AdmitAuditCall) (int, error)) error {
	if channelID <= 0 {
		return fmt.Errorf("audit channel not configured")
	}
	channel, err := op.ChannelGet(channelID, ctx)
	if err != nil || channel == nil {
		return fmt.Errorf("audit channel %d unavailable", channelID)
	}
	if !channel.Enabled {
		return fmt.Errorf("audit channel %d disabled", channelID)
	}
	ck := channel.GetChannelKey()
	key := strings.TrimSpace(ck.ChannelKey)
	if key == "" {
		return fmt.Errorf("audit channel %d has no usable key", channelID)
	}
	// type 6 自定义渠道存的是最终请求地址：审查端点从同源根派生（失败由拼装层拒绝）。
	baseURL := requestaudit.NormalizeAuditBaseURL(channel.GetBaseUrl(), channel.Type == dbmodel.ChannelTypeCustomOpenAIChat)
	// 客户端先构造再进闸门（Fusion 16:20 中-5）：构造失败时一次都没发，
	// 绝不能白占渠道 RPM/TPM 额度。
	httpClient, err := helper.ChannelHttpClientContext(ctx, channel)
	if err != nil {
		return fmt.Errorf("audit channel %d http client: %w", channelID, err)
	}
	admit := func(reqCtx context.Context) (func(), error) {
		admission, reason := balancer.AdmitChannelGate(reqCtx, channel.ID, channel.MaxConcurrent, channel.RPMLimit, channel.TPMLimit, estInputTokens, 0, func() bool { return reqCtx.Err() != nil })
		if reason != "" {
			if admission != nil {
				admission.Release()
			}
			return nil, fmt.Errorf("audit channel gate closed: %s", reason)
		}
		if admission == nil {
			return func() {}, nil
		}
		// 调用方（requestaudit 的 decisions / moderations caller）在本回调之后紧贴 Do，
		// 请求构造失败时根本走不到这里；唯一要拦在封口之前的是「已经取消」：reqCtx
		// 已经结束（下游断开/整轮收工/审查预算已过）时一个字节也发不出去，票留在未封口，
		// 下面返回的 release 按 seq 退还 RPM/TPM 预占，不白扣一次上游尝试。
		if reqCtx == nil || reqCtx.Err() == nil {
			admission.Seal()
		}
		return admission.Release, nil
	}
	_, callErr := fn(baseURL, key, httpClient, admit)
	return callErr
}

// recordAuditRecord 把一笔审查写进 request_audit_records（next-1130 第 3 笔改为
// 逐方法一行：Methods 里每个跑过的方法一行，method 列区分 local/openai/decisions，
// 旧行视为 decisions）。同步插入（本地库）；失败只记日志不影响放行/拦截结论。
// OpenAI 免费；决策费用按调用时的模型价格和实报输入档位记录，平台自担。
// SampleText 逐方法只在拦住或有命中时存原文（见 auditSampleText），未命中行留空。
func recordAuditRecord(logID int64, apiKeyID, userID, channelID int, model string, input requestaudit.RequestInput, outcome requestaudit.Outcome, dur time.Duration) {
	recorder := snapshot.CurrentAuditRecorder()
	if recorder == nil {
		return
	}
	insert := recorder.Begin()
	if insert == nil {
		return
	}
	methods := outcome.Methods
	if len(methods) == 0 {
		// 没有方法明细 = 这一笔没有任何审查方法跑过（启用 + 决策渠道/模型已选齐，但规则为空/
		// 全停、无 OpenAI 块、无本地词条）。审查链此时仍返回 Audited=true（旧的「可放行」契约，
		// 不动），但那不是一次真实决策调用：绝不能按 !CacheHit && Audited 写成 called=true，
		// 否则记录与按天调用数会被凭空加一次。零明细一律落「未调用 + 未审 + config_incomplete」
		// （也不是缓存）；真有 methods 的行按各自 Called 记，真缓存命中照旧。
		methods = []requestaudit.MethodOutcome{{
			Method:     requestaudit.MethodDecisions,
			Audited:    false,
			Called:     false,
			Blocked:    outcome.Blocked,
			Model:      model,
			Reason:     requestaudit.ReasonConfigIncomplete,
			DurationMs: dur.Milliseconds(),
		}}
	}
	for _, method := range methods {
		// 渠道按方法存实际走的那个（Fusion 15:52 中-6）：openai 行是 OpenAI 渠道、
		// decisions 行是决策渠道；method.ChannelID 缺值才回落决策渠道（兼容路径）。
		methodChannel := method.ChannelID
		if methodChannel <= 0 {
			methodChannel = channelID
		}
		rec := dbmodel.RequestAuditRecord{
			RelayLogID: logID,
			APIKeyID:   apiKeyID,
			UserID:     userID,
			ChannelID:  methodChannel,
			AuditModel: method.Model,
			DurationMs: method.DurationMs,
			Called:     method.Called,
			Method:     method.Method,
			Categories: strings.Join(method.Categories, ","),
			Reason:     method.Reason,
		}
		if rec.AuditModel == "" && method.Method == requestaudit.MethodDecisions {
			rec.AuditModel = model
		}
		switch {
		case method.Blocked:
			// 明确拦截优先，未覆盖原因仍保存在 Reason。
			rec.Verdict = "block"
		case method.Observed:
			rec.Verdict = "observe"
		case !method.Audited:
			rec.Verdict = "unaudited"
		default:
			rec.Verdict = "pass"
			if len(method.Uncovered) > 0 {
				// The pass verdict describes the decision; Reason describes its limited coverage.
				rec.Reason = "partially uncovered: " + rec.Reason
			}
		}
		// 整体未审查（所有方法都失败）时原因在 outcome 上，逐行补齐。
		if rec.Reason == "" && !outcome.Audited {
			rec.Reason = outcome.Reason
		}
		if method.Method == requestaudit.MethodDecisions && method.Called {
			rec.InputTokens, rec.OutputTokens = method.InputTokens, method.OutputTokens
			p := price.GetLLMPrice(method.UpstreamModel)
			if p == nil || p.IsZero() {
				p = price.GetLLMPrice(rec.AuditModel)
			}
			if p == nil || p.IsZero() {
				rec.CostState = "platform_unpriced"
			} else {
				rec.CostState = "platform"
				if method.Estimated {
					rec.CostState = "platform_estimated"
				}
				rec.Cost = decisionAuditCost(method, *p)
			}
		} else {
			rec.CostState = "platform_zero"
		}
		// 命中规则与分数：按行所属方法过滤 findings（openai 的 findings RuleID 带
		// "openai:" 前缀；local/decisions 是规则 id）。
		maxScore := 0.0
		hit := make([]string, 0, len(outcome.Findings))
		for _, f := range outcome.Findings {
			// 按方法精确分列（Fusion 16:20 中-6）：Finding.Method 是链内打的真值；
			// 兼容空 Method 的旧路径用 openai: 前缀判。
			fm := f.Method
			if fm == "" {
				if strings.HasPrefix(f.RuleID, "openai:") {
					fm = requestaudit.MethodOpenAI
				} else {
					fm = requestaudit.MethodDecisions
				}
			}
			if fm != method.Method {
				continue
			}
			hit = append(hit, f.RuleID)
			if f.Probability > maxScore {
				maxScore = f.Probability
			}
		}
		rec.RulesHit = strings.Join(hit, ",")
		rec.MaxScore = maxScore
		if method.Blocked || len(hit) > 0 {
			rec.SampleText = auditStageSample(input, method)
		}
		if err := insert(&rec); err != nil {
			log.Warnf("request audit record insert failed: %v", err)
		}
	}
}

func decisionAuditCost(m requestaudit.MethodOutcome, p dbmodel.LLMPrice) float64 {
	if !m.Estimated {
		p = p.ForPrompt(m.InputTokens)
	}
	// 决策输入总数已含缓存读写，不能再按普通输入重复计价。
	uncached := max(0, m.InputTokens-m.CacheReadTokens-m.CacheWriteTokens)
	return (float64(uncached)*p.Input + float64(m.OutputTokens)*p.Output +
		float64(m.CacheReadTokens)*p.CacheRead + float64(m.CacheWriteTokens)*p.CacheWrite) * 1e-6
}

// internalTestChannelNil 让 hook 跳过渠道测试/模型检测的进程内入口
// （检测题目必须原样到达上游，审查只针对真实下游流量）。
func internalTestChannelNil(testChannel *dbmodel.Channel) bool {
	return testChannel == nil
}
