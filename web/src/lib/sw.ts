export const SW_MESSAGE_TYPE = {
    SKIP_WAITING: 'SKIP_WAITING',
    CLEAR_CACHE: 'CLEAR_CACHE',
    CACHE_CLEARED: 'CACHE_CLEARED',
} as const;

export type SwMessageType = (typeof SW_MESSAGE_TYPE)[keyof typeof SW_MESSAGE_TYPE];

// Keep in sync with `web/public/sw.js`
// MOXIA_STATIC/APP_CACHE_NAME 只是「我们自己的缓存」命名样本：SW 退役后不再读写它们，
// 存量安装留下的同名缓存由 cachesToDeleteOnClear / clearOwnedAppCaches 清掉。
export const MOXIA_CACHE_PREFIX = 'moxia-';
export const MOXIA_STATIC_CACHE_NAME = 'moxia-static-v1';
export const MOXIA_APP_CACHE_NAME = 'moxia-app-v1';
// Font cache is version-independent and should persist across updates
export const MOXIA_FONT_CACHE_NAME = 'moxia-font';

// SW 已退役：没有「当前版本」名单了，任何版本的 moxia-static/app 缓存都由
// clearOwnedAppCaches 清掉；下面这些名字只是「哪些缓存属于我们」的判定契约。
// 只认我们自己命名的缓存：字体缓存固定名，加上 moxia-static-v<N> / moxia-app-v<N>。
// 任意 moxia-* 可能是别的应用（同源部署两个前端很常见），不纳入清理范围。
const OWNED_DATA_CACHE_PATTERN = /^moxia-(?:static|app)-v\d+$/;

/** 只认我们自己命名的缓存；不是「同源所有缓存」，也不是「同前缀所有缓存」。 */
export function isOwnedCacheName(name: string) {
    return name === MOXIA_FONT_CACHE_NAME || (name.startsWith(MOXIA_CACHE_PREFIX) && OWNED_DATA_CACHE_PATTERN.test(name));
}

export function isFontCacheName(name: string) {
    return name === MOXIA_FONT_CACHE_NAME;
}

/**
 * 直接从当前线程清掉自己的应用/静态缓存（设置页「强制刷新」用）。
 *
 * SW 已退役，页面可能根本没有活着的 worker，所以这里直接走 CacheStorage，不依赖
 * controller/postMessage。任何一步不可用或失败都只算「没清成」，一律不往外抛：
 * 没有 caches（SSR/老浏览器）、keys() 抛错、单个 delete 失败都不影响调用方刷新。
 */
export async function clearOwnedAppCaches(): Promise<void> {
    let names: readonly string[] = [];
    try {
        // `caches` 可能是 getter（被策略拦住时连 typeof 都会抛），取用和 keys() 一起放进 try。
        if (typeof caches === 'undefined') return;
        names = await caches.keys();
    } catch {
        return;
    }
    await Promise.all(
        cachesToDeleteOnClear(names).map(async (name) => {
            try {
                await caches.delete(name);
            } catch {
                // 单个缓存删不掉不影响其余；调用方只关心「尽力清」
            }
        }),
    );
}

/** 用户点「清缓存」：自己的应用/静态缓存清掉，字体缓存保留。 */
export function cachesToDeleteOnClear(names: readonly string[]): string[] {
    return names.filter((name) => isOwnedCacheName(name) && !isFontCacheName(name));
}

// 只认一个 Service Worker 脚本：/sw.js（现在是退役 tombstone，不再注册；sw-register.tsx
// 只把已有注册 update 一下，让它自己注销）。
export const SERVICE_WORKER_SCRIPT_PATH = '/sw.js';
export const SERVICE_WORKER_SCOPE_PATH = '/';

export function ownedServiceWorkerScriptUrl(origin: string): string {
    return new URL(SERVICE_WORKER_SCRIPT_PATH, origin).href;
}

export function ownedServiceWorkerScopeUrl(origin: string): string {
    return new URL(SERVICE_WORKER_SCOPE_PATH, origin).href;
}

type RegistrationLike = {
    scope: string;
    active?: { scriptURL: string } | null;
    installing?: { scriptURL: string } | null;
    waiting?: { scriptURL: string } | null;
};

function registrationScriptUrl(registration: RegistrationLike): string {
    return registration.active?.scriptURL ?? registration.waiting?.scriptURL ?? registration.installing?.scriptURL ?? '';
}

/**
 * 严格比对：脚本地址和 scope 都必须是我们自己注册的那一个（/sw.js + /）。
 * 不用 endsWith / 前缀猜 —— 同源别的应用可能也注册了 /other/sw.js。
 */
export function isOwnedServiceWorkerRegistration(registration: RegistrationLike, origin: string): boolean {
    const scriptURL = registrationScriptUrl(registration);
    if (!scriptURL) return false;
    try {
        if (new URL(scriptURL, origin).href !== ownedServiceWorkerScriptUrl(origin)) return false;
        return new URL(registration.scope, origin).href === ownedServiceWorkerScopeUrl(origin);
    } catch {
        return false;
    }
}

/** 注册项里哪些属于我们（用于「清理缓存」时只注销自己的 SW）。 */
export function ownedServiceWorkerRegistrations<T extends RegistrationLike>(registrations: readonly T[], origin: string): T[] {
    return registrations.filter((registration) => isOwnedServiceWorkerRegistration(registration, origin));
}
