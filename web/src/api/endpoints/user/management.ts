import { useMutation, useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query';
import { apiClient } from '../../client';
import { getViewerScope, useAuthStore } from './auth-store';
import type { User, UserRole, UserStatus } from './types';

/**
 * 只刷新当前会话的 users 缓存。queryKey 前缀保持原样（['users'] / ['users','list']），
 * 既有调用点和 dashboard 的宽失效仍然命中；predicate 再把其它会话的缓存排除在外。
 */
function invalidateViewerQueries(queryClient: QueryClient, queryKey: readonly unknown[]) {
    const viewer = getViewerScope();
    void queryClient.invalidateQueries({
        queryKey,
        predicate: (query) => query.queryKey.includes(viewer),
    });
}

export type CreateUserRequest = {
    username: string;
    password: string;
    role: UserRole;
    status: UserStatus;
    balance?: number;
    monthly_limit?: number;
    monthly_expire_at?: number;
    note?: string;
    request_limit_enabled?: boolean;
    request_limit_window_minutes?: number;
    request_limit_requests?: number;
    request_limit_success?: number;
    /** 每分钟 token 上限（TPM，固定 60 秒窗口）；0 = 不限。 */
    request_limit_tpm?: number;
    /** 最大并发数（同时进行中的请求数上限）；0 = 不限。 */
    request_limit_max_concurrent?: number;
    access_plan_ids?: number[];
    default_access_plan_id?: number;
};

export type UpdateUserRequest = Omit<User, 'created_at' | 'updated_at'>;

export function useUserList(options?: { enabled?: boolean }) {
    const viewer = useAuthStore((state) => state.sessionId);
    return useQuery({
        queryKey: ['users', 'list', viewer],
        queryFn: () => apiClient.get<User[]>('/api/v1/user/list'),
        refetchInterval: 30000,
        enabled: options?.enabled ?? true,
    });
}

export function useCreateUser() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (data: CreateUserRequest) => apiClient.post<User>('/api/v1/user/create', data),
        onSuccess: () => {
            invalidateViewerQueries(queryClient, ['users']);
        },
    });
}

export function useUpdateUser() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (data: UpdateUserRequest) => apiClient.post<User>('/api/v1/user/update', data),
        onSuccess: () => {
            invalidateViewerQueries(queryClient, ['users', 'list']);
        },
    });
}

export function useResetUserPassword() {
    return useMutation({
        mutationFn: (data: { id: number; password: string }) => apiClient.post<null>('/api/v1/user/reset-password', data),
    });
}

export function useDeleteUser() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (id: number) => apiClient.delete<null>(`/api/v1/user/delete/${id}`),
        onSuccess: () => {
            invalidateViewerQueries(queryClient, ['users']);
        },
    });
}


/** 部分更新：只发改了的字段，没发的后端保持原值。 */
export type PatchUserRequest = { id: number } & Partial<{
    username: string;
    role: UserRole;
    status: UserStatus;
    note: string;
    monthly_limit: number;
    monthly_used: number;
    monthly_expire_at: number;
    request_limit_enabled: boolean;
    request_limit_window_minutes: number;
    request_limit_requests: number;
    request_limit_success: number;
    /** 每分钟 token 上限（TPM）；0 = 不限（没发就不改）。 */
    request_limit_tpm: number;
    /** 最大并发数；0 = 不限（没发就不改）。 */
    request_limit_max_concurrent: number;
    access_plan_ids: number[];
    default_access_plan_id: number;
    /** 乐观并发：开窗时看到的旧方案；必须与上面两项同时发，服务端在同一事务里比对（不一致 → 409）。 */
    expected_access_plan_ids: number[];
    expected_default_access_plan_id: number;
}>;

export function usePatchUser() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (data: PatchUserRequest) => apiClient.post<User>('/api/v1/user/update', data),
        onSuccess: () => {
            invalidateViewerQueries(queryClient, ['users']);
        },
    });
}

export type UserBalanceMode = 'add' | 'subtract' | 'set';

export interface UserBalanceLog {
    id: number;
    user_id: number;
    actor_id: number;
    actor_name: string;
    // Read path is open to system and future modes; the adjustment mutation stays admin-only.
    mode: string;
    task_id?: string;
    receipt_id?: string;
    delta: number;
    balance_before: number;
    balance_after: number;
    reason: string;
    created_at: number;
}

export function useAdjustUserBalance() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (data: { id: number; mode: UserBalanceMode; amount: number; reason?: string }) =>
            apiClient.post<{ user: User; log: UserBalanceLog }>('/api/v1/user/balance', data),
        onSuccess: () => {
            invalidateViewerQueries(queryClient, ['users']);
        },
    });
}

export function useUserBalanceLog(id: number | undefined, limit = 10) {
    const viewer = useAuthStore((state) => state.sessionId);
    return useQuery({
        queryKey: ['users', 'balance-log', viewer, id, limit],
        queryFn: () => apiClient.get<UserBalanceLog[]>(`/api/v1/user/balance-log?id=${id}&limit=${limit}`),
        enabled: !!id,
    });
}

export type UserUsageRange = 'today' | '7d' | '30d' | 'all';

export interface UserUsage {
    user_id: number;
    range: UserUsageRange;
    start: number;
    end: number;
    request_success: number;
    request_failed: number;
    input_tokens: number;
    output_tokens: number;
    total_cost: number;
    daily: { date: string; requests: number; cost: number }[];
    top_models: { model: string; requests: number; tokens: number; cost: number }[];
}

export function useUserUsage(id: number | undefined, range: UserUsageRange) {
    const viewer = useAuthStore((state) => state.sessionId);
    return useQuery({
        queryKey: ['users', 'usage', viewer, id, range],
        queryFn: () => apiClient.get<UserUsage>(`/api/v1/user/usage?id=${id}&range=${range}`),
        enabled: !!id,
    });
}

export type UserBatchAction = 'enable' | 'disable' | 'add_balance' | 'set_plans' | 'delete';

export interface UserBatchResult {
    done: number[];
    failed: { id: number; error: string }[];
}

export function useBatchUsers() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (data: {
            ids: number[];
            action: UserBatchAction;
            amount?: number;
            reason?: string;
            access_plan_ids?: number[];
            default_access_plan_id?: number;
        }) => apiClient.post<UserBatchResult>('/api/v1/user/batch', data),
        onSuccess: () => {
            invalidateViewerQueries(queryClient, ['users']);
        },
    });
}
