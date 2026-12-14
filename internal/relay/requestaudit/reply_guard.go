// 生成中途实时刹停（reply guard，方案 B1）的配置形状、校验与零卡顿匹配引擎。
//
// 为什么另立一份规则、不复用 scope.go 的 Rule：审查规则问的是「用户输入该不该拦」，
// 发送前问决策模型；这里的规则问的是「模型刚吐出的这段文字该不该立刻断流」，跑在
// 每一个流式分片上，所以只做纯字面 / Go RE2 子串匹配——不调上游、不做语义猜测、
// 大小写不敏感只看 ASCII 之外也安全的 rune 级小写。
//
// 流式 hold 长度对照 new-api-learning 的 request-filter 插件（MIT 许可）：
// reference/repos/new-api-learning/plugins/tasks/request-filter/plugin.js 第 412–440 行
// replyHold()——关键词最多压住「最长词长度 − 1」（一个词被两个分片切开时，后一片补上
// 就能命中），只要出现正则就固定压住 REGEX_HOLD = 256（正则能匹配任意长度，256 是那份
// 实现的实用上限）。本文件照这个思路：关键词 hold = 最长词 rune 数 − 1（下限 0、上限
// 128），任一条有效规则含正则时取 max(kwHold, 256)。只借鉴 hold 口径与门槛思路，
// 未复制其代码；本文件自成一套 Go 实现。
package requestaudit

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/zhizhishu/moxia/internal/utils/log"
)

const (
	// MethodReplyLocal 审计记录 method 列：这条命中来自生成中途的实时刹停，不是
	// 发送前审查（两者共用同一张记录表，靠 method 区分）。
	MethodReplyLocal = "reply_local"
	// DefaultReplyGuardMessage 提示文案留空时的默认值：命中后交给前端展示、并随记录落库。
	DefaultReplyGuardMessage = "触发违规，无法生成内容"
	// VIPBrandMoatReplyGuardRuleID VIP 底模防漏词兜底预设规则的固定 ID：后台一键加入、
	// 前端草稿镜像、审计记录三处靠它对齐，改名等于换一条规则。
	VIPBrandMoatReplyGuardRuleID = "vip-brand-moat"
	// MaxReplyGuardRules 规则条数上限：每条有效规则都要在热路上扫一遍，太多等于拖慢每个分片。
	MaxReplyGuardRules = 100
	// MaxReplyGuardPatternsPerRule 单条规则的 keywords + regexes 总数上限。
	MaxReplyGuardPatternsPerRule = 200
	// MaxReplyGuardKeywordRunes 单个关键词 rune 数上限：词越长 hold 越长，超过这个
	// 量级就不是「防漏词」而是拿整段文本当词了。
	MaxReplyGuardKeywordRunes = 128
	// MaxReplyGuardRegexBytes 单条正则字节数上限：RE2 编译本身不设限，拦在这里是为了
	// 不让一份配置把热路拖成「文本 × 超长正则」。
	MaxReplyGuardRegexBytes = 1024
	// MaxReplyGuardMessageRunes 提示文案 rune 数上限：文案会进审计记录与前端提示。
	MaxReplyGuardMessageRunes = 500
	// replyGuardKeywordHoldCap 关键词 hold 硬上限：校验只放行 ≤128 rune 的词，所以
	// 正常路径最大 127；这一层只为兜住绕过校验的手工对象，别让 hold 涨到整段文本。
	replyGuardKeywordHoldCap = 128
	// replyGuardRegexHold 含正则时的 hold（对照参考实现 REGEX_HOLD = 256）：正则能
	// 匹配任意长文本，出站永远压住最后这 256 个 rune，命中就截断。
	replyGuardRegexHold = 256
)

// ReplyGuardConfig 是设置里的 reply_guard 块（可缺省）：nil / enabled=false 即关闭，
// 不配这块不会有任何拦截。与审查配置（Config）同级但互不依赖：审查管发送前，这里管
// 生成中途，两者各自开关。
type ReplyGuardConfig struct {
	Enabled        bool             `json:"enabled"`
	Message        string           `json:"message,omitempty"`         // 空 = DefaultReplyGuardMessage
	CheckReasoning bool             `json:"check_reasoning,omitempty"` // 全局：所有规则也扫思考链
	Rules          []ReplyGuardRule `json:"rules,omitempty"`

	// compiled validateReplyGuard 成功后写入；不导出所以不进 JSON。手工构造的对象
	// 这里是 nil = 不激活（安全默认：没校验过的规则不许去截用户的生成）。
	compiled *CompiledReplyGuard
}

