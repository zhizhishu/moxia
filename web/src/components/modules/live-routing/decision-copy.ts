import type { RoutingTrace, RoutingTry } from '@/api/endpoints/routing/types';

/**
 * 舞台与说明文案的纯函数层。文案键都取自 liveRouting 冻结表（next-intl
 * useTranslations('liveRouting') 的作用域，键名不带命名空间前缀），
 * 这里只组装键和插值，不写死任何一句话。
 */
export type Translate = (key: string, values?: Record<string, string | number>) => string;

export type DecisionKind = 'why' | 'ok' | 'bad' | 'wait' | 'aside';

export interface DecisionStep {
    kind: DecisionKind;
    text: string;
}

export interface ChannelHealth {
    channelId: number;
    channelName: string;
    channelType: number;
    models: string[];
    okCount: number;
    errCount: number;
    status: 'healthy' | 'cooldown' | 'tripped' | 'idle';
    cooldownMs: number;
    lastSeenAt: string;
}

const EMAIL = /[\w.+-]+@[\w-]+(?:\.[\w-]+)+/g;
const IPV4 = /\b\d{1,3}(?:\.\d{1,3}){3}\b/g;
const LONG_TOKEN = /\b[A-Za-z0-9_-]{12,}\b/g;

/** 遮掉文本里的邮箱、IP 与长令牌（人名由 callerTitleOf 负责），没东西可遮就原样返回。 */
export function maskText(text: string): string {
    const raw = (text ?? '').trim();
    if (!raw) return '';
    return raw
        .replace(EMAIL, (match) => `${match.slice(0, 1)}***`)
        .replace(IPV4, '***.***.***.***')
        .replace(LONG_TOKEN, (match) => `${match.slice(0, 1)}***`);
}

const maskName = (name: string): string => {
    const trimmed = (name ?? '').trim();
    return trimmed ? `${Array.from(trimmed)[0]}***` : '';
};

/** 调用方在舞台上的身份键：同一用户的不同 key 分开站台，无身份时按会话/来源兜底。 */
export function callerKeyOf(trace: RoutingTrace): string {
    if (typeof trace.api_key_id === 'number' && trace.api_key_id > 0) return `key:${trace.api_key_id}`;
    if (typeof trace.user_id === 'number' && trace.user_id > 0) return `user:${trace.user_id}`;
    return `anon:${trace.session_key || trace.client_ip || trace.client_label || 'unknown'}`;
}

/** 调用方标题：用户名（mask 时只留首字），有 key 名时挂在后面。 */
export function callerTitleOf(trace: RoutingTrace, mask: boolean, unknownUser: string): string {
    const name = trace.user_name || unknownUser;
    const key = trace.api_key_name || '';
    if (mask) return [maskName(name), key ? maskName(key) : ''].filter(Boolean).join(' · ');
    return key ? `${name} · ${key}` : name;
}

/** 调用方副标题：客户端来源 + 模型 + 思考档位，mask 时来源与模型都过遮罩。 */
export function callerSubtitleOf(trace: RoutingTrace, mask: boolean): string {
    const client = trace.client_label || trace.client_ip || '';
    const parts = [client ? (mask ? maskText(client) : client) : '', trace.model || ''];
    if (trace.reasoning_effort) parts.push(trace.reasoning_effort);
    return parts.filter(Boolean).join(' · ');
}

/** 字节数：0 也返回可读的 "0 B"，不进负数。 */
export function formatBytes(bytes: number): string {
    if (!Number.isFinite(bytes) || bytes <= 0) return '0 B';
    const units = ['B', 'KB', 'MB', 'GB', 'TB'];
    let value = bytes;
    let unit = 0;
    while (value >= 1024 && unit < units.length - 1) {
        value /= 1024;
        unit += 1;
    }
    const digits = unit === 0 || value >= 100 ? 0 : 1;
    return `${value.toFixed(digits)} ${units[unit]}`;
}

/** 毫秒耗时：1s 内给 ms，1min 内给秒，再往上给分秒。 */
export function formatDurationMs(ms: number): string {
    if (!Number.isFinite(ms) || ms <= 0) return '0ms';
    if (ms < 1000) return `${Math.round(ms)}ms`;
    if (ms < 60000) return `${(ms / 1000).toFixed(ms < 10000 ? 2 : 1)}s`;
    const minutes = Math.floor(ms / 60000);
    return `${minutes}m ${Math.round((ms % 60000) / 1000)}s`;
}

