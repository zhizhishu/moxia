import { useEffect, useState } from 'react';
import { useTestChannelConfig } from '@/api/endpoints/channel';
import type { ModelTestResult } from '@/api/endpoints/model';
import { toast } from '@/components/common/Toast';
import { cleanOneMillionModelName } from '@/lib/model-aliases';
import {
    DEFAULT_MODEL_TEST_TIMEOUT_SECONDS, defaultModelTestEndpointForChannel,
    isImageTestEndpoint, isNonStreamOnlyTestEndpoint, makeModelTestPrompt,
    planChannelTestJobs, sanitizeChannelTestError, type ModelTestEndpoint,
} from '@/lib/channel-test';
import { normalizeBaseUrlForChannelType } from './helpers';
import type { FormContext } from './types';
import type { ModelSelection } from './useModelSelection';

export function useChannelTest({ formData, channelId, t }: FormContext, { inputValue, autoModels, effectiveKey }: ModelSelection) {
    const channelTest = useTestChannelConfig();
    const [channelTestResult, setChannelTestResult] = useState<ModelTestResult | null>(null);
    const [testEndpoint, setTestEndpoint] = useState<ModelTestEndpoint>(() => defaultModelTestEndpointForChannel(formData.type));
    const [testImageSize, setTestImageSize] = useState('default');
    const [testImageQuality, setTestImageQuality] = useState('default');
    useEffect(() => {
        setTestEndpoint(defaultModelTestEndpointForChannel(formData.type));
        setTestImageSize('default');
        setTestImageQuality('default');
        setChannelTestResult(null);
    }, [channelId, formData.type]);
    const testModel = inputValue.trim() || autoModels[0] || '';
    const buildChannelTestConfig = () => ({
        id: channelId ?? 0,
        name: formData.name.trim() || 'current channel',
        type: formData.type,
        enabled: formData.enabled,
        priority: formData.priority,
        max_concurrent: formData.max_concurrent,
        rpm_limit: formData.rpm_limit,
        tpm_limit: formData.tpm_limit,
        base_urls: formData.base_urls.map((item) => ({
            ...item,
            url: normalizeBaseUrlForChannelType(formData.type, item.url),
        })),
        keys: formData.keys.filter((key) => key.channel_key.trim()).map((key) => ({
            id: key.id ?? 0,
            channel_id: 0,
            enabled: key.enabled,
            channel_key: key.channel_key.trim(),
            status_code: key.status_code ?? 0,
            last_use_time_stamp: key.last_use_time_stamp ?? 0,
            total_cost: key.total_cost ?? 0,
            remark: key.remark ?? '',
        })),
        model: formData.model,
        custom_model: formData.custom_model,
        selected_models: formData.selected_models?.map(cleanOneMillionModelName).filter(Boolean),
        discovered_models: formData.discovered_models?.map(cleanOneMillionModelName).filter(Boolean),
        anthropic_context_1m: formData.anthropic_context_1m,
        proxy: formData.proxy,
        auto_sync: formData.auto_sync,
        custom_header: formData.custom_header?.filter((header) => header.header_key.trim()) || [],
        cloak: { mode: formData.cloak_mode || 'auto', profile_id: formData.cloak_profile_id ?? 0, shape: formData.cloak_shape || '' },
        channel_proxy: formData.channel_proxy?.trim() || null,
        openai_chat_path: formData.openai_chat_path.trim(),
        openai_models_path: formData.openai_models_path.trim(),
        openai_embeddings_path: formData.openai_embeddings_path.trim(),
        openai_images_path: formData.openai_images_path.trim(),
        capabilities: formData.capabilities,
        param_override: formData.param_override.trim() || null,
        match_regex: formData.match_regex.trim() || null,
    });
    const handleTestCurrentChannel = () => {
        if (!formData.base_urls?.[0]?.url || !effectiveKey || !testModel) {
            toast.error(t('testNeedFields'));
            return;
        }
        // 和对话框共用同一份规划（planChannelTestJobs），不在这里另写一套路由判据。
        //
        // 事故面（#93）：一条 Responses 渠道（type 1）的模型里既有 gpt-6-luna 又有
        // omni-moderation-latest。旧实现把当前模型原样发到选中的对话端点上，于是**审查
        // 模型被发到了 /v1/responses**：上游 400，界面把「我们发错了端点」报成「这条渠道
        // 坏了」——假红。嵌入模型发到 chat 端点同理。只有四种**对话**端点（chat /
        // responses / claude / gemini）会被改投到模型自己的专用端点；'custom' 与用户显式
        // 选的专用端点一律原样保留（人选的那一项就是他要测的）。
        const plan = planChannelTestJobs([testEndpoint], [testModel], formData.type);
        const job = plan.jobs[0];
        const endpoint: ModelTestEndpoint = job?.endpoint ?? testEndpoint;
        const model = job?.model ?? testModel;
        // 🔴 选择器**不同步**到推断结果：它是「这次想访问的上游接口」，保留用户原意
        // （改模型后自动改投会自己消失，不会把渠道配置或意图写坏）。真正发出去的端点
        // 一律是下面这个 endpoint —— prompt / 图片尺寸质量 / stream 必须全部按它算，
        // 一半用显示值、一半用真实值只会造出看不出来的错配。
        channelTest.mutate(
            {
                channel: buildChannelTestConfig(),
                model,
                endpoint,
                test_upstream_endpoint: true,
                prompt: makeModelTestPrompt(endpoint),
                ...(isImageTestEndpoint(endpoint) && testImageSize !== 'default' ? { size: testImageSize } : {}),
                ...(isImageTestEndpoint(endpoint) && testImageQuality !== 'default' ? { quality: testImageQuality } : {}),
                // 专用非流式端点（嵌入 / 决策 / 审查 / SystemOne / 非流式出图）显式带 false：
                // 后端对它们本来就固定非流式，可请求里留空会被日志和读者读成「未指定 → 默认
                // 流式」，两边说法不一致。其余端点保持原来的 undefined（后端默认，别越权）。
                // 流式出图**不在**这个集合里：它恒为 true，交后端默认即可，不能被误伤。
                stream: isNonStreamOnlyTestEndpoint(endpoint) ? false : undefined,
                timeout_seconds: DEFAULT_MODEL_TEST_TIMEOUT_SECONDS,
            },
            {
                onSuccess: (data) => {
                    const result = data.results[0] ?? null;
                    setChannelTestResult(result);
                    if (result?.success) {
                        toast.success(t('testOk'));
                        return;
                    }
                    toast.error(t('testFail'), { description: sanitizeChannelTestError(result?.error || t('testNoResult')) });
                },
                onError: (error) => {
                    setChannelTestResult({
                        // 失败记录也用真实发出去的那个模型名，不写选择器/输入框口径。
                        model,
                        request_model: model,
                        route_used: false,
                        success: false,
                        duration_ms: 0,
                        error: error.message,
                    });
                    toast.error(t('testFail'), { description: sanitizeChannelTestError(error.message) });
                },
            }
        );
    };
    return {
        channelTest, channelTestResult, setChannelTestResult, testEndpoint, setTestEndpoint,
        testImageSize, setTestImageSize, testImageQuality, setTestImageQuality,
        testModel, handleTestCurrentChannel,
    };
}

export type ChannelTestState = ReturnType<typeof useChannelTest>;
