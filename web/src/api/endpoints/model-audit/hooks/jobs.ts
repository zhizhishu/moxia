import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { apiClient } from '../client';
import { logger } from '@/lib/logger';
import type { AuditProbeId } from './reports';

export type AuditJobStatus = 'queued' | 'running' | 'done' | 'canceled';
export type AuditResultStatus = 'pending' | 'running' | 'done' | 'failed' | 'skipped';

/** 任务种类。缺省/空串 = 原有的多探针检测。 */
export type AuditJobKind = 'audit' | 'hlwy_compare';

/**
 * 队列行上的 hlwy 样本账目摘要。
 *
 * 与任务的 finished/total 是两件事：后者是「几个模型跑完了」，这里是「这一轮
 * 100/200 次采样走到哪」。混用会直接说错话（1/1 个模型跑完 ≠ 100 个样本到齐）。
 */
export type HlwyJobSummary = {
    execution: string;
    sufficiency: string;
    comparability: string;
    counts?: HlwyCounts;
    stop_reason?: string;
};

export type HlwyCounts = {
    planned_calls: number;
    started_slots: number;
    valid: number;
    invalid: number;
    failed: number;
    unresolved: number;
};

export type AuditJob = {
    id: number;
    channel_id: number;
    channel_name: string;
    status: AuditJobStatus;
    total: number;
    finished: number;
    probes: string;
    timeout_seconds: number;
    trigger: string;
    created_at: string;
    started_at?: string;
    ended_at?: string;
    preset?: string;
    single_model?: string;
    single_verdict?: string;
    single_status?: string;
    plain_headline?: string;
    plain_summary?: string;
    verdict_counts?: Record<string, number>;
    report_at?: string;
    retrying?: number;
    /** 任务种类：'audit'（旧的多探针检测）或 'hlwy_compare'。 */
    kind?: AuditJobKind | string;
    /** hlwy 对照任务的采样摘要；其它种类为空。 */
    hlwy_summary?: HlwyJobSummary;
    /** 多探针任务按真实计划算的总请求数（跳过的不算）。 */
    planned_requests?: number;
    /** 大约已经发出的请求数：跑完的按计划记，正在跑的按实际发出记。 */
    sent_requests?: number;
    /** 正在跑的那个模型每一项的进度（后端只在内存里记，重启就没了）。 */
    live?: AuditLiveProgress;
};

export type AuditLiveProbeStatus = 'waiting' | 'running' | 'done' | 'failed';

export type AuditLiveProgress = {
    result_id: number;
    model: string;
    sent: number;
    planned: number;
    probes: { id: string; status: AuditLiveProbeStatus; sent: number; planned: number }[];
    started_at: string;
};

export type AuditResult = {
    id: number;
    job_id: number;
    log_id: number;
    channel_id: number;
    channel_name: string;
    model: string;
    upstream_model: string;
    status: AuditResultStatus;
    verdict: string;
    score: number;
    finding_n: number;
    report: string;
    error_msg: string;
    duration_ms: number;
    created_at: string;
    finished_at?: string;
    /**
     * 已尝试次数。失败后会自动重试（翻倍退避，最长 10 分钟一次），
     * 重试期间状态仍是 pending —— 所以界面上必须能看出"它在等重试"，
     * 否则进度条不动，用户会以为卡死了。
     */
    attempt?: number;
    /** 下次重试时间点。有值 = 正在退避等待，不是排队等前面的人。 */
    next_retry_at?: string;
};

export type AuditJobDetail = {
    job: AuditJob;
    results: AuditResult[];
};

export function useAuditJobs(limit = 50) {
    return useQuery({
        queryKey: ['model-audit', 'jobs', limit],
        queryFn: async () => apiClient.get<AuditJob[]>(`/api/v1/model-audit/jobs?limit=${limit}`),
        staleTime: 5_000,
        retry: false,
        // 有任务在跑时靠列表里的状态驱动轮询；这里固定间隔重取，代价是一条索引查询。
        refetchInterval: 5_000,
    });
}

export function useAuditJobDetail(jobId: number | null) {
    return useQuery({
        queryKey: ['model-audit', 'job', jobId],
        queryFn: async () => apiClient.get<AuditJobDetail>(`/api/v1/model-audit/jobs/${jobId}`),
        enabled: jobId !== null && jobId > 0,
        staleTime: 2_000,
        retry: false,
        refetchInterval: (query) => {
            // 任务跑完就停止轮询，避免空转。
            const data = query.state.data as AuditJobDetail | undefined;
            if (!data) return 3_000;
            if (data.job.status === 'done') return false;
            if (data.job.status === 'canceled') {
                // 取消只阻止**新的**采样：已经发出去的那一次还在上游跑着，它的结果
                // 仍会落库。此刻停掉轮询，用户看到的就是一行永远停在「检测中」
                // 的结果——取消不能变成「结果不给你了」。
                const stillRunning = (data.results ?? []).some((item) => item.status === 'running');
                return stillRunning ? 3_000 : false;
            }
            return 3_000;
        },
    });
}

export type EnqueueAuditInput = {
    channel_id: number;
    models: string[];
    probes?: AuditProbeId[];
    timeout_seconds?: number;
    log_id?: number;
};

export function useEnqueueAudit() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: async (payload: EnqueueAuditInput) =>
            apiClient.post<{ job_id: number }>('/api/v1/model-audit/enqueue', payload),
        onSuccess: () => {
            void queryClient.invalidateQueries({ queryKey: ['model-audit', 'jobs'] });
        },
        onError: (error) => {
            logger.error('检测入队失败:', error);
        },
    });
}

export function useCancelAuditJob() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: async (jobId: number) =>
            apiClient.post<{ job_id: number }>(`/api/v1/model-audit/jobs/${jobId}/cancel`, {}),
        onSuccess: (_data, jobId) => {
            void queryClient.invalidateQueries({ queryKey: ['model-audit', 'jobs'] });
            void queryClient.invalidateQueries({ queryKey: ['model-audit', 'job', jobId] });
        },
    });
}
