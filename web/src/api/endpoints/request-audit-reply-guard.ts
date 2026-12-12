// 生成中途实时刹停（reply_guard）的前端形状 + 解析/序列化纯函数。
// 后端契约：internal/relay/requestaudit/reply_guard.go（ReplyGuardConfig / ReplyGuardRule 的 JSON tag、
// 上限常量与 VIP 预设清单）；这里只做「设置里的 JSON 值 ⇄ 前端形状」，校验口径在 reply-guard-draft.ts。
//
// 挂接（主线程在 request-audit.ts 里改三处，本工单不动那份文件——那份的 parse/serialize 目前会把
// 未知键 reply_guard 丢掉，挂接前卡片读不到、也存不回）：
//   1) RequestAuditConfig 类型里加：reply_guard?: ReplyGuardConfig;
//   2) parseRequestAuditConfig 返回的 config 里加：reply_guard: parseReplyGuardConfig(record.reply_guard),
//   3) serializeRequestAuditConfig 的 JSON.stringify 里加：
//      ...(config.reply_guard ? { reply_guard: serializeReplyGuardConfig(config.reply_guard) } : {}),
// 挂接前卡片用下面的 WithReplyGuard<T> 交叉类型读写同一个对象。

/** 一条生成刹停规则：字段与 internal/relay/requestaudit.ReplyGuardRule 的 JSON tag 逐字对齐。 */
export type ReplyGuardRule = {
    id: string;
    name: string;
    enabled: boolean;
    /** 本地字面词条（默认大小写不敏感）；与 regexes 至少填一个才算有效规则。 */
    keywords: string[];
    /** Go RE2 子串匹配（不支持前瞻/反向引用/原子组/条件组）。 */
    regexes: string[];
    /** 关键词与正则共用这一档。 */
    case_sensitive: boolean;
    /** 规则级：全局关思考链时单独让本规则也扫思考链。 */
    check_reasoning: boolean;
};

/** 设置里的 reply_guard 块（可缺省）：enabled=false 即关闭，不配这块不会有任何拦截。 */
export type ReplyGuardConfig = {
    enabled: boolean;
    /** 命中后的提示文案；空 = 后端 DefaultReplyGuardMessage。 */
    message: string;
    /** 全局：所有规则也扫思考链（thinking / reasoning）。 */
    check_reasoning: boolean;
    rules: ReplyGuardRule[];
};

/** 过渡交叉类型：主线程把 reply_guard 并进 RequestAuditConfig 之前，卡片用它读写。 */
export type WithReplyGuard<T> = T & { reply_guard?: ReplyGuardConfig };

function recordOf(value: unknown): Record<string, unknown> | null {
    return value !== null && typeof value === 'object' && !Array.isArray(value) ? (value as Record<string, unknown>) : null;
}

/** 只留字符串项：数字/对象/空值一律丢掉，不让脏 JSON 把规则画成 [object Object]。 */
function stringsOf(value: unknown): string[] {
    return Array.isArray(value) ? value.filter((item): item is string => typeof item === 'string') : [];
}

/**
 * 读设置里的 reply_guard：非对象（含数组/字符串/null）→ undefined（= 没配这块）。
 * 布尔只认 === true：Go 端这几个字段没有默认值，缺省就是 false，宽容解析不能把它读成 true。
 * 规则里的非对象项直接跳过（Go 的 Unmarshal 遇到会整份报错，前端没必要为画界面替它保留垃圾）。
 */
export function parseReplyGuardConfig(value: unknown): ReplyGuardConfig | undefined {
    const record = recordOf(value);
    if (!record) return undefined;
    const rawRules = Array.isArray(record.rules) ? record.rules : [];
    const rules: ReplyGuardRule[] = [];
    for (const item of rawRules) {
        const rule = recordOf(item);
        if (!rule) continue;
        rules.push({
            id: typeof rule.id === 'string' ? rule.id : '',
            name: typeof rule.name === 'string' ? rule.name : '',
            enabled: rule.enabled === true,
            keywords: stringsOf(rule.keywords),
            regexes: stringsOf(rule.regexes),
            case_sensitive: rule.case_sensitive === true,
            check_reasoning: rule.check_reasoning === true,
        });
    }
    return {
        enabled: record.enabled === true,
        message: typeof record.message === 'string' ? record.message : '',
        check_reasoning: record.check_reasoning === true,
        rules,
    };
}

/** 词条规范化：trim、丢空、精确去重保序（与后端 normalizeReplyGuardKeywords/Regexes 同口径）。 */
function normalizedPatterns(items: string[]): string[] {
    const seen = new Set<string>();
    const kept: string[] = [];
    for (const item of items) {
        const value = item.trim();
        if (value === '' || seen.has(value)) continue;
        seen.add(value);
        kept.push(value);
    }
    return kept;
}

/**
 * 存回设置里：形状对齐 Go 的 omitempty，空值一个都不写。
 * enabled 一定写（Go 的 tag 没有 omitempty）；message trim 后非空才写、check_reasoning 为 true 才写、
 * rules 非空才写；规则内 keywords/regexes 同理（各自 trim、丢空、去重后非空才写），
 * case_sensitive/check_reasoning 为 true 才写。undefined → undefined（整块不写）。
 */
export function serializeReplyGuardConfig(config: ReplyGuardConfig | undefined): Record<string, unknown> | undefined {
    if (!config) return undefined;
    const message = config.message.trim();
    const rules = config.rules.map((rule) => {
        const keywords = normalizedPatterns(rule.keywords);
        const regexes = normalizedPatterns(rule.regexes);
        return {
            id: rule.id.trim(),
            name: rule.name.trim(),
            enabled: rule.enabled,
            ...(keywords.length > 0 ? { keywords } : {}),
            ...(regexes.length > 0 ? { regexes } : {}),
            ...(rule.case_sensitive ? { case_sensitive: true } : {}),
            ...(rule.check_reasoning ? { check_reasoning: true } : {}),
        };
    });
    return {
        enabled: config.enabled,
        ...(message !== '' ? { message } : {}),
        ...(config.check_reasoning ? { check_reasoning: true } : {}),
        ...(rules.length > 0 ? { rules } : {}),
    };
}
