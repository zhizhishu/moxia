import { useEffect } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { apiClient, API_BASE_URL, apiCredentialsMode, authHeaders } from '../client';
import { logger } from '@/lib/logger';
import { toast } from '@/components/common/Toast';
import { useAuthStore } from './user';

/**
 * Setting 数据
 */
export interface Setting {
    key: string;
    value: string;
    revision?: string;
    expected_revision?: string;
}

export const SettingKey = {
    MCPEnabled: 'mcp_enabled',
    MCPDefaultModel: 'mcp_default_model',
    ProxyURL: 'proxy_url',
    TrustedProxies: 'trusted_proxies',
    StatsSaveInterval: 'stats_save_interval',
    ModelInfoUpdateInterval: 'model_info_update_interval',
    PriceAutoSyncEnabled: 'price_auto_sync_enabled',
    PriceSyncHoldBigChange: 'price_sync_hold_big_change',
    RelayLogKeepEnabled: 'relay_log_keep_enabled',
    RelayLogKeepPeriod: 'relay_log_keep_period',
    StatsKeepPeriod: 'stats_keep_period',
    RelayLogMaxStorageGB: 'relay_log_max_storage_gb',
    RelayLogReclaimEnabled: 'relay_log_reclaim_enabled',
    // 用户页 IP / 客户端异常提示的风控等级（off/loose/standard/strict/custom）；后五个只在 custom 时生效。
    UserAccessAlertLevel: 'user_access_alert_level',
    UserAccessAlertWindowMin: 'user_access_alert_window_min',
    UserAccessAlertManyIPs: 'user_access_alert_many_ips',
    UserAccessAlertNewIP: 'user_access_alert_new_ip',
    UserAccessAlertNewClient: 'user_access_alert_new_client',
    UserAccessAlertIPv4Prefix: 'user_access_alert_ipv4_prefix',
    // 后端按整数读（非 0 即开）：只写 "1"/"0"。
    UpstreamRequestBodyLog: 'upstream_request_body_log_enabled',
    // 日志模式：normal（普通，默认 warn）/ debug（调试）。切换即时生效。
    LogMode: 'log_mode',
    // 调试模式多少小时后自动切回普通（0 = 不自动，最多 168）。
    LogDebugAutoOffHours: 'log_debug_auto_off_hours',
    // 服务端在切到调试时写入的开始时间（Unix 秒）。前端只读，用来显示还剩多久。
    LogDebugSince: 'log_debug_since',
    AnthropicAutoCacheControl: 'anthropic_auto_cache_control',
    OpenAIAutoPromptCacheKey: 'openai_auto_prompt_cache_key',
    RelayStreamKeepaliveIntervalSeconds: 'relay_stream_keepalive_interval_seconds',
    RelayStreamDataIntervalTimeoutSeconds: 'relay_stream_data_interval_timeout_seconds',
    UpstreamHeaderTimeoutSeconds: 'upstream_header_timeout_seconds',
    FirstByteKeepaliveDelaySeconds: 'first_byte_keepalive_delay_seconds',
    RelayInterventionEnabled: 'relay_intervention_enabled',
    RelayInterventionTimeoutSeconds: 'relay_intervention_timeout_seconds',
    RelayNoBreakerRetryBudgetSeconds: 'relay_no_breaker_retry_budget_seconds',
    // 管理台「实时」页保留「刚结束」请求的秒数：后端默认 45、合法 30–60（只影响实时视图，
    // 不改历史日志保留天数；零 DB 迁移，老库由设置默认值补齐）。
    RelayLiveFinishedRetentionSeconds: 'relay_live_finished_retention_seconds',
    ResponsesSessionTTLSeconds: 'responses_session_ttl_seconds',
    SessionKeepTimeDefault: 'session_keep_time_default',
    FirstTokenTimeOutDefault: 'first_token_time_out_default',
    // 首字超时后立即换渠道：默认开。关掉时首字超时回到改动前的通用判定。
    RelayFirstTokenTimeoutSwitchChannel: 'relay_first_token_timeout_switch_channel',
    RouteModeOverride: 'route_mode_override',
    // 用户 × 方案 请求限制的全站默认层（next-1129b）：值是 JSON
    // {"enabled":bool,"window_minutes":int,"max_requests":int,"max_success":int,
    //  "max_tpm":int,"max_concurrent":int}，0 = 不限。老库里的 JSON 没有后两项 → 按 0（不限）读；
    // 形状与解析见 components/modules/setting/RequestLimit.tsx 的 RequestLimitConfig。
    UserRequestLimit: 'user_request_limit',
    ClaudeHeaderUserAgent: 'claude_header_defaults_user_agent',
    ClaudeHeaderPackageVersion: 'claude_header_defaults_package_version',
    ClaudeHeaderRuntimeVersion: 'claude_header_defaults_runtime_version',
    ClaudeHeaderOS: 'claude_header_defaults_os',
    ClaudeHeaderArch: 'claude_header_defaults_arch',
    ClaudeHeaderTimeout: 'claude_header_defaults_timeout',
    ClaudeHeaderStabilizeDeviceProfile: 'claude_header_defaults_stabilize_device_profile',
    ClaudeCLIReasoningEffort: 'claude_cli_reasoning_effort',
    ClaudeBetaStripFlags: 'claude_beta_strip_flags',
    CodexHeaderUserAgent: 'codex_header_defaults_user_agent',
    CodexHeaderBetaFeatures: 'codex_header_defaults_beta_features',
    CodexFastMode: 'codex_fast_mode',
    CodexDefaultReasoningEffort: 'codex_default_reasoning_effort',
    RelayClaudeCLIShapeKeys: 'relay_claude_cli_shape_keys',
    UserRegistrationEnabled: 'user_registration_enabled',
    CORSAllowOrigins: 'cors_allow_origins',
    CircuitBreakerThreshold: 'circuit_breaker_threshold',
    CircuitBreakerCooldown: 'circuit_breaker_cooldown',
    CircuitBreakerMaxCooldown: 'circuit_breaker_max_cooldown',
    CircuitBreakerErrorRules: 'circuit_breaker_error_rules',
    // 主动探测（P3）：总开关 + 每日上限。键名与后端 seed 默认值（false/200/20/3/false）对齐，
    // 开关按 'true'/'false' 写，数值键按十进制整数写。
    CircuitProbeEnabled: 'circuit_probe_enabled',
    CircuitProbeDailyCap: 'circuit_probe_daily_cap',
    CircuitProbeChannelDailyCap: 'circuit_probe_channel_daily_cap',
    CircuitProbeMaxConsecutiveFailures: 'circuit_probe_max_consecutive_failures',
    CircuitProbeEmbeddingsEnabled: 'circuit_probe_embeddings_enabled',
    UpstreamErrorStatusPassthrough: 'upstream_error_status_passthrough',
    UpstreamErrorBodyMode: 'upstream_error_body_mode',
    UpstreamErrorCustomMessage: 'upstream_error_custom_message',
    UpstreamErrorPublicCode: 'upstream_error_public_code',
    CheckInEnabled: 'checkin_enabled',
    CheckInRewardMode: 'checkin_reward_mode',
    LogPassiveProbeEnabled: 'log_passive_probe_enabled',
    ModelAuditFingerprintRandomPrompts: 'model_audit_fingerprint_random_prompts',
    RedactEnabled: 'redact_enabled',
    RedactDefaultFlags: 'redact_default_flags',
    RedactNoticeEnabled: 'redact_notice_enabled',
    RedactCustomRules: 'redact_custom_rules', // 管理员手动词 + 自定义正则 JSON（仅 M 开启时生效）
    // 实证片段留存天数（后端默认 "7"，0 = 只记统计不存原文；页面读 stats.keep_days，这里做旧库回退）。
    RedactAuditKeepDays: 'redact_audit_keep_days',
    CheckInRewardAmount: 'checkin_reward_amount',
    CheckInRewardMin: 'checkin_reward_min',
    CheckInRewardMax: 'checkin_reward_max',
    PromptOverrideSystem: 'prompt_override_system',
    PromptOverrideMode: 'prompt_override_mode',
    PromptOverrideEnabled: 'prompt_override_enabled',
    PromptAudience: 'prompt_audience',
    EmailVerificationEnabled: 'email_verification_enabled',
    EmailProvider: 'email_provider',
    EmailSMTPHost: 'email_smtp_host',
    EmailSMTPPort: 'email_smtp_port',
    EmailSMTPUser: 'email_smtp_user',
    EmailSMTPPassword: 'email_smtp_password',
    EmailSMTPFrom: 'email_smtp_from',
    EmailSMTPFromName: 'email_smtp_from_name',
    EmailSMTPSSL: 'email_smtp_ssl',
    EmailHTTPBaseURL: 'email_http_base_url',
    EmailHTTPFrom: 'email_http_from',
    EmailHTTPAdminAuth: 'email_http_admin_auth',
    EmailHTTPSiteAuth: 'email_http_site_auth',
    AdminAccessToken: 'admin_access_token',
} as const;

