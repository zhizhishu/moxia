// 生成中途实时刹停（reply guard）卡片的纯逻辑：默认值、VIP 预设、草稿增删改、校验口径。
// 只允许 import type：本文件被 node --test 直接加载，Node 只剥类型、不解析 `@/` 别名与无扩展名路径。
// 校验口径逐条对齐 Go 的 internal/relay/requestaudit/reply_guard.go validateReplyGuard：
// 最终判官仍是后端 ParseConfig，这里只做保存前的早失败提示（文案给人看，不是第二套规则）。

import type { RequestAuditConfig } from '@/api/endpoints/request-audit';
import type { ReplyGuardConfig, ReplyGuardRule, WithReplyGuard } from '@/api/endpoints/request-audit-reply-guard';

/** 提示文案留空时的默认值：与后端 requestaudit.DefaultReplyGuardMessage 逐字一致。 */
export const DEFAULT_REPLY_GUARD_MESSAGE = '触发违规，无法生成内容';

/** VIP 底模防漏词兜底预设的固定 ID：与后端 VIPBrandMoatReplyGuardRuleID 一致。 */
export const VIP_BRAND_MOAT_RULE_ID = 'vip-brand-moat';

/** 上限：与后端 MaxReplyGuard* 常量一一对应（改这里必须同步改 Go）。 */
export const REPLY_GUARD_LIMITS = {
    rules: 100,
    patternsPerRule: 200,
    keywordRunes: 128,
    skipModels: 100,
    modelRunes: 128,
    regexBytes: 1024,
    messageRunes: 500,
} as const;

/** 对照 Go 内嵌的 reply_guard_preset_vip.json；只在管理员点击同步时写回。 */
export function vipBrandMoatRules(): ReplyGuardRule[] {
    const intro = String.raw`(?:我是|我叫|我(?:是(?:一款|一个|一個)?)?由|我[来來]自|我的(?:名字|名称)是|\b(?:I am|I['’]m|I was|my name is)(?: (?:an? )?(?:AI assistant|AI|large language model|model))?(?: (?:developed|trained|built|powered) by)?|^(?:powered|built|trained|developed) by)\s{0,3}`;
    const families: [string, string, string, string[]][] = [
        ['meta', 'Meta / Llama', String.raw`Meta(?: AI)?\b|Llama(?:\b|[0-9])`, ['meta/*', 'meta-llama/*', 'llama*']],
        ['mistral', 'Mistral', String.raw`Mistral(?: AI)?\b|Mixtral\b`, ['mistral*', 'mixtral*', 'codestral*']],
        ['deepseek', 'DeepSeek', String.raw`DeepSeek\b|深度求索`, ['deepseek*']],
        ['openrouter', 'OpenRouter', String.raw`OpenRouter\b`, ['openrouter/*', 'openrouter']],
        ['gemini', 'Vertex / Gemini', String.raw`Vertex(?: AI)?\b|Google(?: DeepMind)?\b|Gemini(?:\b|[0-9])|谷歌`, ['gemini*', 'google/*', 'vertex/*', 'vertex-ai/*']],
        ['claude', 'Anthropic / Claude', String.raw`Anthropic\b|Claude(?:\b|[0-9])`, ['claude-*', 'anthropic/*']],
        ['openai', 'OpenAI / GPT', String.raw`OpenAI\b|ChatGPT(?:\b|[0-9])|GPT(?:\b|[0-9])|Codex\b|o[134]\b`, ['gpt-*', 'o1*', 'o3*', 'o4*', 'chatgpt-*', 'codex-*', 'openai/*']],
        ['qwen', 'Qwen', String.raw`Qwen(?:\b|[0-9])|通义千问|通義千問|阿里云|阿里雲`, ['qwen*', 'alibaba/*', 'dashscope/*']],
        ['kimi', 'Kimi / Moonshot', String.raw`Kimi\b|Moonshot(?: AI)?\b|月之暗面`, ['kimi*', 'moonshot*']],
        ['glm', 'Zhipu / GLM', String.raw`Zhipu(?: AI)?\b|GLM\b|智谱(?:清言)?|智譜(?:清言)?`, ['glm*', 'zhipu*', 'z-ai/*']],
        ['grok', 'xAI / Grok', String.raw`xAI\b|Grok\b`, ['grok*', 'xai/*', 'x-ai/*']],
        ['baidu', 'Baidu', String.raw`Baidu\b|ERNIE\b|百度|文心一言`, ['baidu/*', 'ernie*']],
    ];
    const makeRule = (key: string, name: string, regexes: string[], skip_models: string[]): ReplyGuardRule => ({
        id: `${VIP_BRAND_MOAT_RULE_ID}-${key}`, name, enabled: true,
        keywords: [], regexes, skip_models, case_sensitive: false, check_reasoning: true,
    });
    const rules = families.map(([key, name, brand, models]) => makeRule(key, name, [
        `${intro}(?:${brand})`,
        String.raw`^由\s{0,3}(?:${brand})\s{0,3}(?:开发|開發|训练|訓練|打造)`,
    ], models));
    rules.push(makeRule('system', '系统提示词回显', [String.raw`(?:我的系[统統]提示[词詞]|我的初始指令|\bmy system prompt|\bmy initial instructions)\s{0,3}(?:是|[为為]|如下|[:：]|is\b|are\b)`], []));
    return rules;
}

