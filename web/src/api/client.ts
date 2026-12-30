import type { QueryClient } from '@tanstack/react-query';
import type { ApiError } from './types';
import { HttpStatus } from './types';

export const API_BASE_URL = process.env.NEXT_PUBLIC_API_BASE_URL || '.';

export function apiCredentialsMode(): RequestCredentials {
    return /^(?:https?:)?\/\//i.test(API_BASE_URL) ? 'include' : 'same-origin';
}

// A late logout response carries Set-Cookie. Wait for it before issuing a new login.
let pendingLogout: Promise<void> | null = null;

export async function logoutServerSession(): Promise<void> {
    if (typeof fetch !== 'function') return;
    if (!pendingLogout) {
        pendingLogout = fetch(`${API_BASE_URL}/api/v1/user/logout`, {
            method: 'POST', credentials: apiCredentialsMode(),
        }).then(() => {}, () => {}).finally(() => { pendingLogout = null; });
    }
    await pendingLogout;
}

/**
 * 请求失败时抛出的错误对象：保留 HTTP 状态码和响应体细节，
 * 方便调用方用 `instanceof ApiRequestError` / `error.code` 分支，
 * 而不是去猜一个裸对象。
 */
export class ApiRequestError extends Error implements ApiError {
    readonly code: number;
    readonly details?: unknown;

    constructor(code: number, message: string, details?: unknown) {
        super(message);
        this.name = 'ApiRequestError';
        this.code = code;
        this.details = details;
    }
}

/**
 * 获取认证 Store（延迟导入以避免循环依赖）
 */
let getAuthStore: (() => { token: string | null; logout: () => void }) | null = null;

export function setAuthStoreGetter(getter: () => { token: string | null; logout: () => void }) {
    getAuthStore = getter;
}

/**
 * 全局 QueryClient 注册表：QueryProvider 挂载时登记，认证切换时用它
 * 同步取消在途请求并清空所有用户缓存（见 auth-store 的会话切换）。
 * 由 api 层持有可避免 auth-store -> provider -> React 的额外依赖。
 */
let sharedQueryClient: QueryClient | null = null;
let resetPending = false;

export function setSharedQueryClient(client: QueryClient | null) {
    sharedQueryClient = client;
    // 早于 Provider 登记发生的认证切换（如子组件首帧的 checkAuth）：
    // 等 client 一登记就补一次清空，不能把旧会话缓存留给新身份。
    if (client && resetPending) {
        resetPending = false;
        void client.cancelQueries();
        client.clear();
    }
}

export function getSharedQueryClient(): QueryClient | null {
    return sharedQueryClient;
}

/**
 * 会话身份 getter 注册表：auth-store 是唯一定义者，缓存键等纯模块通过这里读取，
 * 免得 log keys -> auth-store -> 各类 alias 依赖把纯键函数拖进组件层。
 * 未登记时只能是 anonymous（不可能是某位用户的身份）。
 */
let viewerScopeGetter: () => string = () => 'anonymous';

export function setViewerScopeGetter(getter: () => string) {
    viewerScopeGetter = getter;
}

export function getViewerScope(): string {
    return viewerScopeGetter();
}

/**
 * 同步取消所有在途查询，再清空查询/变更缓存。两件事必须按这个顺序做：
 * 先取消，旧响应就没有机会在清空后重新写回缓存。
 */
export function resetUserCaches(client: QueryClient | null = sharedQueryClient): void {
    if (!client) {
        resetPending = true;
        return;
    }
    resetPending = false;
    void client.cancelQueries();
    client.clear();
}

/** 一次请求发出时绑定的身份：token + 不透明会话 id 必须同时匹配。 */
interface RequestIdentity {
    token: string | null;
    viewerScope: string;
}

function currentRequestIdentity(): RequestIdentity {
    return {
        token: currentAuthToken(),
        viewerScope: getViewerScope(),
    };
}

/**
 * 全局错误处理。401 只登出「发起这次请求时的身份」：
 * token 与会话 id 同时相等才算同一身份。只比 token 不够 —— 同一把 API Key
 * 登出后再登录，token 相同但 sessionId 已换，旧请求的 401 不能踢掉新会话。
 */
const handleError = (error: ApiError, identity: RequestIdentity) => {
    // 只打印状态码和文案：details 可能带响应体，不值得复制进控制台。
    console.error('API Error:', error.code, error.message);

    if (error.code !== HttpStatus.UNAUTHORIZED || !getAuthStore) return;
    const store = getAuthStore();
    if (store.token === identity.token && getViewerScope() === identity.viewerScope) {
        store.logout();
    }
};

function summarizeHTMLResponse(value: string): string | undefined {
    if (!/<\/?[a-z][\s\S]*>/i.test(value)) return undefined;
    const title = value.match(/<title[^>]*>([\s\S]*?)<\/title>/i)?.[1]
        || value.match(/<h1[^>]*>([\s\S]*?)<\/h1>/i)?.[1];
    const server = [...value.matchAll(/<center[^>]*>([\s\S]*?)<\/center>/gi)]
        .map((match) => match[1]?.replace(/<[^>]+>/g, ' ').replace(/\s+/g, ' ').trim())
        .filter(Boolean)
        .at(-1);
    const cleanTitle = title?.replace(/<[^>]+>/g, ' ').replace(/\s+/g, ' ').trim();
    if (cleanTitle && server && server !== cleanTitle) return `${cleanTitle} (${server})`;
    return cleanTitle || 'HTML error page returned by upstream proxy';
}

function sanitizeErrorMessage(value: string): string {
    const trimmed = value.trim();
    if (!trimmed) return trimmed;
    return summarizeHTMLResponse(trimmed) ?? trimmed;
}