/** 美元金额：小额保留到 4 位，避免整列都是 $0.00。 */
export function formatCostUsd(cost: number): string {
    if (!Number.isFinite(cost) || cost <= 0) return '$0';
    if (cost < 0.01) return `$${cost.toFixed(4)}`;
    if (cost < 1) return `$${cost.toFixed(3)}`;
    return `$${cost.toFixed(2)}`;
}

/** 相对时间的时长部分（配合 liveRouting.ago 的 {dur} 插值）；入参是毫秒。 */
export function formatRelativeSec(ms: number): string {
    const seconds = Math.max(0, Math.round((Number.isFinite(ms) ? ms : 0) / 1000));
    if (seconds < 60) return `${seconds}s`;
    const minutes = Math.floor(seconds / 60);
    if (minutes < 60) return `${minutes}m`;
    const hours = Math.floor(minutes / 60);
    if (hours < 24) return `${hours}h ${minutes % 60}m`;
    return `${Math.floor(hours / 24)}d ${hours % 24}h`;
}

/**
 * 缓存读占比 × 本次 cost 的保守估算，只用来决定要不要飘币：cost 未计价、
 * 没有缓存读、或计费 token 全为 0 时给 0。它不是任何供应商的真实价目，别当账单。
 */
export function estimateCacheSavings(trace: RoutingTrace): number {
    const cost = trace.cost ?? 0;
    const cacheRead = trace.cache_read_tokens ?? 0;
    if (!(cost > 0) || !(cacheRead > 0)) return 0;
    const billed = (trace.input_tokens ?? 0) + (trace.output_tokens ?? 0) + cacheRead + (trace.cache_write_tokens ?? 0);
    if (!(billed > 0)) return 0;
    return Math.max(0, (cost * cacheRead) / billed);
}

/** 路由策略的冻结键；认不出的模式退回 strategyDefault，且没有描述键（descKey 为空串）。 */
export function strategyKeys(routeMode?: string): { labelKey: string; descKey: string } {
    const mode = (routeMode ?? '').toLowerCase().replace(/[^a-z]/g, '');
    if (mode === 'fillfirst') return { labelKey: 'strategyFillFirst', descKey: 'strategyDescFillFirst' };
    if (mode === 'spread') return { labelKey: 'strategySpread', descKey: 'strategyDescSpread' };
    if (mode === 'spreadtiered' || mode === 'tieredspread') {
        return { labelKey: 'strategySpreadTiered', descKey: 'strategyDescSpreadTiered' };
    }
    if (mode === 'plan' || mode === 'byplan') return { labelKey: 'strategyPlan', descKey: 'strategyDescPlan' };
    return { labelKey: 'strategyDefault', descKey: '' };
}

function skippedLabel(status: string) {
    if (status === 'circuit_open') return 'circuitOpenStatus';
    if (status === 'resting') return 'restingStatus';
    if (status === 'risk_stop') return 'riskStopStatus';
    return status === 'skipped' ? 'skippedStatus' : '';
}

/** 成功判定优先看后端状态，再看 HTTP 码；都没有时以无报错兜底。 */
function trySucceeded(attempt: RoutingTry): boolean {
    if (attempt.status === 'success') return true;
    if (attempt.status === 'error' || skippedLabel(attempt.status)) return false;
    if (typeof attempt.http_status === 'number' && attempt.http_status > 0) {
        return attempt.http_status >= 200 && attempt.http_status < 300;
    }
    return !attempt.error_msg;
}

function tryStatusText(attempt: RoutingTry): string {
    if (typeof attempt.http_status === 'number') return String(attempt.http_status);
    return attempt.status ? String(attempt.status) : '-';
}

function looksCanceled(trace: RoutingTrace): boolean {
    return typeof trace.status === 'string' && /cancel/i.test(trace.status);
}

function channelNameOf(trace: RoutingTrace, channelId: number): string {
    const fromTry = (trace.tries ?? []).find((attempt) => attempt.channel_id === channelId)?.channel_name;
    if (fromTry) return fromTry;
    const fromCandidate = (trace.candidates ?? []).find((candidate) => candidate.channel_id === channelId)?.channel_name;
    return fromCandidate || `#${channelId}`;
}

function modelOf(attempt: RoutingTry | undefined, trace: RoutingTrace): string {
    return attempt?.upstream_model || trace.served_model || trace.model;
}

