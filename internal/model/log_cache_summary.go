package model

// 出站缓存断点摘要。
//
// 目的只有一个：排查「我们到底把 cache_control 打在了哪里」。真实出站 body 超过
// 128 KiB 落库上限时，正文里靠后的断点（最常见的 messages 尾部 tool_result）会被
// 截断掉，从日志上看就像"没打断点"。摘要只记**位置与形态**（第几个 system 块、
// 第几条消息的第几个 content 块），不记正文、不带渠道身份、不参与路由与计费。
//
// 挂在 ChannelAttempt 上（attempts JSON 列）而不是新表/新列：与
// OutputIncompleteReason / ReasoningTokensSeparate 同一个位置，零迁移。

const (
	// OutboundCacheSummaryStatusOK 表示 body 解析成功：Total 就是真实断点数（0 也是真的 0）。
	OutboundCacheSummaryStatusOK = "ok"
	// OutboundCacheSummaryStatusParseError 表示 body 看着该有 Anthropic 结构却解析失败。
	// 此时 Total / Slots 不可信（不是"没有断点"），读侧别把 0 当结论。
	OutboundCacheSummaryStatusParseError = "parse_error"
)

// OutboundCacheSummaryMaxSlots 是一行日志里保留的断点槽上限：超出只涨 Total 并置
// Truncated。8 个足够看出"断点打在哪几类位置上"，又不会让 attempts JSON 膨胀。
const OutboundCacheSummaryMaxSlots = 8

// OutboundCacheSummary 是一次实际出站请求体的缓存断点摘要。
//
// 一切字段都是"这一次真实发出去的字节"的观测：没有任何一个字段会回写请求、
// 影响上游字节或计费。
type OutboundCacheSummary struct {
	// Status 见上面两个常量。
	Status string `json:"status"`
	// Total 是完整扫描出来的断点总数（不是 Slots 的条数）。
	Total int `json:"total"`
	// Slots 是按扫描顺序保留的前 OutboundCacheSummaryMaxSlots 个断点。
	Slots []OutboundCacheSlot `json:"slots,omitempty"`
	// Truncated 表示还有断点没进 Slots（Total > len(Slots)）。
	Truncated bool `json:"truncated,omitempty"`
	// BodyBytes 是完整出站 body 的字节数（不是摘要长度，也不是截断后的日志长度）。
	BodyBytes int `json:"body_bytes"`
}

// OutboundCacheSlot 是一个断点的位置与形态。
//
// Path 形如 system[0] / tools[20] / messages[4].content[1]；BlockType 是块类型
// （text / tool_result / image / document / tool）；CacheType 与 TTL 来自
// cache_control 本身（ephemeral / 5m / 1h）。TTL 空 = 上游没写，落库时省掉。
type OutboundCacheSlot struct {
	Path      string `json:"path"`
	BlockType string `json:"block_type,omitempty"`
	CacheType string `json:"cache_type,omitempty"`
	TTL       string `json:"ttl,omitempty"`
}
