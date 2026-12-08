import { useMemo } from 'react';
import { SettingKey } from '@/api/endpoints/setting';
import { toast } from '@/components/common/Toast';
import type { HeaderProfile } from './useSystemState';
import type { SystemContext } from './useSystemActions';

type HeaderUpdate = {
    key: string;
    value: string;
    label: string;
    apply: (savedValue: string) => void;
};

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
        const updates: HeaderUpdate[] = [];
        const pushText = (
            key: string,
            value: string,
            initial: { current: string },
            set: (value: string) => void,
            label: string,
        ) => {
            if (value === initial.current) return;
            updates.push({
                key,
                value,
                label,
                apply: (savedValue) => {
                    set(savedValue);
                    initial.current = savedValue;
                },
            });
        };
        const pushFlag = (
            key: string,
            value: boolean,
            initial: { current: boolean },
            set: (value: boolean) => void,
            label: string,
        ) => {
            if (value === initial.current) return;
            updates.push({
                key,
                value: value ? 'true' : 'false',
                label,
                apply: (savedValue) => {
                    const saved = savedValue === 'true';
                    set(saved);
                    initial.current = saved;
                },
            });
        };

        if (editingHeaderProfile === 'claude') {
            pushText(SettingKey.ClaudeHeaderUserAgent, headerDraft.claudeUserAgent, initialClaudeHeaderUserAgent, setClaudeHeaderUserAgent, 'User-Agent');
            pushText(SettingKey.ClaudeHeaderPackageVersion, headerDraft.claudePackageVersion, initialClaudeHeaderPackageVersion, setClaudeHeaderPackageVersion, 'X-Stainless-Package-Version');
            pushText(SettingKey.ClaudeHeaderRuntimeVersion, headerDraft.claudeRuntimeVersion, initialClaudeHeaderRuntimeVersion, setClaudeHeaderRuntimeVersion, 'X-Stainless-Runtime-Version');
            pushText(SettingKey.ClaudeHeaderOS, headerDraft.claudeOS, initialClaudeHeaderOS, setClaudeHeaderOS, 'X-Stainless-OS');
            pushText(SettingKey.ClaudeHeaderArch, headerDraft.claudeArch, initialClaudeHeaderArch, setClaudeHeaderArch, 'X-Stainless-Arch');
            pushText(SettingKey.ClaudeHeaderTimeout, headerDraft.claudeTimeout, initialClaudeHeaderTimeout, setClaudeHeaderTimeout, 'X-Stainless-Timeout');
            pushFlag(SettingKey.ClaudeHeaderStabilizeDeviceProfile, headerDraft.claudeStabilizeDeviceProfile, initialClaudeHeaderStabilizeDeviceProfile, setClaudeHeaderStabilizeDeviceProfile, t('headerDefaults.stabilizeDeviceProfile'));
        } else if (editingHeaderProfile === 'codex') {
            pushText(SettingKey.CodexHeaderUserAgent, headerDraft.codexUserAgent, initialCodexHeaderUserAgent, setCodexHeaderUserAgent, 'User-Agent');
            pushText(SettingKey.CodexHeaderBetaFeatures, headerDraft.codexBetaFeatures, initialCodexHeaderBetaFeatures, setCodexHeaderBetaFeatures, 'X-Codex-Beta-Features');
        }
        if (updates.length === 0) {
            setEditingHeaderProfile(null);
            return;
        }

        const results = await Promise.allSettled(
            updates.map((update) => setSetting.mutateAsync({ key: update.key, value: update.value })),
        );
        const succeeded: HeaderUpdate[] = [];
        const failed: Array<{ update: HeaderUpdate; reason: unknown }> = [];
        results.forEach((result, index) => {
            const update = updates[index];
            if (result.status === 'fulfilled') {
                // 用服务端回执（而不是只信草稿）更新已确认值与展示，成功项立刻反映实际保存结果。
                update.apply(result.value?.value ?? update.value);
                succeeded.push(update);
            } else {
                failed.push({ update, reason: result.reason });
            }
        });

        // 成功的 setSetting 已经在 useSetSetting.onSuccess 里 invalidateQueries(['settings','list'])，
        // useSystemSettingsSync 会把服务端值回灌给所有字段；失败项保留草稿供修正后重试，
        // 不能用「整单失败」把已保存的改动覆盖回旧值。
        if (succeeded.length > 0) {
            toast.success(
                failed.length === 0
                    ? t('saved')
                    : `${t('saved')}: ${succeeded.map((update) => update.label).join(', ')}`,
            );
        }
        for (const failure of failed) {
            const message = failure.reason instanceof Error ? failure.reason.message : String(failure.reason);
            toast.error(`${failure.update.label}: ${message || t('saveFailed')}`);
        }
        if (failed.length === 0) setEditingHeaderProfile(null);
    };
    return { claudeHeaderRows, codexHeaderRows, openHeaderEditor, handleSaveHeaderProfile };
}

export type HeaderProfileActions = ReturnType<typeof useHeaderProfile>;