/** 请求故事：为什么这么路由、试过谁、错在哪、最后谁答的；同文只留一条。 */
export function buildDecisionSteps(trace: RoutingTrace, t: Translate, mask: boolean): DecisionStep[] {
    const steps: DecisionStep[] = [];
    const push = (kind: DecisionKind, text: string) => {
        if (text && !steps.some((step) => step.text === text)) steps.push({ kind, text });
    };
    const caller = callerTitleOf(trace, mask, t('unknownUser'));
    push('why', t('storyStepRequest', { caller, model: trace.model, endpoint: trace.endpoint || '-' }));
    if (trace.status === 'blocked') {
        push('aside', t('blockedStatus'));
        return steps;
    }
    const strategy = strategyKeys(trace.route_mode);
    const plan = trace.access_plan_name || trace.group_name || '';
    if (plan || trace.route_mode) {
        push('aside', t('storyStepPlan', { plan: plan || '-', strategy: t(strategy.labelKey) }));
    }
    const tries = trace.tries ?? [];
    const currentChannel = tries.length ? channelNameOf(trace, tries[tries.length - 1].channel_id) : '';
    if (trace.sticky_hit && currentChannel) push('aside', t('storyStepStickyHit', { channel: currentChannel }));
    const candidates = trace.candidates ?? [];
    if (candidates.length) {
        push('aside', t('storyStepCandidates', { count: candidates.length, first: candidates[0].channel_name }));
    }
    for (const candidate of candidates) {
        if (candidate.skip_reason) {
            const key = skippedLabel(candidate.skip_reason);
            push('aside', t('storyStepTrySkipped', { channel: candidate.channel_name, reason: key ? t(key) : candidate.skip_reason }));
        }
    }
    tries.forEach((attempt) => {
        const channel = attempt.channel_name || `#${attempt.channel_id}`;
        const skipped = skippedLabel(attempt.status);
        if (skipped) {
            push('aside', t('storyStepTrySkipped', { channel, reason: t(skipped) }));
        } else if (!attempt.done) {
            push('wait', t('storyStepTryRunning', { channel, model: modelOf(attempt, trace) }));
        } else if (trySucceeded(attempt)) {
            push('ok', t('storyStepTryOk', {
                channel,
                model: modelOf(attempt, trace),
                ms: formatDurationMs(attempt.latency_ms ?? 0),
            }));
        } else {
            const error = attempt.error_msg ? (mask ? maskText(attempt.error_msg) : attempt.error_msg) : '-';
            push('bad', t('storyStepTryErr', { channel, status: tryStatusText(attempt), error }));
        }
    });
    if (looksCanceled(trace)) push('aside', t('storyStepCanceled', { caller }));
    const retries = Math.max(0, tries.filter((attempt) => !skippedLabel(attempt.status)).length - 1);
    if (retries > 0) push('aside', t('retryBadge', { count: retries }));
    const tokens = (trace.input_tokens ?? 0) + (trace.output_tokens ?? 0);
    if (tokens > 0) {
        push('aside', `${t('ctxInputTokens')} ${trace.input_tokens ?? 0} · ${t('ctxOutputTokens')} ${trace.output_tokens ?? 0}`);
    }
    const cache = (trace.cache_read_tokens ?? 0) + (trace.cache_write_tokens ?? 0);
    if (cache > 0) {
        push('aside', `${t('ctxCacheRead')} ${trace.cache_read_tokens ?? 0} · ${t('ctxCacheWrite')} ${trace.cache_write_tokens ?? 0}`);
    }
    return steps;
}

/** 舞台脚下的一句话：失败/取消 > 粘性命中 > 回退 > 已答 > 正在试 > 刚路由。 */
export function buildCaptionSummary(trace: RoutingTrace, t: Translate, mask: boolean): string {
    const tries = trace.tries ?? [];
    if (trace.status === 'blocked') return t('blockedStatus');
    const last = tries[tries.length - 1];
    const skipped = last && skippedLabel(last.status);
    if (skipped) return t(skipped);
    const caller = callerTitleOf(trace, mask, t('unknownUser'));
    if (looksCanceled(trace)) return t('capCanceled', { caller });
    const failed = [...tries].reverse().find((attempt) => attempt.done && !skippedLabel(attempt.status) && !trySucceeded(attempt));
    if (failed && (!last || !trySucceeded(last))) {
        const channel = failed.channel_name || `#${failed.channel_id}`;
        const error = failed.error_msg ? (mask ? maskText(failed.error_msg) : failed.error_msg) : tryStatusText(failed);
        return t('capFailed', { channel, error });
    }
    if (trace.sticky_hit && tries.length) {
        return t('capSticky', { channel: channelNameOf(trace, tries[tries.length - 1].channel_id) });
    }
    if (last && trySucceeded(last)) {
        const channel = last.channel_name || `#${last.channel_id}`;
        const model = modelOf(last, trace);
        if (failed) {
            const from = failed.channel_name || `#${failed.channel_id}`;
            const error = failed.error_msg ? (mask ? maskText(failed.error_msg) : failed.error_msg) : tryStatusText(failed);
            return t('capFailover', { channel: from, error });
        }
        return t('capAnswered', { channel, model });
    }
    if (last && !last.done) {
        return t('capPicked', { channel: last.channel_name || `#${last.channel_id}`, model: modelOf(last, trace) });
    }
    return t('capRouting', { caller, model: trace.model });
}

