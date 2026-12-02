import type { HlwyBaselineEntry,
} from '@/api/endpoints/model-audit';
import { type HlwyComparisonView } from './hlwy-types';
import { isRecord, numOrNull, intOrNull, strOrEmpty, boolOrNull, strArray, readDistribution, readNumbers, readCounts } from './hlwy-primitives';
import { distributionFromNumbers, readDigitCounts } from './hlwy-distribution';
const CONDITION_KEYS = [
    'protocol',
    'protocol_id',
    'parser_version',
    'prompt_sha256',
    'transport_profile',
    'temperature_state',
    'temperature',
    'top_p_state',
    'top_p',
    'stream',
    'max_token_field',
    'max_tokens',
    'thinking',
    'reasoning_effort',
    'system_injected',
    'tools_injected',
    'completeness',
    'unknown_fields',
] as const;
const STAT_KEYS = ['mean', 'std_dev', 'median', 'min', 'max', 'unique', 'mode', 'mode_count'] as const;

function pickPrimitive(source: Record<string, unknown>, keys: readonly string[]): Record<string, unknown> {
    const out: Record<string, unknown> = {};
    for (const key of keys) {
        const value = source[key];
        if (value === undefined) continue;
        if (Array.isArray(value)) {
            // 只有纯字符串数组才是条件字段（currently 仅 unknown_fields）。
            out[key] = value.filter((item) => typeof item === 'string');
            continue;
        }
        if (typeof value === 'string' || typeof value === 'boolean' || (typeof value === 'number' && Number.isFinite(value))) {
            out[key] = value;
        }
        // 其余（对象/函数/undefined）一律不抄：白名单之外没有「顺手带上」。
    }
    return out;
}

export function hlwyExportConditions(value: unknown): Record<string, unknown> | undefined {
    if (!isRecord(value)) return undefined;
    const picked = pickPrimitive(value, CONDITION_KEYS);
    return Object.keys(picked).length > 0 ? picked : undefined;
}

function exportStats(value: unknown): Record<string, unknown> | undefined {
    if (!isRecord(value)) return undefined;
    const picked = pickPrimitive(value, STAT_KEYS);
    return Object.keys(picked).length > 0 ? picked : undefined;
}

/**
 * 快照白名单 = numberdist.Baseline 的字段。
 *
 * 来源只留 `source.kind`：repo/commit/path/note 是导入方的自由文本（note 里什么
 * 都可能写），导出的边界是「来源类别」这条事实，不是那份文本。
 */
function exportSnapshot(value: unknown): Record<string, unknown> | null {
    if (!isRecord(value)) return null;
    const out: Record<string, unknown> = {};
    const schemaVersion = intOrNull(value.schema_version);
    if (schemaVersion !== null) out.schema_version = schemaVersion;
    for (const key of ['id', 'label', 'payload_sha256', 'declared_model', 'api_type', 'collected_at', 'imported_at']) {
        const v = value[key];
        if (typeof v === 'string') out[key] = v;
    }
    const source = isRecord(value.source) ? value.source : null;
        const sourceKind = strOrEmpty(source?.kind);
    if (sourceKind) out.source = { kind: sourceKind };
    const conditions = hlwyExportConditions(value.conditions);
    if (conditions) out.conditions = conditions;
    const rawNumbers = readNumbers(value.raw_numbers);
    if (rawNumbers) out.raw_numbers = rawNumbers;
    const counts = readDigitCounts(value.counts);
    if (counts) out.counts = counts;
    const stats = exportStats(value.stats);
    if (stats) out.stats = stats;
    return Object.keys(out).length > 0 ? out : null;
}

function exportMatch(value: unknown): Record<string, unknown> | null {
    if (!isRecord(value)) return null;
    const baselineId = strOrEmpty(value.baseline_id);
    if (!baselineId) return null;
    const out: Record<string, unknown> = { baseline_id: baselineId };
    for (const key of ['cosine', 'jsd', 'mode_score', 'overall', 'gap_to_previous']) {
        const n = numOrNull(value[key]);
        if (n !== null) out[key] = n;
    }
    const rank = intOrNull(value.rank);
    if (rank !== null) out.rank = rank;
    return out;
}

