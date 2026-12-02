import { HLWY_MIN_CAPTURE_VALID, type HlwyComparisonView, type HlwyMatchView, type HlwySnapshotView, type HlwyBin } from './hlwy-types';
import { isRecord, numOrNull, intOrNull, strOrEmpty, boolOrNull, strArray, readDistribution, readNumbers, readCounts, readStats, readQuality } from './hlwy-primitives';
import { hlwySourceLabel, hlwyExecutionLabel } from './hlwy-labels';
import { distributionFromNumbers, distributionFromCounts, readDigitCounts, hlwyBinShares, hlwyBinRange } from './hlwy-distribution';
function readSnapshots(value: unknown): HlwySnapshotView[] {
    if (!Array.isArray(value)) return [];
    const out: HlwySnapshotView[] = [];
    for (const item of value) {
        if (!isRecord(item)) continue;
        const id = strOrEmpty(item.id);
        if (!id) continue;
        const source = isRecord(item.source) ? item.source : null;
        const sourceKind = strOrEmpty(source?.kind);
        const rawNumbers = readNumbers(item.raw_numbers);
        const counts = readDigitCounts(item.counts);
        let declaredCount: number | null = null;
        if (counts) {
            let total = 0;
    for (const c of counts) total += c;
            declaredCount = total;
        }
        out.push({
            id,
            label: strOrEmpty(item.label) || '未命名参考',
            sourceKind,
            sourceText: hlwySourceLabel(sourceKind),
            declaredModel: strOrEmpty(item.declared_model),
            apiType: strOrEmpty(item.api_type),
            collectedAt: strOrEmpty(item.collected_at) || null,
            // 有效数 = len(raw_numbers)；没有原始数字时退到计数总和（也是同一批样本）。
            validCount: rawNumbers ? rawNumbers.length : declaredCount,
            payloadSha256: strOrEmpty(item.payload_sha256),
            distribution: distributionFromNumbers(rawNumbers) ?? distributionFromCounts(counts),
            conditions: isRecord(item.conditions) ? item.conditions : null,
        });
    }
    return out;
}

function formatPercentValue(value: number | null): string | null {
    if (value === null) return null;
    return `${(value * 100).toFixed(2)}%`;
}

function readMatches(value: unknown, snapshots: HlwySnapshotView[]): HlwyMatchView[] {
    if (!Array.isArray(value)) return [];
    const byId = new Map(snapshots.map((snap) => [snap.id, snap]));
    const rows: HlwyMatchView[] = [];
    value.forEach((item, index) => {
        if (!isRecord(item)) return;
        const baselineId = strOrEmpty(item.baseline_id);
        if (!baselineId) return;
        const snap = byId.get(baselineId);
        const overall = numOrNull(item.overall);
        const gap = numOrNull(item.gap_to_previous);
        // 匹配行只有分数与名次；来源/日期/样本量一律从快照表里查。查不到就说未标注，
        // 不拿匹配行上顺手带的字段充数。
        const sourceKind = snap ? snap.sourceKind : '';
        rows.push({
            baselineId,
            rank: intOrNull(item.rank) ?? index + 1,
            overall,
            percent: formatPercentValue(overall),
            cosine: numOrNull(item.cosine),
            jsd: numOrNull(item.jsd),
            modeScore: numOrNull(item.mode_score),
            gapPoints: gap === null ? null : Math.round(gap * 10000) / 100,
            gapText: gap === null ? null : `${(gap * 100).toFixed(2)} 个百分点`,
            label: snap ? snap.label : '参考名称未知',
            sourceKind,
            sourceText: hlwySourceLabel(sourceKind),
            collectedAt: snap ? snap.collectedAt : null,
            validCount: snap ? snap.validCount : null,
            payloadSha256: snap ? snap.payloadSha256 : '',
        });
    });
    rows.sort((a, b) => a.rank - b.rank);
    return rows;
}

/**
 * 从一份报告对象里读出 hlwy 对照视图。
 *
 * 返回 null 表示「这根本不是 hlwy 对照报告」——调用方应完全走旧的多探针展示，
 * 不要因为这里读不出来就改变旧报告的行为。
 */
