import { useCallback, useEffect, useRef, useState } from 'react';
import { logger } from '@/lib/logger';
import { apiClient, API_BASE_URL } from '../log/client';
import type { RoutingSnapshot, RoutingSummary, RoutingTrace, RoutingUserSeen } from './types';

export interface UseRoutingStreamOptions {
    canvasPlanID?: number;
    onCanvasChange?: () => void;
    enabled?: boolean;
    /** 0 或缺省看全部用户，>0 只看这个用户。 */
    userID?: number;
}

export interface UseRoutingStreamResult {
    routes: RoutingTrace[];
    summary: RoutingSummary;
    usersSeen: RoutingUserSeen[];
    gatewayLabel: string;
    /** 服务端时间 - 本地时间；快照没到之前是 0。 */
    serverTimeSkewMs: number;
    isConnected: boolean;
    isLoading: boolean;
    /** 重取一次快照；禁用时立刻返回，出错只记日志、不抛。 */
    refresh: () => Promise<void>;
}

const MAX_ROUTES = 120;
const RECONNECT_BASE_MS = 1000;
const RECONNECT_MAX_MS = 15000;
const EMPTY_SUMMARY: RoutingSummary = { total: 0, rerouted: 0, errors: 0 };

function startedAtMs(trace: RoutingTrace): number {
    if (!trace.started_at) return 0;
    const parsed = Date.parse(trace.started_at);
    return Number.isFinite(parsed) ? parsed : 0;
}

function byNewest(a: RoutingTrace, b: RoutingTrace): number {
    const dt = startedAtMs(b) - startedAtMs(a);
    if (dt !== 0) return dt;
    if (Boolean(a.hydrated) !== Boolean(b.hydrated)) return a.hydrated ? 1 : -1;
    return b.id - a.id;
}

function isTraceRerouted(trace: RoutingTrace): boolean {
    if (trace.rerouted !== undefined) return trace.rerouted;
    const tries = trace.tries ?? [];
    if (tries.length <= 1) return false;
    let firstChannel = 0;
    for (const attempt of tries) {
        if (!attempt.channel_id || attempt.status === 'skipped') continue;
        if (!firstChannel) {
            firstChannel = attempt.channel_id;
            continue;
        }
        if (attempt.channel_id !== firstChannel) return true;
    }
    return false;
}

function isTraceError(trace: RoutingTrace): boolean {
    if (trace.status === 'failed') return true;
    return trace.done && trace.status !== 'success' && trace.status !== 'ok' && trace.status !== 'canceled';
}

function computeSummary(routes: readonly RoutingTrace[]): RoutingSummary {
    let rerouted = 0;
    let errors = 0;
    for (const trace of routes) {
        if (isTraceRerouted(trace)) rerouted += 1;
        if (isTraceError(trace)) errors += 1;
    }
    return { total: routes.length, rerouted, errors };
}

function withTrace(prev: RoutingTrace[], trace: RoutingTrace): RoutingTrace[] {
    const next = prev.filter((item) => item.id !== trace.id);
    next.push(trace);
    next.sort(byNewest);
    return next.length > MAX_ROUTES ? next.slice(0, MAX_ROUTES) : next;
}

function mergeUserSeen(prev: RoutingUserSeen[], trace: RoutingTrace, isNewTrace: boolean): RoutingUserSeen[] {
    const uid = trace.user_id ?? 0;
    if (uid <= 0) return prev;
    const found = prev.find((item) => item.user_id === uid);
    if (!found) {
        const next = [...prev, { user_id: uid, user_name: trace.user_name || '', request_count: 1 }];
        next.sort((a, b) => b.request_count - a.request_count || a.user_id - b.user_id);
        return next;
    }
    if (!isNewTrace && (!trace.user_name || found.user_name === trace.user_name)) return prev;
    const next = prev.map((item) =>
        item.user_id === uid
            ? {
                  ...item,
                  user_name: trace.user_name || item.user_name,
                  request_count: isNewTrace ? item.request_count + 1 : item.request_count,
              }
            : item
    );
    next.sort((a, b) => b.request_count - a.request_count || a.user_id - b.user_id);
    return next;
}

