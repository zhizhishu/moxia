import type { InfiniteData } from '@tanstack/react-query';
import { useInfiniteQuery, useQueryClient } from '@tanstack/react-query';
import { apiClient, API_BASE_URL } from '../client';
import { logger } from '@/lib/logger';
import { prependLogBatch } from '@/lib/log-auto-refresh';
// 冻结闩 / 缓冲 / 恢复的判定全在纯状态机里（lib/log-live-buffer.ts，node 测试直接跑真模块），
// 这里只负责执行它的输出：setQueryData 合并、refetch、取消在途请求。
import { INITIAL_LIVE_BUFFER_STATE, beginResume, freezeLiveBuffer, receiveLiveLog, settleResume, tickLiveBuffer, type LiveBufferState,
} from '@/lib/log-live-buffer';
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { RelayLog } from './types';
import { appendOptionalParam, logMatchesTimeRange, logMatchesLiveFilters, compareRelayLogsDesc } from './filters';
import { logsInfiniteQueryKey, logsFilterSignature, LOG_STREAM_RECONNECT_BASE_MS, LOG_STREAM_RECONNECT_MAX_MS } from './keys';
import { useAuthStore } from './user';
export function useLogs(options: {
    pageSize?: number; userID?: number; apiKeyID?: number; requestSource?: 'mcp'; endpoint?: string; provider?: string; model?: string; startTime?: number; endTime?: number; live?: boolean; page?: number; severity?: string; search?: string; retried?: boolean; hideModelTest?: boolean; upstreamModelMismatch?: boolean;
    /**
     * live 推来的新日志多久合并插入一次（毫秒）。0=来一条插一条（默认，等同旧「实时动态」）。
     * >0 时先进缓冲，按节奏批量插到第 1 页顶部。
     */
    enabled?: boolean;
    liveFlushMs?: number;
    /** 为 true 时新日志只进缓冲不插列表（用户在看详情 / 往下翻 / 选文字 / 切后台）。 */
    livePaused?: boolean;
    /** SSE 断开时按此间隔兜底重取第 1 页（毫秒，未给=不兜底）；暂停时也不取。 */
    livePollFallbackMs?: number;
    /** 自动刷新真的往列表里插了新行时回调（插入的 id，新的在前），用来给新行一个淡淡的高亮。 */
    onLiveInserted?: (ids: number[]) => void;
} = {}) {
    const { enabled = true, pageSize = 20, userID, apiKeyID, requestSource, endpoint, provider, model, startTime, endTime, live = false, page, severity, search, retried, hideModelTest, upstreamModelMismatch, liveFlushMs = 0, livePaused = false, livePollFallbackMs, onLiveInserted } = options;
    const [isConnected, setIsConnected] = useState(false);
    const [error, setError] = useState<Error | null>(null);
    const eventSourceRef = useRef<EventSource | null>(null);
    const reconnectTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
    const reconnectAttemptRef = useRef(0);
    const latestLogIDRef = useRef(0);
    // 自动刷新的缓冲：SSE 推来的新日志先放这里，没暂停时按 liveFlushMs 合并插入。
    const pendingRef = useRef<RelayLog[]>([]);
    // 冻结闩 / 单飞恢复 / 溢出标记的唯一真源：SSE、timer、resume 三个入口都读写它。
    // 用 ref 是因为 freeze() 必须**同步**生效（state 要等一次渲染，那一拍 SSE 已经插进来了）。
    const liveStateRef = useRef<LiveBufferState>(INITIAL_LIVE_BUFFER_STATE);
    // 计数带上所属列表的签名：筛选/页码一换，旧计数自然作废，不必在 effect 里 setState 清零。
    // overflow = 缓冲曾经满过（最旧的一条被挤掉），此时 UI 只能显示「200+」。
    const [pendingState, setPendingState] = useState<{ key: string; count: number; overflow: boolean }>({ key: '', count: 0, overflow: false });
    // UI 镜像（只负责渲染，判断一律读 liveStateRef）。
    const [liveFrozen, setLiveFrozen] = useState(false);
    const [isResuming, setIsResuming] = useState(false);
    const liveFlushMsRef = useRef(liveFlushMs);
    const livePausedRef = useRef(livePaused);
    const onLiveInsertedRef = useRef(onLiveInserted);
    useEffect(() => {
        liveFlushMsRef.current = liveFlushMs;
        livePausedRef.current = livePaused;
        onLiveInsertedRef.current = onLiveInserted;
    }, [liveFlushMs, livePaused, onLiveInserted]);
    const queryClient = useQueryClient();
    // 会话身份：换登录人/登出后日志缓存必须换域，不能读出上一位用户的日志。
    const isAdmin = useAuthStore((state) => state.user?.role === 'admin');
    const viewerScope = useAuthStore((state) => state.sessionId);
    const queryKey = useMemo(
        () => [...logsInfiniteQueryKey(pageSize, userID, apiKeyID, endpoint, provider, model, startTime, endTime, page, severity, retried, hideModelTest, search, upstreamModelMismatch, viewerScope), requestSource ?? ''] as const,
        [apiKeyID, endpoint, provider, model, endTime, hideModelTest, page, pageSize, retried, search, severity, startTime, upstreamModelMismatch, requestSource, userID, viewerScope]
    );
    // 普通用户的摘要省略了来源。只有服务端按 MCP 筛选的响应才可补回，不能凭请求路径猜。
    const withSource = useCallback((log: RelayLog) =>
        !isAdmin && requestSource === 'mcp' && log.request_source == null
            ? { ...log, request_source: requestSource } : log, [isAdmin, requestSource]);
    const pendingKey = useMemo(() => `${live ? 1 : 0}:${JSON.stringify(queryKey)}`, [live, queryKey]);
    const pendingCount = live && pendingState.key === pendingKey ? pendingState.count : 0;
    const pendingOverflow = live && pendingState.key === pendingKey ? pendingState.overflow : false;
    // 暂停 = 观察到的暂停（滚动/选字/后台/弹窗）或详情冻结闩。闩是粘的，只有一次成功的恢复 GET 解。
    const isLivePaused = livePaused || liveFrozen;
    // settle 时用它判断「这次恢复还算不算当前列表的」（筛选/页码/live 一变就作废）。
    const pendingKeyRef = useRef(pendingKey);
    useEffect(() => {
        pendingKeyRef.current = pendingKey;
    }, [pendingKey]);

    /**
     * 把纯状态机的一步结果同步到 ref（给 SSE/timer 回调读）+ UI 镜像。
     * 值与上次相同就原样返回 previous，避免每条 SSE 都触发一次重渲染。
     */
    const publishLive = useCallback((state: LiveBufferState, buffer: RelayLog[], key: string) => {
        liveStateRef.current = state;
        setLiveFrozen((previous) => (previous === state.frozen ? previous : state.frozen));
        setIsResuming((previous) => (previous === state.resuming ? previous : state.resuming));
        setPendingState((previous) =>
            previous.key === key && previous.count === buffer.length && previous.overflow === state.overflowed
                ? previous
                : { key, count: buffer.length, overflow: state.overflowed }
        );
    }, []);
    const publishLiveRef = useRef(publishLive);
    const logsQuery = useInfiniteQuery({
        enabled,
        queryKey,
        initialPageParam: page ?? 1,
        queryFn: async ({ pageParam }) => {
            const params = new URLSearchParams();
            params.set('page', String(pageParam));
            params.set('page_size', String(pageSize));
            appendOptionalParam(params, 'user_id', userID);
            appendOptionalParam(params, 'api_key_id', apiKeyID);
            appendOptionalParam(params, 'request_source', requestSource);
            appendOptionalParam(params, 'endpoint', endpoint);
            appendOptionalParam(params, 'provider', provider);
            appendOptionalParam(params, 'model', model);
            appendOptionalParam(params, 'start_time', startTime);
            appendOptionalParam(params, 'end_time', endTime);
            appendOptionalParam(params, 'severity', severity);
            appendOptionalParam(params, 'search', search);
            if (retried) params.set('retried', '1');
            if (hideModelTest) params.set('hide_model_test', '1');
            if (upstreamModelMismatch === true) params.set('upstream_model_mismatch', '1');
            if (upstreamModelMismatch === false) params.set('upstream_model_mismatch', '0');
            const result = await apiClient.get<RelayLog[] | null>(`/api/v1/log/list?${params.toString()}`);
            return (result ?? []).map(withSource);
        },
        getNextPageParam: (lastPage, allPages) => {
            // In paginated mode (explicit page), never auto-fetch additional pages.
            if (page !== undefined) return undefined;
            if (!lastPage || lastPage.length < pageSize) return undefined;
            return allPages.length + 1;
        },
        staleTime: 0,
        refetchOnMount: 'always',
        // 切成功/失败等筛选时 queryKey 变化会让 data 短暂为 undefined，列表整列闪空、
        // 等一次网络往返才回来。这里只在**筛选签名没变**时（同条件重取 / 换页）保留上一份
        // 数据先渲染，保证不闪空；筛选一变就放弃旧数据，宁可闪一次空态 ——
        // 否则屏幕上留下的是上一个筛选的结果，用户看到的就是"筛选不生效"。
        placeholderData: (previousData, previousQuery) =>
            previousQuery && logsFilterSignature(previousQuery.queryKey) === logsFilterSignature(queryKey)
                ? previousData
                : undefined,
        // 非实时(SSE)模式：每 3 秒轻量重取第 1 页，让新日志不必手动刷新即可出现。
        // live=true 时由 EventSource 推流接管，此处关闭轮询避免重复拉取。
        // 分页模式(page 明确指定)下不轮询：
        //   1) 用户正在翻历史页，每 3 秒把当前页重拉一次纯属浪费，还会跟翻页
        //      请求抢同一个连接/同一份 DB 扫描，翻页就显得卡；
        //   2) 翻页时 placeholderData 会先用上一页数据渲染，轮询一插进来容易让
        //      刚翻到的页被旧数据顶掉(revalidate 覆盖)。
        // 实时性由 live(SSE) 模式负责；非 live 的无限滚动仍保留轮询。
        // 自动刷新开着但 SSE 断了：按所选节奏兜底重取（暂停时不取，免得列表在用户眼皮底下变）。
        refetchInterval: live
            ? (!isConnected && !isLivePaused && livePollFallbackMs ? livePollFallbackMs : false)
            : page !== undefined ? false : 3000,
        // 详情打开（冻结）期间不许有背景重取改背后的列表：窗口聚焦 / 网络重连默认都会重取，
        // 那会在用户读详情时把背后整块列表换掉（关掉后滚动位置/行都对不上）。
        // 跟着冻结闩一起关；已经在飞的那种由 freeze() 里的 cancelQueries 丢弃。
        refetchOnWindowFocus: !liveFrozen,
        refetchOnReconnect: !liveFrozen,
        refetchIntervalInBackground: false,
    });

    const logs = useMemo(() => {
        const pages = logsQuery.data?.pages ?? [];
        const seen = new Set<number>();
        const merged: RelayLog[] = [];

        for (const page of pages) {
            for (const log of page) {
                if (seen.has(log.id)) continue;
                seen.add(log.id);
                merged.push(log);
            }
        }

        merged.sort(compareRelayLogsDesc);
        return merged;
    }, [logsQuery.data]);

    useEffect(() => {
        latestLogIDRef.current = logs.reduce((maxID, log) => Math.max(maxID, log.id), 0);
    }, [logs]);
    const loadMore = useCallback(async () => {
        if (!logsQuery.hasNextPage) return;
        if (logsQuery.isFetchingNextPage) return;

        try {
            await logsQuery.fetchNextPage();
        } catch (e) {
            logger.error('加载更多日志失败:', e);
        }
    }, [logsQuery]);

    /** 重取当前列表；返回是否真的拿到了数据（恢复流程靠它决定要不要解冻）。 */
    const refresh = useCallback(async (): Promise<boolean> => {
        try {
            // Keep already loaded pages visible while the server is rechecked.
            // resetQueries drops the infinite-query page set back to page 1, which
            // makes older loaded logs look as if they disappeared after refresh.
            const result = await logsQuery.refetch();
            return !result.isError;
        } catch (e) {
            logger.error('刷新日志失败:', e);
            return false;
        }
    }, [logsQuery]);

    /**
     * 把一批日志插到第 1 页顶部（已在列表里的按 id 跳过）。返回实际插入条数。
     * 旧列表的 GET 结果永远不会经过这里（恢复流程会先校验列表签名），所以
     * “较早的 GET 覆盖较新的插入”不可能发生：插入总是发生在一次成功的 GET 之后、
     * 并且 prepend+去重会把两边重合的 id 收成一个。
     */
    const insertLogs = useCallback((batch: RelayLog[]): number => {
        if (batch.length === 0) return 0;
        let inserted: number[] = [];
        queryClient.setQueryData(
            queryKey,
            (old: InfiniteData<RelayLog[], number> | undefined) => {
                if (page === 1) {
                    const current = old?.pages[0] ?? [];
                    const existing = new Set(current.map((item) => item.id));
                    const byID = new Map([...batch, ...current].map((item) => [item.id, item]));
                    const first = Array.from(byID.values()).sort(compareRelayLogsDesc).slice(0, pageSize);
                    inserted = first.map((item) => item.id).filter((id) => !existing.has(id));
                    return { pages: [first], pageParams: [1] };
                }
                if (!old) {
                    const fresh = batch.slice().sort(compareRelayLogsDesc);
                    inserted = fresh.map((item) => item.id);
                    return { pages: [fresh], pageParams: [1] };
                }
                const merged = prependLogBatch(old.pages, batch);
                inserted = merged.inserted;
                if (inserted.length === 0) return old;
                return {
                    ...old,
                    pages: merged.pages,
                    pageParams: old.pageParams.length === merged.pages.length ? old.pageParams : [1],
                };
            }
        );
        if (inserted.length > 0) onLiveInsertedRef.current?.(inserted);
        return inserted.length;
    }, [page, pageSize, queryClient, queryKey]);
    const insertLogsRef = useRef(insertLogs);
    useEffect(() => {
        insertLogsRef.current = insertLogs;
        publishLiveRef.current = publishLive;
    }, [insertLogs, publishLive]);

    // 定时合并：没暂停时每 liveFlushMs 插一次；暂停解除时立即补插一次。
    useEffect(() => {
        if (!live || isLivePaused) return;
        const step = (key: string) => {
            // ⚠ timer 回调可能抢在「冻结」那次渲染 / 本 effect 清理之前跑一拍：
            // 这里用 ref 再判一次闩（tickLiveBuffer 内部读 state.frozen），
            // 只靠 effect 清理挡不住那一拍。
            const next = tickLiveBuffer({
                buffer: pendingRef.current,
                state: liveStateRef.current,
                live,
                paused: livePausedRef.current,
            });
            pendingRef.current = next.buffer;
            publishLiveRef.current(next.state, next.buffer, key);
            if (next.insert.length > 0) insertLogsRef.current(next.insert);
        };
        step(pendingKey);
        if (liveFlushMs <= 0) return;
        const timer = setInterval(() => step(pendingKey), liveFlushMs);
        return () => clearInterval(timer);
    }, [isLivePaused, live, liveFlushMs, pendingKey]);

    /**
     * 同步冻结实时插入（详情打开的第一步就调它，不经过渲染/effect/DOM 观察）。
     * - 闩：关掉详情不会自动解开，否则下一条 SSE 会把积压一次性顶到列表上；
     * - 同时取消在飞的列表 GET：它的响应落地会把背后列表换掉（行/滚动位置都会跑）。
     *   React Query 会丢弃被 cancelQueries 取消那次的响应，不提交数据。
     */
    const freeze = useCallback(() => {
        const step = freezeLiveBuffer({ state: liveStateRef.current, buffer: pendingRef.current });
        pendingRef.current = step.buffer;
        publishLive(step.state, step.buffer, pendingKeyRef.current);
        void queryClient.cancelQueries({ queryKey, exact: true });
    }, [publishLive, queryClient, queryKey]);

    /**
     * 显式恢复（用户点「N 条新日志」或手动刷新）：一次明确的恢复流程。
     * 1) 单飞：已有恢复在飞就忽略重复点（beginResume 返回 null）；
     * 2) 整段 GET 期间**保持冻结**，新 SSE 只进缓冲；
     * 3) GET 成功且列表签名没变 → 把缓冲整批与刚 GET 到的数据合并去重（insertLogs）后再解冻；
     *    所以不会「先插 200 行再收缩回 20 行」，也不依赖 GET 一定包含最近 1 秒内未落库的日志；
     * 4) GET 失败 → 继续冻结，缓冲与溢出标记原样保留，用户可以再点一次（不清空、不丢行）。
     */
    const resume = useCallback(async () => {
        const started = beginResume({ state: liveStateRef.current, buffer: pendingRef.current, key: pendingKey });
        if (!started) return;
        pendingRef.current = started.buffer;
        publishLive(started.state, started.buffer, pendingKey);
        const ok = await refresh();
        const settled = settleResume({
            state: liveStateRef.current,
            buffer: pendingRef.current,
            ok,
            currentKey: pendingKeyRef.current,
        });
        pendingRef.current = settled.buffer;
        publishLive(settled.state, settled.buffer, pendingKeyRef.current);
        if (settled.insert.length > 0) insertLogsRef.current(settled.insert);
    }, [pendingKey, publishLive, refresh]);

    useEffect(() => {
        let cancelled = false;
        const clearReconnectTimer = () => {
            if (!reconnectTimerRef.current) return;
            clearTimeout(reconnectTimerRef.current);
            reconnectTimerRef.current = null;
        };

        const closeEventSource = () => {
            eventSourceRef.current?.close();
            eventSourceRef.current = null;
        };

        // 筛选/页码一变（本 effect 依赖 queryKey）旧缓冲就不属于新列表了：丢掉。
        // 冻结闩/单飞恢复/溢出标记也一并归零：新列表还没有内容可「顶走」，
        // 继续闩着只会让自动刷新永久停摆（在飞的旧恢复会被签名校验作废）。
        pendingRef.current = [];
        publishLiveRef.current(INITIAL_LIVE_BUFFER_STATE, [], pendingKey);

        if (!live) {
            clearReconnectTimer();
            closeEventSource();
            reconnectAttemptRef.current = 0;
            return () => {
                cancelled = true;
                clearReconnectTimer();
            };
        }
        const scheduleReconnect = (nextConnect: () => Promise<void>) => {
            if (cancelled) return;
            const attempt = reconnectAttemptRef.current;
            reconnectAttemptRef.current += 1;
            const delay = Math.min(
                LOG_STREAM_RECONNECT_BASE_MS * (2 ** Math.min(attempt, 5)),
                LOG_STREAM_RECONNECT_MAX_MS
            );

            clearReconnectTimer();
            reconnectTimerRef.current = setTimeout(() => {
                reconnectTimerRef.current = null;
                void nextConnect();
            }, delay);
        };

        const connect = async () => {
            clearReconnectTimer();
            closeEventSource();

            try {
            const params = new URLSearchParams();
            appendOptionalParam(params, 'user_id', userID);
            appendOptionalParam(params, 'api_key_id', apiKeyID);
            appendOptionalParam(params, 'request_source', requestSource);
            appendOptionalParam(params, 'endpoint', endpoint);
            appendOptionalParam(params, 'provider', provider);
            appendOptionalParam(params, 'model', model);
            appendOptionalParam(params, 'start_time', startTime);
            appendOptionalParam(params, 'end_time', endTime);
            appendOptionalParam(params, 'severity', severity);
            appendOptionalParam(params, 'search', search);
            if (retried) params.set('retried', '1');
            if (hideModelTest) params.set('hide_model_test', '1');
            if (upstreamModelMismatch === true) params.set('upstream_model_mismatch', '1');
            if (upstreamModelMismatch === false) params.set('upstream_model_mismatch', '0');
                const suffix = params.toString() ? `?${params.toString()}` : '';
                const { token } = await apiClient.get<{ token: string }>(`/api/v1/log/stream-token${suffix}`);
                if (cancelled) return;
                const streamParams = new URLSearchParams({ token });
                appendOptionalParam(streamParams, 'request_source', requestSource);
                const sinceID = Math.max(latestLogIDRef.current, pendingRef.current[0]?.id ?? 0);
                if (sinceID > 0) {
                    streamParams.set('since_id', String(sinceID));
                }
                const eventSource = new EventSource(`${API_BASE_URL}/api/v1/log/stream?${streamParams.toString()}`);
                eventSourceRef.current = eventSource;

                eventSource.onopen = () => {
                    const wasReconnecting = reconnectAttemptRef.current > 0;
                    reconnectAttemptRef.current = 0;
                    setIsConnected(true);
                    setError(null);
                    // Reconnect must not repaint a frozen or scrolled log list.
                    // Explicit resume reconciles the bounded SSE buffer by GET.
                    if (wasReconnecting && !liveStateRef.current.frozen && !livePausedRef.current) {
                        void queryClient.invalidateQueries({ queryKey, exact: true });
                    }
                };
                eventSource.onmessage = (event) => {
                    try {
                        // Live tail only makes sense on the newest page. When the user has
                        // paged into history (page > 1), never inject a brand-new log into
                        // that page's cache — it would jam the newest record onto an old page.
                        if (page !== undefined && page !== 1) return;
                        if (cancelled) return;
                        const log = withSource(JSON.parse(event.data));
                        if (!logMatchesTimeRange(log, startTime, endTime)) return;
                        if (!logMatchesLiveFilters(log, { requestSource, endpoint, provider, model, severity, search, retried, hideModelTest, upstreamModelMismatch })) return;
                        // 先进缓冲；「来一条插一条」且没冻结/没被暂停时立刻插，其余交给定时合并。
                        // 判定全在纯状态机里（冻结优先、缓冲满就记溢出）。
                        const step = receiveLiveLog({
                            buffer: pendingRef.current,
                            state: liveStateRef.current,
                            log,
                            live,
                            flushMs: liveFlushMsRef.current,
                            paused: livePausedRef.current,
            });
                        pendingRef.current = step.buffer;
                        publishLiveRef.current(step.state, step.buffer, pendingKey);
                        if (step.insert.length > 0) insertLogsRef.current(step.insert);
                    } catch (e) {
                        logger.error('解析日志数据失败:', e);
                    }
                };

                eventSource.onerror = () => {
                    if (cancelled) return;
                    setIsConnected(false);
                    eventSource.close();
                    eventSourceRef.current = null;
                    setError(new Error('SSE disconnected, reconnecting'));
                    scheduleReconnect(connect);
                };
            } catch (e) {
                if (cancelled) return;
                setIsConnected(false);
                scheduleReconnect(connect);
                setError(e instanceof Error ? e : new Error('获取 stream token 失败'));
                logger.error('获取 stream token 失败:', e);
            }
        };

        void connect();

        return () => {
            cancelled = true;
            clearReconnectTimer();
            closeEventSource();
            reconnectAttemptRef.current = 0;
            setIsConnected(false);
        };
    }, [apiKeyID, endpoint, hideModelTest, live, model, page, pageSize, pendingKey, provider, queryClient, queryKey, retried, search, severity, startTime, endTime, upstreamModelMismatch, userID, requestSource, withSource]);

    const clear = useCallback(() => {
        queryClient.removeQueries({ queryKey, exact: true });
    }, [queryClient, queryKey]);

    return {
        logs,
        isConnected,
        error,
        isFetching: logsQuery.isFetching,
        isQueryError: logsQuery.isError,
        queryError: logsQuery.error,
        hasMore: !!logsQuery.hasNextPage,
        isLoading: logsQuery.isLoading,
        isLoadingMore: logsQuery.isFetchingNextPage,
        isRefreshing: logsQuery.isRefetching && !logsQuery.isFetchingNextPage,
        loadMore,
        refresh,
        clear,
        /** 缓冲里等着插入的新日志条数（暂停/详情冻结时累积）。 */
        pendingCount,
        /** 缓冲曾经满过（最旧的一条被挤掉）→ UI 只显示「200+」。 */
        pendingOverflow,
        /** 详情打开期间的冻结闩是否还在（只有一次成功的恢复 GET 会解开）。 */
        isLiveFrozen: liveFrozen,
        /** 恢复 GET 正在跑（单飞；UI 用它禁用重复点）。 */
        isResuming,
        /** 同步冻结实时插入（详情打开的第一步）。 */
        freeze,
        /** 显式恢复：异步，整段 GET 期间保持冻结，成功后合并去重才解冻。 */
        resume,
    };
}