export function readHlwyComparison(report: unknown): HlwyComparisonView | null {
    if (!isRecord(report)) return null;
    const kind = strOrEmpty(report.kind);
    const raw = report.baseline_comparison;
    if (!isRecord(raw) && kind !== 'hlwy_compare') return null;
    const data = isRecord(raw) ? raw : null;

    const problems: string[] = [];
    if (!data) problems.push('报告里没有对照细节');
    const execution = strOrEmpty(data?.execution) || (data ? 'unknown' : '');
    const sufficiency = strOrEmpty(data?.sufficiency) || 'unknown';
    const comparability = strOrEmpty(data?.comparability) || 'unknown';
    const counts = readCounts(data?.counts);
    if (data && !counts) problems.push('采样计数缺失或不完整');
    const snapshots = readSnapshots(data?.baseline_snapshots);
    const matches = readMatches(data?.matches, snapshots);
    const rawNumbers = readNumbers(data?.raw_numbers);
    if (data && data.raw_numbers !== undefined && data.raw_numbers !== null && !rawNumbers) {
        problems.push('原始数字不合法');
    }
    const distribution = readDistribution(data?.distribution) ?? distributionFromNumbers(rawNumbers);
    const scorable = data ? boolOrNull(data.scorable) : null;
    if (data && scorable === null && sufficiency === 'unknown') problems.push('报告没有说明能不能评分');
    const chosenBaselineId =
        strOrEmpty(data?.chosen_baseline_id) || matches[0]?.baselineId || '';
    const chosen = matches.find((m) => m.baselineId === chosenBaselineId) ?? null;
    if (matches.length > 0 && !chosen) problems.push('主对照不在匹配列表里');

    const hasScore =
        data !== null &&
        counts !== null &&
        sufficiency === 'scorable' &&
        scorable !== false &&
        comparability !== 'incompatible' &&
        matches.length > 0;
    const partial = execution === 'canceled' || execution === 'timed_out' || execution === 'interrupted';
    const baselineDist = chosen ? snapshots.find((s) => s.id === chosen.baselineId)?.distribution ?? null : null;
    const runShares = hlwyBinShares(distribution);
    const baseShares = hlwyBinShares(baselineDist);
    const bins: HlwyBin[] = runShares.map((share, index) => {
        const range = hlwyBinRange(index);
        return { from: range.from, to: range.to, run: share, baseline: baseShares[index] ?? null };
    });

    return {
        execution,
        sufficiency,
        comparability,
        reasonCodes: strArray(data?.reason_codes),
        counts,
        stopReason: strOrEmpty(data?.stop_reason),
        selfCompare: boolOrNull(data?.self_compare) === true,
        algorithmVersion: strOrEmpty(data?.algorithm_version),
        schemaVersion: intOrNull(data?.schema_version),
        chosenBaselineId,
        chosen,
        matches,
        top: matches.slice(0, 3),
        snapshots,
        conditions: isRecord(data?.conditions) ? data.conditions : null,
        rawNumbers,
        stats: readStats(data?.stats),
        quality: readQuality(data?.quality),
        distribution,
        bins,
        scorable,
        hasScore,
        partial,
        headline: `数字习惯对照 · ${hlwyExecutionLabel(execution)}`,
        summary: [
            counts ? `收到${counts.valid}个有效回答` : '有效回答数量未知',
            chosen ? `对照参考：${chosen.label}` : '参考名称未知',
        ].join(' · '),
        problem: problems.join('；'),
    };
}

/**
 * 旧多探针报告（Go 侧 behavior.ViewReport）的根字段。
 *
 * 只有至少认识其中一样、且它的形状对得上，才能确认「这确实是一份检测报告」：
 * `{}`、一堆无关键、或者 `{verdict: null}` 这种「键名对但值是一坨」的对象都
 * 不是报告。把它们补成 `results: []` 再打开，等于把一份读不懂的历史数据伪装
 * 成「跑过但没结果」，页面随后还会说「未见需要复核的项」。
 * 所以这里只认**带类型的证据**：非空字符串 / 有限数字 / 数组 / 普通对象；
 * null、undefined、写错类型的值都不算——只看到一个熟悉的键名不等于报告可读。
 * `results` 不在名单里：它在下面单独校验，「有这个键但不是数组」是另一种边界
 * （脏数据，不是缺字段）。
 */