/**
 * 后端在已存储密码时返回该哨兵值（未存储则返回空字符串）。
 * 保存时若回传该哨兵值，后端会保持原密码不变。
 *
 * 改名后新哨兵是 __MOXIA_SECRET_KEPT__；旧服务器/旧页面仍可能给 __OCTOPUS_SECRET_KEPT__，
 * 两边后端都接受，前端用 isSecretKept() 判两种。
 */
export const SECRET_MASK = '__MOXIA_SECRET_KEPT__';
export const LEGACY_SECRET_MASK = '__OCTOPUS_SECRET_KEPT__';

/** 这个值是不是「密钥已保存」哨兵（新旧都认）。真实 Key 原文一律按原样使用，不改写。 */
export function isSecretKept(value: string | null | undefined): boolean {
    const raw = (value ?? '').trim();
    return raw === SECRET_MASK || raw === LEGACY_SECRET_MASK;
}

/**
 * 获取 Setting 列表 Hook
 *
 * @example
 * const { data: settings, isLoading, error } = useSettingList();
 *
 * if (isLoading) return <Loading />;
 * if (error) return <Error message={error.message} />;
 *
 * settings?.forEach(setting => console.log(setting.key, setting.value));
 */
export function useSettingList(options?: { enabled?: boolean }) {
    return useQuery({
        queryKey: ['settings', 'list'],
        queryFn: async () => {
            return apiClient.get<Setting[]>('/api/v1/setting/list');
        },
        enabled: options?.enabled ?? true,
        refetchInterval: 30000,
        refetchOnMount: 'always',
    });
}

