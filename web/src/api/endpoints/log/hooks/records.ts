import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { apiClient, API_BASE_URL } from '../client';
import { apiCredentialsMode, authHeaders } from '../../../client';
import { useAuthStore } from './user';
import { logger } from '@/lib/logger';
import { saveStreamToFile } from '@/lib/log-export';
// 冻结闩 / 缓冲 / 恢复的判定全在纯状态机里（lib/log-live-buffer.ts，node 测试直接跑真模块），
// 这里只负责执行它的输出：setQueryData 合并、refetch、取消在途请求。
import { logSeverityCountQueryOptions } from '../../log-severity';
import type { RelayLog, RelayLogSeverityCounts, LogExportParams, RelayLogStorage, RelayLogQueueHealth } from './types';
import { appendOptionalParam } from './filters';
import { logCountQueryKey } from './keys';
/**
 * 日志列表查询参数
 */

/** Admin detail dialog: fetch one log including request/response bodies. */
export async function fetchLogById(id: number | string, signal?: AbortSignal): Promise<RelayLog> {
    if (typeof id === 'string' && !/^[1-9]\d{0,18}$/.test(id)) throw new Error('Invalid log ID');
    return apiClient.get<RelayLog>(`/api/v1/log/${id}`, undefined, { signal });
}

/**
 * 取「真实出站请求体」里另存的原图（只有管理员能取）。hash 是占位符里的 64 位 id，
 * 调用方先校验过格式再来取。
 */
export async function fetchLogImage(hash: string, signal?: AbortSignal): Promise<Blob> {
    return apiClient.getBlob(`/api/v1/log/image/${hash}`, { signal });
}

function exportFilename(startTime?: number, endTime?: number) {
    const pad = (n: number) => String(n).padStart(2, '0');
    const fmt = (ts?: number) => {
        if (!ts) return '';
        const d = new Date(ts * 1000);
        return `${d.getFullYear()}${pad(d.getMonth() + 1)}${pad(d.getDate())}`;
    };
    const start = fmt(startTime);
    const end = fmt(endTime);
    if (start && end) return `moxia-log-summary-${start}-${end}.json`;
    return `moxia-log-summary-${fmt(Math.floor(Date.now() / 1000))}.json`;
}

export function useExportLogs() {
    return useMutation({
        mutationFn: async (params: LogExportParams = {}) => {
            const query = new URLSearchParams();
            appendOptionalParam(query, 'start_time', params.start_time);
            appendOptionalParam(query, 'end_time', params.end_time);
            appendOptionalParam(query, 'user_id', params.user_id);
            appendOptionalParam(query, 'api_key_id', params.api_key_id);
            appendOptionalParam(query, 'request_source', params.request_source);
            appendOptionalParam(query, 'endpoint', params.endpoint);
            appendOptionalParam(query, 'provider', params.provider);
            appendOptionalParam(query, 'model', params.model);
            appendOptionalParam(query, 'search', params.search);
            appendOptionalParam(query, 'severity', params.severity);
            if (params.retried) query.set('retried', '1');
            if (params.hide_model_test) query.set('hide_model_test', '1');
            if (params.upstream_model_mismatch === true) query.set('upstream_model_mismatch', '1');
            if (params.upstream_model_mismatch === false) query.set('upstream_model_mismatch', '0');
            const res = await fetch(`${API_BASE_URL}/api/v1/log/export?${query.toString()}`, {
                method: 'GET',
                credentials: apiCredentialsMode(),
                headers: authHeaders(useAuthStore.getState()),
                signal: params.signal,
            });
            if (!res.ok) {
                const text = await res.text();
                throw new Error(text || res.statusText);
            }
            // 边收边落盘。后端是流式的，这里 blob() 会把那份设计废掉，
            // 十几 GB 的库一次全量导出足以让标签页 OOM。
            await saveStreamToFile(
                res,
                exportFilename(params.start_time, params.end_time),
                params.onProgress,
                params.signal
            );
        },
        onError: (error) => {
            logger.error('export logs failed:', error);
        },
    });
}

/**
 * 清空日志 Hook
 * 
 * @example
 * const clearLogs = useClearLogs();
 * 
 * clearLogs.mutate();
 */
export function useClearLogs() {
    const queryClient = useQueryClient();

    return useMutation({
        mutationFn: async () => {
            return apiClient.delete<null>('/api/v1/log/clear');
        },
        onSuccess: () => {
            logger.log('日志清空成功');
            queryClient.invalidateQueries({ queryKey: ['logs'] });
        },
        onError: (error) => {
            logger.error('日志清空失败:', error);
        },
    });
}

/** 手动清理的结果。带 before/after 是因为用户真正想知道"降了多少"。 */
export interface RelayLogCleanupResult {
    before_bytes: number;
    after_bytes: number;
    freed_bytes: number;
    vacuumed: boolean;
    note?: string;
}