/**
 * 渠道健康：按 trace id 升序回放（新迹盖旧迹），同一条 trace 的每次尝试只计一次；
 * 冷却/熔断取最新一条候选的现场，计数留在整段时间窗里。
 */
export function buildChannelHealthList(routes: RoutingTrace[]): ChannelHealth[] {
    interface Acc extends ChannelHealth {
        newestId: number;
        tripped: boolean;
        modelSet: Set<string>;
        touched: boolean;
    }
    const now = Date.now();
    const byChannel = new Map<number, Acc>();
    const counted = new Set<string>();
    const ensure = (channelId: number, channelName: string, channelType: number): Acc => {
        const found = byChannel.get(channelId);
        if (found) {
            if (channelName && found.channelName.startsWith('#')) found.channelName = channelName;
            if (channelType && !found.channelType) found.channelType = channelType;
            return found;
        }
        const fresh: Acc = {
            channelId,
            channelName: channelName || `#${channelId}`,
            channelType,
            models: [],
            okCount: 0,
            errCount: 0,
            status: 'idle',
            cooldownMs: 0,
            lastSeenAt: '',
            newestId: -1,
            tripped: false,
            modelSet: new Set<string>(),
            touched: false,
        };
        byChannel.set(channelId, fresh);
        return fresh;
    };
    const routesAsc = [...routes].sort((a, b) => a.id - b.id);
    for (const trace of routesAsc) {
        const seenAt = trace.finished_at || trace.started_at || '';
        (trace.candidates ?? []).forEach((candidate) => {
            const acc = ensure(candidate.channel_id, candidate.channel_name, candidate.channel_type);
            if (trace.id < acc.newestId) return;
            acc.newestId = trace.id;
            if (candidate.upstream_model) acc.modelSet.add(candidate.upstream_model);
            if (candidate.channel_name) acc.channelName = candidate.channel_name;
            if (candidate.channel_type) acc.channelType = candidate.channel_type;
            acc.tripped = candidate.tripped === true;
            acc.cooldownMs = candidate.cooldown_ms ?? 0;
            if (candidate.cooldown_until) {
                const until = new Date(candidate.cooldown_until).getTime();
                if (Number.isFinite(until) && until > now) acc.cooldownMs = Math.max(acc.cooldownMs, until - now);
            }
            if (seenAt) acc.lastSeenAt = seenAt;
        });
        (trace.tries ?? []).forEach((attempt, index) => {
            const acc = ensure(attempt.channel_id, attempt.channel_name || '', attempt.channel_type ?? 0);
            const dedupeKey = `${trace.id}:${index}`;
            if (counted.has(dedupeKey)) return;
            counted.add(dedupeKey);
            if (attempt.channel_name) acc.channelName = attempt.channel_name;
            if (attempt.upstream_model) acc.modelSet.add(attempt.upstream_model);
            if (attempt.done && !skippedLabel(attempt.status)) {
                acc.touched = true;
                if (trySucceeded(attempt)) acc.okCount += 1;
                else acc.errCount += 1;
            }
            if (seenAt) acc.lastSeenAt = seenAt;
        });
    }
    return [...byChannel.values()].map((acc) => ({
        channelId: acc.channelId,
        channelName: acc.channelName,
        channelType: acc.channelType,
        models: [...acc.modelSet].slice(0, 3),
        okCount: acc.okCount,
        errCount: acc.errCount,
        status: acc.tripped ? 'tripped' : acc.cooldownMs > 0 ? 'cooldown' : acc.touched ? 'healthy' : 'idle',
        cooldownMs: acc.cooldownMs,
        lastSeenAt: acc.lastSeenAt,
    }));
}