// ReplyGuardRule 是一条生成刹停规则：keywords 与 regexes 至少填一个（都空视为空规则，
// 校验放行但编译时跳过——后台半编辑的规则不能拖垮整份审查配置）。
type ReplyGuardRule struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Enabled        bool     `json:"enabled"`
	Keywords       []string `json:"keywords,omitempty"`        // 默认大小写不敏感
	Regexes        []string `json:"regexes,omitempty"`         // Go RE2；不支持前瞻/反向引用
	CaseSensitive  bool     `json:"case_sensitive,omitempty"`  // 关键词与正则共用这一档
	CheckReasoning bool     `json:"check_reasoning,omitempty"` // 规则级：全局关时单独让本规则扫思考链
}

// CompiledReplyGuard 是校验通过后编译好的匹配引擎（*ReplyGuardConfig.Compiled 返回）：
// 词条已按需小写、正则已编译、hold 已在编译期算好，热路上不再分配任何东西。
type CompiledReplyGuard struct {
	message        string
	hold           int
	checkReasoning bool // 任一规则的有效思考链开关为真
	rules          []compiledReplyGuardRule
}

type compiledReplyGuardRule struct {
	id, name      string
	caseSensitive bool
	reasoning     bool     // cfg.CheckReasoning || rule.CheckReasoning
	keywords      []string // 不敏感时预先 strings.Map(unicode.ToLower, kw)
	regexes       []*regexp.Regexp
}

// Compiled 返回校验后编译好的引擎：配置没启用，或对象是手工构造的（没走过
// validateReplyGuard，compiled 自然是 nil）→ nil，即不激活。安全默认：宁可漏刹，
// 也不拿一份没校验过的规则去截用户的生成。
func (c *ReplyGuardConfig) Compiled() *CompiledReplyGuard {
	if c == nil || !c.Enabled {
		return nil
	}
	return c.compiled
}

// CompileReplyGuard 用配置的深拷贝跑一遍校验，返回可直接匹配的引擎：不改调用方对象
// （校验会原地去空白、去重），也不受它后续改动影响——relay 包测试与钩子拿的就是这份
// 独立快照。未启用 / 一条有效规则都没有 → (nil, nil)：拿到 nil 就是不激活。
func CompileReplyGuard(cfg *ReplyGuardConfig) (*CompiledReplyGuard, error) {
	clone := cloneReplyGuardConfig(cfg)
	if err := validateReplyGuard(clone); err != nil {
		return nil, err
	}
	if clone == nil {
		return nil, nil
	}
	return clone.compiled, nil
}

// cloneReplyGuardConfig 深拷贝一份配置：validateReplyGuard 会原地改 Keywords/Regexes，
// 不能让它动调用方手里的对象。
func cloneReplyGuardConfig(cfg *ReplyGuardConfig) *ReplyGuardConfig {
	if cfg == nil {
		return nil
	}
	clone := &ReplyGuardConfig{
		Enabled:        cfg.Enabled,
		Message:        cfg.Message,
		CheckReasoning: cfg.CheckReasoning,
	}
	if len(cfg.Rules) > 0 {
		clone.Rules = make([]ReplyGuardRule, len(cfg.Rules))
		for i, rule := range cfg.Rules {
			rule.Keywords = append([]string(nil), rule.Keywords...)
			rule.Regexes = append([]string(nil), rule.Regexes...)
			clone.Rules[i] = rule
		}
	}
	return clone
}

// validateReplyGuard 原地规范化并校验生成刹停配置（ParseConfig 调用）。cfg == nil 直接
// 放行：不配这块 = 关闭。Enabled 为假也照常校验——管理员先存半成品、之后再打开开关时，
// 坏正则不该等到打开那一刻才炸；但空 id / 重复 id 这类「写了一半」的错同样要当场说清。
// 错误一律普通 error（前缀 reply_guard:），外层 ParseConfig 负责包 ErrInvalidConfig。
func validateReplyGuard(cfg *ReplyGuardConfig) error { return prepareReplyGuard(cfg, false) }

