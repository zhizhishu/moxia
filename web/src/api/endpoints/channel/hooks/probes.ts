import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { apiClient, API_BASE_URL } from '../client';
import { logger } from '@/lib/logger';
import { apiCredentialsMode, authHeaders } from '../../../client';
import { useAuthStore } from './user';
import { getAPIMessage } from './import-csv';
/** One open or half-open breaker entry of a channel (key × model, optionally endpoint/capability). */
export interface ChannelCircuitEntry {
    key_id: number;
    model: string;
    endpoint?: string;
    capability?: string;
    state: 'open' | 'half_open' | 'held';
    remaining_seconds: number;
    consecutive_failures: number;
    trip_count: number;
    reason?: string;
    /**
     * 主动探测（P3）对这一行的安排。后端在原来的数组元素上**追加**这个对象，
     * 数组形状不变；旧后端不给就是 undefined（界面按「没有探测信息」处理，不编状态）。
     * state 取值由后端定义（scheduled / probing / wait_upstream / skipped 等），
     * 前端只认得几个已知值，其余原样露出而不是吞掉。
     */
    probe?: ChannelProbeState;
}

/** 一条探测安排：state 给结论，next_in_seconds 给「再过多久探」。 */
export type ChannelProbeState = {
    state: string;
    next_in_seconds: number;
    /** 仅 wait_upstream（上游给了 Retry-After）时有意义：还要等多少秒。 */
    remaining_seconds?: number;
};

/** 探测计数四件套（全站 / 单渠道共用一套形状）。 */
export type ChannelProbeTotals = {
    used: number;
    cap: number;
    recovered: number;
    failed: number;
    skipped: number;
};

/** GET /api/v1/channel/probes/:id —— 单渠道当日用量 + 最近探测历史。 */
export type ChannelProbeDetail = {
    channel_id: number;
    day: string;
    totals: ChannelProbeTotals;
    global_totals: ChannelProbeTotals;
    history: ChannelProbeHistoryEntry[];
};

/**
 * 一条探测历史。timestamp 后端可能给 Unix 秒，也可能给已格式化的时间串，
 * 前端两种都接受（见 components/modules/channel/probe-format.ts）。
 */
export type ChannelProbeHistoryEntry = {
    timestamp: number | string;
    model: string;
    key_id: number;
    prompt: string;
    answer: string;
    duration_ms: number;
    result: string;
};

/** GET /api/v1/channel/probe-stats —— 全站当日用量 + 每个渠道的用量。 */
export type ChannelProbeStats = {
    day: string;
    totals: ChannelProbeTotals;
    channels: Array<ChannelProbeTotals & { channel_id: number }>;
};

/** POST /api/v1/channel/probe 的入参与回执。 */
export type ChannelProbeRequest = { id: number; key_id: number; model: string; endpoint?: string; capability?: string };
export type ChannelProbeResult = ChannelProbeState;

/** 唯一「真的被接受」的 state（见 handlers/circuit_probe.go 的 startChannelProbe）。 */
export const PROBE_STATE_SCHEDULED = 'scheduled';

/** 被拒绝时后端仍会给结论：挂在 Error 上，界面才能说“上游要再等 N 秒”。 */
export type ChannelProbeError = Error & { probe?: ChannelProbeState };

export function useChannelCircuits(channelId: number, enabled = true) {
    return useQuery({
        queryKey: ['channels', 'circuits', channelId],
        queryFn: async () => {
            return apiClient.get<ChannelCircuitEntry[]>(`/api/v1/channel/circuits/${channelId}`);
        },
        enabled: enabled && channelId > 0,
        refetchInterval: 10000,
    });
}

/**
 * 渠道「本分钟」实时 RPM 读数：键是渠道 id 的字符串形式（后端给 {"1": 12}）。
 */
export type ChannelRPMs = Record<string, number>;

/**
 * 批量拉渠道「本分钟」成功请求数（对齐 sub2api 账号页的 current_rpm）。
 *
 * 后端口径是渠道闸门的整分钟桶、只数成功（见 internal/relay/balancer/channel_gate.go）：
 * 这是个「此刻读数」而不是统计汇总，分钟一翻就归零，所以失败/被拒的请求不会让它涨。
 * 5 秒刷一次；refetchIntervalInBackground 显式保持 false——页面不可见时不轮询，
 * 别为一个给人看的实时数字白刷后端。
 */
export function useChannelRPMs(ids: number[], enabled = true) {
    const normalized = Array.from(new Set(ids.filter((id) => Number.isFinite(id) && id > 0)))
        .sort((a, b) => a - b);
    const idParam = normalized.join(',');
    return useQuery({
        queryKey: ['channels', 'rpm', idParam],
        queryFn: async () => {
            return apiClient.get<ChannelRPMs>('/api/v1/channel/rpm', { ids: idParam });
        },
        enabled: enabled && normalized.length > 0,
        refetchInterval: 5000,
        refetchIntervalInBackground: false,
        // 比轮询间隔略短：窗口重新聚焦时不必为了一个 5 秒前的数字再打一枪。
        staleTime: 4000,
    });
}

