export const SW_MESSAGE_TYPE = {
    SKIP_WAITING: 'SKIP_WAITING',
    CLEAR_CACHE: 'CLEAR_CACHE',
    CACHE_CLEARED: 'CACHE_CLEARED',
} as const;

export type SwMessageType = (typeof SW_MESSAGE_TYPE)[keyof typeof SW_MESSAGE_TYPE];

// Keep in sync with `web/public/sw.js`
export const MOXIA_CACHE_PREFIX = 'moxia-';
export const MOXIA_STATIC_CACHE_NAME = 'moxia-static-v1';
export const MOXIA_APP_CACHE_NAME = 'moxia-app-v1';
// Font cache is version-independent and should persist across updates
export const MOXIA_FONT_CACHE_NAME = 'moxia-font';

/** 当前 worker 使用的缓存。 */
export const CURRENT_CACHE_NAMES: readonly string[] = [MOXIA_STATIC_CACHE_NAME, MOXIA_APP_CACHE_NAME, MOXIA_FONT_CACHE_NAME];

// 只认我们自己命名的缓存：字体缓存固定名，加上 moxia-static-v<N> / moxia-app-v<N>。
// 任意 moxia-* 可能是别的应用（同源部署两个前端很常见），不纳入清理范围。
const OWNED_DATA_CACHE_PATTERN = /^moxia-(?:static|app)-v\d+$/;

/** 只认我们自己命名的缓存；不是「同源所有缓存」，也不是「同前缀所有缓存」。 */
export function isOwnedCacheName(name: string) {
    return name === MOXIA_FONT_CACHE_NAME || (name.startsWith(MOXIA_CACHE_PREFIX) && OWNED_DATA_CACHE_PATTERN.test(name));
}

export function isCurrentCacheName(name: string) {
    return CURRENT_CACHE_NAMES.includes(name);
}

export function isFontCacheName(name: string) {
    return name === MOXIA_FONT_CACHE_NAME;
}

/** activate 自动清理的候选：自己的缓存里，不是当前版本的那些。 */
export function cachesToDeleteOnActivate(names: readonly string[]): string[] {
    return names.filter((name) => isOwnedCacheName(name) && !isCurrentCacheName(name));
}

/** 用户点「清缓存」：自己的应用/静态缓存清掉，字体缓存保留。 */
export function cachesToDeleteOnClear(names: readonly string[]): string[] {
    return names.filter((name) => isOwnedCacheName(name) && !isFontCacheName(name));
}

// 我们只注册一个 Service Worker：sw-register.tsx 里 `register('/sw.js', { scope: '/' })`。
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
