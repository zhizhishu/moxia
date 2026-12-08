import { useQuery } from '@tanstack/react-query';
import { apiClient } from '../../client';
import { useAuthStore } from './auth-store';

// ---- IP / 客户端（用户页，仅管理员）----

export type UserAccessAlertKind = 'many_ips' | 'new_ip' | 'new_client';

/** 一条「异常切换」提示。value 是新冒出来的 IP / 客户端 UA，others 是同一时间窗里也在用的其它 IP / UA。 */
export interface UserAccessAlert {
    kind: UserAccessAlertKind;
    window_sec: number;
    count: number;
    value?: string;
    others?: string[];
    at: number;
}

export interface UserAccessLast {
    ip: string;
    user_agent: string;
    api_key_id: number;
    api_key_name?: string;
    at: number;
}

export interface UserAccessSummary {
    user_id: number;
    last: UserAccessLast;
    alerts: UserAccessAlert[];
}

export interface UserAccessKeyUse {
    api_key_id: number;
    api_key_name?: string;
    requests: number;
    last_seen: number;
}

export interface UserAccessGroup {
    value: string;
    first_seen: number;
    last_seen: number;
    requests: number;
    keys: UserAccessKeyUse[];
    values?: string[];
}

/** 风控等级（设置 user_access_alert_level）。只影响用户页的提示，不拦截请求。 */
export type UserAccessAlertLevel = 'off' | 'loose' | 'standard' | 'strict' | 'custom';
export const USER_ACCESS_ALERT_LEVELS: readonly UserAccessAlertLevel[] = ['off', 'loose', 'standard', 'strict', 'custom'];

/** 一套判定阈值（后端 model.UserAccessAlertConfig）。many_ips = 0 不看 IP 数；ipv4_prefix 32 / 24。 */
export interface UserAccessAlertConfig {
    level: UserAccessAlertLevel;
    window_sec: number;
    many_ips: number;
    new_ip: boolean;
    new_client: boolean;
    ipv4_prefix: number;
}

export interface UserAccessAlertSettings {
    current: UserAccessAlertConfig;
    presets: Partial<Record<UserAccessAlertLevel, UserAccessAlertConfig>>;
}

export interface UserAccessDetail {
    user_id: number;
    config?: UserAccessAlertConfig;
    window_sec: number;
    many_ips_limit: number;
    keep_days: number;
    last?: UserAccessLast;
    alerts: UserAccessAlert[];
    ips: UserAccessGroup[];
    clients: UserAccessGroup[];
    total_requests: number;
}

export function useUserAccessList(options?: { enabled?: boolean }) {
    const viewer = useAuthStore((state) => state.sessionId);
    return useQuery({
        queryKey: ['users', 'access', viewer],
        queryFn: () => apiClient.get<UserAccessSummary[]>('/api/v1/user/access'),
        enabled: options?.enabled ?? true,
        refetchInterval: 60_000,
    });
}

export function useUserAccessDetail(id: number | undefined) {
    const viewer = useAuthStore((state) => state.sessionId);
    return useQuery({
        queryKey: ['users', 'access', 'detail', viewer, id],
        queryFn: () => apiClient.get<UserAccessDetail>(`/api/v1/user/access/detail?id=${id}`),
        enabled: !!id,
        refetchInterval: 60_000,
    });
}

/** 一个客户端指纹（后端 model.UserClientFingerprint）。只来自入站请求；秘密头只有名字没有值。 */
export interface UserClientFingerprint {
    id: number;
    user_id: number;
    api_key_id: number;
    fp_hash: string;
    client_name: string;
    client_version: string;
    user_agent: string;
    /** 头名，逗号拼接；header_order=true 时是原始顺序和大小写，否则按字母排。 */
    header_names: string;
    header_order: boolean;
    /** 留了值的非秘密头（JSON 对象字符串）。 */
    notable: string;
    http_version: string;
    ja3: string;
    ja4: string;
    ja4h: string;
    via_proxy: boolean;
    country: string;
    last_ip: string;
    last_path: string;
    first_seen: number;
    last_seen: number;
    requests: number;
}

export interface UserClientKeyInfo {
    api_key_id: number;
    api_key_name?: string;
    /** 管理员名下的访客 Key。 */
    guest?: boolean;
    fingerprints: number;
    requests: number;
    last_seen: number;
}

export interface UserClientDetail {
    user_id: number;
    api_key_id?: number;
    keep_days: number;
    per_key_max: number;
    tls_terminated: boolean;
    keys: UserClientKeyInfo[];
    fingerprints: UserClientFingerprint[];
}

/** 客户端指纹：按用户看（userId），或只按 Key 看（apiKeyId，比如管理员名下发给别人用的 Key）。 */
export function useUserClientTelemetry(params: { userId?: number; apiKeyId?: number }) {
    const viewer = useAuthStore((state) => state.sessionId);
    const { userId, apiKeyId } = params;
    const qs = new URLSearchParams();
    if (userId) qs.set('id', String(userId));
    else if (apiKeyId) qs.set('key', String(apiKeyId));
    return useQuery({
        queryKey: ['users', 'telemetry', viewer, userId ?? 0, userId ? 0 : apiKeyId ?? 0],
        queryFn: () => apiClient.get<UserClientDetail>(`/api/v1/user/telemetry?${qs.toString()}`),
        enabled: !!(userId || apiKeyId),
        refetchInterval: 60_000,
    });
}

/** 风控等级的当前阈值和各预设阈值（设置页说明文字按这里的数拼，和后端判定同一份）。 */
export function useUserAccessConfig(options?: { enabled?: boolean }) {
    const viewer = useAuthStore((state) => state.sessionId);
    return useQuery({
        queryKey: ['users', 'access', 'config', viewer],
        queryFn: () => apiClient.get<UserAccessAlertSettings>('/api/v1/user/access/config'),
        enabled: options?.enabled ?? true,
    });
}
