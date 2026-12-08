import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { apiClient } from '../client';
import { logger } from '@/lib/logger';
import { useAuthStore, type UserUsage, type UserUsageRange, type UserBatchResult } from './user';
import {
    StatsAPIKeyUsage,
    StatsAPIKeyUsageFormatted,
    formatStatsAPIKeyUsage,
} from './stats';

export const API_KEY_ENDPOINT_FAMILIES = ['openai-compatible', 'video', 'gemini', 'anthropic'] as const;
export type APIKeyEndpointFamily = typeof API_KEY_ENDPOINT_FAMILIES[number];
export type APIKeyEndpointFamilyValue = APIKeyEndpointFamily[] | string | null;

/**
 * API Key 数据
 */
export interface APIKey {
    id: number;
    user_id?: number;
    user_name?: string;
    name: string;
    api_key: string;
    enabled: boolean;
    expire_at?: number; // Unix 时间戳（秒），不传表示永不过期
    max_cost?: number; // 不传表示无限制
    // 风控审查的两个旧字段（request_audit / request_audit_threshold）已在 next-1129b 退役：
    // 后端 model.APIKey 不再声明它们（请求体里带了也按未知字段忽略），审查范围改由全局
    // request_audit 设置的三档控制。这里不再声明，避免有人以为「改这个字段能开关审查」。
    supported_models?: string; // 不传表示支持所有模型
    access_plan_ids?: number[];
    endpoint_families?: APIKeyEndpointFamilyValue;
    endpoint_scopes?: APIKeyEndpointFamilyValue;
    allowed_endpoint_families?: APIKeyEndpointFamilyValue;
    endpoint_family_scopes?: APIKeyEndpointFamilyValue;
    default_access_plan_id?: number;
    /**
     * 方案绑定模式：
     *   true  = 跟随主人主档（写入时物化主人唯一主档，主人换主档时自动跟着换）；
     *   false = 管理员显式绑定（默认项失效就进「待配置」，不会被动跟随）。
     */
    access_plan_follows_user?: boolean;
    /** 最近一次转发的时间（Unix 秒，0 = 没用过）和来源 IP。 */
    last_used_at?: number;
    last_used_ip?: string;
    access_plans?: Array<{
        id: number;
        slug: string;
        display_name: string;
        enabled: boolean;
        is_default: boolean;
    }>;
}

/**
 * API Key Stats 响应（包含 stats 和 info）
 */
export interface APIKeyStatsResponse {
    stats: StatsAPIKeyUsage;
    info: APIKey;
}

export interface APIKeyStatsResponseFormatted {
    stats: StatsAPIKeyUsageFormatted;
    info: APIKey;
}

/**
 * 当前会话的 opaque 身份。只在拿到真实 sessionId 时才加进键尾：
 * 旧测试/旧调用点没有会话身份时仍得到原来的键形状（前缀不变，宽失效照旧命中）。
 */
function useViewerScope(): string | null {
    const sessionId = useAuthStore((state) => state.sessionId);
    return typeof sessionId === 'string' && sessionId.length > 0 ? sessionId : null;
}

function viewerScopedKey<T>(key: readonly T[], viewerScope: string | null): readonly (T | string)[] {
    return viewerScope ? [...key, viewerScope] : key;
}

/**
 * API Key 登录 Hook（仅校验 key 是否有效）
 */
export function useAPIKeyLogin() {
    const { setAPIKeyAuth, logout } = useAuthStore();

    return useMutation({
        mutationFn: async (apiKey: string) => {
            // 先设置以便 apiClient 发送请求时带上 token
            setAPIKeyAuth(apiKey);
            await apiClient.get<null>('/api/v1/apikey/login');
            return apiKey;
        },
        onError: (error, apiKey) => {
            // 只撤销这次尝试自己的身份：另一个更晚的登录已经接管时，旧失败不能把人踢下线。
            const state = useAuthStore.getState();
            if (state.isAPIKeyAuth && state.token === apiKey) logout();
            logger.error('API Key 登录失败:', error);
        },
    });
}

/**
 * 获取当前 API Key 的详细统计数据 Hook（仅 API Key 登录用户使用）
 */
