import { useMutation, useQueryClient } from '@tanstack/react-query';
import { apiClient } from '../client';
import { logger } from '@/lib/logger';
import { toast } from '@/components/common/Toast';
import { getApiErrorMessage } from '@/api/error-message';
import { channelCapabilitiesPayload } from '@/lib/channel-capabilities';
import type { Channel, ChannelServer, CreateChannelRequest, UpdateChannelRequest } from './types';
/**
 * 创建渠道 Hook
 *
 * @example
 * const createChannel = useCreateChannel();
 *
 * createChannel.mutate({
 *   name: 'OpenAI',
 *   type: ChannelType.OpenAIChat,
 *   base_urls: [{ url: 'https://api.openai.com', delay: 0 }],
 *   keys: [{ enabled: true, channel_key: 'sk-xxx' }],
 *   model: 'gpt-4',
 * });
 */
export function useCreateChannel() {
    const queryClient = useQueryClient();

    return useMutation({
        mutationFn: async (data: CreateChannelRequest) => {
            return apiClient.post<ChannelServer>('/api/v1/channel/create', data);
        },
        onSuccess: (data) => {
            logger.log('渠道创建成功:', data);
            queryClient.invalidateQueries({ queryKey: ['channels', 'list'] });
            queryClient.invalidateQueries({ queryKey: ['models', 'list'] });
            queryClient.invalidateQueries({ queryKey: ['models', 'channel'] });
            // 新渠道带着方案绑定建出来（或没绑），方案页的成员/目标视图得跟着刷。
            queryClient.invalidateQueries({ queryKey: ['access-plans', 'list'] });
        },
        onError: (error) => {
            logger.error('渠道创建失败:', error);
            // 失败必须让人看见：钩子只负责把后端错误翻成一句话，调用点不再重复弹一次。
            toast.error(getApiErrorMessage(error));
        },
    });
}

/**
 * 复制渠道 Hook
 *
 * 客户端组装克隆 payload, 调用现有 POST /api/v1/channel/create, 后端零改动。
 * name 自动加 _copy / _copy_2 / _copy_3 后缀避免撞库; enabled 默认 false, 让用户审核后再启用。
 *
 * @example
 * const copyChannel = useCopyChannel();
 *
 * copyChannel.mutate(sourceChannel, {
 *   onSuccess: ({ newName }) => toast.success(`已复制为 ${newName}`),
 *   onError: () => toast.error('复制失败'),
 * });
 */
export function useCopyChannel() {
    const queryClient = useQueryClient();

    return useMutation({
        mutationFn: async (source: Channel): Promise<{ server: ChannelServer; newName: string }> => {
            const cached = queryClient.getQueryData<ChannelServer[]>(['channels', 'list']);
            const existingNames = new Set<string>();
            if (Array.isArray(cached)) {
                cached.forEach((item) => {
                    const name = item.name;
                    if (name) {
                        existingNames.add(name);
                    }
                });
            }

            // name 撞库: _copy -> _copy_2 -> _copy_3 ...
            let newName = `${source.name}_copy`;
            let counter = 2;
            while (existingNames.has(newName)) {
                newName = `${source.name}_copy_${counter++}`;
            }
            const clone: CreateChannelRequest = {
                name: newName,
                type: source.type,
                enabled: false, // 用户明确要求默认禁用, 避免误启用克隆出来的渠道
                priority: source.priority,
                max_concurrent: source.max_concurrent,
                rpm_limit: source.rpm_limit,
                // 排队配置是渠道自身的旋钮，复制时一并带上；漏了会把「会排队」的渠道复制成「不排队」。
                queue_size: source.queue_size ?? 0,
                queue_timeout_ms: source.queue_timeout_ms ?? 0,
                key_select_strategy: source.key_select_strategy,
                disable_circuit_breaker: source.disable_circuit_breaker,
                // 主动探测是渠道自身的开关，复制时一并带上；漏了会把“会被探测”的渠道复制成“永不探测”。
                probe_enabled: source.probe_enabled ?? false,
                // 渠道级探测覆写同样要跟着复制：漏了会把“被限流探测”的渠道复制成“沿用全局”。
                probe_daily_cap: source.probe_daily_cap ?? 0,
                probe_max_failures: source.probe_max_failures ?? 0,
                probe_model: source.probe_model ?? '',
                race_mode: source.race_mode,
                race_key_concurrency: source.race_key_concurrency,
                race_delay_ms: source.race_delay_ms,
                base_urls: (source.base_urls ?? []).map((u) => ({ url: u.url, delay: u.delay })),
                keys: (source.keys ?? [])
                    .filter((k) => k.channel_key) // 跳过空 key, 不带 id/status_code/last_use_time_stamp/total_cost 等运行时字段
                    .map((k) => ({
                        enabled: k.enabled,
                        channel_key: k.channel_key,
                        remark: k.remark ?? '',
                    })),
                model: source.model,
                custom_model: source.custom_model,
                discovered_models: [...(source.discovered_models ?? [])],
                selected_models: [...(source.selected_models ?? [])],
                anthropic_context_1m: source.anthropic_context_1m,
                thinking_to_content: source.thinking_to_content,
                // 复制渠道必须带上能力位：漏了会把"能接嵌入"的渠道复制成"只能聊天"。
                // 用同一个 payload helper，空能力位仍然一个字段都不发（存量形状不变）。
                ...channelCapabilitiesPayload(source.capabilities),
                proxy: source.proxy,
                custom_header: (source.custom_header ?? []).map((h) => ({ ...h })),
                cloak: source.cloak ? { ...source.cloak } : undefined,
                channel_proxy: source.channel_proxy,
                openai_chat_path: source.openai_chat_path,
                openai_models_path: source.openai_models_path,
                openai_embeddings_path: source.openai_embeddings_path ?? '',
                openai_images_path: source.openai_images_path ?? '',
                param_override: source.param_override,
                system_prompt_override: source.system_prompt_override,
                prompt_override_mode: source.prompt_override_mode,
                prompt_override_enabled: source.prompt_override_enabled,
                match_regex: source.match_regex,
                model_mapping: source.model_mapping ? { ...source.model_mapping } : undefined,
                // 复制出来的渠道故意不绑定任何方案（access_plan_ids 一个字段都不发）：
                // 复制品默认停用；一复制就把源渠道的方案成员身份带过去，等于绕过
                // 「管理员显式勾成员」这道硬关口（见 internal/op/access_plan_member.go）。
            };
            const server = await apiClient.post<ChannelServer>('/api/v1/channel/create', clone);
            return { server, newName };
        },
        onSuccess: ({ server }) => {
            logger.log('渠道复制成功:', server);
            queryClient.invalidateQueries({ queryKey: ['channels', 'list'] });
            queryClient.invalidateQueries({ queryKey: ['models', 'list'] });
            queryClient.invalidateQueries({ queryKey: ['models', 'channel'] });
            queryClient.invalidateQueries({ queryKey: ['access-plans', 'list'] });
        },
        onError: (error) => {
            logger.error('渠道复制失败:', error);
        },
    });
}