/** 快照打底 + SSE 追增量；每个作用域一套水位，切换时先清空上一作用域的数据。 */
export function useRoutingStream(options?: UseRoutingStreamOptions): UseRoutingStreamResult {
    const enabled = options?.enabled ?? true;
    const userID = options?.userID ?? 0;
    const canvas = options?.canvasPlanID ?? 0;
    const onChange = useRef(options?.onCanvasChange);
    onChange.current = options?.onCanvasChange;
    const [routes, setRoutes] = useState<RoutingTrace[]>([]);
    const [summary, setSummary] = useState<RoutingSummary>(EMPTY_SUMMARY);
    const [usersSeen, setUsersSeen] = useState<RoutingUserSeen[]>([]);
    const [gatewayLabel, setGatewayLabel] = useState('');
    const [serverTimeSkewMs, setServerTimeSkewMs] = useState(0);
    const [isConnected, setIsConnected] = useState(false);
    const [isLoading, setIsLoading] = useState(enabled);
    const refreshRef = useRef<(() => Promise<void>) | null>(null);

    useEffect(() => {
        setRoutes([]);
        setSummary(EMPTY_SUMMARY);
        setUsersSeen([]);
        setGatewayLabel('');
        setServerTimeSkewMs(0);
        setIsConnected(false);
        refreshRef.current = null;
        if (!enabled) {
            setIsLoading(false);
            return;
        }
        setIsLoading(true);
        let cancelled = false;
        let source: EventSource | null = null;
        let reconnectTimer: ReturnType<typeof setTimeout> | null = null;
        let attempt = 0;
        let eventSeq = 0;
        let synced = false;
        let watchdog: ReturnType<typeof setTimeout> | undefined;
        let snapshotSeq = -1;
        let metaSeq = -1;
        const seqByID = new Map<number, number>();
        const sseAtByID = new Map<number, number>();
        const query = userID > 0 ? `?user_id=${userID}` : '';

        const applySnapshot = (snapshot: RoutingSnapshot, startedSeq: number) => {
            if (startedSeq < snapshotSeq) return;
            snapshotSeq = startedSeq;
            const incoming = snapshot.routes ?? [];
            setRoutes((prev) => {
                const merged = new Map<number, RoutingTrace>();
                for (const trace of prev) {
                    if ((sseAtByID.get(trace.id) ?? -1) > startedSeq) merged.set(trace.id, trace);
                }
                for (const trace of incoming) {
                    if ((sseAtByID.get(trace.id) ?? -1) > startedSeq) continue;
                    seqByID.set(trace.id, Math.max(seqByID.get(trace.id) ?? -1, trace.seq ?? 0));
                    merged.set(trace.id, trace);
                }
                const next = [...merged.values()].sort(byNewest).slice(0, MAX_ROUTES);
                setSummary(computeSummary(next));
                return next;
            });
            if (startedSeq >= metaSeq) {
                metaSeq = startedSeq;
                setUsersSeen(snapshot.users_seen ?? []);
                setGatewayLabel(snapshot.gateway_label ?? '');
                if (typeof snapshot.server_time_ms === 'number' && snapshot.server_time_ms > 0) {
                    setServerTimeSkewMs(snapshot.server_time_ms - Date.now());
                }
            }
            setIsLoading(false);
        };

        const applyRoute = (trace: RoutingTrace) => {
            if (!trace || typeof trace.id !== 'number') return;
            if (userID > 0 && trace.user_id !== userID) return;
            const isNewTrace = !seqByID.has(trace.id);
            const last = seqByID.get(trace.id) ?? -1;
            const incoming = typeof trace.seq === 'number' && trace.seq > 0 ? trace.seq : last + 1;
            if (incoming <= last) return;
            seqByID.set(trace.id, incoming);
            sseAtByID.set(trace.id, ++eventSeq);
            setRoutes((prev) => {
                const next = withTrace(prev, trace);
                setSummary(computeSummary(next));
                return next;
            });
            setUsersSeen((prev) => mergeUserSeen(prev, trace, isNewTrace));
            setIsLoading(false);
        };

        const fetchSnapshot = async (): Promise<void> => {
            if (canvas) return;
            const startedSeq = eventSeq;
            const snapshot = await apiClient.get<RoutingSnapshot>(`/api/v1/routing/snapshot${query}`);
            if (!cancelled) applySnapshot(snapshot, startedSeq);
        };

        function scheduleReconnect() {
            if (cancelled) return;
            setIsConnected(false);
            if (canvas) {
                synced = false;
                setRoutes([]);
                clearTimeout(watchdog);
            }
            const delay = Math.min(RECONNECT_BASE_MS * 2 ** Math.min(attempt++, 4), RECONNECT_MAX_MS);
            if (reconnectTimer) clearTimeout(reconnectTimer);
            reconnectTimer = setTimeout(() => {
                reconnectTimer = null;
                void connect();
            }, delay);
        }

        async function connect(): Promise<void> {
            source?.close();
            source = null;
            try {
                // EventSource 带不了 Authorization：沿用持久化日志的短期一次性 token。
                const { token } = await apiClient.get<{ token: string }>('/api/v1/log/stream-token');
                if (cancelled) return;
                const scope = canvas ? `&canvas_plan_id=${canvas}` : userID > 0 ? `&user_id=${userID}` : '';
                const next = new EventSource(`${API_BASE_URL}/api/v1/routing/stream?token=${encodeURIComponent(token)}${scope}`);
                source = next;
                next.onopen = () => {
                    if (cancelled) return;
                    attempt = 0;
                    if (!canvas) setIsConnected(true);
                };
                const onEvent = (type: 'snapshot' | 'route') => (event: Event) => {
                    if (cancelled || source !== next) return;
                    try {
                        const raw = JSON.parse((event as MessageEvent<string>).data) as RoutingSnapshot | RoutingTrace;
                        if (canvas) {
                            if (raw.canvas_plan_id !== canvas || (!synced && type !== 'snapshot')) return;
                            if (type === 'snapshot') {
                                if (!synced) onChange.current?.();
                                synced = true;
                                setIsConnected(true);
                                seqByID.clear();
                                sseAtByID.clear();
                                armWatchdog();
                            }
                        }
                        if (type === 'snapshot') applySnapshot(raw as RoutingSnapshot, eventSeq);
                        else applyRoute(raw as RoutingTrace);
                    } catch (err) {
                        logger.error(`[RoutingStream] ${type} parse error:`, err);
                    }
                };
                const lost = () => {
                    if (cancelled || source !== next) return;
                    next.close();
                    source = null;
                    scheduleReconnect();
                };
                function armWatchdog() {
                    clearTimeout(watchdog);
                    watchdog = setTimeout(lost, 35_000);
                }
                if (canvas) {
                    // An open socket alone is not proof that this plan is live.
                    armWatchdog();
                    next.addEventListener('canvas-snapshot', onEvent('snapshot'));
                    next.addEventListener('canvas-route', onEvent('route'));
                    next.addEventListener('canvas-config', event => {
                        if (!cancelled && source === next && Number((event as MessageEvent).data) === canvas) onChange.current?.();
                    });
                } else {
                    next.addEventListener('snapshot', onEvent('snapshot'));
                    next.addEventListener('route', onEvent('route'));
                }
                next.onerror = lost;
            } catch (err) {
                if (cancelled) return;
                logger.error('[RoutingStream] Connect error:', err);
                scheduleReconnect();
            }
        }

        const refresh = async (): Promise<void> => {
            if (cancelled) return;
            setIsLoading(true);
            try {
                await fetchSnapshot();
            } catch (err) {
                if (cancelled) return;
                logger.error('[RoutingStream] Refresh error:', err);
                setIsLoading(false);
            }
        };
        refreshRef.current = refresh;
        void refresh();
        void connect();

        return () => {
            cancelled = true;
            clearTimeout(watchdog);
            refreshRef.current = null;
            source?.close();
            source = null;
            if (reconnectTimer) clearTimeout(reconnectTimer);
            setIsConnected(false);
        };
    }, [enabled, userID, canvas]);

    const refresh = useCallback(async () => {
        await (refreshRef.current?.() ?? Promise.resolve());
    }, []);

    return { routes, summary, usersSeen, gatewayLabel, serverTimeSkewMs, isConnected, isLoading, refresh };
}
