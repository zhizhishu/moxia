/**
 * 「被动」结论：把 passive_summary / passive_source.hints / passive_probes 三处被动证据
 * 收敛成一句人话——没发现问题（clean）还是有可疑线索（suspicious）。
 *
 * 纯逻辑、零依赖（不引 React、不引 api 类型）：组件和 node 测试共用同一份判定，
 * 否则迟早出现「徽章说一套、弹层说一套」。入参只读结论用得到的那几个字段，
 * 所以 RelayLog 整条记录能直接传进来，测试也不用造完整日志。
 *
 * 🔴 只会发现问题，绝不认证：没有可疑线索 ≠ 已验真。
 */

/** 一条被动特征线索（后端 passive_source.hints[] 的元素）。 */
export type PassiveHint = {
    /** 线索指向哪家上游（后端自报，只用于展示/排查，不参与结论）。 */
    platform: string;
    /** strong/medium 才够格出结论；weak 只是线索，放在弹层里备查。 */
    strength: 'strong' | 'medium' | 'weak';
    /** 机器码，翻译映射见 PASSIVE_REASON_LABEL_KEY。 */
    code: string;
    /** 命中的原始证据（可读串），给人自己复算用。 */
    evidence?: string;
};

/**
 * 判定只读这几个字段。故意收窄（而不是直接引用 RelayLog）：
 * 这是纯逻辑，测试不该为了跑一次判定去满足整条日志的类型。
 */
export type PassiveVerdictInput = {
    error?: string | null;
    passive_summary?: { status?: string; reason?: string } | null;
    passive_source?: {
        hints?: PassiveHint[] | null;
        header_families?: string[] | null;
    } | null;
    passive_probes?: readonly unknown[] | null;
};

/**
 * null      = 不出徽章（失败请求 / 没开被动检测 / 压根判断不了）
 * clean     = 三处证据都看过了，没发现问题
 * suspicious= 有 strong/medium 线索或探针命中；reasons 按强度排好（strong 在前、去重），
 *             只有探针命中时 reasons 为空、由 probeCount 说话。
 */
export type PassiveVerdict =
    | null
    | { kind: 'clean' }
    | { kind: 'suspicious'; reasons: string[]; probeCount: number };

/** not_applicable 里这几个原因说明「这条请求压根没法判断」，一律不出结论。 */
const NO_VERDICT_REASONS = new Set(['error', 'canceled', 'out_of_range']);

/**
 * 被动线索码 → 翻译 key。未知码不丢，落到 passiveReasonUnknown——
 * 「有异常线索」比空字符串诚实。
 */
export const PASSIVE_REASON_LABEL_KEY: Record<string, string> = {
    model_prefix_kiro: 'passiveReasonKiro',
    model_prefix_bedrock: 'passiveReasonBedrock',
    tool_id_bedrock: 'passiveReasonAws',
    tool_id_bedrock_messages: 'passiveReasonBedrock',
    response_id_bedrock: 'passiveReasonBedrock',
    header_aws: 'passiveReasonAws',
    response_id_vertex: 'passiveReasonVertex',
    tool_id_vertex: 'passiveReasonVertex',
    signature_vertex: 'passiveReasonVertex',
    header_openai_cross_vendor: 'passiveReasonOpenAICross',
    header_anthropic_cross_vendor: 'passiveReasonAnthropicCross',
    model_switch_mid_stream: 'passiveReasonModelSwitch',
};

/** 只有探针命中（没有任何 hint 码）时，徽章上那句原因。 */
export const PASSIVE_REASON_PROBE_KEY = 'passiveReasonProbe';
/** 认不出的线索码 / 没有码时的兜底。 */
export const PASSIVE_REASON_UNKNOWN_KEY = 'passiveReasonUnknown';

/** 线索码 → 翻译 key，认不出就 passiveReasonUnknown（绝不返回空串）。 */
export function passiveReasonLabelKey(code: string | null | undefined): string {
    if (!code) return PASSIVE_REASON_UNKNOWN_KEY;
    const key = PASSIVE_REASON_LABEL_KEY[code];
    return typeof key === 'string' && key ? key : PASSIVE_REASON_UNKNOWN_KEY;
}

