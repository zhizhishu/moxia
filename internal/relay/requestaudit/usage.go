package requestaudit

// 计量口径（next-1130 第 8 件计量补全）：审查调用把「真实派发」与「上游实报
// 用量」分开记录，未知量不伪造为 0。UsageState 取 reported / estimated /
// missing / partial / none；历史记录没有该列，按空串读。

const (
	UsageStateReported  = "reported"
	UsageStateEstimated = "estimated"
	UsageStateMissing   = "missing"
	UsageStatePartial   = "partial"
	UsageStateNone      = "none"
)

// TokenUsage 是一次真实上游响应里实报的 token 数（含缓存读写明细）。
type TokenUsage struct {
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
}

// decisionUsageReported 判断 decisions 调用是否拿到上游实报 usage。生产 caller
// 在响应带 usage 对象（哪怕是显式 0）时置 Reported；非零 token 的注入 caller
// 沿用旧口径按实报处理，全部为 0 且未置 Reported 才视为缺用量。
func decisionUsageReported(u DecisionUsage) bool {
	return u.Reported || u.InputTokens != 0 || u.OutputTokens != 0 ||
		u.Details.CachedTokens != 0 || u.CacheWriteTokens != 0 || u.Details.CacheWriteTokens != 0
}

// moderationAPIUsage 是 /v1/moderations 响应里可选的 usage 对象。
// 用指针区分「字段缺省」与「显式 0」：整个 usage 对象不存在 = 未知用量，
// 不能当成 0 token 记账。
type moderationAPIUsage struct {
	PromptTokens        *int64                  `json:"prompt_tokens"`
	CompletionTokens    *int64                  `json:"completion_tokens"`
	InputTokens         *int64                  `json:"input_tokens"`
	OutputTokens        *int64                  `json:"output_tokens"`
	TotalTokens         *int64                  `json:"total_tokens"`
	PromptTokensDetails *moderationTokenDetails `json:"prompt_tokens_details"`
	InputTokensDetails  *moderationTokenDetails `json:"input_tokens_details"`
	CacheWriteTokens    *int64                  `json:"cache_write_tokens"`
}

type moderationTokenDetails struct {
	CachedTokens     *int64 `json:"cached_tokens"`
	CacheWriteTokens *int64 `json:"cache_write_tokens"`
}

// tokenUsage 把上游 usage 对象转成统一形状；nil 表示上游没报 usage。
func (u *moderationAPIUsage) tokenUsage() *TokenUsage {
	if u == nil || (u.InputTokens == nil && u.PromptTokens == nil && u.TotalTokens == nil && u.OutputTokens == nil && u.CompletionTokens == nil) {
		return nil
	}
	out := &TokenUsage{}
	switch {
	case u.InputTokens != nil:
		out.InputTokens = *u.InputTokens
	case u.PromptTokens != nil:
		out.InputTokens = *u.PromptTokens
	}
	switch {
	case u.OutputTokens != nil:
		out.OutputTokens = *u.OutputTokens
	case u.CompletionTokens != nil:
		out.OutputTokens = *u.CompletionTokens
	}
	if u.InputTokens == nil && u.PromptTokens == nil && u.TotalTokens != nil {
		out.InputTokens = *u.TotalTokens - out.OutputTokens
	}
	if u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokens != nil {
		out.CacheReadTokens = *u.PromptTokensDetails.CachedTokens
	}
	if u.InputTokensDetails != nil {
		if u.InputTokensDetails.CachedTokens != nil {
			out.CacheReadTokens = *u.InputTokensDetails.CachedTokens
		}
		if u.InputTokensDetails.CacheWriteTokens != nil {
			out.CacheWriteTokens = *u.InputTokensDetails.CacheWriteTokens
		}
	}
	if u.CacheWriteTokens != nil {
		out.CacheWriteTokens = *u.CacheWriteTokens
	}
	if out.InputTokens < 0 || out.OutputTokens < 0 || out.CacheReadTokens < 0 || out.CacheWriteTokens < 0 ||
		out.CacheReadTokens > out.InputTokens || out.CacheWriteTokens > out.InputTokens-out.CacheReadTokens {
		return nil
	}
	return out
}

// moderationAccounting 累计一次审查行里每批 /v1/moderations 的真实派发与实报
// 用量。缓存命中、闸门拒绝等未走到 Do 的批次不计派发；Do 已发出即计（含超时 /
// 非 200）。合并成功或全失败都保留累计值。
type moderationAccounting struct {
	dispatchCount    int64
	reportedCount    int64
	missingUsage     int64
	inputTokens      int64
	outputTokens     int64
	cacheReadTokens  int64
	cacheWriteTokens int64
	samples          []TokenUsage
}

func (m *moderationAccounting) record(called bool, result *ModerationResult) {
	if !called {
		return
	}
	m.dispatchCount++
	if result == nil || result.Usage == nil {
		m.missingUsage++
		return
	}
	m.reportedCount++
	usage := *result.Usage
	m.samples = append(m.samples, usage)
	m.inputTokens += usage.InputTokens
	m.outputTokens += usage.OutputTokens
	m.cacheReadTokens += usage.CacheReadTokens
	m.cacheWriteTokens += usage.CacheWriteTokens
}

func (m moderationAccounting) called() bool { return m.dispatchCount > 0 }

func (m moderationAccounting) state() string {
	switch {
	case m.dispatchCount == 0:
		return UsageStateNone
	case m.reportedCount == 0:
		return UsageStateMissing
	case m.missingUsage > 0:
		return UsageStatePartial
	default:
		return UsageStateReported
	}
}
