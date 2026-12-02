import type {
    AuditJob,
    AuditPlanResponse,
    AuditProbeId,
    AuditViewReport,
    CreativeItem,
    CreativeReasoningEffort,
    HlwyBaselineEntry,
} from '@/api/endpoints/model-audit';
// 退役名单与谓词放 lib：日志详情也要用，不能让它反向依赖整个 v6。
import { isRetiredHighlightKind, isRetiredProbeId } from '../../../lib/audit-retirement';

/**
 * 检测页 v6 用到的纯函数：估请求数、自动挑基准、任务卡片的小方块、鹈鹕图的隔离框。
 *
 * 全是纯函数，方便单测；页面只负责把结果摆出来。
 */

/* ------------------------------------------------------------------ 查多细 */

export type AuditPreset = 'quick' | 'full' | 'custom';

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

/**
 * 常见的证据键 → 中文名。
 *
 * 只翻认识的那几个：后端的 data 是 map[string]any，加一条观测就可能多一个键，
 * 认不出就原样露出原键——吞掉它会让证据面板看起来完整、其实缺项。
 *
 * log/AuditReportPanel.tsx 有一份同样的表：日志详情不为了这点文案把整个 v6
 * 拖进去（理由同 lib/audit-retirement.ts 的头注释），两边由测试钉住同一批字符。
 */
export const EVIDENCE_KEY_LABELS: Record<string, string> = {
    method: '比对方式',
    repeats: '重复词数',
    base_prompt_tokens: '基准请求输入用量',
    long_prompt_tokens: '加长请求输入用量',
    delta: '实测用量差',
    expected_delta: '标定用量差',
    expected_by_encoding: '各编码的标定值',
    delta_is_golden: '差值符合标定',
    calibrated: '已标定',
    usage_usable: '用量可用',
    usable: '可判样本',
    applicable: '适用',
    not_applicable_reason: '不适用原因',
    reason: '原因',
    insufficient_evidence: '证据不足',
    truncated: '输出被截断',
    finish_reason: '结束原因',
    expected: '期望回显',
    actual: '实际回显',
};

/** 证据键的中文名；认不出的键原样返回。 */
export function evidenceKeyLabel(key: string): string {
    return EVIDENCE_KEY_LABELS[key] ?? key;
}

/**
 * 已知的「不适用 / 证据不足」原因码 → 人话。
 *
 * uncalibrated_family 来自 internal/modelverify/behavior/probe.go（差分家族未标定），
 * no_calibrated_profile 是历史主动检测写过的同义原因。认不出的码原样返回：把未知码
 * 硬翻成一句可能不对的中文，比露出裸码更糟——用户至少能把码贴回日志里搜。
 */
export const PROBE_REASON_LABELS: Record<string, string> = {
    uncalibrated_family: '模型家族未标定，这项不参与判定',
    no_calibrated_profile: '没有可比的标定样本',
};

/** 原因码 → 人话；空值给空串（调用方据此回落到说明文字），认不出的码原样返回。 */
export function probeReasonLabel(reason: unknown): string {
    if (typeof reason !== 'string') return '';
    const value = reason.trim();
    if (value === '') return '';
    return PROBE_REASON_LABELS[value] ?? value;
}

/** 证据值转字：布尔说人话、原因码翻已知的，其余原样（对象走 JSON）。 */
export function evidenceValueText(key: string, value: unknown): string {
    if (value === null || value === undefined) return '—';
    if (typeof value === 'boolean') return value ? '是' : '否';
    if (typeof value === 'string') {
        return key === 'reason' || key === 'not_applicable_reason' ? probeReasonLabel(value) : value;
    }
    if (typeof value === 'number') return String(value);
    try {
        return JSON.stringify(value);
    } catch {
        return String(value);
    }
}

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

function sameModel(a: string | undefined, b: string): boolean {
    const x = (a ?? '').trim().toLowerCase();
    const y = b.trim().toLowerCase();
    return x !== '' && x === y;
}

/**
 * 「自动」挑对比基准：同模型优先用自己录的（local_capture），没有就用同模型的
 * hlwy 内置；再没有就用第一份能用的 hlwy 内置（对照报告里照样会列出它和所有
 * 候选的相似度）。校验没过的件一律不选。一份都没有返回 null。
 */