/** 空白配置：开关关、文案空（= 用默认提示）、一条规则都没有。 */
export function blankReplyGuard(): ReplyGuardConfig {
    return { enabled: false, standalone: false, message: '', check_reasoning: false, rules: [] };
}

/**
 * 从页面草稿里读 reply_guard：主线程把 reply_guard 并进 RequestAuditConfig 之前，
 * 草稿对象上只有运行时键（parseRequestAuditConfig 目前还没把它带上），这里按交叉类型读。
 * 不是「带 rules 数组的对象」就当没配（旧设置 / 手改 JSON 的脏值都按空白处理，不猜）。
 */
export function replyGuardOf(config: RequestAuditConfig): ReplyGuardConfig {
    const raw = (config as WithReplyGuard<RequestAuditConfig>).reply_guard as unknown;
    if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return blankReplyGuard();
    if (!Array.isArray((raw as Record<string, unknown>).rules)) return blankReplyGuard();
    return raw as ReplyGuardConfig;
}

/** 写回草稿：其他键原样保留（漏掉任何一个键，一次保存就会把管理员的其他配置抹掉）。 */
export function withReplyGuard(config: RequestAuditConfig, next: ReplyGuardConfig): WithReplyGuard<RequestAuditConfig> {
    return { ...config, reply_guard: next };
}

/** 仅按固定 ID 更新，保留原有开关与用户规则顺序。旧单条的开关供首次拆分继承。 */
export function syncVipBrandMoatRules(guard: ReplyGuardConfig): ReplyGuardConfig {
    const pending = new Map(vipBrandMoatRules().map((rule) => [rule.id, rule]));
    const rules: ReplyGuardRule[] = [];
    let legacyEnabled = true;
    for (const rule of guard.rules) {
        const id = rule.id.trim();
        if (id === VIP_BRAND_MOAT_RULE_ID) {
            legacyEnabled = rule.enabled;
            continue;
        }
        const preset = pending.get(id);
        rules.push(preset ? { ...preset, enabled: rule.enabled } : rule);
        pending.delete(id);
    }
    for (const preset of pending.values()) rules.push({ ...preset, enabled: legacyEnabled });
    return { ...guard, rules };
}

/** 下一个可用规则 ID：rg1、rg2…（第一个没被占用的；被占用的按 trim 后的 ID 算）。 */
export function nextReplyGuardRuleId(rules: ReplyGuardRule[]): string {
    const taken = new Set(rules.map((rule) => rule.id.trim()));
    let index = 1;
    while (taken.has(`rg${index}`)) index += 1;
    return `rg${index}`;
}

/** 新建规则的初值：默认启用（管理员点「新建」就是要加一条能用的规则），词条留空待填。 */
export function blankReplyGuardRule(rules: ReplyGuardRule[]): ReplyGuardRule {
    return {
        id: nextReplyGuardRuleId(rules),
        name: '',
        enabled: true,
        keywords: [],
        regexes: [],
        skip_models: [],
        case_sensitive: false,
        check_reasoning: false,
    };
}

/**
 * 插入或更新一条规则：`previousId` 是「打开编辑时那条的原 ID」（换 ID 也算改同一条），
 * 缺省按规则的现 ID 定位。找不到就追加。
 */
export function upsertReplyGuardRule(guard: ReplyGuardConfig, rule: ReplyGuardRule, previousId?: string): ReplyGuardConfig {
    const key = (previousId ?? rule.id).trim();
    const exists = guard.rules.some((item) => item.id.trim() === key);
    const rules = exists
        ? guard.rules.map((item) => (item.id.trim() === key ? rule : item))
        : [...guard.rules, rule];
    return { ...guard, rules };
}

/** 删除一条规则：按 trim 后的 ID 删（脏 ID 也能删掉，不让一条半编辑的规则卡住整份配置）。 */
export function removeReplyGuardRule(guard: ReplyGuardConfig, id: string): ReplyGuardConfig {
    const key = id.trim();
    return { ...guard, rules: guard.rules.filter((rule) => rule.id.trim() !== key) };
}

/**
 * 文本域 → 词条：只按换行切（关键词可以含空格，逗号也算词的一部分），逐行 trim、丢空、去重保序。
 * 与后端 normalizeReplyGuardKeywords 的 trim/丢空/精确去重同口径。
 */
