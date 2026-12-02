import { useMemo } from 'react';
import { SettingKey } from '@/api/endpoints/setting';
import { toast } from '@/components/common/Toast';
import type { HeaderProfile } from './useSystemState';
import type { SystemContext } from './useSystemActions';

export function useHeaderProfile(context: SystemContext) {
    const {
        t, setSetting, editingHeaderProfile, setEditingHeaderProfile, headerDraft, setHeaderDraft,
        claudeHeaderUserAgent, setClaudeHeaderUserAgent, initialClaudeHeaderUserAgent,
        claudeHeaderPackageVersion, setClaudeHeaderPackageVersion, initialClaudeHeaderPackageVersion,
        claudeHeaderRuntimeVersion, setClaudeHeaderRuntimeVersion, initialClaudeHeaderRuntimeVersion,
        claudeHeaderOS, setClaudeHeaderOS, initialClaudeHeaderOS,
        claudeHeaderArch, setClaudeHeaderArch, initialClaudeHeaderArch,
        claudeHeaderTimeout, setClaudeHeaderTimeout, initialClaudeHeaderTimeout,
        claudeHeaderStabilizeDeviceProfile, setClaudeHeaderStabilizeDeviceProfile, initialClaudeHeaderStabilizeDeviceProfile,
        codexHeaderUserAgent, setCodexHeaderUserAgent, initialCodexHeaderUserAgent,
        codexHeaderBetaFeatures, setCodexHeaderBetaFeatures, initialCodexHeaderBetaFeatures,
    } = context;
    const claudeHeaderRows = useMemo(() => [
        { key: 'dangerousAccess', label: 'Anthropic-Dangerous-Direct-Browser-Access', value: 'true', editable: false },
        { key: 'anthropicVersion', label: 'Anthropic-Version', value: '2023-06-01', editable: false },
        { key: 'userAgent', label: 'User-Agent', value: claudeHeaderUserAgent, editable: true },
        { key: 'app', label: 'X-App', value: 'cli', editable: false },
        { key: 'lang', label: 'X-Stainless-Lang', value: 'js', editable: false },
        { key: 'os', label: 'X-Stainless-OS', value: claudeHeaderOS, editable: claudeHeaderStabilizeDeviceProfile },
        { key: 'arch', label: 'X-Stainless-Arch', value: claudeHeaderArch, editable: claudeHeaderStabilizeDeviceProfile },
        { key: 'package', label: 'X-Stainless-Package-Version', value: claudeHeaderPackageVersion, editable: true },
        { key: 'retry', label: 'X-Stainless-Retry-Count', value: '0', editable: false },
        { key: 'runtime', label: 'X-Stainless-Runtime', value: 'node', editable: false },
        { key: 'runtimeVersion', label: 'X-Stainless-Runtime-Version', value: claudeHeaderRuntimeVersion, editable: true },
        { key: 'timeout', label: 'X-Stainless-Timeout', value: claudeHeaderTimeout, editable: true },
    ], [
        claudeHeaderArch,
        claudeHeaderOS,
        claudeHeaderPackageVersion,
        claudeHeaderRuntimeVersion,
        claudeHeaderStabilizeDeviceProfile,
        claudeHeaderTimeout,
        claudeHeaderUserAgent,
    ]);
    const codexHeaderRows = useMemo(() => [
        { key: 'connection', label: 'Connection', value: 'Keep-Alive', editable: false },
        { key: 'contentType', label: 'Content-Type', value: 'application/json', editable: false },
        { key: 'originator', label: 'Originator', value: 'codex_cli_rs', editable: false },
        { key: 'userAgent', label: 'User-Agent', value: codexHeaderUserAgent, editable: true },
        { key: 'betaFeatures', label: 'X-Codex-Beta-Features', value: codexHeaderBetaFeatures, editable: true },
    ], [codexHeaderBetaFeatures, codexHeaderUserAgent]);
    const openHeaderEditor = (profile: HeaderProfile) => {
        setHeaderDraft({
            claudeUserAgent: claudeHeaderUserAgent,
            claudePackageVersion: claudeHeaderPackageVersion,
            claudeRuntimeVersion: claudeHeaderRuntimeVersion,
            claudeOS: claudeHeaderOS,
            claudeArch: claudeHeaderArch,
            claudeTimeout: claudeHeaderTimeout,
            claudeStabilizeDeviceProfile: claudeHeaderStabilizeDeviceProfile,
            codexUserAgent: codexHeaderUserAgent,
            codexBetaFeatures: codexHeaderBetaFeatures,
        });
        setEditingHeaderProfile(profile);
    };
    const handleSaveHeaderProfile = async () => {
        if (setSetting.isPending) return;
        const updates: Array<{ key: string; value: string; apply: () => void }> = [];
        if (editingHeaderProfile === 'claude') {
            if (headerDraft.claudeUserAgent !== initialClaudeHeaderUserAgent.current) {
                updates.push({
                    key: SettingKey.ClaudeHeaderUserAgent,
                    value: headerDraft.claudeUserAgent,
                    apply: () => {
                        setClaudeHeaderUserAgent(headerDraft.claudeUserAgent);
                        initialClaudeHeaderUserAgent.current = headerDraft.claudeUserAgent;
                    },
                });
            }
            if (headerDraft.claudePackageVersion !== initialClaudeHeaderPackageVersion.current) {
                updates.push({
                    key: SettingKey.ClaudeHeaderPackageVersion,
                    value: headerDraft.claudePackageVersion,
                    apply: () => {
                        setClaudeHeaderPackageVersion(headerDraft.claudePackageVersion);
                        initialClaudeHeaderPackageVersion.current = headerDraft.claudePackageVersion;
                    },
                });
            }
            if (headerDraft.claudeRuntimeVersion !== initialClaudeHeaderRuntimeVersion.current) {
                updates.push({
                    key: SettingKey.ClaudeHeaderRuntimeVersion,
                    value: headerDraft.claudeRuntimeVersion,
                    apply: () => {
                        setClaudeHeaderRuntimeVersion(headerDraft.claudeRuntimeVersion);
                        initialClaudeHeaderRuntimeVersion.current = headerDraft.claudeRuntimeVersion;
                    },
                });
            }
            if (headerDraft.claudeOS !== initialClaudeHeaderOS.current) {
                updates.push({
                    key: SettingKey.ClaudeHeaderOS,
                    value: headerDraft.claudeOS,
                    apply: () => {
                        setClaudeHeaderOS(headerDraft.claudeOS);
                        initialClaudeHeaderOS.current = headerDraft.claudeOS;
                    },
                });
            }
            if (headerDraft.claudeArch !== initialClaudeHeaderArch.current) {
                updates.push({
                    key: SettingKey.ClaudeHeaderArch,
                    value: headerDraft.claudeArch,
                    apply: () => {
                        setClaudeHeaderArch(headerDraft.claudeArch);
                        initialClaudeHeaderArch.current = headerDraft.claudeArch;
                    },
                });
            }
            if (headerDraft.claudeTimeout !== initialClaudeHeaderTimeout.current) {
                updates.push({
                    key: SettingKey.ClaudeHeaderTimeout,
                    value: headerDraft.claudeTimeout,
                    apply: () => {
                        setClaudeHeaderTimeout(headerDraft.claudeTimeout);
                        initialClaudeHeaderTimeout.current = headerDraft.claudeTimeout;
                    },
                });
            }
            if (headerDraft.claudeStabilizeDeviceProfile !== initialClaudeHeaderStabilizeDeviceProfile.current) {
                updates.push({
                    key: SettingKey.ClaudeHeaderStabilizeDeviceProfile,
                    value: headerDraft.claudeStabilizeDeviceProfile ? 'true' : 'false',
                    apply: () => {
                        setClaudeHeaderStabilizeDeviceProfile(headerDraft.claudeStabilizeDeviceProfile);
                        initialClaudeHeaderStabilizeDeviceProfile.current = headerDraft.claudeStabilizeDeviceProfile;
                    },
                });
            }
        } else if (editingHeaderProfile === 'codex') {
            if (headerDraft.codexUserAgent !== initialCodexHeaderUserAgent.current) {
                updates.push({
                    key: SettingKey.CodexHeaderUserAgent,
                    value: headerDraft.codexUserAgent,
                    apply: () => {
                        setCodexHeaderUserAgent(headerDraft.codexUserAgent);
                        initialCodexHeaderUserAgent.current = headerDraft.codexUserAgent;
                    },
                });
            }
            if (headerDraft.codexBetaFeatures !== initialCodexHeaderBetaFeatures.current) {
                updates.push({
                    key: SettingKey.CodexHeaderBetaFeatures,
                    value: headerDraft.codexBetaFeatures,
                    apply: () => {
                        setCodexHeaderBetaFeatures(headerDraft.codexBetaFeatures);
                        initialCodexHeaderBetaFeatures.current = headerDraft.codexBetaFeatures;
                    },
                });
            }
        }
        if (updates.length === 0) {
            setEditingHeaderProfile(null);
            return;
        }
        try {
            await Promise.all(updates.map((update) => setSetting.mutateAsync({ key: update.key, value: update.value })));
            updates.forEach((update) => update.apply());
            toast.success(t('saved'));
            setEditingHeaderProfile(null);
        } catch (error) {
            toast.error(error instanceof Error ? error.message : String(error));
        }
    };
    return { claudeHeaderRows, codexHeaderRows, openHeaderEditor, handleSaveHeaderProfile };
}

export type HeaderProfileActions = ReturnType<typeof useHeaderProfile>;