function hasReportMetadata(view: Record<string, unknown>): boolean {
    const text = (value: unknown): boolean => typeof value === 'string' && value.trim() !== '';
    const list = (value: unknown): boolean => Array.isArray(value);
    return (
        text(view.requested_model) ||
        list(view.requested_families) ||
        // score=0 是合法的报告分数，不能按 falsy 判掉。
        (typeof view.score === 'number' && Number.isFinite(view.score)) ||
        text(view.verdict) ||
        list(view.findings) ||
        list(view.errors) ||
        list(view.highlights) ||
        text(view.disclaimer) ||
        // plain / provenance 是嵌套对象：null、数组、字符串都不算。
        isRecord(view.plain) ||
        isRecord(view.provenance) ||
        text(view.family)
    );
}

/**
 * 打开展示旧的「检测记录」结果。
 *
 * hlwy 报告没有 results 数组（它没有多探针结论），旧代码用 `results` 长度当
 * 门槛，于是这类结果一打开就是「这份报告不完整」——报告其实好着，是门槛错
 * 了。这里把门槛收回到「报告能不能解析」上：hlwy 补空数组，其它照旧。
 *
 * 非 hlwy 的旧报告也有同样的历史：更早期落库的报告根本没有 results 键。
 * 「有可识别的报告元数据、只是没有这个键」⇒ 补空数组，报告能打开、结论照旧
 * 读库里存的 verdict/plain；「有这个键但不是数组」（脏历史数据）⇒ 仍然算不
 * 完整：硬补空数组等于把一份读不懂的报告伪装成一份「跑过但没结果」的报告。
 * 完全认不出的对象（`{}`、只有无关键）也拒绝：它不是报告，打开只会得到一句
 * 假的「未见需要复核的项」。
 */
export type StoredReportRead =
    | { ok: true; view: Record<string, unknown>; hlwy: boolean }
    | { ok: false; error: string };

export function readStoredReport(text: string): StoredReportRead {
    if (!text || !text.trim()) return { ok: false, error: '这份报告是空的' };
    let parsed: unknown;
    try {
        parsed = JSON.parse(text);
    } catch {
        return { ok: false, error: '这份报告解析失败，可能已损坏' };
    }
    if (!isRecord(parsed)) return { ok: false, error: '这份报告格式不对' };
    const hlwy = strOrEmpty(parsed.kind) === 'hlwy_compare' || isRecord(parsed.baseline_comparison);
    if (hlwy) {
        if (!Array.isArray(parsed.results)) parsed.results = [];
        return { ok: true, view: parsed, hlwy: true };
    }
    // 非 hlwy 多探针报告：results「有这个键但不是数组」⇒ 脏数据，不完整。
    if (Object.hasOwn(parsed, 'results') && !Array.isArray(parsed.results)) {
        return { ok: false, error: '这份报告不完整，无法展示' };
    }
    if (!Array.isArray(parsed.results)) {
        // results 缺失时，只有认得出的报告元数据才允许补空数组。
        if (!hasReportMetadata(parsed)) {
            return { ok: false, error: '这份报告里没有可识别的检测记录，无法展示' };
        }
        parsed.results = [];
    }
    return { ok: true, view: parsed, hlwy: false };
}

/* ------------------------------------------------------------------ *
 * 提交前的资格判断（界面只说事实，不替服务端下结论）
 * ------------------------------------------------------------------ */

export type HlwySaveEligibility = { eligible: boolean; reason: string };

