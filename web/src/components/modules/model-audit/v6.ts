import type { AuditJob, AuditPlanResponse, DriftJobSummary, AuditProbeId, AuditViewReport, HlwyBaselineEntry,
} from '@/api/endpoints/model-audit';
import { matchHlwyBaseline } from './hlwy-match';
import { auditJobPhase } from './audit-summary-meta';
// 退役名单与谓词放 lib：日志详情也要用，不能让它反向依赖整个 v6。
import { isRetiredHighlightKind, isRetiredProbeId } from '../../../lib/audit-retirement';

/**
 * 检测页 v6 用到的纯函数：估请求数、自动挑基准、任务卡片的小方块、鹈鹕图的隔离框。
 *
 * 全是纯函数，方便单测；页面只负责把结果摆出来。
 */

/* ------------------------------------------------------------------ 查多细 */

export type AuditPreset = 'quick' | 'full' | 'custom' | 'drift';

/** 每一项检查在任务卡片和自定义列表里的短名字（大白话）。 */
export const PROBE_SHORT_LABEL: Record<string, string> = {
    liveness: '连通',
    token_delta: '用量差分',
    fingerprint: '取数指纹',
    hlwy: '数字习惯',
};

export function probeShortLabel(id: string): string {
    return PROBE_SHORT_LABEL[id] ?? id;
}

/* ---------------------------- 主动检测白名单 ---------------------------- */

/** 主动检测只剩这三项；hlwy（数字习惯）是独立模式，不在探针枚举里。 */
export const ACTIVE_PROBE_IDS: readonly AuditProbeId[] = ['liveness', 'token_delta', 'fingerprint'];

/** 这一项还在主动检测里吗（入队前拿它再筛一遍，退役项一律不发）。 */
export function isActiveProbe(id: string): boolean {
    return ACTIVE_PROBE_IDS.includes(id as AuditProbeId);
}

/* ---------------------------- 证据与原因的人话 ---------------------------- */

export {
    EVIDENCE_KEY_LABELS,
    PROBE_REASON_LABELS,
    evidenceKeyLabel,
    probeReasonLabel,
    evidenceValueText,
} from '../../../lib/audit-labels';

/* ---------------------------- 差分的标定口径 ---------------------------- */

/** 报告里存下来的家族口径（Go 侧 view.go 的 family / requested_families）。 */
export type StoredFamilySource = {
    family?: string;
    requested_families?: readonly string[];
};

/**
 * 差分 token_delta 的标定家族：后端 behavior.tokenDeltaCalibration 只有 openai
 * （o200k/cl100k 对 80 个 " apple" 各计 1 token，期望 Δ=80）。别的家族一律未标定。
 *
 * 只认后端写的规范名，不认泛化别名（gpt / chatgpt / oai …）：别名是猜的，猜错的
 * 代价是把一条根本没有标定的检测显示成「没问题」。
 */
export const DIFFERENTIAL_CALIBRATED_FAMILIES: readonly string[] = ['openai'];

/** 报告里存下来的家族口径：不只是那个名字，还有「能不能当真」。 */
export type StoredFamilyState = {
    /** 规范化的家族名（小写）；读不出唯一家族时是空串。 */
    family: string;
    /** 报告里有没有家族元数据（requested_families 或 family）。 */
    recorded: boolean;
    /** 元数据在、但读不出唯一家族（空数组 / 多家族 / 类型不对）。 */
    ambiguous: boolean;
    /** 元数据里明确写了非已标定家族（两处并存但矛盾时也算）。 */
    explicitOther: boolean;
};

function normalizeFamilyName(value: unknown): string {
    return typeof value === 'string' ? value.trim().toLowerCase() : '';
}