export function autoBaselineFor(model: string, baselines: readonly HlwyBaselineEntry[]): HlwyBaselineEntry | null {
    const usable = baselines.filter((entry) => entry.unavailable !== true);
    return (
        usable.find((entry) => entry.source_kind === 'local_capture' && sameModel(entry.declared_model, model)) ??
        usable.find((entry) => entry.source_kind === 'builtin_hlwy' && sameModel(entry.declared_model, model)) ??
        usable.find((entry) => entry.source_kind === 'builtin_hlwy') ??
        null
    );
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
    return job.status === 'queued' || job.status === 'running';
}

/** 进行中的任务按队列顺序排（worker 先跑 id 小的），算出「排第几」。 */
export function queueOrder(jobs: readonly AuditJob[]): { job: AuditJob; position: number }[] {
    const active = jobs.filter(isActiveJob).sort((a, b) => a.id - b.id);
    let waiting = 0;
    return active.map((job) => {
        if (job.status === 'running') return { job, position: 0 };
        waiting += 1;
        return { job, position: waiting };
    });
}

/** 任务卡片上的小方块。数字只来自后端（实时进度或采样账目），读不到就写「等待」。 */
export function taskBlocks(job: AuditJob): TaskBlock[] {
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
    if (job.kind === 'hlwy_compare') return job.hlwy_summary?.counts?.started_slots ?? null;
    return typeof job.sent_requests === 'number' ? job.sent_requests : null;
}

/* ------------------------------------------------------------------ 鹈鹕测试 */

export const PELICAN_PROMPT = 'Generate an SVG of a pelican riding a bicycle';

/**
 * 鹈鹕图放进隔离框的 srcdoc。
 *
 * 安全靠两层：iframe 只给 `sandbox="allow-scripts"`（**不给** allow-same-origin，
 * 框里的脚本拿不到本站的 cookie、存储和接口），再加一条只允许内联资源的 CSP，
 * 框里的东西连不了外网、也提交不了表单。SVG 包一层最小页面居中铺满。
 */
export const CREATIVE_FRAME_CSP =
    "default-src 'none'; img-src data: blob:; style-src 'unsafe-inline'; script-src 'unsafe-inline'; font-src data:; media-src data: blob:";

export function creativeSrcDoc(item: Pick<CreativeItem, 'format' | 'content'>): string {
    const csp = `<meta http-equiv="Content-Security-Policy" content="${CREATIVE_FRAME_CSP}">`;
    if (item.format === 'html') {
        const content = item.content ?? '';
        // 已经有 <head> 的整页：把 CSP 塞到 head 最前面；没有就包一层。
        if (/<head[\s>]/i.test(content)) return content.replace(/<head([^>]*)>/i, `<head$1>${csp}`);
        return `<!doctype html><html><head>${csp}<meta charset="utf-8"></head><body>${content}</body></html>`;
    }
    const content = item.content ?? '';
    // 有 viewBox 才让它铺满：preserveAspectRatio 默认等比居中，不会变形。
    // 没有 viewBox 的 SVG 强设 100% 宽高只会被拉伸，只给上限、按原尺寸居中。
    const svgSize = /<svg[^>]*\bviewBox\s*=/i.test(content)
        ? 'svg{max-width:100%;max-height:100%;width:100%;height:100%}'
        : 'svg{max-width:100%;max-height:100%}';
    return (
        `<!doctype html><html><head>${csp}<meta charset="utf-8">` +
        '<style>html,body{margin:0;height:100%;background:#fff}body{display:flex;align-items:center;justify-content:center}' +
        svgSize + '</style></head>' +
        `<body>${content}</body></html>`
    );
}

/**
 * 鹈鹕 PNG 栅格化的隔离框 srcdoc（fix-ui1127b-r2 B1）。
 *
 * 威胁边界和显示框一模一样：模型输出的 SVG 是不可信内容，栅格化也必须在
 * 同一个 sandbox="allow-scripts" + 内联 CSP 的隔离框里做——框里 CSP 只放行
 * data:/blob:，SVG 里的外部 <image href>/外部字体根本发不出请求。主页面
 * 从头到尾不碰这段 SVG（早期的实现是主页面 new Image 栅格化，外部引用会
 * 在主页面上下文真实拉取，已废弃）。
 *
 * 框里脚本把 PNG 字节经 postMessage 回传；token 是每次栅格化的一次性随机串，
 * 主页面只认 token 对得上的消息（模型输出在框里，理论上能伪造消息类型，
 * 但猜不到 128 位随机 token）。
 */
export const CREATIVE_PNG_MESSAGE_TYPE = 'octopus-creative-png';

