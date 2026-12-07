// Moxia Service Worker —— 退役 tombstone（长期保留在 /sw.js）
//
// 这个文件不再缓存任何东西，也不再注册新的 worker。它唯一的职责是：存量浏览器里已经
// 装上的 Moxia SW 拿到这个脚本后，激活时清掉本应用自己的缓存、接管页面，然后把自己
// 注销掉。只要还有存量安装，/sw.js 就必须继续存在并继续被提供：直接删文件会让老
// worker 永远更新不到、永远留在那里。
//
// 约束：
// - 不 precache、不注册 fetch 监听：页面请求一律直连网络。
// - 只碰本应用的缓存名 moxia-static-v<N> / moxia-app-v<N>；字体缓存（moxia-font）与
//   同源其它应用的缓存一律保留。
// - 缓存名必须与 `web/src/lib/sw.ts`（OWNED_DATA_CACHE_PATTERN /
//   MOXIA_FONT_CACHE_NAME）保持一致。
const FONT_CACHE_NAME = 'moxia-font';
const OWNED_DATA_CACHE_PATTERN = /^moxia-(?:static|app)-v\d+$/;

const SW_MESSAGE_TYPE = {
    SKIP_WAITING: 'SKIP_WAITING',
    CLEAR_CACHE: 'CLEAR_CACHE',
    CACHE_CLEARED: 'CACHE_CLEARED',
};

// ============ 安装事件 ============
self.addEventListener('install', (event) => {
    // 不再 precache：装上就直接跳过 waiting。
    event.waitUntil(self.skipWaiting());
});

// ============ 激活事件 ============
self.addEventListener('activate', (event) => {
    event.waitUntil(
        (async () => {
            // 三步彼此独立：任何一步失败都不能拖住另外两步（尤其是最后的注销）。
            try {
                await deleteOwnedAppCaches();
            } catch {
                // 清缓存失败也要继续
            }
            try {
                await self.clients.claim();
            } catch {
                // claim 失败不影响注销
            }
            try {
                await self.registration.unregister();
            } catch {
                // 注销失败：留着也无害，下次激活再试
            }
        })()
    );
});

// ============ 消息事件 ============
self.addEventListener('message', (event) => {
    const { type } = event.data || {};

    switch (type) {
        case SW_MESSAGE_TYPE.SKIP_WAITING:
            // 同样走 waitUntil：事件处理完再回，和 install/activate/CLEAR_CACHE 一致。
            event.waitUntil(self.skipWaiting());
            break;

        case SW_MESSAGE_TYPE.CLEAR_CACHE:
            // 只清自己的应用/静态缓存，字体缓存保留；删失败也照回 CACHE_CLEARED，
            // 否则设置页会一直等一个不会来的确认。
            event.waitUntil(
                (async () => {
                    try {
                        await deleteOwnedAppCaches();
                    } catch {
                        // 清理失败也照样回消息
                    }
                    const clients = await self.clients.matchAll();
                    clients.forEach((client) => client.postMessage({ type: SW_MESSAGE_TYPE.CACHE_CLEARED }));
                })()
            );
            break;
    }
});

// ========= Helpers =========

/** 我们自己的应用/静态缓存（任意版本）；字体缓存与同源其它应用的缓存一律不认。 */
function isOwnedDataCacheName(name) {
    if (name === FONT_CACHE_NAME) return false;
    return OWNED_DATA_CACHE_PATTERN.test(name);
}

/** 删掉所有自己的应用/静态缓存（任意版本）；字体缓存保留。 */
async function deleteOwnedAppCaches() {
    const names = await caches.keys();
    const deletions = names.filter((name) => isOwnedDataCacheName(name)).map((name) => caches.delete(name));
    await Promise.all(deletions);
}
