// 实时状态（SSE 增量 / 快照）的纯合并、分区与过期规则。
//
// 不依赖 React / 浏览器 / React Query：node --test 直接加载这份真模块
// （tests/log-live-feed.test.cjs），hook 只负责执行这里的输出。
//
// 为什么要单独一层：合并规则以前埋在任何测试都碰不到的 hook 闭包里，于是
//   1) 同一轮里后到的旧进度（更小的 token 数）会把新值覆盖掉；
//   2) 终态之后的迟到帧能把行改回 running；
//   3) 前端自己按「终态 5 分钟 / 运行 10 分钟」淘汰，跟服务端的 30–60s 保留期对不上——
//      刚结束的请求还该在，长跑的请求却被本地删了。
// 现在这三件事都有唯一的纯函数实现，且能被 node 直接压用例。

import type { RequestState } from './types';

/** 进度来源的强弱：上游流内实报 > 本地估算 > 未知（未知不能把已知值抹掉）。 */
const OUTPUT_SOURCE_RANK = { '': 0, estimated: 1, upstream_partial: 2 } as const;
const sourceRank = (source: RequestState['output_token_source']): number => OUTPUT_SOURCE_RANK[source ?? ''] ?? 0;

/** 后端没给 expires_at 时的兜底保留期（= relay_live_finished_retention_seconds 默认 45s）。 */
export const FINISHED_RETENTION_FALLBACK_MS = 45_000;

/** 服务端会把「审查拦截」也算终态；TS 的联合类型曾经漏掉它，导致行落到 unknown 分支。 */
export const FINISHED_STATUSES = ['success', 'failed', 'blocked', 'canceled'] as const;

export function isFinishedState(state: RequestState): boolean {
    return state.status !== 'running';
}

function timeOf(value: string | undefined): number {
    if (!value) return Number.NaN;
    const parsed = new Date(value).getTime();
    return Number.isFinite(parsed) ? parsed : Number.NaN;
}

/**
 * 进度字段的合并：同一来源内 token 只增不减，来源一旦升级（估算 → 上游实报）就按新来源的
 * 数值显示（允许向下修正），首字一旦有值就不再被抹掉。
 * 服务端已经做了服务端侧的合并（终态覆盖、每请求 1s 窗口），这里防的是**网络乱序**
 * （旧帧晚到）——UI 不能因为一帧迟到的旧进度从 120 tokens 掉回 40。
 */
function withMonotonicProgress(current: RequestState, incoming: RequestState): RequestState {
    const currentTokens = current.output_tokens ?? 0;
    const incomingTokens = incoming.output_tokens ?? 0;
    const currentSource = current.output_token_source;
    const incomingSource = incoming.output_token_source;
    // 来源优先：上游流内实报（upstream_partial）永远压过本地估算，哪怕数值更小——
    // 估算可能虚高，等服务端给了权威数就该按权威数显示（G2：允许「向下修正」）。
    const incomingWins = sourceRank(incomingSource) > sourceRank(currentSource)
        || (sourceRank(incomingSource) === sourceRank(currentSource) && incomingTokens > currentTokens);
    const tokens = incomingWins ? incomingTokens : currentTokens;
    const source = incomingWins ? (incomingSource ?? currentSource) : currentSource;
    const firstOutputMs = incoming.first_output_ms ?? current.first_output_ms;
    const merged: RequestState = { ...incoming };
    if (tokens > 0) merged.output_tokens = tokens;
    else delete merged.output_tokens;
    if (source) merged.output_token_source = source;
    else delete merged.output_token_source;
    if (firstOutputMs !== undefined) merged.first_output_ms = firstOutputMs;
    return merged;
}

/**
 * 合并同一请求的两帧。
 *
 * 顺序：终态优先（且终态之间不改写结论）→ 轮次大者优先 → 同一轮内进度单向合并。
 * 终态回到 running 是绝不允许的：那意味着 UI 会把一条已经结束的请求重新挂回「在途」。
 */
export function mergeRequestState(current: RequestState, incoming: RequestState): RequestState {
    if (current.row_version !== undefined && incoming.row_version !== undefined) {
        return incoming.row_version > current.row_version ? incoming : current;
    }
    const currentFinished = isFinishedState(current);
    const incomingFinished = isFinishedState(incoming);
    if (currentFinished !== incomingFinished) {
        return incomingFinished ? incoming : current;
    }
    if (currentFinished) {
        // 先到的终态就是结论：重复帧只接受更新的终止细节，状态/错误码不跟着改。
        return current.status === incoming.status ? { ...current, ...incoming } : current;
    }
    const currentAttempts = current.attempts?.length ?? 0;
    const incomingAttempts = incoming.attempts?.length ?? 0;
    // round 对普通用户不下发（undefined）：缺省按 0 比，仍保证「同轮内只做进度单向合并」。
    const currentRound = current.round ?? 0;
    const incomingRound = incoming.round ?? 0;
    if (incomingRound !== currentRound) {
        return incomingRound > currentRound ? incoming : current;
    }
    if (incomingAttempts !== currentAttempts) {
        return incomingAttempts > currentAttempts ? withMonotonicProgress(current, incoming) : current;
    }
    return withMonotonicProgress(current, incoming);
}

