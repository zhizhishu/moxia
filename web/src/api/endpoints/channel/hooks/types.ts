import type { PromptOverrideMode, PromptAudience } from '../../access-plan';
import type { StatsChannel } from '../../stats';
export type { PromptOverrideMode } from '../../access-plan';
/**
 * 渠道类型枚举
 *
 * 🔴 编号与后端 OutboundType（internal/transformer/outbound/register.go）逐位对应，
 * 也是库里 channels.type 的取值。4 号位是退役的 Volcengine（火山那条线已砍掉），
 * **永久空着，绝不复用给别的类型**：挪一位就是库里所有存量渠道错位。
 * 存量 type=4 的渠道会显示为未知类型，交由用户自己改或删。
 */
export enum ChannelType {
    OpenAIChat = 0,
    OpenAIResponse = 1,
    Anthropic = 2,
    Gemini = 3,
    // 4 = 退役的 Volcengine，编号永久保留空洞。
    OpenAIEmbedding = 5,
    CustomOpenAIChat = 6,
    SystemOne = 7,
    // 8/9 = OpenAI 原生决策 / 风控端点（/v1/decisions、/v1/moderations）专用渠道；
    // 与 7 号 SystemOne（Jev 的 /v1/systemone）是两条不同的上游协议，别互相顶替。
    OpenAIDecisions = 8,
    OpenAIModeration = 9,
}

/**
 * Key 选择策略枚举
 */
export enum KeySelectStrategy {
    CostBalanced = 0, // 成本均衡（默认）
    Sticky = 1,       // 同 key 优先
}

export type BaseUrl = {
    url: string;
    delay: number;
};

export type CustomHeader = {
    header_key: string;
    header_value: string;
};

export type ChannelCloak = {
    mode?: 'auto' | 'always' | 'never' | string;
    // 0 = 跟随全局默认指纹（现状）；>0 = 使用对应的指纹 Profile。
    profile_id?: number;
    // Chat 渠道专用：出站身份族（'' 通用 / 'claude' / 'codex'）。Anthropic/Responses 忽略。
    shape?: string;
    fast_mode?: '' | 'on' | 'off' | string;
};

export type ChannelKey = {
    id: number;
    channel_id: number;
    enabled: boolean;
    channel_key: string;
    status_code: number;
    last_use_time_stamp: number;
    total_cost: number;
    remark: string;
};

export type ChannelCircuitMode = 'standard' | 'gentle' | 'direct';
export type ChannelProtectionState = 'ok' | 'resting' | 'risk_stop' | 'tripped';

export interface ChannelProtectionView {
    state: ChannelProtectionState;
    until_ms?: number;
    reason?: string;
    failures?: number;
}

/**
 * 渠道完整数据（与后端 model.Channel 对齐；数组字段在前端保证为 []）
 */
export type Channel = {
    id: number;
    // Optimistic concurrency revision (new channels start at 1, legacy rows 0).
    config_revision: number;
    credential_generation?: number;
    sync_pending?: boolean;
    sync_message?: string;
    name: string;
    type: ChannelType;
    enabled: boolean;
    priority: number;
    max_concurrent: number;
    rpm_limit: number;
    tpm_limit: number;
    // 排队可调：硬限流闸门占不到位时这条渠道最多让几个请求排队（0 = 不排队，满了立刻 429），
    // 以及每个排队请求最多等多少毫秒（0 = 后端默认 3 秒）。与后端 model.Channel 对齐。
    queue_size: number;
    queue_timeout_ms: number;
    key_select_strategy: KeySelectStrategy;
    disable_circuit_breaker: boolean;
    circuit_mode?: ChannelCircuitMode | '';
    max_rest_seconds?: number;
    race_mode: boolean;
    race_key_concurrency: number;
    race_delay_ms: number;
    base_urls: BaseUrl[];
    keys: ChannelKey[];
    model: string;
    custom_model: string;
    discovered_models: string[];
    selected_models: string[];
    anthropic_context_1m: boolean;
    redact_enabled: boolean;
    redact_flags: string;
    thinking_to_content: boolean;
    // 非聊天流量能力位（当前只有 'embeddings'）。空/未定义 = 只接聊天，
    // 与后端 model.Channel.Capabilities 对齐；后端空值会退回按渠道类型判定。
    capabilities?: string[];
    // 主动探测（P3）：这个渠道要不要被探测。全局总开关关着时任何渠道都不探。
    // 后端可能不给这个字段（旧响应）→ 按 false 显示；保存时显式 false 也要发出去。
    probe_enabled?: boolean;
    // 渠道级探测覆写（0 = 沿用全局；探测用的模型空 = 跟熔断的那个模型一样）。
    probe_daily_cap?: number;
    probe_max_failures?: number;
    probe_model?: string;
    proxy: boolean;
    custom_header: CustomHeader[];
    cloak: ChannelCloak;
    param_override?: string | null;
    system_prompt_override?: string | null;
    prompt_override_mode?: PromptOverrideMode | null;
    prompt_override_enabled?: boolean | null;
    prompt_audience?: PromptAudience | null;
    channel_proxy?: string | null;
    openai_chat_path: string;
    openai_models_path: string;
    openai_embeddings_path?: string;
    openai_images_path?: string;
    match_regex?: string | null;
    model_mapping?: Record<string, string>;
    // 渠道绑定的方案 ID：后端由 access_plan_channels 投影过来，升序去重；[] = 这个渠道没绑任何档。
    // 列表 select 用 normalizePlanIds 归一，所以这里恒为数组：明确给的 [] / null 就是最终答案，
    // 不再拿方案成员表去猜（那道反查只在整字段缺失时给纯函数兜底，见 channel-plan-utils）。
    access_plan_ids: number[];
    stats: StatsChannel;
    circuit_tripped: boolean;
    circuit_remaining_seconds: number;
    circuit_open_keys: number;
    protection?: ChannelProtectionView;
};