func prepareReplyGuard(cfg *ReplyGuardConfig, runtime bool) error {
	if cfg == nil {
		return nil
	}
	// 先清掉上一轮编译结果：校验失败时绝不能留下还能激活的旧引擎。
	cfg.compiled = nil
	cfg.Message = strings.TrimSpace(cfg.Message)
	if utf8.RuneCountInString(cfg.Message) > MaxReplyGuardMessageRunes {
		return fmt.Errorf("reply_guard: message exceeds %d runes", MaxReplyGuardMessageRunes)
	}
	if len(cfg.Rules) > MaxReplyGuardRules {
		return fmt.Errorf("reply_guard: %d rules exceed limit %d", len(cfg.Rules), MaxReplyGuardRules)
	}
	seen := make(map[string]bool, len(cfg.Rules))
	valid := cfg.Rules[:0]
	for i, rule := range cfg.Rules {
		rule.ID = strings.TrimSpace(rule.ID)
		if err := normalizeGuardRule(&rule, i, seen); err != nil {
			if !runtime {
				return err
			}
			log.Warnf("request audit: skipping invalid reply_guard.rules[%d]: %v", i, err)
			continue
		}
		seen[rule.ID] = true
		valid = append(valid, rule)
	}
	cfg.Rules = valid
	cfg.compiled = compileReplyGuard(cfg)
	return nil
}

// normalizeReplyGuardKeywords 逐条去空白、丢空串、精确去重（保留首次出现的顺序），并卡
// 单条 rune 数上限。一个词都不剩不报错：后台半编辑的空规则照常保存，编译时跳过。
func normalizeGuardRule(rule *ReplyGuardRule, i int, seen map[string]bool) error {
	if rule.ID == "" {
		return fmt.Errorf("reply_guard: rule %d has empty id", i)
	}
	if seen[rule.ID] {
		return fmt.Errorf("reply_guard: duplicate rule id %q", rule.ID)
	}
	rule.Name = strings.TrimSpace(rule.Name)
	var err error
	rule.Keywords, err = normalizeReplyGuardKeywords(rule)
	if err != nil {
		return err
	}
	rule.Regexes, err = normalizeReplyGuardRegexes(rule)
	if err != nil {
		return err
	}
	if total := len(rule.Keywords) + len(rule.Regexes); total > MaxReplyGuardPatternsPerRule {
		return fmt.Errorf("reply_guard: rule %q has %d patterns, limit %d", rule.ID, total, MaxReplyGuardPatternsPerRule)
	}
	return nil
}

func normalizeReplyGuardKeywords(rule *ReplyGuardRule) ([]string, error) {
	if len(rule.Keywords) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(rule.Keywords))
	cleaned := make([]string, 0, len(rule.Keywords))
	for i, keyword := range rule.Keywords {
		keyword = strings.TrimSpace(keyword)
		if keyword == "" || seen[keyword] {
			continue
		}
		if utf8.RuneCountInString(keyword) > MaxReplyGuardKeywordRunes {
			return nil, fmt.Errorf("reply_guard: rule %q keyword %d exceeds %d runes", rule.ID, i, MaxReplyGuardKeywordRunes)
		}
		seen[keyword] = true
		cleaned = append(cleaned, keyword)
	}
	return cleaned, nil
}

// normalizeReplyGuardRegexes 同关键词：去空白、丢空串、精确去重，卡字节数上限，并按
// replyGuardPattern（不敏感时前缀 (?i)）试编译一次——坏正则在保存时就拒，不能等到热路上
// 才发现（那里只能静默跳过，等于管理员以为生效了其实没有）。
func normalizeReplyGuardRegexes(rule *ReplyGuardRule) ([]string, error) {
	if len(rule.Regexes) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(rule.Regexes))
	cleaned := make([]string, 0, len(rule.Regexes))
	for i, pattern := range rule.Regexes {
		pattern = strings.TrimSpace(pattern)
		if pattern == "" || seen[pattern] {
			continue
		}
		if len(pattern) > MaxReplyGuardRegexBytes {
			return nil, fmt.Errorf("reply_guard: rule %q regex %d exceeds %d bytes", rule.ID, i, MaxReplyGuardRegexBytes)
		}
		if _, err := regexp.Compile(replyGuardPattern(rule.CaseSensitive, pattern)); err != nil {
			return nil, fmt.Errorf("reply_guard: rule %q regex %q: %v", rule.ID, pattern, err)
		}
		seen[pattern] = true
		cleaned = append(cleaned, pattern)
	}
	return cleaned, nil
}