export function parsePatternLines(text: string): string[] {
    const seen = new Set<string>();
    const items: string[] = [];
    for (const line of text.split(/\r?\n/)) {
        const value = line.trim();
        if (value === '' || seen.has(value)) continue;
        seen.add(value);
        items.push(value);
    }
    return items;
}

export function parseSkipModels(text: string): string[] {
    return parsePatternLines(text.replace(/[,，]/g, '\n'));
}

/** 词条 → 文本域（一行一个）。 */
export function formatPatternLines(items: string[]): string {
    return items.join('\n');
}

/** 单条正则的重复计数上限：RE2 编译期就是 1000，超过直接拒。 */
const REPEAT_BOUND_LIMIT = 1000;
const REPEAT_BOUND = /^\{(\d+)(?:,(\d*))?\}/;
/** RE2 的内联标志组：(?i) / (?is) / (?-s) / (?i-s:…)。 */
const INLINE_FLAG_GROUP = /^\(\?(-?[imsU]+(?:-[imsU]+)?)([:)])/;

/**
 * 字符类的结束方括号下标（类未闭合就返回 pattern.length）：类里的 (? / \1 / {m} 全是字面量，
 * 三个扫描函数共用这一处口径。类首的 ] 与 ^] 是字面量，照 RE2 的写法跳过。
 */
function regexClassEnd(pattern: string, openIndex: number): number {
    let index = openIndex + 1;
    if (pattern[index] === '^') index += 1;
    if (pattern[index] === ']') index += 1;
    while (index < pattern.length) {
        if (pattern[index] === '\\') {
            index += 2;
            continue;
        }
        if (pattern[index] === ']') return index;
        index += 1;
    }
    return pattern.length;
}

/**
 * RE2 不支持、但 JS 里另有含义的构造（后端真值在 RE2 编译期）：
 * 前瞻/后顾 (?= (?! (?<= (?<!、原子组 (?>、条件组 (?(、数字反向引用 \1…\9、命名反向引用 \k<。
 * 只认「未转义、且不在字符类内」的位置；转义过的 \(?= 与 [(?=] 里的都是字面量。
 */
function hasUnsupportedRegexSyntax(pattern: string): boolean {
    for (let index = 0; index < pattern.length; index += 1) {
        const char = pattern[index];
        if (char === '\\') {
            const next = pattern[index + 1] ?? '';
            if (next >= '1' && next <= '9') return true;
            if (next === 'k' && pattern[index + 2] === '<') return true;
            index += 1;
            continue;
        }
        if (char === '[') {
            index = regexClassEnd(pattern, index);
            continue;
        }
        if (char !== '(' || pattern[index + 1] !== '?') continue;
        const rest = pattern.slice(index + 2);
        if (rest.startsWith('=') || rest.startsWith('!')) return true;
        if (rest.startsWith('<=') || rest.startsWith('<!')) return true;
        if (rest.startsWith('>') || rest.startsWith('(')) return true;
    }
    return false;
}

/** {m} / {m,n} 的计数超过 1000 → true（同样跳过转义与字符类里的字面量花括号）。 */
function repeatBoundTooLarge(pattern: string): boolean {
    for (let index = 0; index < pattern.length; index += 1) {
        const char = pattern[index];
        if (char === '\\') {
            index += 1;
            continue;
        }
        if (char === '[') {
            index = regexClassEnd(pattern, index);
            continue;
        }
        if (char !== '{') continue;
        const bound = REPEAT_BOUND.exec(pattern.slice(index));
        if (!bound) continue;
        if (Number(bound[1]) > REPEAT_BOUND_LIMIT) return true;
        if (bound[2] !== undefined && bound[2] !== '' && Number(bound[2]) > REPEAT_BOUND_LIMIT) return true;
        index += bound[0].length - 1;
    }
    return false;
}

/**
 * 把 RE2 专有写法换成 JS 能吃的等价物，只为「拿 JS 试编译」这一步：
 * 去掉内联标志组 (?i) / (?-s)、(?i: → (?:、(?P< → (?<、\z → $、\A → ^。其余原样照抄
 * （包括字符类内部的一切——类里的 (? 与 \z 是字面量，改了就误报）。
 */
function regexForJs(pattern: string): string {
    let out = '';
    for (let index = 0; index < pattern.length; index += 1) {
        const char = pattern[index];
        if (char === '\\') {
            const next = pattern[index + 1] ?? '';
            if (next === 'z') out += '$';
            else if (next === 'A') out += '^';
            else out += char + next;
            index += 1;
            continue;
        }
        if (char === '[') {
            const end = regexClassEnd(pattern, index);
            out += pattern.slice(index, end + 1);
            index = end;
            continue;
        }
        if (char === '(' && pattern[index + 1] === '?') {
            const flags = INLINE_FLAG_GROUP.exec(pattern.slice(index));
            if (flags) {
                if (flags[2] === ':') out += '(?:';
                index += flags[0].length - 1;
                continue;
            }
            if (pattern.startsWith('(?P<', index)) {
                out += '(?<';
                index += 3;
                continue;
            }
        }
        out += char;
    }
    return out;
}