// Internal type: backend may return null for slice fields; normalize to [] in select()
export type ChannelServer = Omit<Channel, 'base_urls' | 'custom_header' | 'keys' | 'cloak' | 'discovered_models' | 'selected_models' | 'access_plan_ids' | 'config_revision'> & {
    config_revision?: number;
    base_urls: BaseUrl[] | null;
    custom_header: CustomHeader[] | null;
    cloak?: ChannelCloak | null;
    keys: ChannelKey[] | null;
    discovered_models?: string[] | null;
    selected_models?: string[] | null;
    // 后端可能不给这个字段（undefined）或给 null：select() 一律归一成升序 []，于是「没这一列」也当没绑。
    access_plan_ids?: number[] | null;
};

/**
 * 创建渠道请求：必填字段 + 可选字段
 */
export type CreateChannelRequest = {
    name: string;
    type: ChannelType;
    enabled?: boolean;
    priority?: number;
    max_concurrent?: number;
    rpm_limit?: number;
    tpm_limit?: number;
    queue_size?: number;
    queue_timeout_ms?: number;
    key_select_strategy?: KeySelectStrategy;
    disable_circuit_breaker?: boolean;
    circuit_mode?: ChannelCircuitMode | '';
    max_rest_seconds?: number;
    race_mode?: boolean;
    race_key_concurrency?: number;
    race_delay_ms?: number;
    base_urls: BaseUrl[];
    keys: Array<Pick<ChannelKey, 'enabled' | 'channel_key' | 'remark'>>;
    model: string;
    custom_model?: string;
    discovered_models?: string[];
    selected_models?: string[];
    anthropic_context_1m?: boolean;
    redact_enabled?: boolean;
    redact_flags?: string;
    thinking_to_content?: boolean;
    capabilities?: string[];
    probe_enabled?: boolean;
    probe_daily_cap?: number;
    probe_max_failures?: number;
    probe_model?: string;
    proxy?: boolean;
    custom_header?: CustomHeader[];
    cloak?: ChannelCloak;
    channel_proxy?: string | null;
    openai_chat_path?: string;
    openai_models_path?: string;
    openai_embeddings_path?: string;
    openai_images_path?: string;
    param_override?: string | null;
    system_prompt_override?: string | null;
    prompt_override_mode?: PromptOverrideMode | null;
    prompt_override_enabled?: boolean | null;
    prompt_audience?: PromptAudience | null;
    match_regex?: string | null;
    model_mapping?: Record<string, string>;
    // 方案绑定（可选）：不发 = 后端按「没绑任何档」建；发了就是整集合替换。
    access_plan_ids?: number[];
};

/**
 * 更新渠道请求：id + 可选字段 + keys diff
 */