/**
 * 按服务端时间淘汰终态行。
 *
 * - 终态：优先用服务端 expires_at（= finished_at + 设置值），缺失时用 finished_at + 45s 兜底；
 * - running：**不按本地时长淘汰**（长请求可能跑十几分钟，服务端说结束才算结束）；
 *   服务端重启/删行带来的残留靠快照合并清掉，而不是靠一个猜出来的 10 分钟。
 */
export function pruneRequestStates(states: RequestState[], nowMs: number): RequestState[] {
    const kept = states.filter((state) => {
        if (!isFinishedState(state)) return true;
        const expiresAt = timeOf(state.expires_at);
        if (Number.isFinite(expiresAt)) return nowMs < expiresAt;
        const finishedAt = timeOf(state.finished_at);
        if (!Number.isFinite(finishedAt)) return true;
        return nowMs < finishedAt + FINISHED_RETENTION_FALLBACK_MS;
    });
    return kept.length === states.length ? states : kept;
}

export interface LiveStateGroups {
    /** 进行中：按开始时间升序（跑得最久的排最前，与「展开看最老那条」的直觉一致）。 */
    active: RequestState[];
    /** 刚结束：按服务端完成时间倒序（最新结束的排最前）。 */
    finished: RequestState[];
}

/** 分区 + 稳定排序。两个分区各自排序，行不会因为对方增删而跳动。 */
export function partitionLiveStates(states: RequestState[]): LiveStateGroups {
    const active: RequestState[] = [];
    const finished: RequestState[] = [];
    for (const state of states) {
        (isFinishedState(state) ? finished : active).push(state);
    }
    active.sort((left, right) => {
        const leftTime = timeOf(left.started_at);
        const rightTime = timeOf(right.started_at);
        if (Number.isFinite(leftTime) && Number.isFinite(rightTime) && leftTime !== rightTime) return leftTime - rightTime;
        return left.id - right.id;
    });
    finished.sort((left, right) => {
        const leftTime = timeOf(left.finished_at);
        const rightTime = timeOf(right.finished_at);
        if (Number.isFinite(leftTime) && Number.isFinite(rightTime) && leftTime !== rightTime) return rightTime - leftTime;
        return right.id - left.id;
    });
    return { active, finished };
}

export type LiveOutputSource = 'estimated' | 'upstream_partial' | 'unavailable';

export interface LiveOutputView {
    /** null = 不可用/未知（不能显示成 0，0 是「已知没有输出」）。 */
    tokens: number | null;
    /** estimated = 本地按文本长度粗估；upstream_partial = 上游在流里自报的累计值。 */
    source: LiveOutputSource;
    /** null = 还没有真实业务输出（首字未到）；心跳不算首字。 */
    firstOutputMs: number | null;
}

/** 把后端的三态进度字段收成 UI 可直接渲染的三态（未知 / 估算 / 上游实报）。 */
export function liveOutputView(state: RequestState): LiveOutputView {
    const source: LiveOutputSource = state.output_token_source === 'upstream_partial'
        ? 'upstream_partial'
        : state.output_token_source === 'estimated' ? 'estimated' : 'unavailable';
    const tokens = source === 'unavailable' ? null : (state.output_tokens ?? 0);
    const firstOutputMs = state.first_output_known ? (state.first_output_ms ?? 0)
        : typeof state.first_output_ms === 'number' && state.first_output_ms > 0 ? state.first_output_ms : null;
    return { tokens, source, firstOutputMs };
}

/**
 * 首字文案的口径（已经结束的请求不许再显示「等待首字」）。
 *
 * - 有值：真实观测到的首字毫秒数；
 * - not_delivered：失败/拦截/取消且从未观测到业务输出——客户端什么也没收到；
 * - unrecorded：成功但没有首字数据（非流式成功不经过流内观测点）——是「未采集」，
 *   不能冒充「未交付」，也不能说还在等；
 * - pending：仅运行中的请求可能在等首字。
 */
export type FirstOutputView =
    | { kind: 'value'; ms: number }
    | { kind: 'pending' }
    | { kind: 'not_delivered' }
    | { kind: 'unrecorded' };

export function firstOutputView(state: RequestState): FirstOutputView {
    const ms = state.first_output_ms ?? 0;
    if (state.first_output_known || ms > 0) return { kind: 'value', ms };
    if (!isFinishedState(state)) return { kind: 'pending' };
    return state.status === 'success' ? { kind: 'unrecorded' } : { kind: 'not_delivered' };
}

export type FinishedStatusKey = 'statusSuccess' | 'statusFailed' | 'statusBlocked' | 'statusCanceled' | 'statusUnknown';

/** 终态 → 文案键。UI 不许把「HTTP 200」当成功，也不许把未知状态刷成失败。 */
export function finishedStatusKey(status: RequestState['status']): FinishedStatusKey {
    switch (status) {
        case 'success': return 'statusSuccess';
        case 'failed': return 'statusFailed';
        case 'blocked': return 'statusBlocked';
        case 'canceled': return 'statusCanceled';
        default: return 'statusUnknown';
    }
}
