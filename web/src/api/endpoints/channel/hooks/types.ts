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

/**
 * 渠道完整数据（与后端 model.Channel 对齐；数组字段在前端保证为 []）
 */
export type Channel = {
    id: number;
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
    auto_sync: boolean;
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
    stats: StatsChannel;
    circuit_tripped: boolean;
    circuit_remaining_seconds: number;
    circuit_open_keys: number;
};

// Internal type: backend may return null for slice fields; normalize to [] in select()
export type ChannelServer = Omit<Channel, 'base_urls' | 'custom_header' | 'keys' | 'cloak' | 'discovered_models' | 'selected_models'> & {
    base_urls: BaseUrl[] | null;
    custom_header: CustomHeader[] | null;
    cloak?: ChannelCloak | null;
    keys: ChannelKey[] | null;
    discovered_models?: string[] | null;
    selected_models?: string[] | null;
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
    auto_sync?: boolean;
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
};

/**
 * 更新渠道请求：id + 可选字段 + keys diff
 */
export type UpdateChannelRequest = {
    id: number;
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
    auto_sync?: boolean;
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
    auto_sync?: boolean;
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
};

export type ChannelCSVImportResult = {
    total: number;
    created: number;
    updated: number;
    skipped: number;
    failed: number;
    rows: ChannelCSVImportRowResult[];
};