export function creativeRasterSrcDoc(svgContent: string, token: string, width: number, height: number): string {
    const csp = `<meta http-equiv="Content-Security-Policy" content="${CREATIVE_FRAME_CSP}">`;
    const dataUri = `data:image/svg+xml;charset=utf-8,${encodeURIComponent(svgContent)}`;
    // 宽高/token 都是主页面算好的数值与随机串，直接嵌进脚本；SVG 本体走 data URI，
    // 不拼进 HTML/JS 源码，不存在注入逃逸面。
    const script =
        '<script>(function(){var img=new Image();' +
        'img.onload=function(){try{' +
        'var c=document.createElement("canvas");c.width=' +
        '${W}' +
        ';c.height=' +
        '${H}' +
        ';var x=c.getContext("2d");if(!x)throw 0;' +
        'x.fillStyle="#ffffff";x.fillRect(0,0,c.width,c.height);x.drawImage(img,0,0,c.width,c.height);' +
        'c.toBlob(function(b){if(!b){done(null);return};b.arrayBuffer().then(function(buf){done(buf)},function(){done(null)})},"image/png")' +
        '}catch(e){done(null)}};' +
        'img.onerror=function(){done(null)};' +
        'function done(png){parent.postMessage({type:"${T}",token:"${K}",png:png},"*",png?[png]:[])};' +
        'img.src="${U}";})();</script>';
    const body = script
        .replace('${W}', String(Math.max(1, Math.round(width))))
        .replace('${H}', String(Math.max(1, Math.round(height))))
        .replace('"${T}"', JSON.stringify(CREATIVE_PNG_MESSAGE_TYPE))
        .replace('"${K}"', JSON.stringify(token))
        .replace('${U}', dataUri);
    return `<!doctype html><html><head>${csp}<meta charset="utf-8"></head><body>${body}</body></html>`;
}

/**
 * 校验并取出栅格化回传消息。返回 undefined = 不是我们的消息（别的 postMessage 流量，
 * 主页面该无视）；null = 是我们的但栅格化失败；ArrayBuffer = PNG 字节。
 * 校验：类型/令牌精确相等、png 只能是 ArrayBuffer 或 null——格式之外的一概不认。
 */
export function creativePNGMessageParse(data: unknown, token: string): ArrayBuffer | null | undefined {
    if (!data || typeof data !== 'object') return undefined;
    const msg = data as { type?: unknown; token?: unknown; png?: unknown };
    if (msg.type !== CREATIVE_PNG_MESSAGE_TYPE) return undefined;
    if (typeof token !== 'string' || token.length < 16 || msg.token !== token) return undefined;
    if (msg.png === null) return null;
    if (msg.png instanceof ArrayBuffer && msg.png.byteLength > 0) return msg.png;
    return undefined;
}

/** 每次栅格化的一次性令牌：128 位随机，框里的不可信脚本猜不到。 */
export function creativePNGToken(): string {
    const buf = new Uint8Array(16);
    crypto.getRandomValues(buf);
    return Array.from(buf, (b) => b.toString(16).padStart(2, '0')).join('');
}

export const CREATIVE_EFFORT_OPTIONS: readonly { value: CreativeReasoningEffort; label: string }[] = [
    { value: 'off', label: '关闭' }, { value: 'low', label: '低' }, { value: 'medium', label: '中' },
    { value: 'high', label: '高（默认）' }, { value: 'xhigh', label: '极高' }, { value: 'max', label: '最高' },
];

export function creativeEffortLabel(effort?: string): string {
    const labels: Record<string, string> = { off: '关思考', low: '低思考', medium: '中思考', high: '高思考', xhigh: '极高思考', max: '最高思考', enabled: '开启（不分档）', minimal: '最低思考', unsupported: '不支持' };
    return effort && Object.hasOwn(labels, effort) ? labels[effort] : '';
}

export function creativeEffortMetaText(effort?: string, effective?: string): string {
    const requested = creativeEffortLabel(effort);
    if (!requested || !effective || effective === effort) return requested;
    if (effective === 'unsupported') return `${requested}（模型不支持）`;
    const budget = /^budget:(\d{1,8})$/.exec(effective);
    if (budget) return `${requested}（预算 ${Number(budget[1]).toLocaleString('en-US')} token）`;
    const label = creativeEffortLabel(effective);
    return label ? `${requested}→${label}` : requested;
}
export function creativeMeta(item: Pick<CreativeItem, 'duration_ms' | 'output_tokens' | 'input_tokens' | 'reasoning_effort' | 'effective_reasoning_effort' | 'reasoning_tokens'>): string {
    const parts: string[] = [];
    if (item.duration_ms > 0) parts.push(`${Math.max(1, Math.round(item.duration_ms / 1000))} 秒`);
    const tokens = (item.output_tokens ?? 0) + (item.input_tokens ?? 0);
    if (tokens > 0) parts.push(`${tokens.toLocaleString('en-US')} token`);
    const effort = creativeEffortMetaText(item.reasoning_effort, item.effective_reasoning_effort);
    if (effort) parts.push(effort);
    if (typeof item.reasoning_tokens === 'number') parts.push(`思考 ${item.reasoning_tokens.toLocaleString('en-US')}`);
    return parts.join(' · ');
}