/**
 * 设置 Setting Hook
 *
 * @example
 * const setSetting = useSetSetting();
 *
 * setSetting.mutate({
 *   key: 'theme',
 *   value: 'dark',
 * });
 */
export function useSetSetting() {
    const queryClient = useQueryClient();

    return useMutation({
        mutationFn: async (data: Setting) => {
            return apiClient.post<Setting>('/api/v1/setting/set', data);
        },
        onSuccess: (data) => {
            if (data.revision) {
                queryClient.setQueryData<Setting[]>(['settings', 'list'], (old) =>
                    old?.map(row => row.key === data.key ? data : row));
            }
            logger.log('Setting 设置成功:', data.key);
            queryClient.invalidateQueries({ queryKey: ['settings', 'list'] });
        },
        onError: (error) => {
            logger.error('Setting 设置失败:', error);
        },
    });
}

/**
 * 读取密钥类设置的明文（后端受保护的一次性接口 `GET /setting/secret`）。
 * 只支持 admin_access_token 这一个 key；用管理员令牌自身鉴权的会话会被后端 403。
 * 刻意不走 react-query：明文不进任何查询缓存，随调用方组件卸载即丢。
 */
export type SettingSecretSource = 'setting' | 'env' | 'none';

export interface SettingSecret {
    key: string;
    value: string;
    source: SettingSecretSource;
}

export function fetchSettingSecret(key: string): Promise<SettingSecret> {
    return apiClient.get<SettingSecret>('/api/v1/setting/secret', { key });
}

/** 两档默认；历史空值由后端启动/导入迁移处理，页面读取绝不写回。 */
export type RouteModeOverrideValue = 'spread' | 'fill_first';
export const ROUTE_MODE_OVERRIDE_VALUES: readonly RouteModeOverrideValue[] = ['spread', 'fill_first'];

export function routeModeOverrideLabel(value: RouteModeOverrideValue): string {
    return value === 'spread' ? '轮询' : '优先';
}

