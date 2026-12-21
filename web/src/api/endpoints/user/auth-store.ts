import { create } from 'zustand';
import { createJSONStorage, persist } from 'zustand/middleware';
import { createSafeStorage } from '@/lib/safe-storage';
import { apiClient, getSharedQueryClient, logoutServerSession, resetUserCaches, setAuthStoreGetter, setViewerScopeGetter } from '../../client';
import { logger } from '@/lib/logger';
import type { User } from './types';

/**
 * 认证状态 Store
 *
 * `sessionId` 是当前浏览器会话的**不透明身份**：随机生成、与 token 无关，
 * 只用来给 queryKey 分域（`useAuthStore(s => s.sessionId)`），绝不写进
 * DOM / 日志 / 网络请求。每次认证切换（登录、API Key 登录、登出）都会换新，
 * 常规状态检查（checkAuth）保持稳定；持久化后刷新页面也能恢复同一个身份。
 */
export interface AuthState {
    isAuthenticated: boolean;
    isLoading: boolean;
    isAPIKeyAuth: boolean;
    token: string | null;
    expireAt: string | null;
    user: User | null;
    sessionId: string;

    // Actions
    setAuth: (token: string | null, expireAt: string, user: User) => void;
    setAPIKeyAuth: (apiKey: string) => void;
    checkAuth: () => Promise<void>;
    logout: () => void;
}

// 持久化只写这五个字段；存储层统一走 createSafeStorage()（每个 store 一个实例，隐私模式/配额满也不抛）。
// sessionId 是随机 opaque 值，不是 token 派生标识；不能把 token/其哈希写进键或存储。
type PersistedAuth = Pick<AuthState, 'token' | 'expireAt' | 'isAPIKeyAuth' | 'user' | 'sessionId'>;

const tabSlot = 'moxia-apikey-preview';
type TabPreview = { token: string; sessionId: string };

function saveTabPreview(value: TabPreview | null) {
    if (typeof window === 'undefined') return;
    try {
        if (value) window.sessionStorage.setItem(tabSlot, JSON.stringify(value));
        else window.sessionStorage.removeItem(tabSlot);
    } catch { /* The in-memory session also works without tab storage. */ }
}

function readTabPreview(): TabPreview | null {
    try {
        if (typeof window === 'undefined') return null;
        const v = JSON.parse(window.sessionStorage.getItem(tabSlot) || 'null');
        return v && typeof v.token === 'string' && v.token && typeof v.sessionId === 'string' && v.sessionId
            ? { token: v.token, sessionId: v.sessionId } : null;
    } catch { return null; }
}

// Zustand does not write on a normal merge. Erase pre-cookie credentials on first load.
function scrubLegacyAuth() {
    if (typeof window === 'undefined') return;
    try {
        const disk = window.localStorage;
        const raw = disk.getItem('auth-storage');
        if (!raw) return;
        try {
            const envelope = JSON.parse(raw);
            if (envelope?.state?.token == null) return;
            envelope.state.token = null;
            disk.setItem('auth-storage', JSON.stringify(envelope));
        } catch { disk.removeItem('auth-storage'); }
    } catch { /* Browser storage can be disabled or read-only. */ }
}

let fallbackCounter = 0;

/** 生成不透明、不携带凭据信息的会话身份。 */
function createSessionId(): string {
    const cryptoApi = typeof globalThis !== 'undefined' ? globalThis.crypto : undefined;
    if (cryptoApi && typeof cryptoApi.randomUUID === 'function') {
        return `s_${cryptoApi.randomUUID()}`;
    }
    if (cryptoApi && typeof cryptoApi.getRandomValues === 'function') {
        const bytes = new Uint8Array(16);
        cryptoApi.getRandomValues(bytes);
        return `s_${Array.from(bytes, (byte) => byte.toString(16).padStart(2, '0')).join('')}`;
    }
    fallbackCounter += 1;
    return `s_${Date.now().toString(36)}${fallbackCounter.toString(36)}`;
}

