'use client';

import { useRef, useState } from 'react';
import { useNetworkSettings } from './useNetworkSettings';

export type HeaderProfile = 'claude' | 'codex';
export type HeaderDraft = {
    claudeUserAgent: string;
    claudePackageVersion: string;
    claudeRuntimeVersion: string;
    claudeOS: string;
    claudeArch: string;
    claudeTimeout: string;
    claudeStabilizeDeviceProfile: boolean;
    codexUserAgent: string;
    codexBetaFeatures: string;
};

// All sections stay mounted in the owner, including when only one card is shown.
export function useSystemState() {
    const network = useNetworkSettings();
    const [anthropicAutoCacheControl, setAnthropicAutoCacheControl] = useState(true);
    const [openAIAutoPromptCacheKey, setOpenAIAutoPromptCacheKey] = useState(true);
    const [streamKeepaliveInterval, setStreamKeepaliveInterval] = useState('15');
    const [streamDataTimeoutInterval, setStreamDataTimeoutInterval] = useState('300');
    const [upstreamHeaderTimeout, setUpstreamHeaderTimeout] = useState('0');
    const [firstByteKeepaliveDelay, setFirstByteKeepaliveDelay] = useState('0');
    const [firstTokenTimeOutDefault, setFirstTokenTimeOutDefault] = useState('120');
    const [firstTokenTimeoutSwitchChannel, setFirstTokenTimeoutSwitchChannel] = useState(true);
    const [responsesSessionTTL, setResponsesSessionTTL] = useState('3600');
    const [claudeHeaderUserAgent, setClaudeHeaderUserAgent] = useState('claude-cli/2.1.281 (external, sdk-cli)');
    const [claudeHeaderPackageVersion, setClaudeHeaderPackageVersion] = useState('0.112.1');
    const [claudeHeaderRuntimeVersion, setClaudeHeaderRuntimeVersion] = useState('v26.3.0');
    const [claudeHeaderOS, setClaudeHeaderOS] = useState('Linux');
    const [claudeHeaderArch, setClaudeHeaderArch] = useState('x64');
    const [claudeHeaderTimeout, setClaudeHeaderTimeout] = useState('600');
    const [claudeHeaderStabilizeDeviceProfile, setClaudeHeaderStabilizeDeviceProfile] = useState(true);
    const [claudeCLIReasoningEffort, setClaudeCLIReasoningEffort] = useState('high');
    const [relayClaudeCLIShapeKeys, setRelayClaudeCLIShapeKeys] = useState(true);
    const [claudeBetaStripFlags, setClaudeBetaStripFlags] = useState('');
    const [codexHeaderUserAgent, setCodexHeaderUserAgent] = useState('codex_cli_rs/0.156.1 (Ubuntu 24.04.1; x86_64) unknown (codex_cli_rs; 0.156.1)');
    const [codexHeaderBetaFeatures, setCodexHeaderBetaFeatures] = useState('remote_compaction_v2');
    const [codexFastMode, setCodexFastMode] = useState(false);
    const [codexDefaultReasoningEffort, setCodexDefaultReasoningEffort] = useState('none');
    const [editingHeaderProfile, setEditingHeaderProfile] = useState<HeaderProfile | null>(null);
    const [headerDraft, setHeaderDraft] = useState<HeaderDraft>({
        claudeUserAgent: 'claude-cli/2.1.281 (external, sdk-cli)',
        claudePackageVersion: '0.112.1',
        claudeRuntimeVersion: 'v26.3.0',
        claudeOS: 'Linux',
        claudeArch: 'x64',
        claudeTimeout: '600',
        claudeStabilizeDeviceProfile: true,
        codexUserAgent: 'codex_cli_rs/0.156.1 (Ubuntu 24.04.1; x86_64) unknown (codex_cli_rs; 0.156.1)',
        codexBetaFeatures: 'remote_compaction_v2',
    });
    const [userRegistrationEnabled, setUserRegistrationEnabled] = useState(false);
    const [upstreamErrorStatusPassthrough, setUpstreamErrorStatusPassthrough] = useState(true);
    const [upstreamErrorBodyMode, setUpstreamErrorBodyMode] = useState('redacted_upstream');
    const [upstreamErrorCustomMessage, setUpstreamErrorCustomMessage] = useState('');
    const [upstreamErrorPublicCode, setUpstreamErrorPublicCode] = useState('service_busy');
    // 旧品牌 Key 兼容：后端默认开；缺行时页面也按开显示。
    const [legacyOctopusKeyCompat, setLegacyOctopusKeyCompat] = useState(true);
    const [checkInEnabled, setCheckInEnabled] = useState(false);
    const [checkInRewardMode, setCheckInRewardMode] = useState('fixed');
    const [checkInRewardAmount, setCheckInRewardAmount] = useState('100');
    const [checkInRewardMin, setCheckInRewardMin] = useState('100');
    const [checkInRewardMax, setCheckInRewardMax] = useState('200');
    const [emailVerificationEnabled, setEmailVerificationEnabled] = useState(false);
    const [emailProvider, setEmailProvider] = useState('smtp');
    const [emailSMTPHost, setEmailSMTPHost] = useState('');
    const [emailSMTPPort, setEmailSMTPPort] = useState('587');
    const [emailSMTPUser, setEmailSMTPUser] = useState('');
    const [emailSMTPPassword, setEmailSMTPPassword] = useState('');
    const [emailSMTPFrom, setEmailSMTPFrom] = useState('');
    const [emailSMTPFromName, setEmailSMTPFromName] = useState('Moxia');
    const [emailSMTPSSL, setEmailSMTPSSL] = useState(false);
    const [emailHTTPBaseURL, setEmailHTTPBaseURL] = useState('');
    const [emailHTTPFrom, setEmailHTTPFrom] = useState('');
    const [emailHTTPAdminAuth, setEmailHTTPAdminAuth] = useState('');
    const [emailHTTPSiteAuth, setEmailHTTPSiteAuth] = useState('');

    const initialAnthropicAutoCacheControl = useRef(true);
    const initialOpenAIAutoPromptCacheKey = useRef(true);
    const initialStreamKeepaliveInterval = useRef('15');
    const initialStreamDataTimeoutInterval = useRef('300');
    const initialUpstreamHeaderTimeout = useRef('0');
    const initialFirstByteKeepaliveDelay = useRef('0');
    const initialFirstTokenTimeOutDefault = useRef('120');
    const initialFirstTokenTimeoutSwitchChannel = useRef(true);
    const initialResponsesSessionTTL = useRef('3600');
    const initialClaudeHeaderUserAgent = useRef('claude-cli/2.1.281 (external, sdk-cli)');
    const initialClaudeHeaderPackageVersion = useRef('0.112.1');
    const initialClaudeHeaderRuntimeVersion = useRef('v26.3.0');
    const initialClaudeHeaderOS = useRef('Linux');
    const initialClaudeHeaderArch = useRef('x64');
    const initialClaudeHeaderTimeout = useRef('600');
    const initialClaudeHeaderStabilizeDeviceProfile = useRef(true);
    const initialClaudeCLIReasoningEffort = useRef('high');
    const initialRelayClaudeCLIShapeKeys = useRef(true);
    const initialClaudeBetaStripFlags = useRef('');
    const initialCodexHeaderUserAgent = useRef('codex_cli_rs/0.156.1 (Ubuntu 24.04.1; x86_64) unknown (codex_cli_rs; 0.156.1)');
    const initialCodexHeaderBetaFeatures = useRef('remote_compaction_v2');
    const initialCodexFastMode = useRef(false);
    const initialCodexDefaultReasoningEffort = useRef('none');
    const initialUserRegistrationEnabled = useRef(false);
    const initialUpstreamErrorStatusPassthrough = useRef(true);
    const initialUpstreamErrorBodyMode = useRef('redacted_upstream');
    const initialUpstreamErrorCustomMessage = useRef('');
    const initialUpstreamErrorPublicCode = useRef('service_busy');
    const initialLegacyOctopusKeyCompat = useRef(true);
    const initialCheckInEnabled = useRef(false);
    const initialCheckInRewardMode = useRef('fixed');
    const initialCheckInRewardAmount = useRef('100');
    const initialCheckInRewardMin = useRef('100');
    const initialCheckInRewardMax = useRef('200');
    const initialEmailVerificationEnabled = useRef(false);
    const initialEmailProvider = useRef('smtp');
    const initialEmailSMTPHost = useRef('');
    const initialEmailSMTPPort = useRef('587');
    const initialEmailSMTPUser = useRef('');
    const initialEmailSMTPPassword = useRef('');
    const initialEmailSMTPFrom = useRef('');
    const initialEmailSMTPFromName = useRef('Moxia');
    const initialEmailSMTPSSL = useRef(false);
    const initialEmailHTTPBaseURL = useRef('');
    const initialEmailHTTPFrom = useRef('');
    const initialEmailHTTPAdminAuth = useRef('');
    const initialEmailHTTPSiteAuth = useRef('');

    return {
        ...network,
        anthropicAutoCacheControl, setAnthropicAutoCacheControl, initialAnthropicAutoCacheControl,
        openAIAutoPromptCacheKey, setOpenAIAutoPromptCacheKey, initialOpenAIAutoPromptCacheKey,
        streamKeepaliveInterval, setStreamKeepaliveInterval, initialStreamKeepaliveInterval,
        streamDataTimeoutInterval, setStreamDataTimeoutInterval, initialStreamDataTimeoutInterval,
        upstreamHeaderTimeout, setUpstreamHeaderTimeout, initialUpstreamHeaderTimeout,
        firstByteKeepaliveDelay, setFirstByteKeepaliveDelay, initialFirstByteKeepaliveDelay,
        firstTokenTimeOutDefault, setFirstTokenTimeOutDefault, initialFirstTokenTimeOutDefault,
        firstTokenTimeoutSwitchChannel, setFirstTokenTimeoutSwitchChannel, initialFirstTokenTimeoutSwitchChannel,
        responsesSessionTTL, setResponsesSessionTTL, initialResponsesSessionTTL,
        claudeHeaderUserAgent, setClaudeHeaderUserAgent, initialClaudeHeaderUserAgent,
        claudeHeaderPackageVersion, setClaudeHeaderPackageVersion, initialClaudeHeaderPackageVersion,
        claudeHeaderRuntimeVersion, setClaudeHeaderRuntimeVersion, initialClaudeHeaderRuntimeVersion,
        claudeHeaderOS, setClaudeHeaderOS, initialClaudeHeaderOS,
        claudeHeaderArch, setClaudeHeaderArch, initialClaudeHeaderArch,
        claudeHeaderTimeout, setClaudeHeaderTimeout, initialClaudeHeaderTimeout,
        claudeHeaderStabilizeDeviceProfile, setClaudeHeaderStabilizeDeviceProfile, initialClaudeHeaderStabilizeDeviceProfile,
        claudeCLIReasoningEffort, setClaudeCLIReasoningEffort, initialClaudeCLIReasoningEffort,
        relayClaudeCLIShapeKeys, setRelayClaudeCLIShapeKeys, initialRelayClaudeCLIShapeKeys,
        claudeBetaStripFlags, setClaudeBetaStripFlags, initialClaudeBetaStripFlags,
        codexHeaderUserAgent, setCodexHeaderUserAgent, initialCodexHeaderUserAgent,
        codexHeaderBetaFeatures, setCodexHeaderBetaFeatures, initialCodexHeaderBetaFeatures,
        codexFastMode, setCodexFastMode, initialCodexFastMode,
        codexDefaultReasoningEffort, setCodexDefaultReasoningEffort, initialCodexDefaultReasoningEffort,
        editingHeaderProfile, setEditingHeaderProfile, headerDraft, setHeaderDraft,
        userRegistrationEnabled, setUserRegistrationEnabled, initialUserRegistrationEnabled,
        upstreamErrorStatusPassthrough, setUpstreamErrorStatusPassthrough, initialUpstreamErrorStatusPassthrough,
        upstreamErrorBodyMode, setUpstreamErrorBodyMode, initialUpstreamErrorBodyMode,
        upstreamErrorCustomMessage, setUpstreamErrorCustomMessage, initialUpstreamErrorCustomMessage,
        upstreamErrorPublicCode, setUpstreamErrorPublicCode, initialUpstreamErrorPublicCode,
        legacyOctopusKeyCompat, setLegacyOctopusKeyCompat, initialLegacyOctopusKeyCompat,
        checkInEnabled, setCheckInEnabled, initialCheckInEnabled,
        checkInRewardMode, setCheckInRewardMode, initialCheckInRewardMode,
        checkInRewardAmount, setCheckInRewardAmount, initialCheckInRewardAmount,
        checkInRewardMin, setCheckInRewardMin, initialCheckInRewardMin,
        checkInRewardMax, setCheckInRewardMax, initialCheckInRewardMax,
        emailVerificationEnabled, setEmailVerificationEnabled, initialEmailVerificationEnabled,
        emailProvider, setEmailProvider, initialEmailProvider,
        emailSMTPHost, setEmailSMTPHost, initialEmailSMTPHost,
        emailSMTPPort, setEmailSMTPPort, initialEmailSMTPPort,
        emailSMTPUser, setEmailSMTPUser, initialEmailSMTPUser,
        emailSMTPPassword, setEmailSMTPPassword, initialEmailSMTPPassword,
        emailSMTPFrom, setEmailSMTPFrom, initialEmailSMTPFrom,
        emailSMTPFromName, setEmailSMTPFromName, initialEmailSMTPFromName,
        emailSMTPSSL, setEmailSMTPSSL, initialEmailSMTPSSL,
        emailHTTPBaseURL, setEmailHTTPBaseURL, initialEmailHTTPBaseURL,
        emailHTTPFrom, setEmailHTTPFrom, initialEmailHTTPFrom,
        emailHTTPAdminAuth, setEmailHTTPAdminAuth, initialEmailHTTPAdminAuth,
        emailHTTPSiteAuth, setEmailHTTPSiteAuth, initialEmailHTTPSiteAuth,
    };
}

export type SystemState = ReturnType<typeof useSystemState>;