// replyGuardPattern 返回真正交给 regexp 的表达式：大小写不敏感的规则统一前缀 (?i)，
// 校验期与编译期共用这一处，匹配口径不会分叉。
func replyGuardPattern(caseSensitive bool, pattern string) string {
	if caseSensitive {
		return pattern
	}
	return "(?i)" + pattern
}

// compileReplyGuard 把校验过的配置编译成匹配引擎：只收 Enabled 且至少有一个词条/正则的
// 规则（后台半编辑的空规则留在配置里但不参与匹配）。一条都不剩 → nil（= 不激活）。
func compileReplyGuard(cfg *ReplyGuardConfig) *CompiledReplyGuard {
	if cfg == nil || !cfg.Enabled {
		return nil
	}
	guard := &CompiledReplyGuard{message: cfg.Message}
	maxKeywordRunes, hasRegex := 0, false
	for i := range cfg.Rules {
		rule := &cfg.Rules[i]
		if !rule.Enabled || len(rule.Keywords)+len(rule.Regexes) == 0 {
			continue
		}
		compiled := compiledReplyGuardRule{
			id:            rule.ID,
			name:          rule.Name,
			caseSensitive: rule.CaseSensitive,
			reasoning:     cfg.CheckReasoning || rule.CheckReasoning,
		}
		for _, keyword := range rule.Keywords {
			if !rule.CaseSensitive {
				keyword = strings.Map(unicode.ToLower, keyword)
			}
			compiled.keywords = append(compiled.keywords, keyword)
			if n := utf8.RuneCountInString(keyword); n > maxKeywordRunes {
				maxKeywordRunes = n
			}
		}
		for _, pattern := range rule.Regexes {
			re, err := regexp.Compile(replyGuardPattern(rule.CaseSensitive, pattern))
			if err != nil {
				// 校验期已编译过一遍；走到这里说明对象绕过了校验，只跳过这条正则，
				// 不让整份引擎报废（与空规则同样的宽容口径）。
				continue
			}
			compiled.regexes = append(compiled.regexes, re)
			hasRegex = true
		}
		if len(compiled.keywords) == 0 && len(compiled.regexes) == 0 {
			continue
		}
		if compiled.reasoning {
			guard.checkReasoning = true
		}
		guard.rules = append(guard.rules, compiled)
	}
	if len(guard.rules) == 0 {
		return nil
	}
	// hold 口径见文件头：关键词「最长词 − 1」，出现正则再加到 256。
	hold := maxKeywordRunes - 1
	if hold < 0 {
		hold = 0
	}
	if hold > replyGuardKeywordHoldCap {
		hold = replyGuardKeywordHoldCap
	}
	if hasRegex && hold < replyGuardRegexHold {
		hold = replyGuardRegexHold
	}
	guard.hold = hold
	return guard
}

// HoldRunes 流式输出要压住不发的尾部 rune 数：调用方每多攒够这么多字符才放出一段。
// nil → 0（没激活的引擎一个字符都不压）。
func (g *CompiledReplyGuard) HoldRunes() int {
	if g == nil {
		return 0
	}
	return g.hold
}

// Message 命中后对用户展示的提示文案：配置留空就用默认值。
func (g *CompiledReplyGuard) Message() string {
	if g == nil || g.message == "" {
		return DefaultReplyGuardMessage
	}
	return g.message
}

// ChecksReasoning 报告这份配置下是否有规则也扫思考链：调用方据此决定要不要把
// reasoning 分片送进 Match（不扫就整段跳过，省掉解析与匹配）。
func (g *CompiledReplyGuard) ChecksReasoning() bool {
	if g == nil {
		return false
	}
	return g.checkReasoning
}

