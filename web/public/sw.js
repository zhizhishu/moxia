// Service Worker for Moxia PWA
// Next.js: hashed assets under /_next/static/ are immutable (Cache First)

/**
 * Cache naming
 * - Prefix MUST match `web/src/lib/sw.ts` (MOXIA_CACHE_PREFIX)
 * - Bump CACHE_VERSION when you change caching behavior in this file
 * - FONT cache is version-independent (fonts persist across updates)
 */
const CACHE_PREFIX = 'moxia';
const CACHE_VERSION = 'v1';
const CACHE_NAMES = {
    static: `${CACHE_PREFIX}-static-${CACHE_VERSION}`,
    app: `${CACHE_PREFIX}-app-${CACHE_VERSION}`,
    // Font cache is NOT versioned - persists across app updates
    font: `${CACHE_PREFIX}-font`,
};

const CURRENT_CACHE_NAMES = [CACHE_NAMES.static, CACHE_NAMES.app, CACHE_NAMES.font];

const SW_MESSAGE_TYPE = {
    SKIP_WAITING: 'SKIP_WAITING',
    CLEAR_CACHE: 'CLEAR_CACHE',
    CACHE_CLEARED: 'CACHE_CLEARED',
};

// Precache (PWA essentials)
const PRECACHE_URLS = ['/', '/manifest.json', '/web-app-manifest-192x192.png', '/web-app-manifest-512x512.png', '/logo-dark.svg'];

// ============ 安装事件 ============
self.addEventListener('install', (event) => {
    event.waitUntil(
        (async () => {
            // Best-effort precache: if one asset fails, we still want the SW to install.
            try {
                const cache = await caches.open(CACHE_NAMES.app);
                await cache.addAll(PRECACHE_URLS);
            } catch {
                // ignore
            }
            await self.skipWaiting();
        })()
    );
});

// ============ 激活事件 ============
self.addEventListener('activate', (event) => {
    event.waitUntil(
        (async () => {
            // Delete only our own caches that are not the current version.
            await deleteStaleOwnedCaches();
            await self.clients.claim();
        })()
    );
});

// ============ Fetch 事件 ============
self.addEventListener('fetch', (event) => {
    const { request } = event;
    const url = new URL(request.url);

    // 只处理同源 GET 请求
    if (url.origin !== location.origin || request.method !== 'GET') {
        return;
    }

    // 跳过 API 请求和开发环境 HMR
    if (url.pathname.startsWith('/api/') || url.pathname.includes('webpack-hmr')) {
        return;
    }

    // 字体资源：Cache First（永久缓存，跨版本持久化）
    if (url.pathname.endsWith('.woff2') || url.pathname.endsWith('.woff') || url.pathname.endsWith('.ttf')) {
        event.respondWith(cacheFirst(request, CACHE_NAMES.font));
        return;
    }

    // /_next/static/ 资源：Cache First（带哈希，永不变）
    if (url.pathname.startsWith('/_next/static/')) {
        event.respondWith(cacheFirst(request, CACHE_NAMES.static));
        return;
    }

    // /_next/data/ (预取数据)：Network First
    if (url.pathname.startsWith('/_next/data/')) {
        event.respondWith(networkFirst(request, CACHE_NAMES.app));
        return;
    }

    // 页面导航：Network First，离线时返回缓存
    if (request.mode === 'navigate') {
        event.respondWith(networkFirst(request, CACHE_NAMES.app, { fallbackUrl: '/' }));
        return;
    }

    // 其他静态资源（public 目录）：Stale While Revalidate
    event.respondWith(staleWhileRevalidate(request, CACHE_NAMES.app));
});

// ============ 缓存策略 ============

/**
 * Cache First：优先缓存，适用于带哈希的不变资源
 */
async function cacheFirst(request, cacheName) {
    const cache = await caches.open(cacheName);
    const cached = await cache.match(request);
    if (cached) {
        return cached;
    }

    try {
        const response = await fetch(request);
        if (response.ok) {
            cache.put(request, response.clone());
        }
        return response;
    } catch {
        // 离线且无缓存
        return new Response('Offline', { status: 503 });
    }
}

/**
 * Network First：优先网络，适用于需要最新内容的资源
 */
async function networkFirst(request, cacheName, { fallbackUrl = null } = {}) {
    const cache = await caches.open(cacheName);
    try {
        const response = await fetch(request);
        if (response.ok) {
            cache.put(request, response.clone());
        }
        return response;
    } catch {
        const cached = await cache.match(request);
        if (cached) {
            return cached;
        }
        // 如果有 fallback（通常是首页），返回 fallback
        if (fallbackUrl) {
            const fallback = await cache.match(fallbackUrl);
            if (fallback) return fallback;
        }
        return new Response('Offline', { status: 503 });
    }
}

/**
 * Stale While Revalidate：返回缓存同时后台更新
 */
async function staleWhileRevalidate(request, cacheName) {
    const cache = await caches.open(cacheName);
    const cached = await cache.match(request);

    const fetchPromise = fetch(request)
        .then((response) => {
            if (response.ok) {
                cache.put(request, response.clone());
            }
            return response;
        })
        .catch(() => cached || new Response('Offline', { status: 503 }));

    return cached || fetchPromise;
}

// ============ 消息事件 ============
self.addEventListener('message', (event) => {
    const { type } = event.data || {};

    switch (type) {
        case SW_MESSAGE_TYPE.SKIP_WAITING:
            self.skipWaiting();
            break;

        case SW_MESSAGE_TYPE.CLEAR_CACHE:
            // Only clear our own caches (never another app's same-origin caches).
            // PRESERVE the font cache - fonts should persist across updates.
            event.waitUntil(
                (async () => {
                    await deleteOwnedAppCaches();
                    const clients = await self.clients.matchAll();
                    clients.forEach((client) => client.postMessage({ type: SW_MESSAGE_TYPE.CACHE_CLEARED }));
                })()
            );
            break;
    }
});

// ========= Helpers =========

/** 我们自己的缓存：字体缓存固定名，或 moxia-static-v<N> / moxia-app-v<N>。
 * 同源可能有别的应用的 `moxia-other` 缓存，一概不认。 */
function isOwnedCacheName(name) {
    return name === CACHE_NAMES.font || /^moxia-(?:static|app)-v\d+$/.test(name);
}

/** 当前版本的缓存。 */
function isCurrentCacheName(name) {
    return CURRENT_CACHE_NAMES.includes(name);
}

/** activate 自动清理：只删自己的、且不是当前版本的缓存。 */
async function deleteStaleOwnedCaches() {
    const names = await caches.keys();
    const deletions = names
        .filter((name) => isOwnedCacheName(name))
        .filter((name) => !isCurrentCacheName(name))
        .map((name) => caches.delete(name));
    await Promise.all(deletions);
}

/** 用户点「清缓存」：只清自己的应用/静态缓存；字体缓存保留。 */
async function deleteOwnedAppCaches() {
    const names = await caches.keys();
    const deletions = names
        .filter((name) => isOwnedCacheName(name))
        .filter((name) => name !== CACHE_NAMES.font)
        .map((name) => caches.delete(name));
    await Promise.all(deletions);
}
