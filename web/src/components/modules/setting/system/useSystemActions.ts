import type { useTranslations } from 'next-intl';
import { SettingKey, useSetSetting } from '@/api/endpoints/setting';
import { toast } from '@/components/common/Toast';
import type { SystemState } from './useSystemState';

export type SystemTranslator = ReturnType<typeof useTranslations<'setting'>>;
export type SettingMutation = ReturnType<typeof useSetSetting>;

export function createSystemActions(state: SystemState, setSetting: SettingMutation, t: SystemTranslator) {
    const savedRefs: Record<string, { current: string }> = {
        [SettingKey.ProxyURL]: state.initialProxyUrl,
        [SettingKey.TrustedProxies]: state.initialTrustedProxies,
        [SettingKey.StatsSaveInterval]: state.initialStatsSaveInterval,
        [SettingKey.RelayStreamKeepaliveIntervalSeconds]: state.initialStreamKeepaliveInterval,
        [SettingKey.RelayStreamDataIntervalTimeoutSeconds]: state.initialStreamDataTimeoutInterval,
        [SettingKey.UpstreamHeaderTimeoutSeconds]: state.initialUpstreamHeaderTimeout,
        [SettingKey.FirstByteKeepaliveDelaySeconds]: state.initialFirstByteKeepaliveDelay,
        [SettingKey.FirstTokenTimeOutDefault]: state.initialFirstTokenTimeOutDefault,
        [SettingKey.ResponsesSessionTTLSeconds]: state.initialResponsesSessionTTL,
        [SettingKey.CORSAllowOrigins]: state.initialCorsAllowOrigins,
        [SettingKey.UpstreamErrorBodyMode]: state.initialUpstreamErrorBodyMode,
        [SettingKey.UpstreamErrorCustomMessage]: state.initialUpstreamErrorCustomMessage,
        [SettingKey.UpstreamErrorPublicCode]: state.initialUpstreamErrorPublicCode,
        [SettingKey.CheckInRewardMode]: state.initialCheckInRewardMode,
        [SettingKey.CheckInRewardAmount]: state.initialCheckInRewardAmount,
        [SettingKey.CheckInRewardMin]: state.initialCheckInRewardMin,
        [SettingKey.CheckInRewardMax]: state.initialCheckInRewardMax,
        [SettingKey.EmailSMTPHost]: state.initialEmailSMTPHost,
        [SettingKey.EmailSMTPPort]: state.initialEmailSMTPPort,
        [SettingKey.EmailSMTPUser]: state.initialEmailSMTPUser,
        [SettingKey.EmailSMTPPassword]: state.initialEmailSMTPPassword,
        [SettingKey.EmailSMTPFrom]: state.initialEmailSMTPFrom,
        [SettingKey.EmailSMTPFromName]: state.initialEmailSMTPFromName,
        [SettingKey.EmailProvider]: state.initialEmailProvider,
        [SettingKey.EmailHTTPBaseURL]: state.initialEmailHTTPBaseURL,
        [SettingKey.EmailHTTPFrom]: state.initialEmailHTTPFrom,
        [SettingKey.EmailHTTPAdminAuth]: state.initialEmailHTTPAdminAuth,
        [SettingKey.EmailHTTPSiteAuth]: state.initialEmailHTTPSiteAuth,
        [SettingKey.ClaudeHeaderUserAgent]: state.initialClaudeHeaderUserAgent,
        [SettingKey.ClaudeHeaderPackageVersion]: state.initialClaudeHeaderPackageVersion,
        [SettingKey.ClaudeHeaderRuntimeVersion]: state.initialClaudeHeaderRuntimeVersion,
        [SettingKey.ClaudeHeaderOS]: state.initialClaudeHeaderOS,
        [SettingKey.ClaudeHeaderArch]: state.initialClaudeHeaderArch,
        [SettingKey.ClaudeHeaderTimeout]: state.initialClaudeHeaderTimeout,
        [SettingKey.ClaudeCLIReasoningEffort]: state.initialClaudeCLIReasoningEffort,
        [SettingKey.CodexDefaultReasoningEffort]: state.initialCodexDefaultReasoningEffort,
        [SettingKey.ClaudeBetaStripFlags]: state.initialClaudeBetaStripFlags,
        [SettingKey.CodexHeaderUserAgent]: state.initialCodexHeaderUserAgent,
        [SettingKey.CodexHeaderBetaFeatures]: state.initialCodexHeaderBetaFeatures,
    };
    const rollback: Record<string, { set: (value: string) => void; initial: { current: string }; fallback: string }> = {
        [SettingKey.RelayStreamKeepaliveIntervalSeconds]: { set: state.setStreamKeepaliveInterval, initial: state.initialStreamKeepaliveInterval, fallback: '15' },
        [SettingKey.RelayStreamDataIntervalTimeoutSeconds]: { set: state.setStreamDataTimeoutInterval, initial: state.initialStreamDataTimeoutInterval, fallback: '300' },
        [SettingKey.UpstreamHeaderTimeoutSeconds]: { set: state.setUpstreamHeaderTimeout, initial: state.initialUpstreamHeaderTimeout, fallback: '0' },
        [SettingKey.FirstByteKeepaliveDelaySeconds]: { set: state.setFirstByteKeepaliveDelay, initial: state.initialFirstByteKeepaliveDelay, fallback: '0' },
        [SettingKey.FirstTokenTimeOutDefault]: { set: state.setFirstTokenTimeOutDefault, initial: state.initialFirstTokenTimeOutDefault, fallback: '120' },
        [SettingKey.ResponsesSessionTTLSeconds]: { set: state.setResponsesSessionTTL, initial: state.initialResponsesSessionTTL, fallback: '3600' },
    };
    const handleSave = (key: string, value: string, initialValue: string) => {
        if (value === initialValue) return;
        if (setSetting.isPending) return;
        setSetting.mutate({ key, value }, {
            onSuccess: () => {
                toast.success(t('saved'));
                if (key === SettingKey.UpstreamHeaderTimeoutSeconds) state.setUpstreamHeaderTimeout(value);
                if (savedRefs[key]) savedRefs[key].current = value;
            },
            onError: () => {
                toast.error(t('saveFailed'));
                const field = rollback[key];
                if (field) field.set(field.initial.current || field.fallback);
            },
        });
    };

    const intervalBlur = (key: string, value: string, invalidKey: Parameters<SystemTranslator>[0], max?: number) => () => {
        const field = rollback[key];
        const rawValue = value.trim();
        const numericValue = Number(rawValue);
        if (!rawValue || !Number.isInteger(numericValue) || numericValue < 0 || (max !== undefined && numericValue > max)) {
            field.set(field.initial.current || field.fallback);
            toast.error(t(invalidKey));
            return;
        }
        const normalizedValue = String(numericValue);
        field.set(normalizedValue);
        handleSave(key, normalizedValue, field.initial.current);
    };
    const flagChange = (key: string, set: (value: boolean) => void, initial: { current: boolean }) => (checked: boolean) => {
        if (setSetting.isPending) return;
        set(checked);
        if (checked === initial.current) return;
        setSetting.mutate({ key, value: checked ? 'true' : 'false' }, {
            onSuccess: () => {
                toast.success(t('saved'));
                initial.current = checked;
            },
            onError: () => {
                toast.error(t('saveFailed'));
                set(initial.current);
            },
        });
    };
    return {
        handleSave,
        handleStreamKeepaliveIntervalBlur: intervalBlur(SettingKey.RelayStreamKeepaliveIntervalSeconds, state.streamKeepaliveInterval, 'streamKeepalive.invalid'),
        handleStreamDataTimeoutIntervalBlur: intervalBlur(SettingKey.RelayStreamDataIntervalTimeoutSeconds, state.streamDataTimeoutInterval, 'streamDataTimeout.invalid'),
        handleUpstreamHeaderTimeoutBlur: intervalBlur(SettingKey.UpstreamHeaderTimeoutSeconds, state.upstreamHeaderTimeout, 'upstreamHeaderTimeout.invalid', 86400),
        handleFirstTokenTimeOutDefaultBlur: intervalBlur(SettingKey.FirstTokenTimeOutDefault, state.firstTokenTimeOutDefault, 'firstTokenTimeOutDefault.invalid'),
        handleFirstByteKeepaliveDelayBlur: intervalBlur(SettingKey.FirstByteKeepaliveDelaySeconds, state.firstByteKeepaliveDelay, 'firstByteKeepalive.invalid'),
        handleResponsesSessionTTLBlur: intervalBlur(SettingKey.ResponsesSessionTTLSeconds, state.responsesSessionTTL, 'responsesSessionTTL.invalid'),
        handleFirstTokenTimeoutSwitchChannelChange: flagChange(SettingKey.RelayFirstTokenTimeoutSwitchChannel, state.setFirstTokenTimeoutSwitchChannel, state.initialFirstTokenTimeoutSwitchChannel),
        handleAnthropicAutoCacheControlChange: flagChange(SettingKey.AnthropicAutoCacheControl, state.setAnthropicAutoCacheControl, state.initialAnthropicAutoCacheControl),
        handleOpenAIAutoPromptCacheKeyChange: flagChange(SettingKey.OpenAIAutoPromptCacheKey, state.setOpenAIAutoPromptCacheKey, state.initialOpenAIAutoPromptCacheKey),
        handleRelayClaudeCLIShapeKeysChange: flagChange(SettingKey.RelayClaudeCLIShapeKeys, state.setRelayClaudeCLIShapeKeys, state.initialRelayClaudeCLIShapeKeys),
        handleCodexFastModeChange: flagChange(SettingKey.CodexFastMode, state.setCodexFastMode, state.initialCodexFastMode),
        handleUserRegistrationEnabledChange: flagChange(SettingKey.UserRegistrationEnabled, state.setUserRegistrationEnabled, state.initialUserRegistrationEnabled),
        handleEmailVerificationEnabledChange: flagChange(SettingKey.EmailVerificationEnabled, state.setEmailVerificationEnabled, state.initialEmailVerificationEnabled),
        handleEmailSMTPSSLChange: flagChange(SettingKey.EmailSMTPSSL, state.setEmailSMTPSSL, state.initialEmailSMTPSSL),
        handleUpstreamErrorStatusPassthroughChange: flagChange(SettingKey.UpstreamErrorStatusPassthrough, state.setUpstreamErrorStatusPassthrough, state.initialUpstreamErrorStatusPassthrough),
        handleLegacyOctopusKeyCompatChange: flagChange(SettingKey.LegacyOctopusKeyCompat, state.setLegacyOctopusKeyCompat, state.initialLegacyOctopusKeyCompat),
        handleCheckInEnabledChange: flagChange(SettingKey.CheckInEnabled, state.setCheckInEnabled, state.initialCheckInEnabled),
    };
}

export type SystemContext = SystemState & ReturnType<typeof createSystemActions> & {
    t: SystemTranslator;
    setSetting: SettingMutation;
    className: string;
};
