import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { apiClient } from '../client';
import { logger } from '@/lib/logger';


/** 首版只允许 100 或 200：样本量直接决定费用，也决定「够不够当参考」。 */
export type HlwySampleCount = 100 | 200;

/** 采样条件（三态：unknown 未观测 / absent 观测到最终请求体省略 / value 显式值）。 */
export type HlwyConditions = {
    protocol?: string;
    protocol_id?: string;
    parser_version?: string;
    prompt_sha256?: string;
    transport_profile?: string;
    temperature_state?: string;
    temperature?: number;
    top_p_state?: string;
    top_p?: number;
    stream?: boolean;
    max_token_field?: string;
    max_tokens?: number;
    thinking?: string;
    reasoning_effort?: string;
    system_injected?: boolean;
    tools_injected?: boolean;
    completeness?: string;
    unknown_fields?: string[];
};

/**
 * 基准目录里的一条（catalog Entry）。
 *
 * 刻意不带 raw_numbers/counts：目录只回答「有哪些基准、它们从哪来、采了多少」。
 * 完整分布跟着任务选项冻结、跟着报告快照回放，不在列表里重复一遍重量级数据。
 */
export type HlwyBaselineEntry = {
    id: string;
    label: string;
    /** 'builtin_hlwy' | 'imported_hlwy' | 'local_capture'（后端权威，前端只映射文案）。 */
    source_kind: string;
    declared_model?: string;
    canonical_stem?: string;
    api_type?: string;
    /** 采集日期。旧文件缺失/无效时为 null —— 前端只能说「日期未知」，不能补今天。 */
    collected_at?: string | null;
    imported_at?: string;
    valid_count: number;
    payload_sha256: string;
    builtin?: boolean;
    source_result_id?: number;
    conditions?: HlwyConditions;
    /**
     * 服务端重读时没通过自洽校验的本地件（哈希/计数/统计对不上、内容读不出）。
     *
     * 这类件**只是自己不能选**：它不阻断内置件和别的健康件，也不隐藏已有历史。
     * 前端据此禁用该选项并把 `reason_code` 翻成人话；不在这里猜原因。
     */
    unavailable?: boolean;
    reason_code?: string;
};

export type HlwyBaselineSummary = HlwyBaselineEntry;
export type HlwyJobStatus = 'queued' | 'pending' | 'running' | 'pausing' | 'paused' | 'done' | 'canceled';

export type HlwyBaselinesResponse = { baselines: HlwyBaselineEntry[] };

export type HlwyBaselineResponse = { baseline: HlwyBaselineEntry; existed: boolean };

/**
 * 服务器给出的计划（零请求、零费用）。
 *
 * 失败时**没有**计划：界面不许自己编一个「约 N 次」占位数字——那是拿猜测冒充
 * 价格承诺。没有计划就不给开始。
 */
export type HlwyPlanResponse = {
    kind: string;
    enabled: boolean;
    samples: HlwySampleCount;
    max_calls: number;
    timeout_seconds: number;
    sample_timeout_seconds: number;
    protocol_id: string;
    baseline: HlwyBaselineEntry;
    conditions_note: string;
};

export function useHlwyBaselines(enabled = true) {
    return useQuery({
        queryKey: ['model-audit', 'hlwy-baselines'],
        queryFn: async () => apiClient.get<HlwyBaselinesResponse>('/api/v1/model-audit/hlwy-baselines'),
        enabled,
        staleTime: 60_000,
        retry: false,
    });
}

/**
 * 读「这一单会花多少钱/多少时间」的计划。
 *
 * baseline_id 是必填的查询条件：同一轮里换了主对照，超时与调用上限可能不同，
 * 而计划正是给用户看「这一单」的账。
 */
export function useHlwyPlan(input: {
    channelId: number;
    model: string;
    samples: HlwySampleCount;
    baselineId: string;
    enabled?: boolean;
}) {
    const ready =
        input.channelId > 0 && input.model.trim() !== '' && input.baselineId.trim() !== '';
    return useQuery({
        queryKey: ['model-audit', 'hlwy-plan', input.channelId, input.model, input.samples, input.baselineId],
        queryFn: async () =>
            apiClient.get<HlwyPlanResponse>('/api/v1/model-audit/plan', {
                kind: 'hlwy_compare',
                channel_id: input.channelId,
                model: input.model,
                samples: input.samples,
                baseline_id: input.baselineId,
            }),
        enabled: (input.enabled ?? true) && ready,
        // 计划只是一次本地计算，但没必要每敲一个字都重读；换了基准/样本量键就变了。
        staleTime: 15_000,
        retry: false,
    });
}

/** 提交一轮基准对照。请求体里**没有** probes / log_id：多探针与日志回填都不适用于本模式。 */
export type EnqueueHlwyInput = {
    channel_id: number;
    /** 一轮只允许一个模型：采样账目与「哪个模型」必须一一对应。 */
    models: [string];
    kind: 'hlwy_compare';
    hlwy: { samples: HlwySampleCount; baseline_id: string; protocol_id: string };
};

export function useEnqueueHlwyCompare() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: async (payload: EnqueueHlwyInput) =>
            apiClient.post<{ job_id: number }>('/api/v1/model-audit/enqueue', payload),
        onSuccess: () => {
            void queryClient.invalidateQueries({ queryKey: ['model-audit', 'jobs'] });
        },
        onError: (error) => {
            logger.error('基准对照入队失败:', error);
        },
    });
}

/** 导入一份旧 hlwy JSON（最多 1 MiB，服务端还会计数校验）。 */
export function useImportHlwyBaseline() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: async (payload: Record<string, unknown>) =>
            apiClient.post<HlwyBaselineResponse>('/api/v1/model-audit/hlwy-baselines/import', payload),
        onSuccess: () => {
            queryClient.invalidateQueries({ queryKey: ['model-audit', 'hlwy-baselines'] });
        },
    });
}

/** 把一条已完成的对照结果存成「我的基准」（服务端还会再核一遍资格）。 */
export function useSaveHlwyBaselineFromResult() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: async (payload: { result_id: number; label?: string }) =>
            apiClient.post<HlwyBaselineResponse>('/api/v1/model-audit/hlwy-baselines/from-result', payload),
        onSuccess: () => {
            queryClient.invalidateQueries({ queryKey: ['model-audit', 'hlwy-baselines'] });
        },
    });
}

/**
 * 换一份基准重算：完全离线，不发请求、不写库、不改原报告。
 *
 * 因此这里刻意不 invalidate 任何列表——它没有改变任何服务端事实，
 * 只是把同一批已存数字重新算了一遍。
 */
export type HlwyRecompareInput = { result_id: number; baseline_id: string };

export function useRecompareHlwy() {
    return useMutation({
        mutationFn: async (payload: HlwyRecompareInput) =>
            apiClient.post<{ report: Record<string, unknown> }>('/api/v1/model-audit/hlwy-compare', payload),
        onError: (error) => {
            logger.error('换基准重算失败:', error);
        },
    });
}

function useHlwyControl(action: 'pause' | 'resume') {
    const client = useQueryClient();
    return useMutation({
        mutationFn: (jobID: number) => apiClient.post<{job_id: number; status: HlwyJobStatus}>(
            action === 'pause' ? '/api/v1/model-audit/hlwy-pause' : '/api/v1/model-audit/hlwy-resume',
            { job_id: jobID },
        ),
        onSuccess: () => { void client.invalidateQueries({ queryKey: ['model-audit'] }); },
    });
}

export const usePauseHlwyJob = () => useHlwyControl('pause');
export const useResumeHlwyJob = () => useHlwyControl('resume');