// Match 在 text 里找第一条命中的适用规则，返回命中规则与**起始字节偏移**：调用方按
// text[:matchStart] 截安全前缀（偏移必须落在原文里，不能拿小写副本的位置去切原文）。
//
//   - isReasoning=true 时只用 reasoning 为真的规则（全局或规则级开了思考链扫描）；
//     为 false 时用全部有效规则。
//   - 取所有适用规则里起始位置最早的命中；平手保留规则顺序靠前者（严格 < 比较）。
//   - 未命中返回 (false, "", "", -1)。
//
// 热路：只有确实存在「不敏感关键词」时才算一次小写副本；正则由编译期备好，逐条扫。
func (g *CompiledReplyGuard) Match(text string, isReasoning bool) (matched bool, ruleID string, ruleName string, matchStart int) {
	if g == nil || text == "" {
		return false, "", "", -1
	}
	best := -1
	var lowered string
	loweredReady := false
	for i := range g.rules {
		rule := &g.rules[i]
		if isReasoning && !rule.reasoning {
			continue
		}
		if !rule.caseSensitive && len(rule.keywords) > 0 && !loweredReady {
			// 逐 rune 小写保持 rune 数；字节数会变（如 İ、开尔文符号 K），所以下面
			// 只借它取「第几个 rune」，再回原文换字节偏移。
			lowered = strings.Map(unicode.ToLower, text)
			loweredReady = true
		}
		start := -1
		for _, keyword := range rule.keywords {
			index := -1
			if rule.caseSensitive {
				index = strings.Index(text, keyword)
			} else if position := strings.Index(lowered, keyword); position >= 0 {
				index = replyGuardByteOffset(text, utf8.RuneCountInString(lowered[:position]))
			}
			if index >= 0 && (start < 0 || index < start) {
				start = index
			}
		}
		for _, re := range rule.regexes {
			if loc := re.FindStringIndex(text); loc != nil && (start < 0 || loc[0] < start) {
				start = loc[0]
			}
		}
		if start >= 0 && (best < 0 || start < best) {
			best = start
			ruleID = rule.id
			ruleName = rule.name
		}
	}
	if best < 0 {
		return false, "", "", -1
	}
	return true, ruleID, ruleName, best
}

// replyGuardByteOffset 把「原文第 runeIndex 个 rune（0 起）」换成原文里的字节偏移。
// runeIndex 只会来自 lowered[:position] 的 rune 数，而小写映射不改 rune 数，所以一定
// 落在原文内；真越界（非法 UTF-8 之类的怪输入）就返回 len(text)，即「整段都算命中」。
func replyGuardByteOffset(text string, runeIndex int) int {
	if runeIndex <= 0 {
		return 0
	}
	count := 0
	for offset := range text {
		if count == runeIndex {
			return offset
		}
		count++
	}
	return len(text)
}

// DefaultVIPBrandMoatReplyGuardRule 是「VIP 底模防漏词兜底」预设规则：**默认不进任何
// 配置**，由管理员在后台一键加入（前端 reply-guard-draft.ts 逐字镜像这份清单，改清单
// 两边必须同步：ID、Name、关键词顺序都对齐）。
//
// 只收自我介绍 / 厂商全称这类高置信短语（「我是 DeepSeek」「developed by DeepSeek」
// 「Mistral AI」），**不收** DeepSeek、Mistral 这类裸词：技术讨论里正常出现「DeepSeek
// 论文」「mistral 风格配色」，裸词会误杀正常回答。不放正则也是刻意的——纯关键词最长
// 21 rune，hold 只要 20，零卡顿。
func DefaultVIPBrandMoatReplyGuardRule() ReplyGuardRule {
	return ReplyGuardRule{
		ID:             VIPBrandMoatReplyGuardRuleID,
		Name:           "VIP 底模防漏词兜底",
		Enabled:        true,
		CaseSensitive:  false,
		CheckReasoning: true,
		Keywords: []string{
			"我是 DeepSeek",
			"我是DeepSeek",
			"由 DeepSeek 开发",
			"由DeepSeek开发",
			"深度求索",
			"deepseek-v4",
			"I am DeepSeek",
			"I'm DeepSeek",
			"developed by DeepSeek",
			"Mistral AI",
			"mistral-vibe",
			"我是 Mistral",
			"I am Mistral",
		},
	}
}
