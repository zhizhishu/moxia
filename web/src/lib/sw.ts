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

/** 旧品牌缓存前缀：同一产品改名前的缓存，只有这些才允许清理，其它应用的缓存一律不碰。 */
export const LEGACY_CACHE_PREFIX = 'octopus-';
export const LEGACY_FONT_CACHE_NAME = 'octopus-font';

/** 当前 worker 使用的缓存。 */
export const CURRENT_CACHE_NAMES: readonly string[] = [MOXIA_STATIC_CACHE_NAME, MOXIA_APP_CACHE_NAME, MOXIA_FONT_CACHE_NAME];

/**
 * 过渡期保留的旧品牌缓存（必须和 public/sw.js 的 RETAINED_LEGACY_CACHES 一致）。
 * 还没刷新的标签页仍会读这里的旧哈希分块；清理必须显式改这张名单，不能靠升版本号顺手删。
 */
export const RETAINED_LEGACY_CACHE_NAMES: readonly string[] = [
    'octopus-static-v1',
    'octopus-app-v1',
    LEGACY_FONT_CACHE_NAME,
];

// 只认我们自己命名的缓存：字体缓存固定名，加上 <prefix>-static-v<N> / <prefix>-app-v<N>。
// 任意 moxia-* / octopus-* 可能是别的应用（同源部署两个前端很常见），不纳入清理范围。
const OWNED_DATA_CACHE_PATTERN = /^(?:moxia|octopus)-(?:static|app)-v\d+$/;

export function isMoxiaCacheName(name: string) {
    return name === MOXIA_FONT_CACHE_NAME || (name.startsWith(MOXIA_CACHE_PREFIX) && OWNED_DATA_CACHE_PATTERN.test(name));
}

export function isLegacyOwnedCacheName(name: string) {
    return name === LEGACY_FONT_CACHE_NAME || (name.startsWith(LEGACY_CACHE_PREFIX) && OWNED_DATA_CACHE_PATTERN.test(name));
}

/** 只认我们自己命名的缓存；不是「同源所有缓存」，也不是「同前缀所有缓存」。 */
export function isOwnedCacheName(name: string) {
    return isMoxiaCacheName(name) || isLegacyOwnedCacheName(name);
}

export function isFontCacheName(name: string) {
    return name === MOXIA_FONT_CACHE_NAME || name === LEGACY_FONT_CACHE_NAME;
}

export function isRetainedCacheName(name: string) {
    return CURRENT_CACHE_NAMES.includes(name) || RETAINED_LEGACY_CACHE_NAMES.includes(name);
}

/** activate 自动清理的候选：自己的缓存里，既不是当前、也不在保留名单的那些。 */
export function cachesToDeleteOnActivate(names: readonly string[]): string[] {
    return names.filter((name) => isOwnedCacheName(name) && !isRetainedCacheName(name));
}

/** 用户点「清缓存」：自己的应用/静态缓存清掉，新旧字体缓存都保留。 */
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
