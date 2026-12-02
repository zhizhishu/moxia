import { useMutation, useQueries, useQuery, useQueryClient } from '@tanstack/react-query';
import { apiClient } from '../client';
import type { AuditProbeId } from './reports';

export type AuditProbePlan = {
    id: AuditProbeId;
    requests: number;
    applicable: boolean;
    skip_reason?: string;
    reference_only?: boolean;
    advanced?: boolean;
};

export type AuditPlanResponse = {
    protocol: string;
    model: string;
    probes: AuditProbePlan[];
    quick: { ids: AuditProbeId[]; requests: number };
    full: { ids: AuditProbeId[]; requests: number };
};

export function useAuditPlan(channelId: number, model: string, enabled = true) {
    return useQuery({
        queryKey: ['model-audit', 'plan', channelId, model],
        queryFn: async () =>
            apiClient.get<AuditPlanResponse>(
                `/api/v1/model-audit/plan?channel_id=${channelId}&model=${encodeURIComponent(model)}`,
            ),
        enabled: enabled && channelId > 0,
        staleTime: 30_000,
    });
}

/**
 * 一次读几个模型的计划（每个模型一份，零上游请求）。多选模型时「约 N 次」要按
 * 每个模型各自的计划加起来：Claude 才有签名那 2 次，不能拿第一个模型乘以个数。
 */
export function useAuditPlans(channelId: number, models: string[], enabled = true) {
    return useQueries({
        queries: models.map((model) => ({
        queryKey: ['model-audit', 'plan', channelId, model],
            queryFn: async () =>
                apiClient.get<AuditPlanResponse>(
                `/api/v1/model-audit/plan?channel_id=${channelId}&model=${encodeURIComponent(model)}`,
                ),
            enabled: enabled && channelId > 0 && model !== '',
            staleTime: 30_000,
    })),
    });
}

/** 今日检测额度（定时体检和鹈鹕测试从这里扣）。 */
export type AuditBudget = { used: number; limit: number; remaining: number };

export function useAuditBudget(enabled = true) {
    return useQuery({
        queryKey: ['model-audit', 'budget'],
        queryFn: async () => apiClient.get<AuditBudget>('/api/v1/model-audit/budget'),
        enabled,
        staleTime: 10_000,
        refetchInterval: 30_000,
        retry: false,
    });
}

/* ------------------------------------------------------------------ *
 * 检测记录的手动清理：单条删、勾选批量删、清空已完成。
 * 还在排队/在跑的任务后端一律不删，并在 skipped_busy 里告诉我们是哪几条。
 * ------------------------------------------------------------------ */

export type AuditDeleteResult = { deleted: number; skipped_busy: number[] };

function invalidateAuditRecords(queryClient: ReturnType<typeof useQueryClient>) {
            void queryClient.invalidateQueries({ queryKey: ['model-audit', 'jobs'] });
}

export function useDeleteAuditJob() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: async (jobId: number) => apiClient.delete<{ deleted: number }>(`/api/v1/model-audit/jobs/${jobId}`),
        onSuccess: () => invalidateAuditRecords(queryClient),
    });
}

export function useDeleteAuditJobs() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: async (ids: number[]) => apiClient.post<AuditDeleteResult>('/api/v1/model-audit/jobs/delete', { ids }),
        onSuccess: () => invalidateAuditRecords(queryClient),
    });
}

export function useClearFinishedAuditJobs() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: async () => apiClient.post<AuditDeleteResult>('/api/v1/model-audit/jobs/clear-finished', {}),
        onSuccess: () => invalidateAuditRecords(queryClient),
    });
}