/**
 * 更新渠道 Hook
 *
 * @example
 * const updateChannel = useUpdateChannel();
 *
 * updateChannel.mutate({
 *   id: 1,
 *   name: 'OpenAI Updated',
 *   type: ChannelType.OpenAIChat,
 *   enabled: true,
 *   base_urls: [{ url: 'https://api.openai.com', delay: 0 }],
 *   keys_to_add: [{ enabled: true, channel_key: 'sk-xxx' }],
 *   model: 'gpt-4-turbo',
 *   proxy: false,
 * });
 */
export function useUpdateChannel() {
    const queryClient = useQueryClient();

    return useMutation({
        mutationFn: async (data: UpdateChannelRequest) => {
            return apiClient.post<ChannelServer>('/api/v1/channel/update', data);
        },
        onSuccess: (data) => {
            logger.log('渠道更新成功:', data);
            if (data?.sync_pending) {
                toast.warning(data.sync_message || '已保存待同步');
            }
            queryClient.invalidateQueries({ queryKey: ['channels', 'list'] });
            queryClient.invalidateQueries({ queryKey: ['models', 'channel'] });
            queryClient.invalidateQueries({ queryKey: ['models', 'list'] });
            // A disable/enable (or model change) reconciles access-plan routes on the
            // backend; refresh the plan view so the canvas drops the evicted targets.
            queryClient.invalidateQueries({ queryKey: ['access-plans', 'list'] });
        },
        onError: (error) => {
            logger.error('渠道更新失败:', error);
            // 保存失败不能只落日志：卡片/编辑弹窗里没有任何其它可见反馈。
            toast.error(getApiErrorMessage(error));
        },
    });
}

/**
 * 删除渠道 Hook
 *
 * @example
 * const deleteChannel = useDeleteChannel();
 *
 * deleteChannel.mutate(1); // 删除 ID 为 1 的渠道
 */
export function useDeleteChannel() {
    const queryClient = useQueryClient();

    return useMutation({
        mutationFn: async (id: number) => {
            return apiClient.delete<null>(`/api/v1/channel/delete/${id}`);
        },
        onSuccess: () => {
            logger.log('渠道删除成功');
            queryClient.invalidateQueries({ queryKey: ['channels', 'list'] });
            queryClient.invalidateQueries({ queryKey: ['models', 'channel'] });
            queryClient.invalidateQueries({ queryKey: ['models', 'list'] });
            // The delete handler reconciles access-plan routes on the backend; refresh the
            // plan view so the canvas drops the deleted channel's targets automatically.
            queryClient.invalidateQueries({ queryKey: ['access-plans', 'list'] });
        },
        onError: (error) => {
            logger.error('渠道删除失败:', error);
            // 删除失败时确认态由调用点保留，这里只负责把原因说出来。
            toast.error(getApiErrorMessage(error));
        },
    });
}

/**
 * 启用/禁用渠道 Hook
 *
 * @example
 * const enableChannel = useEnableChannel();
 *
 * enableChannel.mutate({ id: 1, enabled: true }); // 启用 ID 为 1 的渠道
 * enableChannel.mutate({ id: 1, enabled: false }); // 禁用 ID 为 1 的渠道
 */
export function useEnableChannel() {
    const queryClient = useQueryClient();

    return useMutation({
        mutationFn: async (data: { id: number; enabled: boolean; expected_revision: number }) => {
            return apiClient.post<{ id: number; enabled: boolean; config_revision: number; sync_pending?: boolean; sync_message?: string } | null>('/api/v1/channel/enable', data);
        },
        onSuccess: (data) => {
            if (data?.sync_pending) {
                toast.warning(data.sync_message || '已保存待同步');
            }
            logger.log('渠道状态更新成功');
            queryClient.invalidateQueries({ queryKey: ['channels', 'list'] });
            queryClient.invalidateQueries({ queryKey: ['models', 'channel'] });
            queryClient.invalidateQueries({ queryKey: ['models', 'list'] });
            // The server reconciles AutoSyncChannels plan targets on every enable/disable.
            // Invalidate so the access-plan page reflects the updated route targets
            // automatically without requiring a manual rebuild click.
            queryClient.invalidateQueries({ queryKey: ['access-plans', 'list'] });
        },
        onError: (error) => {
            logger.error('渠道状态更新失败:', error);
            toast.error(getApiErrorMessage(error));
        },
    });
}