export function useRouteModeOverrideSetting() {
    const { data: settings, isFetching, isSuccess, isError } = useSettingList();
    const queryClient = useQueryClient();
    const setSetting = useSetSetting();
    const persisted = settings?.find((s) => s.key === SettingKey.RouteModeOverride)?.value;
    // 旧服务器或异常响应不冒充某档已保存；仍只有两个选项，禁用并报读取失败。
    const valid = persisted === 'spread' || persisted === 'fill_first';
    const isReady = isSuccess && valid && !isError && !isFetching;
    const value = setSetting.isPending
        ? setSetting.variables?.value ?? persisted ?? ''
        : persisted ?? '';

    useEffect(() => {
        if (isError || (isSuccess && !isFetching && !valid)) {
            toast.error('默认分配方式读取失败');
        }
    }, [isError, isSuccess, isFetching, valid]);

    const update = (next: RouteModeOverrideValue) => {
        if (!isReady || setSetting.isPending || !ROUTE_MODE_OVERRIDE_VALUES.includes(next) || next === persisted) return;
        setSetting.mutate(
            { key: SettingKey.RouteModeOverride, value: next },
            {
                onSuccess: (saved) => {
                    queryClient.setQueryData<Setting[]>(['settings', 'list'], (current) =>
                        current?.map((setting) => setting.key === saved.key ? saved : setting));
                    toast.success('默认分配方式已保存');
                },
                // 不改查询缓存：失败后自然回到最后确认的服务端值。
                onError: () => toast.error('默认分配方式保存失败'),
            },
        );
    };

    return { value, update, isPending: setSetting.isPending, isReady };
}

/**
 * 数据库导入/导出
 */
export interface DBImportResult {
    rows_affected: Record<string, number>;
}

export interface DBExportOptions {
    include_logs?: boolean;
    include_stats?: boolean;
}

type ApiResponse<T> = {
    code?: number;
    message?: string;
    data?: T;
};

function isRecord(value: unknown): value is Record<string, unknown> {
    return typeof value === 'object' && value !== null;
}

function getMessageField(value: unknown): string | undefined {
    if (!isRecord(value)) return undefined;
    const msg = value.message;
    return typeof msg === 'string' ? msg : undefined;
}

function getDataField<T>(value: unknown): T | undefined {
    if (!isRecord(value)) return undefined;
    return (value as ApiResponse<T>).data;
}

function parseFilename(contentDisposition: string | null): string | null {
    if (!contentDisposition) return null;
    // e.g. attachment; filename="moxia-export-20250101120000.json"
    const match = contentDisposition.match(/filename="([^"]+)"/i);
    return match?.[1] ?? null;
}

function exportFallbackFilename() {
    const d = new Date();
    const pad = (n: number) => String(n).padStart(2, '0');
    const ts = `${d.getFullYear()}${pad(d.getMonth() + 1)}${pad(d.getDate())}${pad(d.getHours())}${pad(d.getMinutes())}${pad(d.getSeconds())}`;
    // 后端 Content-Disposition 现在是 moxia-export-*；拿不到头时用同一套名字。
    return `moxia-export-${ts}.json`;
}

async function downloadBlob(blob: Blob, filename: string) {
    const url = URL.createObjectURL(blob);
    try {
        const a = document.createElement('a');
        a.href = url;
        a.download = filename;
        document.body.appendChild(a);
        a.click();
        a.remove();
    } finally {
        URL.revokeObjectURL(url);
    }
}

/**
 * 导出数据库（下载 JSON 文件）
 */
export function useExportDB() {
    return useMutation({
        mutationFn: async (options: DBExportOptions = {}) => {
            const params = new URLSearchParams();
            params.set('include_logs', String(!!options.include_logs));
            params.set('include_stats', String(!!options.include_stats));

            const res = await fetch(`${API_BASE_URL}/api/v1/setting/export?${params.toString()}`, {
                method: 'GET',
                credentials: apiCredentialsMode(),
                headers: authHeaders(useAuthStore.getState()),
            });

            if (!res.ok) {
                const text = await res.text();
                throw new Error(text || res.statusText);
            }

            const blob = await res.blob();
            const filename = parseFilename(res.headers.get('content-disposition')) || exportFallbackFilename();
            await downloadBlob(blob, filename);
            return { filename };
        },
        onError: (error) => {
            logger.error('导出数据库失败:', error);
        },
    });
}

/**
 * 导入数据库（上传 JSON 文件，增量导入）
 */
