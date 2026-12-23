import { apiClient, API_BASE_URL } from '../client';
import { logger } from '@/lib/logger';
// 冻结闩 / 缓冲 / 恢复的判定全在纯状态机里（lib/log-live-buffer.ts，node 测试直接跑真模块），
// 这里只负责执行它的输出：setQueryData 合并、refetch、取消在途请求。
//
// 合并/分区/过期规则同样挪到了纯模块 request-state-feed.ts（node 测试直接压真模块）：
// 这里只做「收到帧就合并、定时按服务端 expires_at 淘汰、断开重连补快照」。
import { useEffect, useRef, useState } from 'react';
import type { RequestState } from './types';
import { mergeRequestState, pruneRequestStates } from './request-state-feed';


/**
 * 订阅实时请求状态流（running 日志）
 * 用于显示"调用中"状态，点击后查看每轮重试详情
 */
export function useRequestStateStream(enabled = true) {
    const [states, setStates] = useState<RequestState[]>([]);
    const [isConnected, setIsConnected] = useState(false);
    const eventSourceRef = useRef<EventSource | null>(null);
    const reconnectTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
    // 帧序号表跟着连接走，但放在 ref 里：淘汰终态行时必须同步删掉对应条目，否则 Map 只涨不落。
    const lastEventSeqByIDRef = useRef<Map<number, number>>(new Map());

    useEffect(() => {
        if (!enabled) {
            setStates([]);
            setIsConnected(false);
            // 关掉观测就同时丢掉帧序号：换账号/换页面时不复用上一份归属缓存。
            lastEventSeqByIDRef.current.clear();
            return;
        }
        let cancelled = false;
        let reconnectAttempt = 0;
        let eventSeq = 0;
        let appliedSnapshotSeq = 0;
        const lastEventSeqByID = lastEventSeqByIDRef.current;
        // 每条连接从 0 重新编号，所以旧序号必须先清掉：跨连接的序号会把「快照里已经没有」
        // 误判成「刚收到过更新」，让已结束/已被服务端删掉的行永远留在 running 分区。
        lastEventSeqByID.clear();
        const mergeState = (state: RequestState) => {
            const seq = ++eventSeq;
            lastEventSeqByID.set(state.id, seq);
            setStates((prev) => {
                const index = prev.findIndex((item) => item.id === state.id);
                if (index < 0) return [state, ...prev];
                const updated = [...prev];
                updated[index] = mergeRequestState(prev[index], state);
                return updated;
            });
        };
        const mergeSnapshot = (snapshot: RequestState[], startedSeq: number) => {
            if (startedSeq < appliedSnapshotSeq) return;
            appliedSnapshotSeq = startedSeq;
            const liveIDs = new Set(snapshot.map((state) => state.id));
            setStates((prev) => {
                const merged = new Map<number, RequestState>();
                for (const state of prev) {
                    const seenAfterStart = (lastEventSeqByID.get(state.id) ?? 0) > startedSeq;
                    if (state.status === 'running' && !liveIDs.has(state.id) && !seenAfterStart) continue;
                    merged.set(state.id, state);
                }
                for (const state of snapshot) {
                    const current = merged.get(state.id);
                    merged.set(state.id, current ? mergeRequestState(current, state) : state);
                }
                return Array.from(merged.values()).sort((a, b) => b.id - a.id);
            });
        };
        const refreshSnapshot = async () => {
            const startedSeq = eventSeq;
            const snapshot = await apiClient.get<RequestState[]>('/api/v1/log/state-snapshot');
            if (!cancelled) mergeSnapshot(snapshot, startedSeq);
        };

        const connect = async () => {
            eventSourceRef.current?.close();
            try {
                // EventSource cannot attach Authorization headers. Reuse the same short-lived,
                // one-shot stream token as persisted relay logs instead of exposing state publicly.
                const { token } = await apiClient.get<{ token: string }>('/api/v1/log/stream-token');
                if (cancelled) return;
                const eventSource = new EventSource(`${API_BASE_URL}/api/v1/log/stream-state?token=${encodeURIComponent(token)}`);
                eventSourceRef.current = eventSource;
                eventSource.onopen = () => {
                    reconnectAttempt = 0;
                    setIsConnected(true);
                    void refreshSnapshot();
                };
                eventSource.onmessage = (event) => {
                    try {
                        mergeState(JSON.parse(event.data) as RequestState);
                    } catch (err) {
                        logger.error('[RequestStateStream] Parse error:', err);
                    }
                };
                // 服务端订阅积压超过硬上限时会发一个 reset：那段增量可能整段缺失（不是少一行），
                // 所以丢掉本地帧序号、重拉一次权威快照。不重连、不重建队列（在线继续）。
                eventSource.addEventListener('resync', () => {
                    lastEventSeqByID.clear();
                    void refreshSnapshot().catch((err) => logger.error('[RequestStateStream] Resync snapshot error:', err));
                });
                eventSource.onerror = () => {
                    eventSource.close();
                    if (cancelled) return;
                    setIsConnected(false);
                    const delay = Math.min(1000 * (2 ** Math.min(reconnectAttempt++, 5)), 15000);
                    reconnectTimerRef.current = setTimeout(() => void connect(), delay);
                };
            } catch (err) {
                if (cancelled) return;
                setIsConnected(false);
                    const delay = Math.min(1000 * (2 ** Math.min(reconnectAttempt++, 5)), 15000);
                    reconnectTimerRef.current = setTimeout(() => void connect(), delay);
                logger.error('[RequestStateStream] Connection error:', err);
            }
        };

        // Fill the refresh/navigation gap before the live connection is ready.
        // Use the same monotonic merge path as reconnect to avoid racing the
        // initial SSE events with a stale snapshot.
        void refreshSnapshot().catch((err) => logger.error('[RequestStateStream] Snapshot error:', err));
        void connect();

        return () => {
            cancelled = true;
            eventSourceRef.current?.close();
            if (reconnectTimerRef.current) clearTimeout(reconnectTimerRef.current);
            setIsConnected(false);
        };
    }, [enabled]);

    useEffect(() => {
        const cleanup = setInterval(() => {
            // 终态按服务端 expires_at（= 完成时间 + 30–60s 设置）淘汰；running 不按本地时长删。
            setStates((prev) => {
                const next = pruneRequestStates(prev, Date.now());
                if (next === prev) return prev;
                const liveIDs = new Set(next.map((state) => state.id));
                for (const id of lastEventSeqByIDRef.current.keys()) {
                    if (!liveIDs.has(id)) lastEventSeqByIDRef.current.delete(id);
                }
                return next;
            });
        }, 5000);
        return () => clearInterval(cleanup);
    }, []);

    return {
        states,
        isConnected,
        runningCount: states.filter((state) => state.status === 'running').length,
    };
}