function normalizeSessionId(value: unknown): string {
    return typeof value === 'string' && value.length > 0 ? value : createSessionId();
}

let sessionTransitionDepth = 0;
let checkAuthSequence = 0;

/** 认证切换时同步取消在途请求并清空所有用户缓存（含 mutation 结果）。 */
function isolateSessionCaches(): void {
    try {
        resetUserCaches();
    } catch (error) {
        logger.warn('会话缓存清理失败:', error);
    }
}

/**
 * 认证状态管理 Store（使用 zustand + persist）
 */
export const useAuthStore = create<AuthState>()(
    persist(
        (set, get) => {
            const publishSession = (patch: Partial<AuthState>) => {
                // 顺序契约：先 cancelQueries + clear，再发布新身份；
                // 这样旧请求的响应不可能在清空后写回旧用户的缓存。
                isolateSessionCaches();
                sessionTransitionDepth += 1;
                try {
                    set(patch);
                } finally {
                    sessionTransitionDepth -= 1;
                }
            };

            return {
                isAuthenticated: false,
                isLoading: true,
                isAPIKeyAuth: false,
                token: null,
                expireAt: null,
                user: null,
                sessionId: createSessionId(),

                setAuth: (_token: string | null, expireAt: string, user: User) => {
                    saveTabPreview(null);
                    publishSession({
                        isAuthenticated: true,
                        isAPIKeyAuth: false,
                        token: null,
                        expireAt,
                        user,
                        sessionId: createSessionId(),
                        isLoading: false
                    });
                },

                setAPIKeyAuth: (apiKey: string) => {
                    const sessionId = createSessionId();
                    saveTabPreview({ token: apiKey, sessionId });
                    publishSession({
                        isAuthenticated: true,
                        isAPIKeyAuth: true,
                        token: apiKey,
                        expireAt: null,
                        user: null,
                        sessionId,
                        isLoading: false
                    });
                },

                checkAuth: async () => {
                    const { token, expireAt, isAPIKeyAuth, sessionId, user, isAuthenticated } = get();
                    if (isAPIKeyAuth && !token) { get().logout(); return; }
                    if (!isAPIKeyAuth) {
                        const hasCookieSessionHint = Boolean(expireAt || user || isAuthenticated);
                        if (!hasCookieSessionHint) {
                            isolateSessionCaches();
                            set({ isAuthenticated: false, isLoading: false });
                            return;
                        }
                        if (!expireAt || !(Date.now() < Date.parse(expireAt))) {
                            get().logout();
                            return;
                        }
                    }

                    const run = ++checkAuthSequence;
                    try {
                        // API Key 模式只需校验 key 是否有效即可
                        const endpoint = isAPIKeyAuth ? '/api/v1/apikey/login' : '/api/v1/user/status';
                        const user = await apiClient.get<User | null>(endpoint, undefined, { logoutOn401: false });
                        // 在途期间登录/登出/换号（或有更新的一次状态检查）了：
                        // 这份响应属于旧会话，直接丢弃，既不能覆盖新用户，也不能把新身份踢下线。
                        const current = get();
                        if (run !== checkAuthSequence || current.sessionId !== sessionId || current.token !== token || current.isAPIKeyAuth !== isAPIKeyAuth) {
                            return;
                        }
                        set({ isAuthenticated: true, isLoading: false, user: isAPIKeyAuth ? null : user });
                    } catch (error) {
                        const current = get();
                        if (run !== checkAuthSequence || current.sessionId !== sessionId || current.token !== token || current.isAPIKeyAuth !== isAPIKeyAuth) {
                            return;
                        }
                        logger.error('认证验证失败:', error);
                        current.logout();
                    }
                },

                logout: () => {
                    const { isAPIKeyAuth, isAuthenticated, user, expireAt } = get();
                    const hadWebSession = !isAPIKeyAuth && Boolean(isAuthenticated || user || expireAt);
                    saveTabPreview(null);
                    publishSession({
                        isAuthenticated: false,
                        isAPIKeyAuth: false,
                        token: null,
                        expireAt: null,
                        user: null,
                        sessionId: createSessionId(),
                        isLoading: false
                    });
                    if (hadWebSession) void logoutServerSession();
                }
            };
        },
        {
            name: 'auth-storage',
            storage: createJSONStorage<PersistedAuth>(createSafeStorage),
            partialize: (state) => ({
                token: null,
                expireAt: state.isAPIKeyAuth ? null : state.expireAt,
                isAPIKeyAuth: false,
                user: state.isAPIKeyAuth ? null : state.user,
                sessionId: state.sessionId,
            }),
            // 持久化恢复完成（含失败）同样清一次缓存：恢复出来的身份不能继承
            // 上一轮内存缓存；启动时 client 还没登记也没关系，client 会在登记时补清。
            onRehydrateStorage: () => () => {
                scrubLegacyAuth();
                // 启动时 Provider 还没登记（也没有缓存）就不必排队清空；
                // 异步恢复发生在运行期时 client 已在，恢复出来的身份不能继承旧缓存。
                if (getSharedQueryClient()) isolateSessionCaches();
            },
            merge: (persistedState, currentState): AuthState => {
                const persisted: Partial<PersistedAuth> = persistedState && typeof persistedState === 'object'
                    ? persistedState as Partial<PersistedAuth>
                    : {};
                const preview = readTabPreview();
                const webHint = !preview && !persisted.isAPIKeyAuth && Boolean(persisted.expireAt && persisted.user);
                return {
                    ...currentState,
                    isAuthenticated: false,
                    isLoading: true,
                    token: preview?.token ?? null,
                    isAPIKeyAuth: Boolean(preview),
                    expireAt: webHint ? persisted.expireAt! : null,
                    user: webHint ? persisted.user! : null,
                    sessionId: preview?.sessionId ?? normalizeSessionId(persisted.sessionId),
                };
            },
        }
    )
);