export function useAPIKeyDashboardStats() {
    const { isAPIKeyAuth, isAuthenticated } = useAuthStore();
    // 访客（API Key）面板同样按会话分域：换 Key / 登出后绝不能命中上一位访客的统计缓存。
    const viewerScope = useViewerScope() ?? 'anonymous';

    return useQuery({
        queryKey: ['apikey', 'dashboard', 'stats', viewerScope],
        queryFn: () => apiClient.get<APIKeyStatsResponse>('/api/v1/apikey/stats'),
        select: (data): APIKeyStatsResponseFormatted => ({
            stats: formatStatsAPIKeyUsage(data.stats),
            info: data.info,
        }),
        enabled: isAPIKeyAuth && isAuthenticated,
        refetchInterval: 30000,
    });
}

/**
 * 创建 API Key 请求
 */
export type CreateAPIKeyRequest = Omit<APIKey, 'id' | 'api_key'> & { enabled?: boolean };

/**
 * 更新 API Key 请求
 */
export type UpdateAPIKeyRequest = Pick<APIKey, 'id'> & CreateAPIKeyRequest;

/**
 * 获取 API Key 列表 Hook
 *
 * 末尾什么都不传 = 老行为（不带任何 query）：管理员拿到全站、普通用户拿到本人。
 * 日志、风控审查、报表、用量这些老页面继续这么用，别改。
 *
 * - `scope: 'mine'` → `?scope=mine`：只列当前登录用户自己的（Key 页用这个）。
 * - `scope: 'all'`  → `?scope=all`：全站（只有管理员真拿到全站，普通用户后端仍只给本人）。
 * - `userID`        → `?user_id=<id>`：按归属人取。
 * - `enabled: false`：先不拉（等角色/依赖就绪再开）。
 *
 * queryKey 兼容：不带 scope / userID 时前缀仍然是 `['apikeys', 'list']`（老日志、风控、
 * 报表、既有预取都按这个前缀读）；带范围时是 `['apikeys', 'list', { scope, userID }]`，
 * 当前会话存在时还会在键尾追加 opaque sessionId，前缀不变，所以
 * `invalidateQueries({ queryKey: ['apikeys', 'list'] })` 连同当前页的「我的」缓存一起刷到。
 *
 * @example
 * const { data: apiKeys, isLoading, error } = useAPIKeyList({ scope: 'mine' });
 *
 * if (isLoading) return <Loading />;
 * if (error) return <Error message={error.message} />;
 *
 * apiKeys?.forEach(key => console.log(key.name));
 */
export function useAPIKeyList(options?: {
    scope?: 'mine' | 'all';
    userID?: number;
    enabled?: boolean;
}) {
    const scope = options?.scope;
    const userID = options?.userID;
    const viewerScope = useViewerScope();
    // 只有真带了范围才换 key / 拼 query，没带就跟改造前一模一样；
    // viewer scope 只追加在键尾，['apikeys','list'] 前缀和所有宽失效都不变。
    const queryKey = viewerScopedKey(
        scope !== undefined || userID !== undefined
            ? ['apikeys', 'list', { scope: scope ?? null, userID: userID ?? null }]
            : ['apikeys', 'list'],
        viewerScope,
    );
    const query = [
        scope ? `scope=${scope}` : '',
        userID !== undefined ? `user_id=${userID}` : '',
    ].filter(Boolean).join('&');
    return useQuery({
        queryKey,
        queryFn: async () => {
            return apiClient.get<APIKey[]>(`/api/v1/apikey/list${query ? `?${query}` : ''}`);
        },
        enabled: options?.enabled ?? true,
        refetchInterval: 30000,
    });
}

/**
 * 创建 API Key Hook
 *
 * @example
 * const createAPIKey = useCreateAPIKey();
 *
 * createAPIKey.mutate({
 *   name: 'My API Key',
 * });
 */
export function useCreateAPIKey() {
    const queryClient = useQueryClient();

    return useMutation({
        mutationFn: async (data: CreateAPIKeyRequest) => {
            return apiClient.post<APIKey>('/api/v1/apikey/create', data);
        },
        onSuccess: (data) => {
            logger.log('API Key 创建成功:', data.id);
            queryClient.invalidateQueries({ queryKey: ['apikeys', 'list'] });
        },
        onError: (error) => {
            logger.error('API Key 创建失败:', error);
        },
    });
}

