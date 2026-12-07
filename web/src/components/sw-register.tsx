'use client';

import { useEffect } from 'react';
import { ownedServiceWorkerRegistrations } from '@/lib/sw';

/**
 * Service Worker 已退役（见 `web/public/sw.js` 的 tombstone）。
 *
 * 这里**不再注册**任何 worker，也不再因为 controllerchange 强制刷新页面：只把自己
 * 那份 /sw.js + / 的注册 update 一下，让浏览器取到 tombstone、清完缓存后自行注销。
 * getRegistrations() / update() 的失败（包括同步抛错）一律吞掉——退不掉也不该影响页面。
 */
export function ServiceWorkerRegister() {
    useEffect(() => {
        if (typeof window === 'undefined') return;
        if (process.env.NODE_ENV !== 'production') return;

        void (async () => {
            try {
                if (!('serviceWorker' in navigator)) return;
                const container = navigator.serviceWorker;
                if (typeof container.getRegistrations !== 'function') return;
                const registrations = await container.getRegistrations();
                await Promise.all(
                    ownedServiceWorkerRegistrations(registrations, window.location.origin).map(async (registration) => {
                        try {
                            await registration.update();
                        } catch {
                            // 单个注册更新失败（含同步抛错）不影响其余
                        }
                    }),
                );
            } catch {
                // navigator.serviceWorker 取不到 / getRegistrations 同步抛错：退不掉也不影响页面
            }
        })();
    }, []);

    return null;
}