/** 强度 → 排序名次：strong 排前、medium 其后、weak 最后（徽章只显示第一条）。 */
function strengthRank(strength: string | null | undefined): number {
    if (strength === 'strong') return 0;
    if (strength === 'medium') return 1;
    return 2;
}

/** 按强度排序的副本（稳定：同强度保持后端给的顺序）。弹层按这个顺序列线索。 */
export function sortPassiveHints(hints: readonly PassiveHint[] | null | undefined): PassiveHint[] {
    if (!Array.isArray(hints)) return [];
    return hints
        .map((hint, index) => ({ hint, index }))
        .sort((left, right) => {
            const byStrength = strengthRank(left.hint && left.hint.strength)
                - strengthRank(right.hint && right.hint.strength);
            return byStrength === 0 ? left.index - right.index : byStrength;
        })
        .map((entry) => entry.hint);
}

/**
 * 判定顺序是硬约定（测试逐条盯）：
 *   1. error 非空      → null（失败请求判断不了）
 *   2. 三处证据都没有  → null（旧记录 / 没开被动检测）
 *   3. not_applicable 且原因属于「本来就不适用」→ null
 *   4. strong/medium 线索或探针命中 → suspicious
 *   5. 其余 → clean
 */
export function passiveVerdict(log: PassiveVerdictInput): PassiveVerdict {
    // 1. 失败的请求没有可判断的回复：不出任何结论（也不许出「正常」）。
    const errorText = typeof log.error === 'string' ? log.error.trim() : '';
    if (errorText) return null;

    const summary = log.passive_summary ?? null;
    const source = log.passive_source ?? null;
    const rawProbes = log.passive_probes;
    const probes: readonly unknown[] = Array.isArray(rawProbes) ? rawProbes : [];
    // 说明型 finding（severity info）不是证据：既不算命中，也不能因为它就说「看过了」。
    const countedProbes = probes.filter(
        (probe) => (probe as { severity?: unknown } | null)?.severity !== 'info',
    );

    // 2. 三处被动证据一个都没有：旧记录或没开被动检测，没东西可说。
    if (!summary && !source && countedProbes.length === 0) return null;

    // 3. 「不适用」行：原本不给结论的原因继续 null；其余给中性结论（没发现问题），
    //    且 **绝不** 因为线索或探针变成「可疑」——“未评估/范围外”与“可疑”互斥。
    if (summary && summary.status === 'not_applicable') {
        return NO_VERDICT_REASONS.has(summary.reason ?? '') ? null : { kind: 'clean' };
    }

    // 4. “要了思考、上游却没给明细”的日志在用量比值这一项上是未评估状态。
    //    Hark 的字面规则：未评估不得与可疑并存——即使它同时还有别的探针命中或强线索，
    //    这一行也只给中性结论（详情区仍能看到说明与全部证据）。
    const hasUnevaluatedRatio = probes.some((probe) => {
        const p = probe as {
            code?: unknown;
            severity?: unknown;
            evidence?: { skip_reason?: unknown } | null;
        } | null;
        return p?.severity === 'info' &&
            p?.code === 'char_token_ratio_unavailable' &&
            p?.evidence?.skip_reason === 'reasoning_detail_missing';
    });
    if (hasUnevaluatedRatio) return { kind: 'clean' };

    // 5. 够格出结论的线索（weak 不够格），或硬事实探针命中。
    const rawHints = source ? source.hints : null;
    const hints: PassiveHint[] = Array.isArray(rawHints) ? rawHints : [];
    const reasons: string[] = [];
    for (const hint of sortPassiveHints(hints)) {
        if (!hint) continue;
        const strength = hint.strength;
        if (strength !== 'strong' && strength !== 'medium') continue;
        if (typeof hint.code !== 'string' || !hint.code) continue;
        if (!reasons.includes(hint.code)) reasons.push(hint.code);
    }
    const countedProbeHits = countedProbes.length;
    if (reasons.length > 0 || countedProbeHits > 0) {
        return { kind: 'suspicious', reasons, probeCount: countedProbeHits };
    }

    // 6. 看过了，没发现问题。注意这只是「没发现」，不是「验真」。
    return { kind: 'clean' };
}