/**
 * 更新 API Key Hook
 *
 * @example
 * const updateAPIKey = useUpdateAPIKey();
 *
 * updateAPIKey.mutate({
 *   id: 1,
 *   name: 'Updated API Key',
 *   enabled: false,
 * });
 */
export function useUpdateAPIKey() {
    const queryClient = useQueryClient();

    return useMutation({
        mutationFn: async (data: UpdateAPIKeyRequest) => {
            return apiClient.post<APIKey>('/api/v1/apikey/update', data);
        },
        onSuccess: (data) => {
            logger.log('API Key 更新成功:', data.id);
            queryClient.invalidateQueries({ queryKey: ['apikeys', 'list'] });
        },
        onError: (error) => {
            logger.error('API Key 更新失败:', error);
        },
    });
}

/**
 * 删除 API Key Hook
 *
 * @example
 * const deleteAPIKey = useDeleteAPIKey();
 *
 * deleteAPIKey.mutate(1); // 删除 ID 为 1 的 API Key
 */
export function useDeleteAPIKey() {
    const queryClient = useQueryClient();

    return useMutation({
        mutationFn: async (id: number) => {
            return apiClient.delete<null>(`/api/v1/apikey/delete/${id}`);
        },
        onSuccess: () => {
            logger.log('API Key 删除成功');
            queryClient.invalidateQueries({ queryKey: ['apikeys', 'list'] });
        },
        onError: (error) => {
            logger.error('API Key 删除失败:', error);
        },
    });
}

/**
 * 获取当前 API Key 的统计数据 Hook
 *
 * 此接口使用 API Key 认证，通过 API Key 获取对应的统计数据
 *
 * @example
 * const { data: stats, isLoading } = useAPIKeyStats();
 */
export function useAPIKeyStats() {
    const viewerScope = useViewerScope() ?? 'anonymous';
    return useQuery({
        queryKey: ['apikey', 'stats', viewerScope],
        queryFn: async () => {
            return apiClient.get<StatsAPIKeyUsage>('/api/v1/apikey/stats');
        },
        select: formatStatsAPIKeyUsage,
        refetchInterval: 30000,
        refetchOnMount: 'always',
    });
}

export type APIKeyBatchAction = 'enable' | 'disable' | 'delete';

/** 批量启用 / 停用 / 删除。逐个执行，谁没成功、为什么都会报出来（形状同 /user/batch）。 */
export function useBatchAPIKeys() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (data: { ids: number[]; action: APIKeyBatchAction }) =>
            apiClient.post<UserBatchResult>('/api/v1/apikey/batch', data),
        onSuccess: () => {
            queryClient.invalidateQueries({ queryKey: ['apikeys'] });
            queryClient.invalidateQueries({ queryKey: ['stats', 'apikey'] });
        },
    });
}

/** 一把 Key 在某段时间的用量（形状同用户用量，多一个 api_key_id）。 */
export type APIKeyUsage = UserUsage & { api_key_id?: number };

export function useAPIKeyUsage(id: number | undefined, range: UserUsageRange) {
    const viewerScope = useViewerScope();
    return useQuery({
        queryKey: viewerScopedKey(['apikeys', 'usage', id, range], viewerScope),
        queryFn: () => apiClient.get<APIKeyUsage>(`/api/v1/apikey/usage?id=${id}&range=${range}`),
        enabled: !!id,
    });
}

/**
 * 某个用户的 Key 能限定的模型：他的方案里当前有可用渠道的模型。
 * 普通用户只能看自己的（userID 会被后端忽略）；管理员给别人建 Key 时带上那个人的 id。
 */
export function useAPIKeyModels(userID: number | undefined, options?: { enabled?: boolean }) {
    const viewerScope = useViewerScope();
    return useQuery({
        queryKey: viewerScopedKey(['apikeys', 'models', userID ?? 0], viewerScope),
        queryFn: () => apiClient.get<string[] | null>(`/api/v1/apikey/models${userID ? `?user_id=${userID}` : ''}`),
        select: (data) => data ?? [],
        enabled: options?.enabled ?? true,
    });
}