export function useImportDB() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: async (file: File) => {
            const form = new FormData();
            form.append('file', file);

            const res = await fetch(`${API_BASE_URL}/api/v1/setting/import`, {
                method: 'POST',
                credentials: apiCredentialsMode(),
                headers: authHeaders(useAuthStore.getState()),
                body: form,
            });

            const contentType = res.headers.get('content-type') || '';
            const isJson = contentType.includes('application/json');
            const data = isJson ? await res.json() : await res.text();

            if (!res.ok) {
                const message = getMessageField(data) ?? (typeof data === 'string' ? data : res.statusText);
                throw new Error(message);
            }

            // 支持后端标准 ApiResponse：{code,message,data:{...}}
            const nested = getDataField<DBImportResult>(data);
            return nested ?? (data as DBImportResult);
        },
        onSuccess: (data) => {
            // 导入会 upsert 设置 / 模型价格 / 方案，并增量补齐用户、渠道与 Key。
            // 按实际查询键逐项刷新；带参数后缀的键由 React Query 前缀匹配一起命中。
            const invalidate = (queryKey: readonly string[]) => {
                void queryClient.invalidateQueries({ queryKey });
            };
            for (const queryKey of DB_IMPORT_INVALIDATE_KEYS) invalidate(queryKey);

            const touched = new Set(Object.keys(data?.rows_affected ?? {}));
            if (touched.has('redeem_codes')) invalidate(['redeem', 'list']);
            if (touched.has('relay_logs')) invalidate(['logs']);
            if (Array.from(touched).some((table) => table.startsWith('stats_'))) invalidate(['stats']);
        },
        onError: (error) => {
            logger.error('导入数据库失败:', error);
        },
    });
}

// 导入影响的数据族（与 src/api/endpoints 下的实际查询键逐字对齐；
// 带参数后缀的键用前缀 invalidation 覆盖，例如 channels/circuits/:id、apikeys/usage/:id/:range）：
// settings/list、models/{list,channel,last-update-time,price-sync-status}、
// access-plans/list、channels/{list,circuits,probes,rpm,probe-stats}、
// users/{list,access,telemetry,usage}、user-limits/*（导入可能新增用户 ID）、
// guestkeys/*（访客 Key 就是 api_keys 行）、apikeys/{list,usage,models}、apikey/{stats,dashboard/stats}。
const DB_IMPORT_INVALIDATE_KEYS: readonly (readonly string[])[] = [
    ['settings', 'list'],
    ['settings', 'database'],
    ['models', 'list'],
    ['models', 'channel'],
    ['models', 'last-update-time'],
    ['models', 'price-sync-status'],
    ['access-plans', 'list'],
    ['channels', 'list'],
    ['channels', 'circuits'],
    ['channels', 'probes'],
    ['channels', 'rpm'],
    ['channels', 'probe-stats'],
    ['users', 'list'],
    ['users', 'access'],
    ['users', 'telemetry'],
    ['users', 'usage'],
    ['user-limits'],
    ['guestkeys'],
    ['apikeys', 'list'],
    ['apikeys', 'usage'],
    ['apikeys', 'models'],
    ['apikey', 'stats'],
    ['apikey', 'dashboard', 'stats'],
    ['usage-report'],
    ['usage-report-keys'],
];

/** 数据库大小信息（压缩按钮用）。非 SQLite 时 supported=false，前端隐藏按钮。 */
export interface DBCompactInfo {
    dialect: string;
    supported: boolean;
    file_bytes: number;
    main_bytes?: number;
    wal_bytes?: number;
    shm_bytes?: number;
    stats_valid?: boolean;
    error_code?: string;
    free_bytes: number;
    running: boolean;
    /** 下一次压缩要完整 VACUUM（重建整个文件，库越大停顿越久）。 */
    needs_full: boolean;
}

/** 一次手动压缩的结果：前后真实磁盘占用。 */
export interface DBCompactResult {
    before_bytes: number;
    after_bytes: number;
    freed_bytes: number;
    duration_ms: number;
    mode: 'incremental' | 'full';
    checkpoint_status?: 'truncated' | 'not_needed' | 'busy' | 'skipped' | 'error';
    checkpoint_error_code?: string;
    stats_valid?: boolean;
    error_code?: string;
}

export function useDBCompactInfo() {
    return useQuery({
        queryKey: ['settings', 'database'],
        queryFn: async () => apiClient.get<DBCompactInfo>('/api/v1/setting/database'),
        staleTime: 60000,
        retry: false,
        refetchOnWindowFocus: false,
        refetchOnReconnect: false,
        refetchOnMount: 'always',
    });
}

/**
 * 立即压缩数据库（仅 SQLite、仅管理员）。后端单飞：已有压缩或自动回收在跑时回 409。
 */
export function useDBCompactNow() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: async () => apiClient.post<DBCompactResult>('/api/v1/setting/database/compact'),
        onSettled: () => {
            queryClient.invalidateQueries({ queryKey: ['settings', 'database'] });
            queryClient.invalidateQueries({ queryKey: ['logs', 'storage'] });
        },
    });
}
