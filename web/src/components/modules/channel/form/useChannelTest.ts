import { useEffect, useState } from 'react';
import { useTestChannelConfig } from '@/api/endpoints/channel';
import type { ModelTestResult } from '@/api/endpoints/model';
import { toast } from '@/components/common/Toast';
import { cleanOneMillionModelName } from '@/lib/model-aliases';
import {
    DEFAULT_MODEL_TEST_TIMEOUT_SECONDS, defaultModelTestEndpointForChannel,
    isImageTestEndpoint, makeModelTestPrompt, sanitizeChannelTestError, type ModelTestEndpoint,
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
        channelTest.mutate(
            {
                channel: buildChannelTestConfig(),
                model: testModel,
                endpoint: testEndpoint,
                test_upstream_endpoint: true,
                prompt: makeModelTestPrompt(testEndpoint),
                ...(isImageTestEndpoint(testEndpoint) && testImageSize !== 'default' ? { size: testImageSize } : {}),
                ...(isImageTestEndpoint(testEndpoint) && testImageQuality !== 'default' ? { quality: testImageQuality } : {}),
                stream: undefined,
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
                        model: testModel,
                        request_model: testModel,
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