export type UpdateChannelRequest = {
    id: number;
    expected_revision: number;
    name?: string;
    type?: ChannelType;
    enabled?: boolean;
    priority?: number;
    max_concurrent?: number;
    rpm_limit?: number;
    tpm_limit?: number;
    // 显式 0 有意义（关掉排队 / 用默认等待），所以更新时靠「和现值不同才发」表达，不靠缺省跳过。
    queue_size?: number;
    queue_timeout_ms?: number;
    key_select_strategy?: KeySelectStrategy;
    disable_circuit_breaker?: boolean;
    circuit_mode?: ChannelCircuitMode | '';
    max_rest_seconds?: number;
    race_mode?: boolean;
    race_key_concurrency?: number;
    race_delay_ms?: number;
    base_urls?: BaseUrl[];
    model?: string;
    custom_model?: string;
    discovered_models?: string[];
    selected_models?: string[];
    anthropic_context_1m?: boolean;
    redact_enabled?: boolean;
    redact_flags?: string;
    thinking_to_content?: boolean;
    capabilities?: string[];
    proxy?: boolean;
    custom_header?: CustomHeader[];
    cloak?: ChannelCloak;
    channel_proxy?: string | null;
    openai_chat_path?: string;
    openai_models_path?: string;
    openai_embeddings_path?: string;
    openai_images_path?: string;
    param_override?: string | null;
    system_prompt_override?: string | null;
    prompt_override_mode?: PromptOverrideMode | null;
    prompt_override_enabled?: boolean | null;
    prompt_audience?: PromptAudience | null;
    match_regex?: string | null;
    model_mapping?: Record<string, string>;
    // 方案绑定（可选）：不发 = 不动绑定；发了就是整集合替换（[] = 解绑全部）。
    access_plan_ids?: number[];
    // 主动探测开关：显式 false 是有意义的（关掉探测），所以不能靠「缺省跳过」表达。
    probe_enabled?: boolean;
    probe_daily_cap?: number;
    probe_max_failures?: number;
    probe_model?: string;
    // keys diff
    keys_to_add?: Array<Pick<ChannelKey, 'enabled' | 'channel_key' | 'remark'>>;
    keys_to_update?: Array<{ id: number; enabled?: boolean; channel_key?: string; remark?: string }>;
    keys_to_delete?: number[];
};

export type FetchModelRequest = {
    type: ChannelType;
    base_urls: BaseUrl[];
    keys: Array<Pick<ChannelKey, 'enabled' | 'channel_key'>>;
    proxy?: boolean;
    channel_proxy?: string | null;
    match_regex?: string | null;
    custom_header?: CustomHeader[];
    openai_chat_path?: string;
    openai_models_path?: string;
};

export type ChannelTestConfig = {
    queue_size?: number;
    queue_timeout_ms?: number;
    key_select_strategy?: KeySelectStrategy;
    circuit_mode?: Channel['circuit_mode'];
    disable_circuit_breaker?: boolean;
    max_rest_seconds?: number;
    thinking_to_content?: boolean;
    model_mapping_alias_only?: string[];
    capabilities?: string[];
    openai_embeddings_path?: string;
    openai_images_path?: string;
    id?: number;
    name?: string;
    type: ChannelType;
    enabled?: boolean;
    priority?: number;
    base_urls: BaseUrl[];
    keys: Array<Partial<ChannelKey> & Pick<ChannelKey, 'enabled' | 'channel_key'>>;
    model?: string;
    custom_model?: string;
    discovered_models?: string[];
    selected_models?: string[];
    anthropic_context_1m?: boolean;
    proxy?: boolean;
    custom_header?: CustomHeader[];
    cloak?: ChannelCloak;
    channel_proxy?: string | null;
    openai_chat_path?: string;
    openai_models_path?: string;
    param_override?: string | null;
    system_prompt_override?: string | null;
    prompt_override_mode?: PromptOverrideMode | null;
    prompt_override_enabled?: boolean | null;
    prompt_audience?: PromptAudience | null;
    match_regex?: string | null;
    model_mapping?: Record<string, string>;
};

export type ChannelTestRequest = {
    channel_key_id?: number;
    test_upstream_endpoint?: boolean;
    channel: ChannelTestConfig;
    model?: string;
    endpoint?: string;
    prompt?: string;
    size?: string;
    quality?: string;
    stream?: boolean;
    timeout_seconds?: number;
};

export type ChannelCSVImportRowResult = {
    row: number;
    name: string;
    action: 'created' | 'updated' | 'skipped' | 'failed' | string;
    channel_id?: number;
    error?: string;
    warning?: string;
};

export type ChannelCSVImportResult = {
    total: number;
    created: number;
    updated: number;
    skipped: number;
    failed: number;
    rows: ChannelCSVImportRowResult[];
};

/**
 * 方案 ID 数组归一化：只留正整数、去重、升序。undefined / null / 非数组一律当「没绑」返回 []，
 * 于是 Channel.access_plan_ids 在前端恒为数组（与后端 member_channel_ids「升序、非 nil」同口径）。
 * 注意：列表 select() 就是用它兜底的，所以走 useChannelList 的渠道永远带着数组，
 * 不会落到 channel-plan-utils 里「整字段缺失才按方案成员反查」的那条分支。
 *
 * 放在 types 层是因为列表 select() 先要用它，组件层的 channel-plan-utils 再转出同一个实现，
 * 依赖方向始终是「组件 → api」，不会反过来。
 */
export function normalizePlanIds(ids: readonly number[] | null | undefined): number[] {
    const seen = new Set<number>();
    const list: readonly number[] = Array.isArray(ids) ? ids : [];
    for (const value of list) {
        if (Number.isInteger(value) && value > 0) seen.add(value);
    }
    return Array.from(seen).sort((a, b) => a - b);
}
