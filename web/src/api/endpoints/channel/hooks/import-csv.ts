import { useMutation, useQueryClient } from '@tanstack/react-query';
import { API_BASE_URL } from '../client';
import { logger } from '@/lib/logger';
import { useAuthStore } from './user';
import type { ChannelCSVImportResult } from './types';
export function getAuthHeader() {
    const token = useAuthStore.getState().token;
    if (!token) throw new Error('Not authenticated');
    return `Bearer ${token}`;
}

export function getAPIMessage(value: unknown): string | undefined {
    if (!value || typeof value !== 'object') return undefined;
    const message = (value as { message?: unknown }).message;
    return typeof message === 'string' ? message : undefined;
}

function getAPIData<T>(value: unknown): T | undefined {
    if (!value || typeof value !== 'object') return undefined;
    return (value as { data?: T }).data;
}

export function useImportChannelCSV() {
    const queryClient = useQueryClient();

    return useMutation({
        mutationFn: async (data: { file: File; replaceKey?: boolean; dryRun?: boolean }) => {
            const form = new FormData();
            form.append('file', data.file);
            if (data.replaceKey) form.append('replace_key', 'true');
            if (data.dryRun) form.append('dry_run', 'true');
            const res = await fetch(`${API_BASE_URL}/api/v1/channel/import-csv`, {
                method: 'POST',
                headers: { Authorization: getAuthHeader() },
                body: form,
            });
            const contentType = res.headers.get('content-type') || '';
            const payload = contentType.includes('application/json') ? await res.json() : await res.text();
            if (!res.ok) {
                throw new Error(getAPIMessage(payload) ?? (typeof payload === 'string' ? payload : res.statusText));
            }
            return getAPIData<ChannelCSVImportResult>(payload) ?? (payload as ChannelCSVImportResult);
        },
        onSuccess: () => {
            queryClient.invalidateQueries({ queryKey: ['channels', 'list'] });
            queryClient.invalidateQueries({ queryKey: ['models', 'list'] });
            queryClient.invalidateQueries({ queryKey: ['models', 'channel'] });
        },
        onError: (error) => {
            logger.error('渠道 CSV 导入失败:', error);
        },
    });
}
