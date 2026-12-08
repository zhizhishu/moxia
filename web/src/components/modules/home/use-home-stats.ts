'use client';

import { useQuery } from '@tanstack/react-query';
import { apiClient } from '@/api/client';
import { useAuthStore, type UserCheckInStatus } from '@/api/endpoints/user';
import {
    formatStatsMetrics,
    type ModelHealthResponse,
    type StatsDaily,
    type StatsDailyFormatted,
    type StatsHourly,
    type StatsHourlyFormatted,
    type StatsModelRank,
    type StatsModelRankFormatted,
    type StatsTotal,
} from '@/api/endpoints/stats';
import { formatCount, formatMoney, formatPercent, formatTime } from '@/lib/utils';

/**
 * Home keeps its own stats hooks because the shared `@/api/endpoints/stats` hooks use global
 * query keys. Every entry here is scoped by the opaque auth-store session id, so a login /
 * logout / account switch can never read another viewer's cached aggregates. Intervals,
 * select formatting and the underlying endpoints are the same as the shared hooks.
 */
function useViewerScope(): string {
    return useAuthStore((state) => state.sessionId);
}

export function homeStatsQueryKey(resource: string, viewer: string) {
    return ['stats', resource, viewer] as const;
}

export function useHomeStatsDaily() {
    const viewer = useViewerScope();
    return useQuery({
        queryKey: homeStatsQueryKey('daily', viewer),
        queryFn: () => apiClient.get<StatsDaily[]>('/api/v1/stats/daily'),
        select: (data) => data.map((item): StatsDailyFormatted => ({
            ...formatStatsMetrics(item),
            date: item.date,
        })),
        refetchInterval: 3600000,
        refetchOnWindowFocus: 'always',
        refetchOnMount: 'always',
    });
}

export function useHomeStatsHourly() {
    const viewer = useViewerScope();
    return useQuery({
        queryKey: homeStatsQueryKey('hourly', viewer),
        queryFn: () => apiClient.get<StatsHourly[]>('/api/v1/stats/hourly'),
        select: (data) => data.map((item): StatsHourlyFormatted => ({
            ...formatStatsMetrics(item),
            hour: item.hour,
            date: item.date,
        })),
        refetchInterval: 10000,
        refetchOnWindowFocus: 'always',
        refetchOnMount: 'always',
    });
}

export function useHomeStatsTotal() {
    const viewer = useViewerScope();
    return useQuery({
        queryKey: homeStatsQueryKey('total', viewer),
        queryFn: () => apiClient.get<StatsTotal>('/api/v1/stats/total'),
        select: formatStatsMetrics,
        refetchInterval: 10000,
        refetchOnWindowFocus: 'always',
        refetchOnMount: 'always',
    });
}

export function useHomeModelHealth() {
    const viewer = useViewerScope();
    return useQuery({
        queryKey: homeStatsQueryKey('model-health', viewer),
        queryFn: () => apiClient.get<ModelHealthResponse>('/api/v1/stats/model-health'),
        refetchInterval: 10000,
        refetchOnWindowFocus: 'always',
        refetchOnMount: 'always',
    });
}

export function useHomeStatsModelRank() {
    const viewer = useViewerScope();
    return useQuery({
        queryKey: homeStatsQueryKey('model-rank', viewer),
        queryFn: () => apiClient.get<StatsModelRank[]>('/api/v1/stats/model-rank'),
        select: (data) => data.map((item): StatsModelRankFormatted => {
            const requestSuccess = item.request_success ?? 0;
            const requestFailed = item.request_failed ?? 0;
            const inputToken = item.input_token ?? 0;
            const outputToken = item.output_token ?? 0;

            return {
                model: item.request_model_name?.trim() || item.model?.trim() || item.name?.trim() || 'unknown',
                request_count: formatCount(item.request_count ?? requestSuccess + requestFailed),
                request_success: formatCount(requestSuccess),
                request_failed: formatCount(requestFailed),
                input_token: formatCount(inputToken),
                output_token: formatCount(outputToken),
                total_token: formatCount(item.total_token ?? inputToken + outputToken),
                total_cost: formatMoney(item.total_cost),
                cache_hit_token: formatCount(item.cache_hit_token),
                cache_input_token: formatCount(item.cache_input_token),
                cache_write_token: formatCount(item.cache_write_token),
                cache_hit_rate: formatPercent(item.cache_hit_rate),
                first_token_p90_ms: formatTime(item.first_token_p90_ms),
                // 吞吐中位数：一位小数直显。无有效样本时显示 --，与共享 hook 完全一致。
                avg_throughput: item.avg_throughput_samples === 0 ? '--' : (item.avg_throughput ?? 0).toFixed(1),
                recent_actual_models: item.recent_actual_models ?? [],
            };
        }),
        refetchInterval: 30000,
        refetchOnWindowFocus: 'always',
        refetchOnMount: 'always',
    });
}

export function useHomeCheckInStatus(options?: { enabled?: boolean }) {
    const viewer = useViewerScope();
    return useQuery({
        queryKey: ['user', 'check-in', 'status', viewer] as const,
        queryFn: () => apiClient.get<UserCheckInStatus>('/api/v1/user/check-in/status'),
        enabled: options?.enabled ?? true,
        refetchInterval: 30000,
    });
}
