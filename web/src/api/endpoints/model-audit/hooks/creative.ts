import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { apiClient, API_BASE_URL, apiCredentialsMode, authHeaders } from '../client';



/* ------------------------------------------------------------------ *
 * 鹈鹕测试：同一道创作题发给几个模型，各交一份 SVG/HTML 并排看。
 * 每张逻辑卡预留一份额度；有界补试与手动重画须分开显示。
 * ------------------------------------------------------------------ */

export type CreativeKind = 'pelican' | 'html' | 'custom';
export type CreativeReasoningEffort = 'off' | 'low' | 'medium' | 'high' | 'xhigh' | 'max';
export type CreativeStatus = 'pending' | 'paused' | 'running' | 'retry_wait' | 'done' | 'invalid' | 'failed' | 'timeout' | 'canceled';

export type CreativeItem = {
    id: number;
    round_id: string;
    generation?: number;
    paused_from?: string;
    retry_count?: number;
    max_retries?: number;
    next_retry_at?: string;
    wait_reason?: string;
    finish_reason?: string;
    artifact_truncated?: boolean;
    raw_storage_truncated?: boolean;
    stop_requested?: boolean;
    dispatch_phase?: string;
    auto_retry_invalid?: boolean;
    attempt_deadline?: string;
    channel_id: number;
    channel_name: string;
    model: string;
    kind: CreativeKind | string;
    prompt: string;
    format: 'svg' | 'html' | '';
    content: string;
    raw: string;
    status: CreativeStatus;
    error: string;
    // 排队位置：只对 pending 有值（1 = 下一个就轮到它），由后端每次读列表时算，
    // 不落库；running/终态的行没有这个键（老后端也没有，前端按缺字段处理）。
    queue_position?: number;
    duration_ms: number;
    input_tokens: number;
    output_tokens: number;
    reasoning_tokens?: number | null;
    reasoning_effort?: string;
    effective_reasoning_effort?: string;
    pinned: boolean;
    // 自动存的 PNG：列表只带字节数（0 = 还没有），字节要下载时另取。
    png_size: number;
    created_at: string;
    finished_at?: string;
};

export type CreativeRound = {
    reasoning_effort?: string;
    round_id: string;
    kind: CreativeKind | string;
    prompt: string;
    created_at: string;
    total: number;
    active: number;
    pinned: number;
};

export type CreativeTarget = { channel_id: number; model: string };

export function useCreativeRounds(limit = 30) {
    // retry: false：失败了就立刻把错误态交给页面（鹈鹕页自己给「重试」按钮），
    // 不在后台反复重试刷屏。
    return useQuery({
        queryKey: ['model-audit', 'creative', 'rounds', limit],
        queryFn: async () => apiClient.get<CreativeRound[]>(`/api/v1/model-audit/creative/rounds?limit=${limit}`),
        staleTime: 5_000,
        retry: false,
        refetchInterval: false,
    });
}

export function useCreativeRound(roundId: string, enabled = true) {
    // 同上：isError 会透到 PelicanTest，页面显示「读取失败 + 重试」而不是「图都删掉了」。
    return useQuery({
        queryKey: ['model-audit', 'creative', 'round', roundId],
        queryFn: async ({ signal }) => apiClient.get<CreativeItem[]>(`/api/v1/model-audit/creative/rounds/${encodeURIComponent(roundId)}`, undefined, { signal }),
        enabled: enabled && roundId !== '',
        staleTime: Infinity,
        retry: false,
        refetchInterval: false,
    });
}

function invalidateCreative(queryClient: ReturnType<typeof useQueryClient>) {
    void queryClient.invalidateQueries({ queryKey: ['model-audit', 'creative'] });
    void queryClient.invalidateQueries({ queryKey: ['model-audit', 'budget'] });
}

export function useCreateCreativeRound() {
    const queryClient = useQueryClient();
    return useMutation({
        networkMode: 'always',
        retry: false,
        mutationFn: async (payload: { kind: CreativeKind; prompt?: string; targets: CreativeTarget[]; reasoning_effort?: CreativeReasoningEffort; auto_retry_invalid?: boolean }) =>
            globalThis.navigator?.onLine === false ? Promise.reject(new Error('Offline')) : apiClient.post<{ round_id: string; ids: number[] }>('/api/v1/model-audit/creative/rounds', payload),
        onSuccess: () => invalidateCreative(queryClient),
    });
}

export function usePinCreative() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: async (input: { id: number; pinned: boolean }) =>
            apiClient.post<{ id: number; pinned: boolean }>(`/api/v1/model-audit/creative/items/${input.id}/pin`, { pinned: input.pinned }),
        onSuccess: () => invalidateCreative(queryClient),
    });
}

export function useDeleteCreative() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: async (id: number) => apiClient.delete<{ deleted: number }>(`/api/v1/model-audit/creative/items/${id}`),
        onSuccess: () => invalidateCreative(queryClient),
    });
}

export function useClearUnpinnedCreatives() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: async () => apiClient.post<{ deleted: number }>('/api/v1/model-audit/creative/clear-unpinned', {}),
        onSuccess: () => invalidateCreative(queryClient),
    });
}

/* 鹈鹕图自动存的 PNG：SVG 渲染完成后上传一次、下载时再取字节。 */

/**
 * 上传一张自动截的 PNG（请求体是 PNG 原始字节，不是 JSON，所以不走 apiClient.post；
 * 鉴权头复用 client.ts 的 authHeaders）。已存过（服务端防重复）时返回 stored=false，
 * 不覆盖。
 */
export async function uploadCreativePNG(id: number, blob: Blob, generation = 1): Promise<{ stored: boolean }> {
    const headers = authHeaders();
    headers.set('Content-Type', 'image/png');
    const res = await fetch(`${API_BASE_URL}/api/v1/model-audit/creative/items/${id}/png?generation=${generation}`, {
        method: 'POST',
        credentials: typeof apiCredentialsMode === 'function' ? apiCredentialsMode() : 'same-origin',
        headers,
        body: blob,
    });
    const contentType = res.headers.get('content-type') || '';
    const payload = contentType.includes('application/json') ? await res.json() : await res.text();
    if (!res.ok) {
        const message =
            payload && typeof payload === 'object' && 'message' in payload && typeof payload.message === 'string'
                ? payload.message
                : typeof payload === 'string' && payload
                  ? payload
                  : res.statusText;
        throw new Error(message);
    }
    const data = payload && typeof payload === 'object' && 'data' in payload ? (payload as { data?: { stored?: boolean } }).data : undefined;
    return { stored: data?.stored === true };
}

/** 取一张图的 PNG 字节（带登录 token 的二进制拉取，套路同日志另存图）。 */
export function fetchCreativePNG(id: number, signal?: AbortSignal): Promise<Blob> {
    return apiClient.getBlob(`/api/v1/model-audit/creative/items/${id}/png`, { signal });
}

export * from './creative-control';
export * from './creative-progress';
