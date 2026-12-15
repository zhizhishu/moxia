import type { ChannelType, KeySelectStrategy, Channel } from '@/api/endpoints/channel';
import type { useTranslations } from 'next-intl';

export interface ChannelKeyFormItem {
    id?: number;
    enabled: boolean;
    channel_key: string;
    status_code?: number;
    last_use_time_stamp?: number;
    total_cost?: number;
    remark?: string;
}

export interface ChannelFormData {
    name: string;
    type: ChannelType;
    priority: number;
    max_concurrent: number;
    rpm_limit: number;
    tpm_limit: number;
    queue_size: number;
    queue_timeout_ms: number;
    race_mode: boolean;
    race_key_concurrency: number;
    race_delay_ms: number;
    key_select_strategy: KeySelectStrategy;
    disable_circuit_breaker: boolean;
    circuit_mode?: Channel['circuit_mode'];
    max_rest_seconds?: number;
    // 主动探测（P3）：0 = 沿用全局；空模型 = 跟熔断的模型一样。
    probe_enabled: boolean;
    probe_daily_cap: number;
    probe_max_failures: number;
    probe_model: string;
    base_urls: Channel['base_urls'];
    custom_header: Channel['custom_header'];
    cloak_mode: string;
    cloak_profile_id: number;
    cloak_shape: string;
    channel_proxy: string;
    param_override: string;
    keys: ChannelKeyFormItem[];
    model: string;
    custom_model: string;
    discovered_models: string[];
    selected_models: string[];
    anthropic_context_1m: boolean;
    thinking_to_content: boolean;
    capabilities: string[];
    // 渠道绑定的方案 ID（渠道 × 方案）：编辑页多选，保存时整集合替换；空数组 = 不绑任何方案。
    access_plan_ids: number[];
    enabled: boolean;
    proxy: boolean;
    auto_sync: boolean;
    match_regex: string;
    openai_chat_path: string;
    openai_models_path: string;
    openai_embeddings_path: string;
    openai_images_path: string;
    model_mapping?: Record<string, string>;
    model_mapping_alias_only?: string[];
}

export interface ChannelFormProps {
    formData: ChannelFormData;
    onFormDataChange: (data: ChannelFormData | ((prev: ChannelFormData) => ChannelFormData)) => void;
    onSubmit: (event: React.FormEvent<HTMLFormElement>) => void;
    isPending: boolean;
    submitText: string;
    pendingText: string;
    onCancel?: () => void;
    cancelText?: string;
    idPrefix?: string;
    advancedMode?: 'accordion' | 'panel';
    advancedOpen?: boolean;
    channelId?: number;
    formId?: string;
    hideMobileActions?: boolean;
}

export type FormContext = Pick<ChannelFormProps, 'formData' | 'onFormDataChange' | 'channelId'> & {
    t: ReturnType<typeof useTranslations<'channel.form'>>;
    idPrefix: string;
    /** 手机档的分区本身已经是 region，嵌在里面的卡片不再自画一层。 */
    isMobile?: boolean;
};
