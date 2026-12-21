import { useEffect } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { apiClient } from '../../client';
import { logger } from '@/lib/logger';
import { useAuthStore } from './auth-store';
import type {
    UserLoginRequest, UserLoginResponse, ChangePasswordRequest, ChangeUsernameRequest,
    UserRegistrationOptions, UserCheckInStatus, UserCheckInResponse, UserRegisterRequest,
} from './types';

/**
 * 用户登录 Hook
 *
 * @example
 * const login = useLogin();
 * login.mutate({ username: 'admin', password: '123456', expire: 86400 });
 *
 * if (login.isPending) return <Loading />;
 * if (login.isError) return <Error message={login.error.message} />;
 */
export function useLogin() {
    const { setAuth } = useAuthStore();

    return useMutation({
        mutationFn: async (data: UserLoginRequest) => {
            const { expire_at, user } = await apiClient.post<UserLoginResponse>('/api/v1/user/login', data);
            return { expire_at, user };
        },
        onSuccess: (data) => {
            // 保存到 zustand store
            setAuth(null, data.expire_at, data.user);
        },
        onError: (error) => {
            logger.error('登录失败:', error);
        },
    });
}

/**
 * 修改密码 Hook
 *
 * @example
 * const changePassword = useChangePassword();
 * changePassword.mutate({ oldPassword: '123', newPassword: '456' });
 */
export function useChangePassword() {
    return useMutation({
        mutationFn: async (data: { oldPassword: string; newPassword: string }) => {
            const payload: ChangePasswordRequest = {
                old_password: data.oldPassword,
                new_password: data.newPassword,
            };
            return apiClient.post<string>('/api/v1/user/change-password', payload);
        },
        onSuccess: (message) => {
            logger.log('密码修改成功:', message);
        },
        onError: (error) => {
            logger.error('密码修改失败:', error);
        },
    });
}

/**
 * 修改用户名 Hook
 *
 * @example
 * const changeUsername = useChangeUsername();
 * changeUsername.mutate({ newUsername: 'newname' });
 */
export function useChangeUsername() {
    return useMutation({
        mutationFn: async (data: { newUsername: string }) => {
            const payload: ChangeUsernameRequest = {
                new_username: data.newUsername,
            };
            return apiClient.post<string>('/api/v1/user/change-username', payload);
        },
        onSuccess: (message) => {
            logger.log('用户名修改成功:', message);
        },
        onError: (error) => {
            logger.error('用户名修改失败:', error);
        },
    });
}

/**
 * 认证状态和方法 Hook
 *
 * @example
 * const auth = useAuth();
 *
 * if (auth.isAuthenticated) {
 *   // 已登录
 * }
 *
 * auth.logout(); // 登出
 */
export function useAuth() {
    const store = useAuthStore();
    const { checkAuth, isLoading } = store;

    // 只在首次挂载时检查认证状态
    useEffect(() => {
        if (isLoading) {
            checkAuth();
        }
        // eslint-disable-next-line react-hooks/exhaustive-deps
    }, []); // 有意只在挂载时执行一次

    return {
        isAuthenticated: store.isAuthenticated,
        isAPIKeyAuth: store.isAPIKeyAuth,
        isLoading: store.isLoading,
        user: store.user,
        isAdmin: store.user?.role === 'admin',
        logout: () => {
            // Delayed account-change callbacks must not clear a subsequently signed-in user.
            if (useAuthStore.getState().sessionId === store.sessionId) store.logout();
        },
    };
}

export function useRegistrationOptions() {
    return useQuery({
        queryKey: ['user', 'registration-options'],
        queryFn: () => apiClient.get<UserRegistrationOptions>('/api/v1/user/registration-options'),
        staleTime: 30000,
    });
}

export function useCheckInStatus(options?: { enabled?: boolean }) {
    return useQuery({
        queryKey: ['user', 'check-in', 'status'],
        queryFn: () => apiClient.get<UserCheckInStatus>('/api/v1/user/check-in/status'),
        enabled: options?.enabled ?? true,
        refetchInterval: 30000,
    });
}

export function useCheckIn() {
    const queryClient = useQueryClient();
    // 记下发起签到的会话：登出/换号后才落地的旧响应不允许把新用户资料写回 store。
    return useMutation({
        mutationFn: () => apiClient.post<UserCheckInResponse>('/api/v1/user/check-in', {}),
        onMutate: () => useAuthStore.getState().sessionId,
        onSuccess: (data, _variables, sessionAtStart) => {
            if (sessionAtStart !== useAuthStore.getState().sessionId) return;
            useAuthStore.setState({ user: data.user });
            queryClient.invalidateQueries({ queryKey: ['user', 'check-in', 'status'] });
        },
        onError: (error) => {
            logger.error('签到失败:', error);
        },
    });
}

export function useRegister() {
    const { setAuth } = useAuthStore();

    return useMutation({
        mutationFn: async (data: UserRegisterRequest) => {
            const { expire_at, user } = await apiClient.post<UserLoginResponse>('/api/v1/user/register', data);
            return { expire_at, user };
        },
        onSuccess: (data) => {
            setAuth(null, data.expire_at, data.user);
        },
        onError: (error) => {
            logger.error('注册失败:', error);
        },
    });
}

export function useSendVerificationCode() {
    return useMutation({
        mutationFn: async (email: string) => {
            return apiClient.post<string>('/api/v1/user/send-verification-code', { email });
        },
        onError: (error) => {
            logger.error('发送验证码失败:', error);
        },
    });
}