/**
 * 报告里存下来的家族口径：requested_families（后端标定用的就是它）优先，
 * **只有旧报告没有这个键时才退回展示用的单值 family**。
 *
 * 三件不能混为一谈的事：
 *  - 没记录（不追回退）：family 也读不出名字 ⇒ family 为空串、`recorded=false`；
 *  - 记录了但读不出唯一家族（空数组 / 多家族 / 类型不对）⇒ `ambiguous=true`。
 *    后端 tokenDeltaCalibratedDelta 要求「恰好一个家族」，多家族即使 PrimaryFamily
 *    挑得出一个也不能当已标定；这种时候更不能回退到 family 去挑一个好看的；
 *  - 记录了且明确是**别的**家族 ⇒ `explicitOther=true`（和 family 矛盾时也算）。
 *
 * 这时都**不能**拿型号名去猜：型号是渠道/用户自己写的别名，跟真实家族没有可信关系。
 */
export function storedFamilyState(view: StoredFamilySource | null | undefined): StoredFamilyState {
    const single = normalizeFamilyName(view?.family);
    const state: StoredFamilyState = { family: '', recorded: single !== '', ambiguous: false, explicitOther: false };
    if (!view) return state;
    const rawFamilies: unknown = view.requested_families;
    if (rawFamilies !== undefined) {
        state.recorded = true;
        const families = Array.isArray(rawFamilies) ? rawFamilies : null;
        const only = families && families.length === 1 ? normalizeFamilyName(families[0]) : '';
        if (!families || families.length !== 1 || only === '') {
            state.ambiguous = true;
        } else {
            state.family = only;
        }
    } else {
        state.family = single;
    }
    const explicit = [state.family, single].filter((value) => value !== '');
    state.explicitOther = explicit.some((value) => !DIFFERENTIAL_CALIBRATED_FAMILIES.includes(value));
    return state;
}

/** 报告里存下来的家族名；读不出唯一家族时为空串（调用方据此不显绿）。 */
export function storedFamily(view: StoredFamilySource | null | undefined): string {
    return storedFamilyState(view).family;
}

/** 这条结果是不是差分口径的 token_delta（旧粗估口径没有 method，与家族无关）。 */
export function isDifferentialResult(
    result: { probe_id?: string; data?: Record<string, unknown> } | null | undefined,
): boolean {
    if (!result || result.probe_id !== 'token_delta') return false;
    return result.data?.method === 'differential';
}

/**
 * 一条差分结果算不算「已标定样本」。
 *
 * 新报告自己写 calibrated；旧报告没有这个键，只能看报告里存下来的家族：只有明确
 * 是已标定家族才恢复绿色。非 OpenAI / 没记录 / 记录歧义一律按未标定处理——历史
 * 重放时探针层的 usable 仍然是 true，照抄它就会把一条什么都没标定的检测显示成
 * 「没问题」（后端 probeCountsTowardVerdictFor 也是同一口径把它踢出分母）。
 *
 * 但 calibrated=true 也不是通行证：报告存下来的元数据如果读不出唯一家族，
 * 或明确写的是另一个家族（与 calibrated 矛盾），就不能翻绿——两边冲突时以保守的
 * 那条为准，否则一条写着 family=xai 的旧样本会被一个手写的 true 洗白。
 */
export function differentialCalibrated(
    data: Record<string, unknown>,
    view: StoredFamilySource | null | undefined,
): boolean {
    const stored = storedFamilyState(view);
    if (stored.ambiguous || stored.explicitOther) return false;
    if (typeof data.calibrated === 'boolean') return data.calibrated;
    return DIFFERENTIAL_CALIBRATED_FAMILIES.includes(stored.family);
}

/**
 * 一个数组元素还能不能展示。
 *
 * null / 非对象一律丢弃：旧报告里可能混着脏元素，渲染端一碰 `item.probe_id`
 * 就是白屏。未知 ID 的对象照旧保留（只剔名单里的那八个/三个）。
 */
function isRenderableEntry(item: unknown, field: string, isRetired: (value: unknown) => boolean): boolean {
    if (item === null || typeof item !== 'object') return false;
    return !isRetired((item as Record<string, unknown>)[field]);
}