/** 从批量读数里取一个渠道的本分钟成功数（没拉到 / 值非法就是 0）。 */
export function channelRPMOf(data: ChannelRPMs | undefined, channelId: number): number {
    if (!data || !Number.isFinite(channelId) || channelId <= 0) return 0;
    const value = data[String(channelId)];
    return typeof value === 'number' && Number.isFinite(value) && value > 0 ? value : 0;
}

/** 单渠道当日探测用量与最近探测历史。探测全局关着时也照常拉（页面要显示“已关闭”）。 */
export function useChannelProbes(channelId: number, enabled = true) {
    return useQuery({
        queryKey: ['channels', 'probes', channelId],
        queryFn: async () => {
            return apiClient.get<ChannelProbeDetail>(`/api/v1/channel/probes/${channelId}`);
        },
        enabled: enabled && channelId > 0,
        refetchInterval: 30000,
    });
}

/** 全站探测用量 + 每渠道用量（设置页的「今日已用」和渠道卡片的「今日 X / Y」共用）。 */
export function useProbeStats(enabled = true) {
    return useQuery({
        queryKey: ['channels', 'probe-stats'],
        queryFn: async () => {
            return apiClient.get<ChannelProbeStats>('/api/v1/channel/probe-stats');
        },
        enabled,
        refetchInterval: 30000,
    });
}

/**
 * 手动探测一个 key×模型。
 *
 * 不用 apiClient，而且不拿 HTTP 状态码当结论，两个原因：
 *   1. 后端把「现在不能探」当正常回答：200 + {state, next_in_seconds, remaining_seconds}
 *      （见 internal/server/handlers/circuit_probe.go 的 respondChannelProbeRejection）。
 *      只看 res.ok 会把一个被拒的探测当成功报给用户。
 *   2. apiClient 报错只留 message，remaining_seconds 会丢。这里把结构体贴在 Error 上，
 *      界面才能说「上游还要再等 N 秒」。
 *
 * 真正的接受只有一个：state === 'scheduled'。其余 state（wait_upstream / disabled /
 * stopped / not_probed_media / skipped_traffic）都是「没探」，一律走 onError 分支。
 */
export function useRunChannelProbe() {
    const queryClient = useQueryClient();

    return useMutation({
        mutationFn: async (data: ChannelProbeRequest): Promise<ChannelProbeResult> => {
            const headers = authHeaders(useAuthStore.getState());
            headers.set('Content-Type', 'application/json');
            const res = await fetch(`${API_BASE_URL}/api/v1/channel/probe`, {
                method: 'POST',
                credentials: apiCredentialsMode(),
                headers,
                body: JSON.stringify(data),
            });
            const contentType = res.headers.get('content-type') || '';
            const payload = contentType.includes('application/json') ? await res.json() : await res.text();
            const body = (payload && typeof payload === 'object' && 'data' in payload)
                ? (payload as { data?: unknown }).data
                : payload;
            const probe = (body && typeof body === 'object' && typeof (body as ChannelProbeState).state === 'string')
                ? body as ChannelProbeState
                : undefined;
            const accepted = res.ok && probe?.state === PROBE_STATE_SCHEDULED;
            if (!accepted) {
                const message = getAPIMessage(payload)
                    ?? (typeof payload === 'string' ? payload : res.statusText);
                const error = new Error(message || 'probe not accepted') as ChannelProbeError;
                if (probe) error.probe = probe;
                throw error;
            }
            return probe as ChannelProbeResult;
        },
        onSettled: (_data, _error, variables) => {
            queryClient.invalidateQueries({ queryKey: ['channels', 'circuits', variables.id] });
            queryClient.invalidateQueries({ queryKey: ['channels', 'probes', variables.id] });
            queryClient.invalidateQueries({ queryKey: ['channels', 'probe-stats'] });
        },
        onError: (error) => {
            logger.error('手动探测失败:', error);
        },
    });
}

/** Leave key_id and model out to reset the whole channel; set either to narrow the reset. */
export function useResetChannelCircuit() {
    const queryClient = useQueryClient();

    return useMutation({
        mutationFn: async (data: { id: number; key_id?: number; model?: string }) => {
            return apiClient.post<{ cleared: number } | null>('/api/v1/channel/reset-circuit', data);
        },
        onSuccess: (_data, variables) => {
            queryClient.invalidateQueries({ queryKey: ['channels', 'list'] });
            queryClient.invalidateQueries({ queryKey: ['channels', 'circuits', variables.id] });
        },
    });
}
