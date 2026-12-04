import { SettingKey, type Setting } from '@/api/endpoints/setting';
import { useEffect, useRef } from 'react';
import { normalizeUpstreamErrorBodyMode } from '../../../../lib/upstream-error-mode';
import type { SystemState } from './useSystemState';

export type SettingSystemSection =
    | 'network'
    | 'stats'
    | 'claude'
    | 'codex'
    | 'claudeBetaStrip'
    | 'cache'
    | 'stream'
    | 'registration'
    | 'checkIn'
    | 'upstreamError'
    | 'compat';

export const DEFAULT_EFFORT_VALUES = ['none', 'low', 'medium', 'high', 'xhigh', 'max'] as const;

export function normalizeDefaultEffort(raw: string | undefined, fallback: 'high' | 'none'): string {
    const value = (raw ?? '').trim().toLowerCase();
    if (value === 'off' || value === 'false' || value === 'disabled') return 'none';
    return (DEFAULT_EFFORT_VALUES as readonly string[]).includes(value) ? value : fallback;
}

// String rows only replace a local draft when the confirmed server value changes.
// Boolean rows intentionally refresh on every settings-array change, as before.
export function useSystemSettingsSync(settings: Setting[] | undefined, state: SystemState) {
    // Only setters and initial-value refs are read below; their identities are stable.
    const bindings = useRef(state);
    useEffect(() => {
        const state = bindings.current;
        if (!settings) return;
        const text = (
            key: string,
            initial: { current: string },
            set: (value: string) => void,
            normalize: (value: string) => string = value => value,
        ) => {
            const row = settings.find(s => s.key === key);
            if (!row) return;
            const value = normalize(row.value);
            if (value !== initial.current) {
                queueMicrotask(() => set(value));
                initial.current = value;
            }
        };
        const flag = (
            key: string,
            initial: { current: boolean },
            set: (value: boolean) => void,
            defaultOn = false,
        ) => {
            const row = settings.find(s => s.key === key);
            if (!row) return;
            const enabled = defaultOn ? row.value !== 'false' : row.value === 'true';
            queueMicrotask(() => set(enabled));
            initial.current = enabled;
        };
        text(SettingKey.ProxyURL, state.initialProxyUrl, state.setProxyUrl);
        text(SettingKey.TrustedProxies, state.initialTrustedProxies, state.setTrustedProxies);
        text(SettingKey.StatsSaveInterval, state.initialStatsSaveInterval, state.setStatsSaveInterval);
        text(SettingKey.CORSAllowOrigins, state.initialCorsAllowOrigins, state.setCorsAllowOrigins);
        flag(SettingKey.AnthropicAutoCacheControl, state.initialAnthropicAutoCacheControl, state.setAnthropicAutoCacheControl);
        flag(SettingKey.OpenAIAutoPromptCacheKey, state.initialOpenAIAutoPromptCacheKey, state.setOpenAIAutoPromptCacheKey);
        text(SettingKey.RelayStreamKeepaliveIntervalSeconds, state.initialStreamKeepaliveInterval, state.setStreamKeepaliveInterval, value => value || '15');
        text(SettingKey.RelayStreamDataIntervalTimeoutSeconds, state.initialStreamDataTimeoutInterval, state.setStreamDataTimeoutInterval, value => value || '300');
        text(SettingKey.FirstTokenTimeOutDefault, state.initialFirstTokenTimeOutDefault, state.setFirstTokenTimeOutDefault, value => value || '120');
        flag(SettingKey.RelayFirstTokenTimeoutSwitchChannel, state.initialFirstTokenTimeoutSwitchChannel, state.setFirstTokenTimeoutSwitchChannel, true);
        text(SettingKey.UpstreamHeaderTimeoutSeconds, state.initialUpstreamHeaderTimeout, state.setUpstreamHeaderTimeout, value => value || '0');
        text(SettingKey.FirstByteKeepaliveDelaySeconds, state.initialFirstByteKeepaliveDelay, state.setFirstByteKeepaliveDelay, value => value || '0');
        text(SettingKey.ResponsesSessionTTLSeconds, state.initialResponsesSessionTTL, state.setResponsesSessionTTL, value => value || '3600');
        text(SettingKey.ClaudeHeaderUserAgent, state.initialClaudeHeaderUserAgent, state.setClaudeHeaderUserAgent);
        text(SettingKey.ClaudeHeaderPackageVersion, state.initialClaudeHeaderPackageVersion, state.setClaudeHeaderPackageVersion);
        text(SettingKey.ClaudeHeaderRuntimeVersion, state.initialClaudeHeaderRuntimeVersion, state.setClaudeHeaderRuntimeVersion);
        text(SettingKey.ClaudeHeaderOS, state.initialClaudeHeaderOS, state.setClaudeHeaderOS);
        text(SettingKey.ClaudeHeaderArch, state.initialClaudeHeaderArch, state.setClaudeHeaderArch);
        text(SettingKey.ClaudeHeaderTimeout, state.initialClaudeHeaderTimeout, state.setClaudeHeaderTimeout);
        flag(SettingKey.ClaudeHeaderStabilizeDeviceProfile, state.initialClaudeHeaderStabilizeDeviceProfile, state.setClaudeHeaderStabilizeDeviceProfile);
        flag(SettingKey.RelayClaudeCLIShapeKeys, state.initialRelayClaudeCLIShapeKeys, state.setRelayClaudeCLIShapeKeys, true);
        text(SettingKey.ClaudeCLIReasoningEffort, state.initialClaudeCLIReasoningEffort, state.setClaudeCLIReasoningEffort, value => normalizeDefaultEffort(value, 'high'));
        text(SettingKey.CodexDefaultReasoningEffort, state.initialCodexDefaultReasoningEffort, state.setCodexDefaultReasoningEffort, value => normalizeDefaultEffort(value, 'none'));
        text(SettingKey.ClaudeBetaStripFlags, state.initialClaudeBetaStripFlags, state.setClaudeBetaStripFlags);
        text(SettingKey.CodexHeaderUserAgent, state.initialCodexHeaderUserAgent, state.setCodexHeaderUserAgent);
        text(SettingKey.CodexHeaderBetaFeatures, state.initialCodexHeaderBetaFeatures, state.setCodexHeaderBetaFeatures);
        flag(SettingKey.CodexFastMode, state.initialCodexFastMode, state.setCodexFastMode, true);
        flag(SettingKey.UserRegistrationEnabled, state.initialUserRegistrationEnabled, state.setUserRegistrationEnabled);
        flag(SettingKey.UpstreamErrorStatusPassthrough, state.initialUpstreamErrorStatusPassthrough, state.setUpstreamErrorStatusPassthrough);
        // 旧品牌 Key 兼容：后端默认开，缺行时按开处理（和 relay 的默认一致）。
        flag(SettingKey.LegacyOctopusKeyCompat, state.initialLegacyOctopusKeyCompat, state.setLegacyOctopusKeyCompat, true);
        text(SettingKey.UpstreamErrorBodyMode, state.initialUpstreamErrorBodyMode, state.setUpstreamErrorBodyMode, value => normalizeUpstreamErrorBodyMode(value));
        text(SettingKey.UpstreamErrorCustomMessage, state.initialUpstreamErrorCustomMessage, state.setUpstreamErrorCustomMessage);
        text(SettingKey.UpstreamErrorPublicCode, state.initialUpstreamErrorPublicCode, state.setUpstreamErrorPublicCode);
        flag(SettingKey.CheckInEnabled, state.initialCheckInEnabled, state.setCheckInEnabled);
        text(SettingKey.CheckInRewardMode, state.initialCheckInRewardMode, state.setCheckInRewardMode, value => value || 'fixed');
        text(SettingKey.CheckInRewardAmount, state.initialCheckInRewardAmount, state.setCheckInRewardAmount);
        text(SettingKey.CheckInRewardMin, state.initialCheckInRewardMin, state.setCheckInRewardMin);
        text(SettingKey.CheckInRewardMax, state.initialCheckInRewardMax, state.setCheckInRewardMax);
        flag(SettingKey.EmailVerificationEnabled, state.initialEmailVerificationEnabled, state.setEmailVerificationEnabled);
        text(SettingKey.EmailProvider, state.initialEmailProvider, state.setEmailProvider, value => value === 'http' ? 'http' : 'smtp');
        text(SettingKey.EmailSMTPHost, state.initialEmailSMTPHost, state.setEmailSMTPHost);
        text(SettingKey.EmailSMTPPort, state.initialEmailSMTPPort, state.setEmailSMTPPort, value => value || '587');
        text(SettingKey.EmailSMTPUser, state.initialEmailSMTPUser, state.setEmailSMTPUser);
        text(SettingKey.EmailSMTPPassword, state.initialEmailSMTPPassword, state.setEmailSMTPPassword);
        text(SettingKey.EmailSMTPFrom, state.initialEmailSMTPFrom, state.setEmailSMTPFrom);
        text(SettingKey.EmailSMTPFromName, state.initialEmailSMTPFromName, state.setEmailSMTPFromName, value => value || 'Moxia');
        flag(SettingKey.EmailSMTPSSL, state.initialEmailSMTPSSL, state.setEmailSMTPSSL);
        text(SettingKey.EmailHTTPBaseURL, state.initialEmailHTTPBaseURL, state.setEmailHTTPBaseURL);
        text(SettingKey.EmailHTTPFrom, state.initialEmailHTTPFrom, state.setEmailHTTPFrom);
        text(SettingKey.EmailHTTPAdminAuth, state.initialEmailHTTPAdminAuth, state.setEmailHTTPAdminAuth);
        text(SettingKey.EmailHTTPSiteAuth, state.initialEmailHTTPSiteAuth, state.setEmailHTTPSiteAuth);
    }, [settings]);
}