/**
 * 导出「完整对照报告」：逐层显式白名单。
 *
 * 这里不能写成 `{...report}` 再删几个键——报告的每一层都可能混入渠道信息
 * （endpoint、header、备注、url），而删键永远漏一个。只能反过来做：只抄
 * 明确点名、且类型正确的字段。
 */
export function hlwyExportFull(report: unknown): Record<string, unknown> | null {
    if (!isRecord(report)) return null;
    const comparison = isRecord(report.baseline_comparison) ? report.baseline_comparison : null;
    if (!comparison) return null;
    const out: Record<string, unknown> = { kind: 'hlwy_compare' };
    for (const key of ['requested_model', 'upstream_model', 'verdict', 'preset', 'model']) {
        const v = report[key];
        if (typeof v === 'string') out[key] = v;
    }
    const score = numOrNull(report.score);
    if (score !== null) out.score = score;
    for (const key of ['started_at', 'finished_at']) {
        const v = report[key];
        if (typeof v === 'string') out[key] = v;
    }
    if (isRecord(report.plain)) {
        const plain: Record<string, unknown> = {};
        for (const key of ['headline', 'summary']) {
            const v = report.plain[key];
            if (typeof v === 'string') plain[key] = v;
        }
        if (Object.keys(plain).length > 0) out.plain = plain;
    }
    // 报告骨架里的空数组原样保留，非空的（正常情况下不存在）不抄。
    for (const key of ['results', 'findings', 'errors']) {
        const v = report[key];
        if (Array.isArray(v) && v.length === 0) out[key] = [];
    }
    const bc: Record<string, unknown> = {};
    for (const key of ['execution', 'sufficiency', 'comparability', 'reason', 'stop_reason', 'algorithm_version', 'chosen_baseline_id']) {
        const v = comparison[key];
        if (typeof v === 'string') bc[key] = v;
    }
    for (const key of ['valid_count', 'schema_version']) {
        const n = intOrNull(comparison[key]);
        if (n !== null) bc[key] = n;
    }
    for (const key of ['scorable', 'self_compare']) {
        const b = boolOrNull(comparison[key]);
        if (b !== null) bc[key] = b;
    }
    const reasonCodes = strArray(comparison.reason_codes);
    if (reasonCodes.length > 0) bc.reason_codes = reasonCodes;
    const counts = readCounts(comparison.counts);
    if (counts) bc.counts = counts;
    const rawNumbers = readNumbers(comparison.raw_numbers);
    if (rawNumbers) bc.raw_numbers = rawNumbers;
    const conditions = hlwyExportConditions(comparison.conditions);
    if (conditions) bc.conditions = conditions;
    const distribution = readDistribution(comparison.distribution);
    if (distribution) bc.distribution = distribution;
    const stats = exportStats(comparison.stats);
    if (stats) bc.stats = stats;
    if (isRecord(comparison.quality)) {
        const quality: Record<string, unknown> = {};
        for (const key of ['strict_integer', 'permissive', 'truncated']) {
            const n = intOrNull(comparison.quality[key]);
            if (n !== null) quality[key] = n;
        }
        if (Object.keys(quality).length > 0) bc.quality = quality;
    }
    if (Array.isArray(comparison.baseline_snapshots)) {
        bc.baseline_snapshots = comparison.baseline_snapshots
            .map(exportSnapshot)
            .filter((item): item is Record<string, unknown> => item !== null);
    }
    if (Array.isArray(comparison.matches)) {
        bc.matches = comparison.matches
            .map(exportMatch)
            .filter((item): item is Record<string, unknown> => item !== null);
    }
    out.baseline_comparison = bc;
    return out;
}

