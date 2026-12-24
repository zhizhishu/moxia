import { apiClient, API_BASE_URL } from '../client';
import { useEffect, useState } from 'react';
import { useAuthStore } from '@/api/endpoints/user/auth-store';
import type { RequestState } from './types';
import { LiveView } from './live-view';

type Display = { scope: string; states: RequestState[]; connected: boolean; gap: boolean };
const empty = (scope: string, gap = false): Display => ({ scope, states: [], connected: false, gap });

export function useRequestStateStream(enabled = true) {
    const scope = useAuthStore(s => s.sessionId + ':' + (s.user?.role ?? ''));
    const [display, setDisplay] = useState<Display>(() => empty(scope));
    useEffect(() => {
        setDisplay(empty(scope));
        if (!enabled) return;
        let closed = false, generation = 0, attempt = 0, hadGap = false;
        let lastComplete: LiveView | undefined;
        let source: EventSource | undefined;
        let retry: ReturnType<typeof setTimeout> | undefined;
        let paint: ReturnType<typeof setTimeout> | undefined;
        let expire: ReturnType<typeof setTimeout> | undefined;
        const clear = () => {
            source?.close();
            clearTimeout(paint);
            clearTimeout(expire);
            paint = expire = undefined;
        };
        const displayView = (view: LiveView, connected: boolean) => {
            if (closed || view !== lastComplete) return;
            clearTimeout(expire);
            const { rows, nextIn } = view.visible(performance.now());
            setDisplay({ scope, states: rows, connected, gap: hadGap || view.hasGap });
            if (Number.isFinite(nextIn)) expire = setTimeout(() => displayView(view, connected), Math.max(1, Math.ceil(nextIn)));
        };
        const connect = async () => {
            const id = ++generation;
            const active = () => !closed && id === generation;
            const retryFresh = (retainLast = false) => {
                if (!active()) return;
                generation++;
                clear();
                hadGap = true;
                if (!retainLast) lastComplete = undefined;
                if (lastComplete) displayView(lastComplete, false);
                else setDisplay(empty(scope, true));
                retry = setTimeout(() => void connect(), Math.min(1000 * 2 ** Math.min(attempt++, 4), 15000));
            };
            try {
                const { token } = await apiClient.get<{ token: string }>('/api/v1/log/stream-token');
                if (!active()) return;
                const view = new LiveView();
                source = new EventSource(`${API_BASE_URL}/api/v1/log/stream-state?view=2&token=${encodeURIComponent(token)}`);
                const publish = () => {
                    paint = undefined;
                    if (!active() || !view.ready) return;
                    lastComplete = view;
                    displayView(view, true);
                };
                source.onmessage = e => {
                    if (!active()) return;
                    try {
                        const frame = JSON.parse(e.data);
                        const status = view.accept(frame, performance.now());
                        if (status === 'gap') return retryFresh();
                        if (view.ready) attempt = 0;
                        if (view.ready && paint === undefined && (status === 'changed' || frame.kind === 'clock')) {
                            paint = setTimeout(publish, 16);
                        }
                    } catch { retryFresh(); }
                };
                source.addEventListener('resync', () => retryFresh());
                source.onerror = () => retryFresh(true);
            } catch { retryFresh(); }
        };
        void connect();
        return () => { closed = true; clear(); clearTimeout(retry); };
    }, [enabled, scope]);
    const current = enabled && display.scope === scope ? display : empty(scope);
    return { states: current.states, isConnected: current.connected, hasGap: current.gap,
        runningCount: current.states.filter(s => s.status === 'running').length };
}
