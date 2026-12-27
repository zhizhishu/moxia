import { useEffect, useState } from 'react';
import { useTranslations } from 'next-intl';
import { useTestChannelConfig } from '@/api/endpoints/channel';
import type { ModelTestResult } from '@/api/endpoints/model';
import { toast } from '@/components/common/Toast';
import { cleanOneMillionModelName } from '@/lib/model-aliases';
import {
    DEFAULT_MODEL_TEST_TIMEOUT_SECONDS, defaultModelTestEndpointForChannel,
    isImageTestEndpoint, isNonStreamOnlyTestEndpoint, makeModelTestPrompt,
    channelTestUpstreamPath, channelTestResponsePreview, findChannelTestEndpointMismatches,
    type ChannelTestEndpointMismatch, type ModelTestEndpoint,
} from '@/lib/channel-test';
import { buildChannelCloakPayload, normalizeBaseUrlForChannelType } from './helpers';
import type { FormContext } from './types';
import type { ModelSelection } from './useModelSelection';
import { channelTestFailureText } from '../channel-test-results';

type DisplayResult = Pick<ModelTestResult, 'success' | 'error' | 'upstream_path' | 'response_preview'>;

export function useChannelTest({ formData, channelId, t }: FormContext, { inputValue, autoModels, effectiveKey }: ModelSelection) {
    const channelTest = useTestChannelConfig();
    const failure = channelTestFailureText(formData, useTranslations());
    const [channelTestResult, setChannelTestResult] = useState<DisplayResult | null>(null);
    const [channelTestResultEndpoint, setChannelTestResultEndpoint] = useState<ModelTestEndpoint | null>(null);
    const [testEndpoint, setTestEndpoint] = useState<ModelTestEndpoint>(() => defaultModelTestEndpointForChannel(formData.type));
    const [testImageSize, setTestImageSize] = useState('default');
    const [testImageQuality, setTestImageQuality] = useState('default');
    useEffect(() => {
        setTestEndpoint(defaultModelTestEndpointForChannel(formData.type));
        setTestImageSize('default');
        setTestImageQuality('default');
        setChannelTestResult(null);
        setChannelTestResultEndpoint(null);
    }, [channelId, formData.type]);
    const testModel = inputValue.trim() || autoModels[0] || '';
    // 单一分类器：当前单测目标与当前接口不匹配时只提示；按钮只改 testEndpoint，不发请求。
    const testMismatches = findChannelTestEndpointMismatches([testEndpoint], [testModel], formData.type);
    const applyTestMismatch = (mismatch: ChannelTestEndpointMismatch) => {
        setTestEndpoint(mismatch.endpoint);
        setChannelTestResult(null);
        setChannelTestResultEndpoint(null);
    };
    const buildChannelTestConfig = () => ({
        id: channelId ?? 0,
        name: formData.name.trim() || 'current channel',
        type: formData.type,
        enabled: formData.enabled,
        priority: formData.priority,
        max_concurrent: formData.max_concurrent,
        rpm_limit: formData.rpm_limit,
        tpm_limit: formData.tpm_limit,
        queue_size: formData.queue_size,
        queue_timeout_ms: formData.queue_timeout_ms,
        key_select_strategy: formData.key_select_strategy,
        disable_circuit_breaker: formData.disable_circuit_breaker,
        circuit_mode: formData.circuit_mode,
        max_rest_seconds: formData.max_rest_seconds,
        model_mapping: formData.model_mapping,
        model_mapping_alias_only: formData.model_mapping_alias_only,
        thinking_to_content: formData.thinking_to_content,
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
        custom_header: formData.custom_header?.filter((header) => header.header_key.trim()) || [],
        cloak: buildChannelCloakPayload(formData),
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
        // 🔴 Scheme A：选择器里的端点**原样进请求**，不按模型名做任何推断/改投。
        // 对齐 reference/repos/new-api-learning/controller/channel-test.go:150-181：人给了
        // endpointType 就只发那个端点，模型名只决定模型，不决定协议。审查 / 嵌入模型发在
        // 对话端点上可能被上游拒——那就是真实结果（人可以把选择器改成对应专用端点）。
        const endpoint: ModelTestEndpoint = testEndpoint;
        const model = testModel;
        // prompt / 图片尺寸质量 / stream 必须全部按这个**真实发出**的端点算，一半用显示值、
        // 一半用推断值只会造出看不出来的错配。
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
                    const result = data.results?.[0];
                    // Store only display fields, not attempts, raw paths, proxies or response bodies.
                    const safeResult: DisplayResult = {
                        success: !!result?.success,
                        upstream_path: failure.clean(channelTestUpstreamPath(result?.upstream_path)),
                        error: result?.success ? undefined : failure.result(result),
                        response_preview: result?.success ? channelTestResponsePreview(endpoint, result.response_preview) : undefined,
                    };
                    setChannelTestResult(safeResult);
                    setChannelTestResultEndpoint(endpoint);
                    if (result?.success) {
                        if (result.response_kind === 'tool_call' || result.response_kind === 'reasoning') {
                        toast.warning(t('testWithoutText'));
                    } else {
                        toast.success(t('testOk'));
                    }
                        return;
                    }
                    toast.error(t('testFail'), { description: safeResult.error });
                },
                onError: (error) => {
                    const detail = failure.request(error);
                    setChannelTestResult({ success: false, error: detail });
                    setChannelTestResultEndpoint(endpoint);
                    toast.error(t('testFail'), { description: detail });
                },
            }
        );
    };
    return {
        channelTest, channelTestResult, setChannelTestResult, testEndpoint, setTestEndpoint,
        testImageSize, setTestImageSize, testImageQuality, setTestImageQuality,
        testModel, handleTestCurrentChannel,
        testMismatches, applyTestMismatch, channelTestResultEndpoint,
    };
}

export type ChannelTestState = ReturnType<typeof useChannelTest>;
