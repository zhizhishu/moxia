import { useMutation, useQueryClient } from '@tanstack/react-query';
import { apiClient } from '../client';
import type { RoundAction } from './creative-progress';

export type CreativeCommand =
    | { round: string; action: RoundAction; id?: never; revision: number }
    | { round: string; action: 'cancel' | 'retry'; id: number; generation: number };
export function creativeCommandPath(c: CreativeCommand) {
    return '/api/v1/model-audit/creative/' + (c.id === undefined
        ? 'rounds/' + encodeURIComponent(c.round)
        : 'items/' + c.id) + '/' + c.action;
}
export function useCreativeControl() {
    const client = useQueryClient();
    return useMutation({
        retry: false,
        networkMode: 'always', // Never enqueue a paid command for replay on reconnect.
        mutationFn: async (c: CreativeCommand) => {
            if (globalThis.navigator?.onLine === false) throw new Error('Offline');
            return apiClient.post<{ changed: number; settling_running: number }>(creativeCommandPath(c),
                c.id === undefined ? { expected_revision: c.revision } : { generation: c.generation });
        },
        // A lost response is ambiguous. Reconcile via GET, never replay the POST.
        onSettled: (_data, _error, c) => Promise.all([
            client.invalidateQueries({ queryKey: ['model-audit','creative','progress', c.round] }),
            client.invalidateQueries({ queryKey: ['model-audit','creative','rounds'] }),
            client.invalidateQueries({ queryKey: ['model-audit','budget'] }),
        ]),
    });
}
