import { useEffect, useState } from 'react';
import type { CreativeProgress } from '@/api/endpoints/model-audit';

const isForeground = () => typeof document !== 'undefined' && !document.hidden && navigator.onLine !== false;
export function useCreativeForeground() {
    const [front, setFront] = useState(isForeground);
    useEffect(() => {
        const update = () => setFront(isForeground());
        document.addEventListener('visibilitychange', update);
        window.addEventListener('online', update);
        window.addEventListener('offline', update);
        update();
        return () => {
            document.removeEventListener('visibilitychange', update);
            window.removeEventListener('online', update);
            window.removeEventListener('offline', update);
        };
    }, []);
    return front;
}
export function useCreativeClock(p: CreativeProgress | undefined, front: boolean, updatedAt: number) {
    const [now, setNow] = useState(NaN);
    const waiting = !!p?.items.some(i => i.status === 'retry_wait');
    const stamp = p?.server_now;
    useEffect(() => {
        const server = Date.parse(stamp ?? '');
        if (!front || !waiting || !Number.isFinite(server)) { setNow(NaN); return; }
        const start = performance.now();
        const tick = () => setNow(server + Math.max(0, performance.now() - start));
        tick();
        const id = window.setInterval(tick, 1000);
        return () => window.clearInterval(id);
    }, [front, waiting, stamp, updatedAt]);
    return now;
}
