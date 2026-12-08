import type { LogAnomalyFinding, LogAnomalyProbeBucket } from '@/api/endpoints/model-audit';

/**
 * 「日常监测」卡片里要跳去日志的那个模型，以及它的线索数。
 *
 * 计数和链接必须同一个范围：以前按钮数的是全部 finding，点进去却只按第一个
 * 带模型名的 finding 过滤，数字和结果对不上。现在先按模型归组，挑一个最值得
 * 看的（硬校验优先），展示它的条数，点击也只筛选它。
 */
export type AnomalyFocus = {
    /** 选中的模型；空串 = 所有线索都没带模型，只能按时间看。 */
    model: string;
    /** 这个模型对应的线索条数（probe_findings + findings 的条目数）。 */
    count: number;
    /** 其中硬校验（账目/口径）条数。 */
    hardCount: number;
    /** 其中真正属于用量/ token 账目的条数。 */
    usageCount: number;
};

/**
 * 硬校验里哪些是「用量对不上」。
 *
 * 后端探针码见 internal/model/relay_probe.go。未知码按硬校验但不按用量算，
 * 宁可少说一句，也不把延迟/输出形状的线索说成用量问题。
 */
const USAGE_CODES = new Set([
    'token_arithmetic',
    'cache_exceeds_prompt',
    'empty_output_with_tokens',
    'char_token_ratio',
    'tokenizer_residual',
]);

type Entry = {
    model: string;
    hard: boolean;
    usage: boolean;
};

/** 后端 logAnomalyModelName 在模型缺失时回落的哨兵值，不是真实模型名。 */
const UNKNOWN_MODEL = 'unknown';

function anomalyModel(value: string | undefined): string {
    const model = (value ?? '').trim();
    return model === UNKNOWN_MODEL ? '' : model;
}

export function anomalyFocus(
    probeFindings: LogAnomalyProbeBucket[] | undefined,
    findings: LogAnomalyFinding[] | undefined,
): AnomalyFocus | null {
    const entries: Entry[] = [
        ...(probeFindings ?? []).map((item) => ({
            model: anomalyModel(item.model),
            hard: true,
            usage: USAGE_CODES.has(item.code ?? ''),
        })),
        ...(findings ?? []).map((item) => ({
            model: anomalyModel(item.model),
            hard: false,
            usage: false,
        })),
    ];
    if (entries.length === 0) return null;

    const groups = new Map<string, Omit<AnomalyFocus, 'model'>>();
    for (const entry of entries) {
        if (!entry.model) continue;
        const group = groups.get(entry.model) ?? { count: 0, hardCount: 0, usageCount: 0 };
        group.count += 1;
        if (entry.hard) {
            group.hardCount += 1;
            if (entry.usage) group.usageCount += 1;
        }
        groups.set(entry.model, group);
    }

    let best: AnomalyFocus | null = null;
    for (const [model, group] of groups) {
        if (!best) {
            best = { model, ...group };
            continue;
        }
        const better = group.hardCount > best.hardCount
            || (group.hardCount === best.hardCount && group.usageCount > best.usageCount)
            || (group.hardCount === best.hardCount && group.usageCount === best.usageCount && group.count > best.count);
        if (better) best = { model, ...group };
    }
    if (best) return best;
    // 没有任何带模型名的线索：数字 = 全部线索，链接退化为只按时间筛。
    return { model: '', count: entries.length, hardCount: 0, usageCount: 0 };
}

/** 卡片按钮文案；只有真的有用量类硬校验时才说「用量对不上」。 */
export function anomalyFocusLabel(focus: AnomalyFocus, days: number): string {
    if (!focus.model) return `⚠ 近 ${days} 天发现 ${focus.count} 条异常线索（未带模型）`;
    const detail = focus.usageCount > 0
        ? '线索（含用量对不上）'
        : focus.hardCount > 0
            ? '线索（含硬校验异常）'
            : '异常线索';
    return `⚠ 近 ${days} 天「${focus.model}」有 ${focus.count} 条${detail}`;
}
