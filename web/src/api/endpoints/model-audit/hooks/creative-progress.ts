import { useQuery } from '@tanstack/react-query';
import { apiClient } from '../client';
import type { CreativeItem, CreativeStatus } from './creative';

export type CreativeProgressItem = Omit<CreativeItem, 'content' | 'raw'>;
export type RoundAction = 'pause' | 'resume' | 'cancel' | 'retry-failed';
export interface CreativeProgress {
    round_id: string;
    mode: 'open' | 'paused' | 'stopped';
    revision: number;
    auto_retry_invalid: boolean;
    server_now: string;
    counts: Partial<Record<CreativeStatus, number>>;
    allowed_actions: RoundAction[];
    items: CreativeProgressItem[];
}
export type CreativeView = CreativeProgress | CreativeItem[];
export const progressKey = (round: string) => ['model-audit', 'creative', 'progress', round] as const;
export function progressInterval(view: CreativeView | undefined, foreground: boolean, failed: boolean) {
    if (!view || !foreground || failed) return false;
    const rows = Array.isArray(view) ? view : view.items;
    return rows.some(i => ['pending', 'running', 'retry_wait'].includes(i.status)) ? 2500 : false;
}
export function useCreativeProgress(round: string, foreground: boolean) {
    return useQuery({
        queryKey: progressKey(round),
        queryFn: async ({ signal }) => {
            const view = await apiClient.get<CreativeView>(
                `/api/v1/model-audit/creative/rounds/${encodeURIComponent(round)}?view=progress`, undefined, { signal },
            );
            const rows = Array.isArray(view) ? view : view?.items;
            if (!Array.isArray(rows) || rows.some(i => !i || i.round_id !== round) ||
                (!Array.isArray(view) && view.round_id !== round)) throw new Error('Invalid round projection');
            return view;
        },
        enabled: !!round && foreground,
        staleTime: 0,
        retry: false,
        refetchInterval: q => progressInterval(q.state.data, foreground, q.state.status === 'error'),
        refetchIntervalInBackground: false,
        refetchOnWindowFocus: true,
        refetchOnReconnect: false,
    });
}