/**
 * 把一份报告视图里的退役探针抹掉，供页面渲染。
 *
 * 只过滤渲染用得到的四个数组，不改入参、不重算历史结论（verdict/plain/provenance/
 * family 原样透传）：旧报告少数组或带 null 都按空处理，读不懂的条目宁可不出。
 */
export function stripRetiredProbes(view: AuditViewReport): AuditViewReport {
    const results = Array.isArray(view.results) ? view.results : [];
    const findings = Array.isArray(view.findings) ? view.findings : [];
    const errors = Array.isArray(view.errors) ? view.errors : [];
    const highlights = Array.isArray(view.highlights) ? view.highlights : [];
    return {
        ...view,
        results: results.filter((item) => isRenderableEntry(item, 'probe_id', isRetiredProbeId)),
        findings: findings.filter((item) => isRenderableEntry(item, 'probe', isRetiredProbeId)),
        errors: errors.filter((item) => isRenderableEntry(item, 'probe', isRetiredProbeId)),
        highlights: highlights.filter((item) => isRenderableEntry(item, 'kind', isRetiredHighlightKind)),
    };
}

/**
 * 每项检查的兜底成本：计划没读到时用它。
 *
 * **不允许**按 1 次估：少报次数就是少报钱（用量差分要发两次、指纹要发三道题）。
 * 只有理论上进不了主动列表的未知 ID 才按 1 兜底。
 */
const PROBE_FALLBACK_REQUESTS: Record<string, number> = {
    liveness: 1,
    token_delta: 2,
    fingerprint: 3,
};

function fallbackRequests(id: string): number {
    return PROBE_FALLBACK_REQUESTS[id] ?? 1;
}

/**
 * 按真实计划算一组检查对一个模型要发几次请求。
 *
 * 计划没读到、或计划里缺这一行时，按每项的已知兜底成本算（见上表）；计划说这项
 * 不适用时按 0。宁可说多也不说少：说少了用户会按错的价格点下去。
 */
export function requestsFor(plan: AuditPlanResponse | undefined | null, ids: readonly string[]): number {
    const rows = Array.isArray(plan?.probes) ? plan.probes : [];
    const byId = new Map(rows.map((row) => [row.id as string, row]));
    return ids.reduce((sum, id) => {
        const row = byId.get(id);
        if (!row) return sum + fallbackRequests(id);
        if (row.applicable === false) return sum;
        return sum + (typeof row.requests === 'number' ? row.requests : fallbackRequests(id));
    }, 0);
}

/** 一组模型合起来要发几次：每个模型用它自己的计划，不拿第一个模型乘个数。 */
export function totalRequests(
    models: readonly string[],
    planOf: (model: string) => AuditPlanResponse | undefined | null,
    idsOf: (model: string) => readonly string[],
): number {
    return models.reduce((sum, model) => sum + requestsFor(planOf(model), idsOf(model)), 0);
}

/**
 * 按「这一组模型要跑哪些检查」分组：一次入队只能带一套检查，Claude 和非 Claude
 * 混在一起时签名那项不一样，就分成两个任务提交。顺序保持用户选的顺序。
 */
export function groupModelsByProbes(
    models: readonly string[],
    idsOf: (model: string) => readonly AuditProbeId[],
): { models: string[]; probes: AuditProbeId[] }[] {
    const groups = new Map<string, { models: string[]; probes: AuditProbeId[] }>();
    for (const model of models) {
        const probes = [...idsOf(model)];
        if (probes.length === 0) continue;
        const key = probes.join(',');
        const group = groups.get(key);
        if (group) group.models.push(model);
        else groups.set(key, { models: [model], probes });
    }
    return [...groups.values()];
}

/* ------------------------------------------------------------------ 对比基准 */

/** Keep the candidate and its provenance together. Only exact matches may select a paid target. */
export function autoBaselineFor(model: string, baselines: readonly HlwyBaselineEntry[], upstreamModel?: string): HlwyBaselineEntry | null {
    const match = matchHlwyBaseline(model, upstreamModel, baselines);
    return match.matchKind === 'exact' ? match.baseline : null;
}