export type HlwyLegacyExport = {
    name: string;
    model: string;
    apiType: string;
    timestamp: string;
    iterations: number;
    distribution: number[];
    rawData: number[];
    stats: {
        mean: number | null;
        stdDev: number | null;
        median: number | null;
        min: number | null;
        max: number | null;
        unique: number | null;
        mode: number | null;
        modeCount: number | null;
    };
};

/**
 * 导出「旧 hlwy 格式」的 8 个字段，好让这次结果能被别的 hlwy 工具直接读。
 *
 * 两个容易错的地方：
 *  - `stats.mode` 是**数字本身**（1..355），不是出现次数；次数在 modeCount。
 *  - `stats.median` 用报告里的整数中位数（上游口径是上中位数），不在这里
 *    重新拿浮点插值算一遍——那会与原始文件对不上。
 * `iterations` 必须等于 rawData 长度（导入侧会校验），因此由本地长度决定。
 */
export function hlwyExportLegacy(
    view: HlwyComparisonView | null,
    meta: { model?: string; apiType?: string; timestamp?: string }
): HlwyLegacyExport | null {
    if (!view || !view.rawNumbers || view.rawNumbers.length === 0) return null;
    const numbers = view.rawNumbers;
    const distribution = distributionFromNumbers(numbers) ?? view.distribution;
    if (!distribution) return null;
    const stats = view.stats;
    return {
        name: meta.model || view.chosen?.label || 'hlwy 对照结果',
        model: meta.model || '',
        apiType: meta.apiType || '',
        timestamp: meta.timestamp || '',
        iterations: numbers.length,
        distribution,
        rawData: numbers,
        stats: {
            mean: stats?.mean ?? null,
            stdDev: stats?.stdDev ?? null,
            median: stats?.median ?? null,
            min: stats?.min ?? null,
            max: stats?.max ?? null,
            unique: stats?.unique ?? null,
            mode: stats?.mode ?? null,
            modeCount: stats?.modeCount ?? null,
        },
    };
}

/** 触发一次浏览器下载。只在浏览器里调用（测试不碰这里）。 */
export function downloadJson(filename: string, payload: unknown): void {
    const text = JSON.stringify(payload, null, 2);
    const blob = new Blob([text], { type: 'application/json' });
            const url = URL.createObjectURL(blob);
    const anchor = document.createElement('a');
    anchor.href = url;
    anchor.download = filename;
    document.body.appendChild(anchor);
    anchor.click();
    document.body.removeChild(anchor);
    URL.revokeObjectURL(url);
}

/** 选项只显示名称；来源、日期与样本数由选择器下面的资料行展示。 */
export function hlwyBaselineOptionLabel(entry: HlwyBaselineEntry): string {
    return entry.label || '未命名参考';
}

/**
 * 服务端标记「这份基准读不出来」时的人话原因。
 *
 * 已知原因码翻译成人话，不认识的原因码把原码用括号带上（不丢掉可追查的那一点）。
 * 无论哪种情况，都只说「这份不能选」，不说「基准目录坏了」——一份坏的本地件
 * 不该把健康的内置件一起弄成不可用。
 */
const HLWY_UNAVAILABLE_REASONS: Record<string, string> = {
    hash_mismatch: '内容和哈希对不上，可能被改过',
    payload_hash_mismatch: '内容和哈希对不上，可能被改过',
    counts_mismatch: '计数和原始数字对不上',
    distribution_mismatch: '分布和原始数字对不上',
    stats_mismatch: '统计值和原始数字对不上',
    parse_error: '内容读不出来',
    corrupt: '内容已损坏',
    unsupported_schema: '结构版本不认识',
    missing_numbers: '没有原始数字，无法离线重算',
};

export function hlwyEntryUnavailableText(entry: HlwyBaselineEntry): string {
    const code = (entry.reason_code ?? '').trim();
    const known = code ? HLWY_UNAVAILABLE_REASONS[code] : '';
    if (known) return known;
    return code ? `服务端校验没通过（${code}）` : '服务端校验没通过';
}
