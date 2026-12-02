import { apiClient, API_BASE_URL } from '../client';
import { logger } from '@/lib/logger';
// 冻结闩 / 缓冲 / 恢复的判定全在纯状态机里（lib/log-live-buffer.ts，node 测试直接跑真模块），
// 这里只负责执行它的输出：setQueryData 合并、refetch、取消在途请求。
import { useEffect, useRef, useState } from 'react';
import type { RequestState } from './types';
function mergeRequestState(current: RequestState, incoming: RequestState): RequestState {
    const currentFinished = current.status !== 'running';
    const incomingFinished = incoming.status !== 'running';
    if (currentFinished !== incomingFinished) {
        return incomingFinished ? incoming : current;
    }
    const currentAttempts = current.attempts?.length ?? 0;
    const incomingAttempts = incoming.attempts?.length ?? 0;
    if (incoming.round !== current.round) {
        return incoming.round > current.round ? incoming : current;
    }
    if (incomingAttempts !== currentAttempts) {
        return incomingAttempts > currentAttempts ? incoming : current;
    }
    return incoming;
}


/**
 * 订阅实时请求状态流（running 日志）
 * 用于显示"调用中"状态，点击后查看每轮重试详情
 */
export function useRequestStateStream(enabled = true) {
    const [states, setStates] = useState<RequestState[]>([]);
    const [isConnected, setIsConnected] = useState(false);
    const eventSourceRef = useRef<EventSource | null>(null);
    const reconnectTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

    useEffect(() => {
        if (!enabled) {
            setStates([]);
            setIsConnected(false);
            return;
        }
        let cancelled = false;
        let reconnectAttempt = 0;
        let eventSeq = 0;
        let appliedSnapshotSeq = 0;
        const lastEventSeqByID = new Map<number, number>();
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
            const now = Date.now();
            const fiveMinutesAgo = now - 5 * 60 * 1000;
            const tenMinutesAgo = now - 10 * 60 * 1000;
            setStates((prev) => prev.filter((state) => {
                if (state.status === 'running') {
                    return new Date(state.started_at).getTime() > tenMinutesAgo;
                }
                if (!state.finished_at) return true;
                return new Date(state.finished_at).getTime() > fiveMinutesAgo;
            }));
        }, 30000);
        return () => clearInterval(cleanup);
    }, []);

    return {
        states,
        isConnected,
        runningCount: states.filter((state) => state.status === 'running').length,
    };
}