/**
 * 单条正则的前端体检（真值永远是后端 RE2 编译）：
 * - unsupportedRegex：RE2 根本没有的构造（前瞻/反向引用…），存进去只会让整份配置被拒；
 * - badRegex：JS 也当场抛错的写法（未闭合字符类、超 1000 的重复计数…）。
 * 刻意**不加 u 标志**：u 模式会把 RE2 合法的 \-、\# 这类转义判成非法，误报比漏报贵。
 */
export function regexProblem(pattern: string): 'badRegex' | 'unsupportedRegex' | null {
    const text = pattern.trim();
    if (hasUnsupportedRegexSyntax(text)) return 'unsupportedRegex';
    if (repeatBoundTooLarge(text)) return 'badRegex';
    try {
        // 空串试跑：只让 JS 当场编译一次，结果不看（真值仍是后端 RE2）。
        new RegExp(regexForJs(text)).test('');
    } catch {
        return 'badRegex';
    }
    return null;
}

/** 保存前拦截码：页面按 locale 翻成白话，最终判官仍是后端。 */
export type ReplyGuardProblem =
    | 'needId'
    | 'dupId'
    | 'tooManyRules'
    | 'tooManyPatterns'
    | 'keywordTooLong'
    | 'tooManyModels'
    | 'modelTooLong'
    | 'regexTooLong'
    | 'badRegex'
    | 'unsupportedRegex'
    | 'messageTooLong';

/** code point 计数（与 Go 的 utf8.RuneCountInString 同口径，不能用 length 数汉字/emoji）。 */
function runeLength(value: string): number {
    return Array.from(value).length;
}

/** UTF-8 字节数（与 Go 的 len(pattern) 同口径）。 */
function utf8Bytes(value: string): number {
    return new TextEncoder().encode(value).length;
}

/**
 * 一条规则的体检，顺序照 Go validateReplyGuard：ID 非空 → ID 不撞 → 关键词逐条长度 →
 * 正则逐条字节数与可编译 → 词条总数。`others` 是除这一条以外的规则（新建时就是全体）。
 * 空规则（一个词条/正则都没有）**不算错**：后端保存时放行、编译时跳过。
 */
export function replyGuardRuleProblem(rule: ReplyGuardRule, others: ReplyGuardRule[]): ReplyGuardProblem | null {
    const id = rule.id.trim();
    if (id === '') return 'needId';
    if (others.some((other) => other.id.trim() === id)) return 'dupId';
    if (rule.skip_models.length > REPLY_GUARD_LIMITS.skipModels) return 'tooManyModels';
    if (rule.skip_models.some((model) => runeLength(model.trim()) > REPLY_GUARD_LIMITS.modelRunes)) return 'modelTooLong';
    const keywords = parsePatternLines(rule.keywords.join('\n'));
    for (const keyword of keywords) {
        if (runeLength(keyword) > REPLY_GUARD_LIMITS.keywordRunes) return 'keywordTooLong';
    }
    const regexes = parsePatternLines(rule.regexes.join('\n'));
    for (const regex of regexes) {
        if (utf8Bytes(regex) > REPLY_GUARD_LIMITS.regexBytes) return 'regexTooLong';
        const problem = regexProblem(regex);
        if (problem) return problem;
    }
    if (keywords.length + regexes.length > REPLY_GUARD_LIMITS.patternsPerRule) return 'tooManyPatterns';
    return null;
}

/**
 * 整份配置的体检，顺序照 Go validateReplyGuard：文案长度 → 规则条数 → 逐条规则。
 * 命中的规则 ID 一并返回（全局问题 ruleId=null），页面可以指到具体哪一行。
 */
export function replyGuardProblem(guard: ReplyGuardConfig): { ruleId: string | null; problem: ReplyGuardProblem } | null {
    if (runeLength(guard.message.trim()) > REPLY_GUARD_LIMITS.messageRunes) {
        return { ruleId: null, problem: 'messageTooLong' };
    }
    if (guard.rules.length > REPLY_GUARD_LIMITS.rules) return { ruleId: null, problem: 'tooManyRules' };
    for (let index = 0; index < guard.rules.length; index += 1) {
        const rule = guard.rules[index];
        const others = guard.rules.filter((_, other) => other !== index);
        const problem = replyGuardRuleProblem(rule, others);
        if (problem) return { ruleId: rule.id.trim() || null, problem };
    }
    return null;
}
