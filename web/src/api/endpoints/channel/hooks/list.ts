import { useQuery } from '@tanstack/react-query';
import { apiClient } from '../client';
import { formatCount, formatMoney, formatTime } from '@/lib/utils';
import type { StatsMetricsFormatted } from '../../stats';
import { normalizePlanIds, type Channel, type ChannelServer } from './types';
/**
 * 获取渠道列表 Hook
 * 
 * @example
 * const { data: channels, isLoading, error } = useChannelList();
 * 
 * if (isLoading) return <Loading />;
 * if (error) return <Error message={error.message} />;
 * 
 * channels?.forEach(channel => console.log(channel.raw.name));
 */
export function useChannelList(options?: { enabled?: boolean; subscribed?: boolean }) {
    return useQuery({
        queryKey: ['channels', 'list'],
        queryFn: async () => {
            return apiClient.get<ChannelServer[]>('/api/v1/channel/list');
        },
        select: (data) => data.map((item) => ({
            raw: ({
                ...item,
                config_revision: item.config_revision ?? 0,
                credential_generation: item.credential_generation ?? 0,
                sync_pending: item.sync_pending ?? false,
                sync_message: item.sync_message ?? '',
                base_urls: item.base_urls ?? [],
                custom_header: item.custom_header ?? [],
                cloak: item.cloak ?? { mode: 'auto', profile_id: 0 },
                keys: item.keys ?? [],
                discovered_models: item.discovered_models ?? [],
                selected_models: item.selected_models ?? [],
                anthropic_context_1m: item.anthropic_context_1m ?? false,
                redact_enabled: item.redact_enabled ?? false,
                redact_flags: item.redact_flags ?? '',
                thinking_to_content: item.thinking_to_content ?? false,
                capabilities: item.capabilities ?? [],
                openai_chat_path: item.openai_chat_path ?? '',
                openai_models_path: item.openai_models_path ?? '',
                openai_embeddings_path: item.openai_embeddings_path ?? '',
                openai_images_path: item.openai_images_path ?? '',
                priority: item.priority ?? 0,
                max_concurrent: item.max_concurrent ?? 0,
                rpm_limit: item.rpm_limit ?? 0,
                queue_size: item.queue_size ?? 0,
                queue_timeout_ms: item.queue_timeout_ms ?? 0,
                key_select_strategy: item.key_select_strategy ?? 0,
                disable_circuit_breaker: item.disable_circuit_breaker ?? false,
                race_mode: item.race_mode ?? false,
                race_key_concurrency: item.race_key_concurrency ?? 2,
                race_delay_ms: item.race_delay_ms ?? 0,
                circuit_tripped: item.circuit_tripped ?? false,
                circuit_remaining_seconds: item.circuit_remaining_seconds ?? 0,
                circuit_open_keys: item.circuit_open_keys ?? 0,
                probe_enabled: item.probe_enabled ?? false,
                probe_daily_cap: item.probe_daily_cap ?? 0,
                probe_max_failures: item.probe_max_failures ?? 0,
                probe_model: item.probe_model ?? '',
                // 方案绑定：后端可能给 null / 不给 / 乱序重复，列表层先归一成升序去重 []，卡片的徽章才算得干净。
                access_plan_ids: normalizePlanIds(item.access_plan_ids),
            }) satisfies Channel,
            formatted: {
                input_token: formatCount(item.stats.input_token),
                output_token: formatCount(item.stats.output_token),
                total_token: formatCount(item.stats.input_token + item.stats.output_token),
                input_cost: formatMoney(item.stats.input_cost),
                output_cost: formatMoney(item.stats.output_cost),
                total_cost: formatMoney(item.stats.input_cost + item.stats.output_cost),
                request_success: formatCount(item.stats.request_success),
                request_failed: formatCount(item.stats.request_failed),
                request_count: formatCount(item.stats.request_success + item.stats.request_failed),
                wait_time: formatTime(item.stats.wait_time),
            }
        })) as Array<{ raw: Channel; formatted: StatsMetricsFormatted }>,
        enabled: options?.enabled ?? true,
        // Cache-only consumers still observe updates when enabled is false.
        subscribed: options?.subscribed ?? true,
        refetchInterval: options?.enabled === false ? false : 30000,
        refetchOnMount: 'always',
    });
}
