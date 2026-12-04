// Service Worker for Moxia PWA
// Next.js: hashed assets under /_next/static/ are immutable (Cache First)

/**
 * Cache naming
 * - Prefix MUST match `web/src/lib/sw.ts` (MOXIA_CACHE_PREFIX / LEGACY_CACHE_PREFIX)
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

// Previous brand caches. They are OURS (same product, renamed), so they are the only
// old caches this worker may ever touch — never a cache belonging to another app.
const LEGACY_CACHE_PREFIX = 'octopus';
const LEGACY_CACHE_NAMES = {
    static: `${LEGACY_CACHE_PREFIX}-static-${CACHE_VERSION}`,
    app: `${LEGACY_CACHE_PREFIX}-app-${CACHE_VERSION}`,
    font: `${LEGACY_CACHE_PREFIX}-font`,
};

/**
 * Retention policy (deliberate, not automatic):
 * A tab that is still open keeps running the previous frontend build until it reloads.
 * Its hashed /_next/static chunks and prefetched data live in the LEGACY caches, so those
 * are retained on activate and are still consulted on cache misses. Retire them only by an
 * explicit edit of this list (after no old tab can be running); bumping CACHE_VERSION alone
 * must never start deleting them.
 */
const RETAINED_LEGACY_CACHES = [LEGACY_CACHE_NAMES.static, LEGACY_CACHE_NAMES.app, LEGACY_CACHE_NAMES.font];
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
            // Copy fonts from the previous brand cache (old cache is always preserved:
            // if the copy fails it stays the only usable copy).
            await copyLegacyFonts();
            // Delete only our own caches that are neither current nor explicitly retained.
            await deleteOwnedUnretainedCaches();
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
        event.respondWith(cacheFirst(request, [CACHE_NAMES.font, LEGACY_CACHE_NAMES.font]));
        return;
    }

    // /_next/static/ 资源：Cache First（带哈希，永不变）
    // 仍然保留的旧 static 缓存一起查：还没刷新的标签页请求的旧哈希分块只存在那里。
    if (url.pathname.startsWith('/_next/static/')) {
        event.respondWith(cacheFirst(request, [CACHE_NAMES.static, LEGACY_CACHE_NAMES.static]));
        return;
    }

    // /_next/data/ (预取数据)：Network First
    if (url.pathname.startsWith('/_next/data/')) {
        event.respondWith(networkFirst(request, CACHE_NAMES.app, { fallbackCaches: legacyAppCaches() }));
        return;
    }

    // 页面导航：Network First，离线时返回缓存
    if (request.mode === 'navigate') {
        event.respondWith(networkFirst(request, CACHE_NAMES.app, { fallbackUrl: '/', fallbackCaches: legacyAppCaches() }));
        return;
    }

    // 其他静态资源（public 目录）：Stale While Revalidate
    event.respondWith(staleWhileRevalidate(request, CACHE_NAMES.app));
});

function legacyAppCaches() {
    return [LEGACY_CACHE_NAMES.app];
}

// ============ 缓存策略 ============

/**
 * 依次在这些缓存里找（第一个是写入口，其余只读）：
 * 先看新缓存，再看保留的旧品牌缓存，都没有才算未命中。
 */
async function matchAcrossCaches(request, cacheNames) {
    for (const name of cacheNames) {
        if (!(await caches.has(name))) continue;
        const cache = await caches.open(name);
        const cached = await cache.match(request);
        if (cached) return cached;
    }
    return null;
}

/**
 * Cache First：优先缓存，适用于带哈希的不变资源
 */
async function cacheFirst(request, cacheNames) {
    const cached = await matchAcrossCaches(request, cacheNames);
    if (cached) {
        return cached;
    }

    try {
        const response = await fetch(request);
        if (response.ok) {
            const cache = await caches.open(cacheNames[0]);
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
async function networkFirst(request, cacheName, { fallbackUrl = null, fallbackCaches = [] } = {}) {
    const cache = await caches.open(cacheName);
    try {
        const response = await fetch(request);
        if (response.ok) {
            cache.put(request, response.clone());
        }
        return response;
    } catch {
        const cached = (await cache.match(request)) || (await matchAcrossCaches(request, fallbackCaches));
        if (cached) {
            return cached;
        }
        // 如果有 fallback（通常是首页），返回 fallback
        if (fallbackUrl) {
            const fallback = (await cache.match(fallbackUrl)) || (await matchAcrossCaches(fallbackUrl, fallbackCaches));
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
    const cached = (await cache.match(request)) || (await matchAcrossCaches(request, legacyAppCaches()));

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
            // PRESERVE both font caches - fonts should persist across updates.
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

/** 我们自己的缓存：字体缓存固定名，或 <brand>-static-v<N> / <brand>-app-v<N>。
 * 同源可能有别的应用的 `moxia-other` / `octopus-other` 缓存，一概不认。 */
function isOwnedCacheName(name) {
    return name === CACHE_NAMES.font || name === LEGACY_CACHE_NAMES.font || /^(?:moxia|octopus)-(?:static|app)-v\d+$/.test(name);
}

/** 当前正在用的缓存 + 明确保留的旧品牌缓存。 */
function isRetainedCacheName(name) {
    return CURRENT_CACHE_NAMES.includes(name) || RETAINED_LEGACY_CACHES.includes(name);
}

/** activate 自动清理：只删自己的、且不在保留名单里的缓存。 */
async function deleteOwnedUnretainedCaches() {
    const names = await caches.keys();
    const deletions = names
        .filter((name) => isOwnedCacheName(name))
        .filter((name) => !isRetainedCacheName(name))
        .map((name) => caches.delete(name));
    await Promise.all(deletions);
}

/** 用户点「清缓存」：只清自己的应用/静态缓存；新旧字体缓存都保留。 */
async function deleteOwnedAppCaches() {
    const fonts = new Set([CACHE_NAMES.font, LEGACY_CACHE_NAMES.font]);
    const names = await caches.keys();
    const deletions = names
        .filter((name) => isOwnedCacheName(name))
        .filter((name) => !fonts.has(name))
        .map((name) => caches.delete(name));
    await Promise.all(deletions);
}

/**
 * 把旧品牌字体缓存复制到新缓存。任何一步失败都只放弃复制：旧缓存绝不删除、也不清空，
 * 不会因为改名把用户已经下载的字体弄丢，也不会动无关的字体条目。
 */
async function copyLegacyFonts() {
    try {
        if (!(await caches.has(LEGACY_CACHE_NAMES.font))) return;
        const owned = await caches.open(CACHE_NAMES.font);
        if ((await owned.keys()).length > 0) return; // 新缓存已有字体，不重复搬
        const legacy = await caches.open(LEGACY_CACHE_NAMES.font);
        const requests = await legacy.keys();
        for (const request of requests) {
            const response = await legacy.match(request);
            if (!response) continue;
            try {
                await owned.put(request, response);
            } catch {
                // 单条失败就跳过；旧缓存仍然完整。
            }
        }
    } catch {
        // 旧字体缓存保留，下次 activate 再试。
    }
}