/**
 * 给非 Hook 的缓存键/工具函数用的当前会话身份。
 * 直接返回 sessionId 本身：随机 opaque、不含 token，也不是 token 的弱哈希。
 */
export function getViewerScope(): string {
    return useAuthStore.getState().sessionId;
}

// 让不依赖 React 的缓存键模块（如 log keys）也读到同一个身份：
// 它们从 api/client 的注册表取，而不是 import 本文件（避免把 alias 依赖带进纯键模块）。
setViewerScopeGetter(getViewerScope);

// 手动 setState 改 token（或身份）也必须清缓存并换会话身份：认证切换函数之外的后门同样不能漏。
// 认证切换函数内部已同步清过，这里用 depth 跳过，避免重复 clear / 无限自触发。
useAuthStore.subscribe((state, previousState) => {
    if (sessionTransitionDepth > 0) return;
    const tokenChanged = state.token !== previousState.token;
    const sessionChanged = state.sessionId !== previousState.sessionId;
    if (!tokenChanged && !sessionChanged) return;

    isolateSessionCaches();
    if (!tokenChanged || sessionChanged) return;

    // 只改 token 的后门：同步换掉 sessionId，让 token-only selector 也看到新作用域；
    // depth 让这次嵌套 set 的订阅回调直接返回，不会形成循环。
    sessionTransitionDepth += 1;
    try {
        useAuthStore.setState({ sessionId: createSessionId() });
    } finally {
        sessionTransitionDepth -= 1;
    }
});

// 注册 auth store getter 到 apiClient
if (typeof window !== 'undefined') {
    setAuthStoreGetter(() => {
        const state = useAuthStore.getState();
        return {
            token: state.isAPIKeyAuth ? state.token : null,
            logout: state.logout
        };
    });
}