/** 没出成图时卡片上那句话。失败原因优先用后端给的 item.error（真因），没给才回落通用文案。 */
export function creativeFailureText(item: Pick<CreativeItem, 'status' | 'error' | 'kind'>): string {
    switch (item.status) {
        case 'pending':
            return '排队中…';
        case 'running':
            return '正在出图…';
        case 'timeout':
            return item.error || '超时了';
        case 'invalid':
            // 后端会说清楚为什么（回复是空的 / 没返回合法的 SVG/HTML / 图太大…），照实显示。
            return item.error || (item.kind === 'html' ? '没返回能用的 HTML' : '没返回合法 SVG');
        case 'failed':
            return item.error ? `没出成：${item.error}` : '没出成';
        default:
            return '';
    }
}

/* ---------------------------- SVG 自动存 PNG ---------------------------- */

/** 这张图有没有自动存的 PNG（列表只带 png_size，字节另取）。 */
export function creativeHasPNG(item: Pick<CreativeItem, 'png_size'>): boolean {
    return (item.png_size ?? 0) > 0;
}

/** 要不要给这张图自动截 PNG：出完、是 SVG、有内容、还没有 PNG。 */
export function creativePNGCandidate(item: Pick<CreativeItem, 'status' | 'format' | 'content' | 'png_size'>): boolean {
    return item.status === 'done' && item.format === 'svg' && item.content !== '' && !creativeHasPNG(item);
}

/** 下载时用的文件名，与后端 Content-Disposition 里的名字一致。 */
export function creativePNGFileName(item: Pick<CreativeItem, 'id'>): string {
    return `creative-${item.id}.png`;
}

/**
 * 从 SVG 里读出「这张图本来的尺寸」：优先 <svg> 的 width/height 属性（px 数字），
 * 退回 viewBox 的宽高。都读不出返回 null（栅格化时退回默认尺寸）。
 * 百分比 / em / 负数 / 0 一律不算数。
 */
export function creativeSVGIntrinsicSize(content: string): { width: number; height: number } | null {
    const open = /<svg\b[^>]*>/i.exec(content);
    if (!open) return null;
    const attrs = open[0];
    const px = (name: string): number | null => {
        const m = new RegExp(`(?:^|\\s)${name}\\s*=\\s*["']([^"']*)["']`, 'i').exec(attrs);
        const raw = (m?.[1] ?? '').trim().replace(/px$/i, '');
        if (!/^\d+(\.\d+)?$/.test(raw)) return null;
        const n = Number(raw);
        return n > 0 ? n : null;
    };
    const w = px('width');
    const h = px('height');
    if (w !== null && h !== null) return { width: w, height: h };
    const vb = /(?:^|\s)viewBox\s*=\s*["']([^"']*)["']/i.exec(attrs);
    if (vb) {
        const parts = vb[1].trim().split(/[\s,]+/).map(Number);
        if (parts.length === 4 && parts.every((n) => Number.isFinite(n)) && parts[2] > 0 && parts[3] > 0) {
            return { width: parts[2], height: parts[3] };
        }
    }
    // 只有一边时按 1:1 补另一边（浏览器对缺尺寸的 SVG 也这么猜）。
    if (w !== null) return { width: w, height: w };
    if (h !== null) return { width: h, height: h };
    return null;
}

/**
 * 栅格化目标尺寸：长边夹在 [512, 2048]，短边按比例；读不出尺寸时用 1024×768。
 * 下限避免小图存出缩略图，上限避免超大 SVG 存出几十 MB 的 PNG。
 */
export function creativePNGRasterSize(intrinsic: { width: number; height: number } | null): { width: number; height: number } {
    let width = intrinsic?.width ?? 0;
    let height = intrinsic?.height ?? 0;
    if (!(width > 0) || !(height > 0)) {
        width = 1024;
        height = 768;
    }
    const long = Math.max(width, height);
    const scale = long < 512 ? 512 / long : long > 2048 ? 2048 / long : 1;
    return { width: Math.max(1, Math.round(width * scale)), height: Math.max(1, Math.round(height * scale)) };
}