/**
 * 立即按当前上限收缩一次日志占用（仅管理员）。
 *
 * 为什么不只依赖定时任务：磁盘已经涨上来时，用户不该被迫等到下一个调度周期。
 * 后端对并发调用做了单飞，重复点会直接被拒，不会并发跑两份。
 */
export function useLogCleanupNow() {
    const queryClient = useQueryClient();

    return useMutation({
        mutationFn: async () => {
            return apiClient.post<RelayLogCleanupResult>('/api/v1/log/cleanup');
        },
        onSuccess: (result) => {
            queryClient.invalidateQueries({ queryKey: ['logs'] });
        },
    });
}

export function useLogStorage() {
    return useQuery({
        queryKey: ['logs', 'storage'],
        queryFn: async () => {
            return apiClient.get<RelayLogStorage>('/api/v1/log/storage');
        },
        staleTime: 60000,
        retry: false,
        refetchOnWindowFocus: false,
        refetchOnReconnect: false,
        refetchOnMount: 'always',
    });
}

/**
 * 日志落库队列健康（仅管理员接口）。轮询间隔比容量慢得多：它反映的是“落库跟不跟得上”，
 * 不需要秒级。
 */
export function useLogQueueHealth() {
    return useQuery({
        queryKey: ['logs', 'queue-health'],
        queryFn: async () => {
            return apiClient.get<RelayLogQueueHealth>('/api/v1/log/health');
        },
        refetchInterval: 60000,
        refetchOnMount: 'always',
    });
}

/**
 * 日志严重程度计数 Hook
 * 接受与 useLogs 相同的过滤参数（不含 page/page_size/severity），返回符合条件的
 * 全量总数 + 成功/警告/错误各自的总数，供日志页徽章与分页页数使用（不受当前页限制）。
 */
export function useLogSeverityCounts(options: {
    userID?: number;
    apiKeyID?: number;
    requestSource?: 'mcp';
    endpoint?: string;
    provider?: string;
    model?: string;
    startTime?: number;
    endTime?: number;
    retried?: boolean;
    hideModelTest?: boolean;
    search?: string;
    upstreamModelMismatch?: boolean;
    enabled?: boolean;
    /**
     * false：只取一次（筛选变化或手动 refetch 才再要）。空列表的「不限日期」
     * 总数用这个，避免一条没有时间范围的计数在后台反复扫全表。
     * 默认 true：60 秒一轮。筛选变化和手动刷新仍然立刻重取。
     */
    poll?: boolean;
} = {}) {
    const { userID, apiKeyID, requestSource, endpoint, provider, model, startTime, endTime, retried, hideModelTest, search, upstreamModelMismatch, enabled = true, poll = true } = options;
    return useQuery({
        queryKey: logCountQueryKey(userID, apiKeyID, endpoint, provider, model, startTime, endTime, retried, hideModelTest, search, upstreamModelMismatch, requestSource),
        queryFn: async () => {
            const params = new URLSearchParams();
            appendOptionalParam(params, 'user_id', userID);
            appendOptionalParam(params, 'api_key_id', apiKeyID);
            appendOptionalParam(params, 'request_source', requestSource);
            appendOptionalParam(params, 'endpoint', endpoint);
            appendOptionalParam(params, 'provider', provider);
            appendOptionalParam(params, 'model', model);
            appendOptionalParam(params, 'start_time', startTime);
            appendOptionalParam(params, 'end_time', endTime);
            appendOptionalParam(params, 'search', search);
            if (retried) params.set('retried', '1');
            if (hideModelTest) params.set('hide_model_test', '1');
            if (upstreamModelMismatch === true) params.set('upstream_model_mismatch', '1');
            if (upstreamModelMismatch === false) params.set('upstream_model_mismatch', '0');
            return apiClient.get<RelayLogSeverityCounts>(`/api/v1/log/count?${params.toString()}`);
        },
        enabled,
        // 筛选变化时不要把徽章数字清空重算（保留上一份计数，避免 0/— 闪一下）。
        placeholderData: keepPreviousData,
        ...logSeverityCountQueryOptions(poll),
    });
}

/**
 * 日志管理 Hook
 * 整合初始加载、SSE 实时推送、滚动加载更多
 *
 * @param options.page - 指定后进入分页模式：只拉该页数据，不自动加载下一页。
 *                       未指定（或 live=true）时保持无限滚动行为。
 * @example
 * const { logs, isConnected, hasMore, isLoadingMore, loadMore, clear } = useLogs();
 *
 * // logs 自动包含历史日志和实时日志，按时间倒序
 * logs.forEach(log => console.log(log.request_model_name));
 *
 * // 滚动到底部时加载更多
 * if (hasMore && !isLoadingMore) loadMore();
 */

export { getRelayLogSeverity } from './severity';