/**
 * 处理响应
 */
async function handleResponse<T>(response: Response, identity: RequestIdentity, logoutOn401 = true): Promise<T> {
    const contentType = response.headers.get('content-type');
    const isJson = contentType?.includes('application/json');

    let data: unknown;
    if (isJson) {
        data = await response.json();
    } else {
        data = await response.text();
    }

    if (!response.ok) {
        const payload = data && typeof data === 'object' ? data as Record<string, unknown> : undefined;
        const error = new ApiRequestError(
            response.status,
            (payload && typeof payload.message === 'string')
                ? sanitizeErrorMessage(payload.message)
                : (typeof data === 'string' ? sanitizeErrorMessage(data) : response.statusText),
            payload && 'details' in payload ? payload.details : payload,
        );

        if (logoutOn401) handleError(error, identity);
        throw error;
    }

    // 如果是标准的 ApiResponse 格式，返回 data 字段
    if (data && typeof data === 'object' && 'data' in data) {
        return data.data as T;
    }

    return data as T;
}

/**
 * 带上登录 token 的请求头（从 zustand store 取）。也导出给需要裸 fetch 的
 * 端点用（如鹈鹕 PNG 的字节上传——apiClient.post 只会发 JSON）。
 */
export function authHeaders(state?: { isAuthenticated: boolean; token: string | null; user: unknown }): Headers {
    if (state && !state.isAuthenticated && !state.token && !state.user) throw new Error('Not authenticated');
    const headers = new Headers();
    const token = currentAuthToken();
    if (token) {
        headers.set('Authorization', `Bearer ${token}`);
    }
    return headers;
}

/** 当前请求实际带出去的身份（只在内存里比较，不写日志/DOM）。 */
function currentAuthToken(): string | null {
    if (typeof window === 'undefined' || !getAuthStore) return null;
    return getAuthStore().token;
}

/**
 * 以 Blob 取回二进制资源（如日志里另存的图片）。
 * `<img src>` 带不了 Authorization 头，所以要先这样拉下来再转 object URL。
 * 出错时与 JSON 请求一样抛 ApiError（401 照样触发登出）。
 */
async function requestBlob(path: string, options?: { signal?: AbortSignal }): Promise<Blob> {
    const identity = currentRequestIdentity();
    const response = await fetch(`${API_BASE_URL}${path}`, {
        method: 'GET',
        credentials: apiCredentialsMode(),
        headers: authHeaders(),
        signal: options?.signal,
    });
    if (!response.ok) {
        return handleResponse<never>(response, identity);
    }
    return response.blob();
}

/**
 * 发送请求
 */
async function request<T>(
    method: string,
    path: string,
    body?: BodyInit,
    params?: Record<string, string | number | boolean>,
    // 可选：调用方传入 AbortSignal 以取消这单次请求（不传时行为完全不变）。
    options?: { signal?: AbortSignal; logoutOn401?: boolean; readSuccess?: (response: Response) => Promise<T> }
): Promise<T> {
    if (pendingLogout && method === 'POST' && (path === '/api/v1/user/login' || path === '/api/v1/user/register')) {
        await pendingLogout;
    }
    // 构建 URL
    const searchParams = params ? new URLSearchParams(
        Object.entries(params).map(([k, v]) => [k, String(v)])
    ).toString() : '';
    const url = `${API_BASE_URL}${path}${searchParams ? `?${searchParams}` : ''}`;

    // 构建请求头
    const identity = currentRequestIdentity();
    const headers = authHeaders();

    // 只在有 body 时设置 Content-Type
    if (body) {
        headers.set('Content-Type', 'application/json');
    }

    // 发送请求
    const response = await fetch(url.toString(), {
        method,
        credentials: apiCredentialsMode(),
        headers,
        body,
        signal: options?.signal,
    });

    if (response.ok && options?.readSuccess) return options.readSuccess(response);
    return handleResponse<T>(response, identity, options?.logoutOn401);
}

/**
 * API 客户端 - 基础 HTTP 方法
 */
export const apiClient = {
    /**
     * GET 请求
     */
    get: <T>(path: string, params?: Record<string, string | number | boolean>, options?: { signal?: AbortSignal; logoutOn401?: boolean }): Promise<T> =>
        request<T>('GET', path, undefined, params, options),

    /**
     * GET 二进制（Blob），带登录 token。
     */
    getBlob: (path: string, options?: { signal?: AbortSignal }): Promise<Blob> =>
        requestBlob(path, options),

    /**
     * POST 请求
     */
    post: <T>(path: string, data?: unknown, params?: Record<string, string | number | boolean>, options?: { signal?: AbortSignal; readSuccess?: (response: Response) => Promise<T> }): Promise<T> =>
        request<T>('POST', path, data ? JSON.stringify(data) : undefined, params, options),

    /**
     * PUT 请求
     */
    put: <T>(path: string, data?: unknown, params?: Record<string, string | number | boolean>, options?: { signal?: AbortSignal }): Promise<T> =>
        request<T>('PUT', path, data ? JSON.stringify(data) : undefined, params, options),

    /**
     * DELETE 请求
     */
    delete: <T>(path: string, params?: Record<string, string | number | boolean>, options?: { signal?: AbortSignal }): Promise<T> =>
        request<T>('DELETE', path, undefined, params, options),

    /**
     * PATCH 请求
     */
    patch: <T>(path: string, data?: unknown, params?: Record<string, string | number | boolean>, options?: { signal?: AbortSignal }): Promise<T> =>
        request<T>('PATCH', path, data ? JSON.stringify(data) : undefined, params, options),
};