/* ------------------------------------------------------------------ 任务卡片 */

export type BlockState = 'done' | 'running' | 'waiting' | 'failed';

export type TaskBlock = {
    id: string;
    label: string;
    state: BlockState;
    /** 方块第二行：✓ 3/3、采样 60/100、等待… */
    detail: string;
};

export function isActiveJob(job: Pick<AuditJob, 'status'>): boolean {
    return auditJobPhase(job.status) !== null;
}

/** 进行中的任务按队列顺序排（worker 先跑 id 小的），算出「排第几」。 */
export function queueOrder(jobs: readonly AuditJob[]): { job: AuditJob; position: number }[] {
    const active = jobs.filter(isActiveJob).sort((a, b) => a.id - b.id);
    let waiting = 0;
    return active.map((job) => {
        if (auditJobPhase(job.status) !== 'queued') return { job, position: 0 };
        waiting += 1;
        return { job, position: waiting };
    });
}

/** 任务卡片上的小方块。数字只来自后端（实时进度或采样账目），读不到就写「等待」。 */
export function driftSummary(job: AuditJob & { drift_summary?: DriftJobSummary }): DriftJobSummary | null {
    return job.kind === 'drift_check' ? job.drift_summary ?? null : null;
}

export function taskBlocks(job: AuditJob): TaskBlock[] {
    if (job.kind === 'drift_check') return [];
    if (job.kind === 'hlwy_compare') {
        const counts = job.hlwy_summary?.counts;
        const planned = counts?.planned_calls ?? 0;
        const started = counts?.started_slots ?? 0;
        const running = job.status === 'running' && planned > 0;
        return [
            {
                id: 'hlwy',
                label: '数字习惯',
                state: job.status === 'queued' ? 'waiting' : running && started < planned ? 'running' : started >= planned && planned > 0 ? 'done' : 'waiting',
                detail: planned > 0 ? `采样 ${started} / ${planned}` : '等待',
            },
        ];
    }
    const live = job.live;
    if (live?.probes?.length) {
        return live.probes.map((probe) => {
            const label = probeShortLabel(probe.id);
            switch (probe.status) {
                case 'done':
                    return { id: probe.id, label, state: 'done', detail: probe.planned === 0 ? '不适用' : `✓ ${probe.sent}/${probe.planned}` };
                case 'failed':
                    return { id: probe.id, label, state: 'failed', detail: probe.planned === 0 ? '不适用' : '没跑成' };
                case 'running':
                    return { id: probe.id, label, state: 'running', detail: `进行中 ${probe.sent}/${Math.max(probe.planned, probe.sent)}` };
                default:
                    return { id: probe.id, label, state: 'waiting', detail: '等待' };
            }
        });
    }
    const ids = (job.probes ?? '').split(',').map((id) => id.trim()).filter(Boolean);
    return ids.map((id) => ({ id, label: probeShortLabel(id), state: 'waiting' as const, detail: '等待' }));
}

/** 记录表里「有问题」：可疑或没测成。 */
export function jobHasProblem(job: AuditJob): boolean {
    if (job.kind === 'drift_check') return driftSummary(job)?.execution === 'failed' || job.single_status === 'failed';
    if (job.kind === 'hlwy_compare') return job.hlwy_summary?.execution === 'failed';
    const counts = job.verdict_counts ?? {};
    return (
        job.single_verdict === 'medium' ||
        job.single_verdict === 'high' ||
        job.single_status === 'failed' ||
        (counts.medium ?? 0) + (counts.high ?? 0) + (counts.failed ?? 0) > 0
    );
}

/** 记录表里的「花了多少次」：多探针看后端账，对照看采样账目。 */
export function jobRequestsSpent(job: AuditJob): number | null {
    if (job.kind === 'drift_check') return driftSummary(job)?.started_calls ?? null;
    if (job.kind === 'hlwy_compare') return job.hlwy_summary?.counts?.started_slots ?? null;
    return typeof job.sent_requests === 'number' ? job.sent_requests : null;
}

export * from './creative-frame';
