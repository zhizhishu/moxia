'use client';

import { useEffect, useState, useRef } from 'react';
import { useTranslations } from 'next-intl';
import { useSettingList, useSetSetting, SettingKey } from '@/api/endpoints/setting';
import { useClearLogs, useLogStorage, useLogQueueHealth, useLogCleanupNow } from '@/api/endpoints/log';
import { toast } from '@/components/common/Toast';
import { parseUpstreamRequestBodyLog, formatUpstreamRequestBodyLog } from './format';

export function useLogSettings() {
    const t = useTranslations('setting');
    const { data: settings } = useSettingList();
    const storageQuery = useLogStorage();
    const { data: storage } = storageQuery;
    const queueQuery = useLogQueueHealth();
    const { data: queueHealth } = queueQuery;
    const savedLimit = settings?.find(s => s.key === SettingKey.RelayLogMaxStorageGB)?.value;
    const limitGB = savedLimit?.trim() ? Number(savedLimit) : NaN;
    const limitKnown = Number.isFinite(limitGB) && limitGB >= 0;
    const setSetting = useSetSetting();
    const clearLogs = useClearLogs();
    const cleanupNow = useLogCleanupNow();

    const [enabled, setEnabled] = useState(true);
    const [keepPeriod, setKeepPeriod] = useState('7');
    const [maxStorageGB, setMaxStorageGB] = useState(savedLimit ?? '');
    const [interventionEnabled, setInterventionEnabled] = useState(true);
    const [noBreakerRetryBudget, setNoBreakerRetryBudget] = useState('300');
    // 实时页「刚结束」保留秒数（30–60，默认 45）：后端权威，前端只提交整数。
    const [liveRetention, setLiveRetention] = useState('45');
    const [isClearing, setIsClearing] = useState(false);
    const [clearOpen, setClearOpen] = useState(false);
    // 死空间回收开关：关掉=只有本轮删了行才回收，用于 VACUUM 卡住时应急止血。
    const [reclaimEnabled, setReclaimEnabled] = useState(true);
    // 记录真实出站请求体：默认关（存储成本与请求体同量级，且按原样保存、不打码）。
    const [upstreamBodyLog, setUpstreamBodyLog] = useState(false);

    const initialEnabled = useRef(true);
    const initialKeepPeriod = useRef('7');
    const initialMaxStorageGB = useRef(savedLimit ?? '');
    const initialInterventionEnabled = useRef(true);
    const initialNoBreakerRetryBudget = useRef('300');
    const initialLiveRetention = useRef('45');
    const initialReclaimEnabled = useRef(true);
    const initialUpstreamBodyLog = useRef(false);

    useEffect(() => {
        if (settings) {
            const enabledSetting = settings.find(s => s.key === SettingKey.RelayLogKeepEnabled);
            const periodSetting = settings.find(s => s.key === SettingKey.RelayLogKeepPeriod);
            const maxStorageSetting = settings.find(s => s.key === SettingKey.RelayLogMaxStorageGB);
            const interventionEnabledSetting = settings.find(s => s.key === SettingKey.RelayInterventionEnabled);
            const noBreakerRetryBudgetSetting = settings.find(s => s.key === SettingKey.RelayNoBreakerRetryBudgetSeconds);
            const liveRetentionSetting = settings.find(s => s.key === SettingKey.RelayLiveFinishedRetentionSeconds);
            const reclaimSetting = settings.find(s => s.key === SettingKey.RelayLogReclaimEnabled);
            const upstreamBodyLogSetting = settings.find(s => s.key === SettingKey.UpstreamRequestBodyLog);
            if (enabledSetting) {
                const isEnabled = enabledSetting.value === 'true';
                queueMicrotask(() => setEnabled(isEnabled));
                initialEnabled.current = isEnabled;
            }
            if (periodSetting) {
                if (periodSetting.value !== initialKeepPeriod.current) {
                    queueMicrotask(() => setKeepPeriod(periodSetting.value));
                    initialKeepPeriod.current = periodSetting.value;
                }
            }
            if (maxStorageSetting) {
                if (maxStorageSetting.value !== initialMaxStorageGB.current) {
                    queueMicrotask(() => setMaxStorageGB(maxStorageSetting.value));
                    initialMaxStorageGB.current = maxStorageSetting.value;
                }
            }
            if (interventionEnabledSetting) {
                const isInterventionEnabled = interventionEnabledSetting.value === 'true';
                queueMicrotask(() => setInterventionEnabled(isInterventionEnabled));
                initialInterventionEnabled.current = isInterventionEnabled;
            }
            if (reclaimSetting) {
                const isReclaimEnabled = reclaimSetting.value === 'true';
                queueMicrotask(() => setReclaimEnabled(isReclaimEnabled));
                initialReclaimEnabled.current = isReclaimEnabled;
            }
            if (upstreamBodyLogSetting) {
                const isUpstreamBodyLog = parseUpstreamRequestBodyLog(upstreamBodyLogSetting.value);
                queueMicrotask(() => setUpstreamBodyLog(isUpstreamBodyLog));
                initialUpstreamBodyLog.current = isUpstreamBodyLog;
            }
            if (noBreakerRetryBudgetSetting) {
                if (noBreakerRetryBudgetSetting.value !== initialNoBreakerRetryBudget.current) {
                    queueMicrotask(() => setNoBreakerRetryBudget(noBreakerRetryBudgetSetting.value));
                    initialNoBreakerRetryBudget.current = noBreakerRetryBudgetSetting.value;
                }
            }
            if (liveRetentionSetting) {
                if (liveRetentionSetting.value !== initialLiveRetention.current) {
                    queueMicrotask(() => setLiveRetention(liveRetentionSetting.value));
                    initialLiveRetention.current = liveRetentionSetting.value;
                }
            }
        }
    }, [settings]);

    const handleEnabledChange = (checked: boolean) => {
        if (setSetting.isPending) return;
        setEnabled(checked);
        setSetting.mutate(
            { key: SettingKey.RelayLogKeepEnabled, value: checked ? 'true' : 'false' },
            {
                onSuccess: () => {
                    toast.success(t('saved'));
                    initialEnabled.current = checked;
                },
                onError: () => {
                    toast.error(t('saveFailed'));
                    setEnabled(initialEnabled.current);
                }
            }
        );
    };

    const handleReclaimEnabledChange = (checked: boolean) => {
        if (setSetting.isPending) return;
        // 乐观更新 + 失败回滚：这是应急开关，点了必须立刻生效或立刻复位。
        setReclaimEnabled(checked);
        setSetting.mutate(
            { key: SettingKey.RelayLogReclaimEnabled, value: checked ? 'true' : 'false' },
            {
                onSuccess: () => {
                    toast.success(t('saved'));
                    initialReclaimEnabled.current = checked;
                },
                onError: () => {
                    toast.error(t('saveFailed'));
                    setReclaimEnabled(initialReclaimEnabled.current);
                }
            }
        );
    };

    const handleUpstreamBodyLogChange = (checked: boolean) => {
        if (setSetting.isPending) return;
        // 与其它开关一致：乐观更新，失败回滚到已确认值。
        setUpstreamBodyLog(checked);
        setSetting.mutate(
            { key: SettingKey.UpstreamRequestBodyLog, value: formatUpstreamRequestBodyLog(checked) },
            {
                onSuccess: () => {
                    toast.success(t('saved'));
                    initialUpstreamBodyLog.current = checked;
                },
                onError: () => {
                    toast.error(t('saveFailed'));
                    setUpstreamBodyLog(initialUpstreamBodyLog.current);
                }
            }
        );
    };

    const handleKeepPeriodSave = () => {
        if (keepPeriod === initialKeepPeriod.current) return;
        if (setSetting.isPending) return;

        setSetting.mutate(
            { key: SettingKey.RelayLogKeepPeriod, value: keepPeriod },
            {
                onSuccess: () => {
                    toast.success(t('saved'));
                    initialKeepPeriod.current = keepPeriod;
                },
                onError: () => {
                    // 保留草稿不回滚：再次失焦即可重试。
                    toast.error(t('saveFailed'));
                }
            }
        );
    };

    const handleMaxStorageSave = () => {
        if (maxStorageGB === initialMaxStorageGB.current) return;
        if (setSetting.isPending) return;

        setSetting.mutate(
            { key: SettingKey.RelayLogMaxStorageGB, value: maxStorageGB },
            {
                onSuccess: () => {
                    toast.success(t('saved'));
                    initialMaxStorageGB.current = maxStorageGB;
                },
                onError: () => {
                    // 保留草稿不回滚：再次失焦即可重试。
                    toast.error(t('saveFailed'));
                }
            }
        );
    };

    const handleInterventionEnabledChange = (checked: boolean) => {
        if (setSetting.isPending) return;
        setInterventionEnabled(checked);
        setSetting.mutate(
            { key: SettingKey.RelayInterventionEnabled, value: checked ? 'true' : 'false' },
            {
                onSuccess: () => {
                    toast.success(t('saved'));
                    initialInterventionEnabled.current = checked;
                },
                onError: () => {
                    toast.error(t('saveFailed'));
                    setInterventionEnabled(initialInterventionEnabled.current);
                }
            }
        );
    };

    const handleNoBreakerRetryBudgetSave = () => {
        if (setSetting.isPending) return;
        const parsed = Number.parseInt(noBreakerRetryBudget, 10);
        const normalized = String(Number.isFinite(parsed) ? Math.min(300, Math.max(0, parsed)) : 300);
        setNoBreakerRetryBudget(normalized);
        if (normalized === initialNoBreakerRetryBudget.current) return;
        setSetting.mutate(
            { key: SettingKey.RelayNoBreakerRetryBudgetSeconds, value: normalized },
            {
                onSuccess: () => {
                    toast.success(t('saved'));
                    initialNoBreakerRetryBudget.current = normalized;
                },
                onError: () => {
                    // 保留钳制后的草稿不回滚：再次失焦即可重试。
                    toast.error(t('saveFailed'));
                }
            }
        );
    };

    const handleLiveRetentionSave = () => {
        if (setSetting.isPending) return;
        // 与后端 Validate 同一区间：越界在本地先夹住（30–60），非法输入回退默认 45。
        const parsed = Number.parseInt(liveRetention, 10);
        const normalized = String(Number.isFinite(parsed) ? Math.min(60, Math.max(30, parsed)) : 45);
        setLiveRetention(normalized);
        if (normalized === initialLiveRetention.current) return;
        setSetting.mutate(
            { key: SettingKey.RelayLiveFinishedRetentionSeconds, value: normalized },
            {
                onSuccess: () => {
                    toast.success(t('saved'));
                    initialLiveRetention.current = normalized;
                },
                onError: () => {
                    // 保留钳制后的草稿不回滚：再次失焦即可重试。
                    toast.error(t('saveFailed'));
                }
            }
        );
    };

    const handleClearLogs = () => {
        if (isClearing || clearLogs.isPending) return;
        setIsClearing(true);
        clearLogs.mutate(undefined, {
            onSuccess: () => {
                toast.success(t('log.clearSuccess'));
                setClearOpen(false);
                setIsClearing(false);
            },
            onError: () => {
                toast.error(t('log.clearFailed'));
                setIsClearing(false);
            }
        });
    };

    return {
        t, storageQuery, storage, queueQuery, queueHealth, limitGB, limitKnown, cleanupNow,
        enabled, keepPeriod, setKeepPeriod, maxStorageGB, setMaxStorageGB,
        interventionEnabled, noBreakerRetryBudget, setNoBreakerRetryBudget,
        liveRetention, setLiveRetention,
        isClearing, clearOpen, setClearOpen, reclaimEnabled, upstreamBodyLog,
        handleEnabledChange, handleReclaimEnabledChange, handleUpstreamBodyLogChange,
        handleKeepPeriodSave, handleMaxStorageSave, handleInterventionEnabledChange,
        handleNoBreakerRetryBudgetSave, handleLiveRetentionSave, handleClearLogs,
    };
}