/** 「把这次结果存成基准」的按钮该不该亮。服务端仍会独立再校验一次。 */
export function hlwySaveEligibility(
    view: HlwyComparisonView | null,
    opts: { resultId?: number; resultStatus?: string }
): HlwySaveEligibility {
    if (!view) return { eligible: false, reason: '这份结果里没有可保存的对照快照' };
    if (!opts.resultId) return { eligible: false, reason: '要从「检测记录」里打开这条结果才能保存' };
    if (opts.resultStatus !== 'done') {
        return { eligible: false, reason: '只有正常跑完的结果才能存成基准' };
    }
    if (view.execution !== 'complete') {
        return { eligible: false, reason: '这次没有完整跑完，不存成基准' };
    }
    if (!view.counts) return { eligible: false, reason: '报告缺少采样计数，无法确认样本量' };
    if (view.counts.unresolved > 0) {
        return { eligible: false, reason: `还有 ${view.counts.unresolved} 个采样槽位没确认结果` };
    }
    if (view.counts.started_slots !== view.counts.planned_calls) {
        return { eligible: false, reason: '计划里的采样槽位没有全部走完' };
    }
    if (view.counts.valid < HLWY_MIN_CAPTURE_VALID) {
        return {
            eligible: false,
            reason: `有效样本 ${view.counts.valid} 个，少于 ${HLWY_MIN_CAPTURE_VALID} 个`,
        };
    }
    if (!view.rawNumbers) return { eligible: false, reason: '报告里没有原始数字，存不成基准' };
    if (view.rawNumbers.length !== view.counts.valid) {
        return {
            eligible: false,
            reason: `原始数字 ${view.rawNumbers.length} 个，和有效计数 ${view.counts.valid} 对不上`,
        };
    }
    return { eligible: true, reason: '' };
}

export type HlwyStartState = { disabled: boolean; reason: string };

/**
 * 唯一的「开始对照」按钮什么时候能按。
 *
 * 顺序是刻意的：先看有没有计划，再看开关，最后才看用户选项。计划读不到就
 * 一定不给按——没有计划就没有价格承诺，按钮亮着等于骗一次点击。
 */
export function hlwyStartState(input: {
    hasTarget: boolean;
    /** 上一轮用的渠道已经不在列表里（或已被删掉）：说清原因，不悄悄换一个渠道。 */
    channelMissing?: string;
    baselineId: string;
    /** 选中的基准已经被服务端标成校验不通过（目录刷新后残留的旧选中）。 */
    baselineUnavailable?: boolean;
    flagEnabled: boolean;
    plan: { enabled?: boolean; max_calls?: number; protocol_id?: string } | null;
    planError: string;
    planLoading: boolean;
    pending: boolean;
}): HlwyStartState {
    if (input.pending) return { disabled: true, reason: '正在提交…' };
    // 渠道没了要先说这一条：它比「先选渠道」具体，也更接近用户真正要处理的事。
    if (input.channelMissing) return { disabled: true, reason: input.channelMissing };
    if (!input.hasTarget) return { disabled: true, reason: '先选渠道和模型' };
    if (input.planLoading && !input.plan) return { disabled: true, reason: '正在读取这一单的计划…' };
    if (input.planError) return { disabled: true, reason: `计划没读出来：${input.planError}` };
    if (!input.plan) return { disabled: true, reason: '计划没读出来，先别提交' };
    if (input.plan.enabled === false) return { disabled: true, reason: '服务器当前没有启用基准对照' };
    if (typeof input.plan.max_calls === 'number' && input.plan.max_calls <= 0) {
        return { disabled: true, reason: '计划里没有可用的调用额度' };
    }
    if (!input.baselineId) return { disabled: true, reason: '先选一份基准' };
    // 目录刷新后旧 baselineId 可能已经不可用：照样不给提交，理由写清楚。
    if (input.baselineUnavailable === true) {
        return { disabled: true, reason: '选中的基准现在不能用（服务端校验没通过），换一份再提交' };
    }
    if (!input.flagEnabled) {
        return { disabled: true, reason: '基准对照已在设置里关闭；开启后才能提交新的对照' };
    }
    return { disabled: false, reason: '' };
}

/* ------------------------------------------------------------------ *
 * 队列 / 历史记录上的 kind 感知
 * ------------------------------------------------------------------ */
