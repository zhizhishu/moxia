package relay

import (
	"strings"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/price"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
	"github.com/zhizhishu/moxia/internal/snapshot"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// request_audit_usage.go — 审查记录的计量落库（next-1130 第 8 件计量补全）。
//
// 每次真实派发（Do 即尝试，缓存/未派发为 0）与上游实报 usage 分开记：
//   - DispatchCount：真实派发次数，多图每张一批累计，合并成功或全失败都不丢；
//   - CacheHit：只在真正命中审查结果缓存时为 true（决策指纹缓存 / OpenAI 放行缓存）；
//   - UsageState：reported / estimated / missing / partial / none（历史行空串）；
//   - MissingUsageCalls：已派发但上游没报 usage 的调用数；
//   - CostState：platform / platform_estimated / platform_unpriced / platform_zero /
//     platform_unknown。缺 usage 或未定价都不能写成免费（platform_zero）。
//
// 费用按落库时的价格快照计算并写入 Cost（沿用 decisionAuditCost 与价格查找），
// 不用现在的价格补历史行；多图按每批自己的 token 档位分别计价，不拼成长上下文。

// recordAuditRecord 把一笔审查写进 request_audit_records（next-1130 第 3 笔改为
// 逐方法一行：Methods 里每个跑过的方法一行，method 列区分 local/openai/decisions，
// 旧行视为 decisions）。同步插入（本地库）；失败只记日志不影响放行/拦截结论。
// SampleText 逐方法只在拦住或有命中时存原文（见 auditStageSample），未命中行留空。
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
			UsageState: requestaudit.UsageStateNone,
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
		rec.DispatchCount, rec.CacheHit, rec.UsageState, rec.MissingUsageCalls = auditRecordAccounting(method)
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
		applyAuditCost(&rec, method)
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

// auditRecordAccounting 把方法计量转成落库列。新行显式写 dispatch_count（含 0），
// 与历史行 nil 区分；UsageState 空串只可能来自旧构造的 MethodOutcome，按是否派发
// 与是否估算补齐，不影响生产路径（生产路径总会写明确状态）。
func auditRecordAccounting(method requestaudit.MethodOutcome) (*int64, bool, string, int64) {
	dispatch := method.DispatchCount
	if !method.Called {
		dispatch = 0
	} else if dispatch <= 0 {
		// 兼容只设置 Called 的旧构造 / 单测。
		dispatch = 1
	}
	state := method.UsageState
	if state == "" {
		switch {
		case !method.Called:
			state = requestaudit.UsageStateNone
		case method.Estimated:
			state = requestaudit.UsageStateEstimated
		case method.MissingUsageCalls > 0:
			state = requestaudit.UsageStateMissing
		default:
			state = requestaudit.UsageStateReported
		}
	}
	return &dispatch, method.CacheHit, state, method.MissingUsageCalls
}

// applyAuditCost 按方法写 tokens 与费用状态；价格用落库时的查找结果，平台自担。
// 缺 usage（missing）→ platform_unknown；部分缺 usage（partial）→ platform_unknown；
// 未定价 → platform_unpriced；成功但缺 usage 的估算沿用 platform_estimated。
// 未真实派发（缓存/本地/未配置/未走到 Do）才是 platform_zero。
func applyAuditCost(rec *dbmodel.RequestAuditRecord, method requestaudit.MethodOutcome) {
	if !method.Called || (method.Method != requestaudit.MethodDecisions && method.Method != requestaudit.MethodOpenAI) {
		rec.CostState = "platform_zero"
		return
	}
	rec.InputTokens, rec.OutputTokens = method.InputTokens, method.OutputTokens
	p := price.GetLLMPrice(method.UpstreamModel)
	if p == nil || p.IsZero() {
		p = price.GetLLMPrice(rec.AuditModel)
	}
	unpriced := p == nil || p.IsZero()
	switch {
	case rec.UsageState == requestaudit.UsageStateMissing:
		rec.CostState = "platform_unknown"
	case unpriced:
		rec.CostState = "platform_unpriced"
	case rec.UsageState == requestaudit.UsageStatePartial:
		rec.CostState = "platform_unknown"
		rec.Cost = auditMethodCost(method, *p)
	case method.Estimated:
		rec.CostState = "platform_estimated"
		rec.Cost = auditMethodCost(method, *p)
	default:
		rec.CostState = "platform"
		rec.Cost = auditMethodCost(method, *p)
	}
}

// auditMethodCost 计算一次审查行的费用。多图分批（多批实报 usage）按每批自己的
// token 数分别套上下文档位计价，绝不把多批拼成一个长上下文；单批/估算沿用旧口径。
func auditMethodCost(method requestaudit.MethodOutcome, p dbmodel.LLMPrice) float64 {
	if !method.Estimated && len(method.UsageSamples) > 1 {
		var total float64
		for _, usage := range method.UsageSamples {
			total += decisionAuditCost(requestaudit.MethodOutcome{
				InputTokens:      usage.InputTokens,
				OutputTokens:     usage.OutputTokens,
				CacheReadTokens:  usage.CacheReadTokens,
				CacheWriteTokens: usage.CacheWriteTokens,
			}, p)
		}
		return total
	}
	return decisionAuditCost(method, p)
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
