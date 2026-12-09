'use client';

import { useQuery } from '@tanstack/react-query';
import { apiClient } from '@/api/client';
import { useAuthStore, type UserCheckInStatus } from '@/api/endpoints/user';
import {
    formatModelRankRow,
    formatStatsMetrics,
    type ModelHealthResponse,
    type StatsDaily,
    type StatsDailyFormatted,
    type StatsHourly,
    type StatsHourlyFormatted,
    type StatsModelRank,
    type StatsTotal,
} from '@/api/endpoints/stats';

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
        select: (data) => data.map(formatModelRankRow),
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
