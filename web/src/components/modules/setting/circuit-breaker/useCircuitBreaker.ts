'use client';

import { useEffect, useState, useRef } from 'react';
import { useTranslations } from 'next-intl';
import { useSettingList, useSetSetting, SettingKey } from '@/api/endpoints/setting';
import { useProbeStats } from '@/api/endpoints/channel';
import { toast } from '@/components/common/Toast';

export function useCircuitBreaker() {
    const t = useTranslations('setting');
    const { data: settings } = useSettingList();
    const setSetting = useSetSetting();

    const [threshold, setThreshold] = useState('');
    const [cooldown, setCooldown] = useState('');
    const [maxCooldown, setMaxCooldown] = useState('');

    const initialThreshold = useRef('');
    const initialCooldown = useRef('');
    const initialMaxCooldown = useRef('');
    const [rules, setRules] = useState('');
    const initialRules = useRef('');
    const [policyKeywords, setPolicyKeywords] = useState('');
    const initialPolicyKeywords = useRef('');
    const [auditConfig, setAuditConfig] = useState('');
    const initialAuditConfig = useRef('');
    const [auditRevision, setAuditRevision] = useState<string>();

    // 主动探测（P3）：开关存 'true'/'false'，上限/停手次数存十进制整数（与后端 seed 默认值同形）。
    const [probeOpen, setProbeOpen] = useState(false);
    const [probeEnabled, setProbeEnabled] = useState('false');
    const [probeDailyCap, setProbeDailyCap] = useState('');
    const [probeChannelCap, setProbeChannelCap] = useState('');
    const [probeMaxFailures, setProbeMaxFailures] = useState('');
    const [probeEmbeddings, setProbeEmbeddings] = useState('false');
    const initialProbeEnabled = useRef('false');
    const initialProbeDailyCap = useRef('');
    const initialProbeChannelCap = useRef('');
    const initialProbeMaxFailures = useRef('');
    const initialProbeEmbeddings = useRef('false');
    // 今日用量：探测统计不在 settings 列表里，单独查（后端偶尔没给就显示 —，不编 0）。
    const { data: probeStats } = useProbeStats();

    useEffect(() => {
        if (settings) {
            const th = settings.find(s => s.key === SettingKey.CircuitBreakerThreshold);
            const cd = settings.find(s => s.key === SettingKey.CircuitBreakerCooldown);
            const mcd = settings.find(s => s.key === SettingKey.CircuitBreakerMaxCooldown);
            const rl = settings.find(s => s.key === SettingKey.CircuitBreakerErrorRules);
            const ed = settings.find(s => s.key === SettingKey.CircuitProbeEnabled);
            const dc = settings.find(s => s.key === SettingKey.CircuitProbeDailyCap);
            const cc = settings.find(s => s.key === SettingKey.CircuitProbeChannelDailyCap);
            const mf = settings.find(s => s.key === SettingKey.CircuitProbeMaxConsecutiveFailures);
            const em = settings.find(s => s.key === SettingKey.CircuitProbeEmbeddingsEnabled);
            if (em && em.value !== initialProbeEmbeddings.current) {
                queueMicrotask(() => setProbeEmbeddings(em.value));
                initialProbeEmbeddings.current = em.value;
            }
            if (ed && ed.value !== initialProbeEnabled.current) {
                queueMicrotask(() => setProbeEnabled(ed.value));
                initialProbeEnabled.current = ed.value;
            }
            if (dc && dc.value !== initialProbeDailyCap.current) {
                queueMicrotask(() => setProbeDailyCap(dc.value));
                initialProbeDailyCap.current = dc.value;
            }
            if (cc && cc.value !== initialProbeChannelCap.current) {
                queueMicrotask(() => setProbeChannelCap(cc.value));
                initialProbeChannelCap.current = cc.value;
            }
            if (mf && mf.value !== initialProbeMaxFailures.current) {
                queueMicrotask(() => setProbeMaxFailures(mf.value));
                initialProbeMaxFailures.current = mf.value;
            }
            if (rl && rl.value !== initialRules.current) {
                queueMicrotask(() => setRules(prettyRules(rl.value)));
                initialRules.current = rl.value;
            }
            const pk = settings.find(s => s.key === 'relay_content_policy_keywords');
            if (pk && pk.value !== initialPolicyKeywords.current) {
                queueMicrotask(() => setPolicyKeywords(pk.value));
                initialPolicyKeywords.current = pk.value;
            }
            const ra = settings.find(s => s.key === 'request_audit');
            if (ra && (ra.value !== initialAuditConfig.current || ra.revision !== auditRevision)) {
                queueMicrotask(() => { setAuditConfig(ra.value); setAuditRevision(ra.revision); });
                initialAuditConfig.current = ra.value;
            }
            if (th) {
                if (th.value !== initialThreshold.current) {
                    queueMicrotask(() => setThreshold(th.value));
                    initialThreshold.current = th.value;
                }
            }
            if (cd) {
                if (cd.value !== initialCooldown.current) {
                    queueMicrotask(() => setCooldown(cd.value));
                    initialCooldown.current = cd.value;
                }
            }
            if (mcd) {
                if (mcd.value !== initialMaxCooldown.current) {
                    queueMicrotask(() => setMaxCooldown(mcd.value));
                    initialMaxCooldown.current = mcd.value;
                }
            }
        }
    }, [settings, auditRevision]);

    const handleSave = (key: string, value: string, initialValue: string) => {
        if (value === initialValue) return;
        if (setSetting.isPending) return;

        // 探测的四个数值/开关字段共用同一套「确认值 / 回滚」规则，不另建一套。
        const probeField = (() => {
            if (key === SettingKey.CircuitProbeDailyCap) {
                return { ref: initialProbeDailyCap, set: setProbeDailyCap };
            }
            if (key === SettingKey.CircuitProbeChannelDailyCap) {
                return { ref: initialProbeChannelCap, set: setProbeChannelCap };
            }
            if (key === SettingKey.CircuitProbeMaxConsecutiveFailures) {
                return { ref: initialProbeMaxFailures, set: setProbeMaxFailures };
            }
            return null;
        })();

        setSetting.mutate({ key, value }, {
            onSuccess: () => {
                toast.success(t('saved'));
                if (key === SettingKey.CircuitBreakerThreshold) {
                    initialThreshold.current = value;
                } else if (key === SettingKey.CircuitBreakerCooldown) {
                    initialCooldown.current = value;
                } else if (key === SettingKey.CircuitBreakerMaxCooldown) {
                    initialMaxCooldown.current = value;
                } else if (probeField) {
                    probeField.ref.current = value;
                }
            },
            onError: () => {
                // 合法值也可能因 401/403/500/断网而失败：必须可见，且不能假装已保存。
                // initial ref 未变，展示值回滚到已确认值后，再次失焦即可重试。
                toast.error(t('saveFailed'));
                if (key === SettingKey.CircuitBreakerThreshold) {
                    setThreshold(initialThreshold.current);
                } else if (key === SettingKey.CircuitBreakerCooldown) {
                    setCooldown(initialCooldown.current);
                } else if (key === SettingKey.CircuitBreakerMaxCooldown) {
                    setMaxCooldown(initialMaxCooldown.current);
                } else if (probeField) {
                    probeField.set(probeField.ref.current);
                }
            }
        });
    };

    // 开关立即生效（和 System.tsx 的开关同一套写法）：失败就回滚到已确认值。
    const handleProbeSwitch = (key: string, checked: boolean, initial: { current: string }, setter: (v: string) => void) => {
        const next = checked ? 'true' : 'false';
        if (setSetting.isPending) return;
        setter(next);
        if (next === initial.current) return;
        setSetting.mutate({ key, value: next }, {
            onSuccess: () => {
                toast.success(t('saved'));
                initial.current = next;
            },
            onError: () => {
                toast.error(t('saveFailed'));
                setter(initial.current);
            },
        });
    };

    /** 探测上限/停手次数：负数归 0，非数字回落到已确认值（与 Log.tsx 数值键同一口径）。 */
    const saveProbeNumber = (key: string, raw: string, initial: { current: string }, setter: (v: string) => void) => {
        const parsed = Number(raw);
        const fallback = initial.current === '' ? '0' : initial.current;
        const next = Number.isFinite(parsed) ? String(Math.max(0, Math.trunc(parsed))) : fallback;
        if (next !== raw) setter(next);
        handleSave(key, next, initial.current);
    };

    // 上游前审查配置（request_audit）：JSON 编辑 + 客户端预检，与后端
    // requestaudit.ParseConfig 同口径（id 唯一/非空、instructions 非空、
    // action ∈ block|warn、threshold ∈ (0,1]）；服务端 Validate 是最终判官。
    const handleSaveAuditConfig = () => {
        if (setSetting.isPending) return;
        const raw = auditConfig.trim();
        let compact = '';
        if (raw !== '') {
            try {
                const parsed = JSON.parse(raw);
                const rules = Array.isArray(parsed.rules) ? parsed.rules : [];
                const seen = new Set();
                for (const r of rules) {
                    if (!r.id || seen.has(r.id)) throw new Error('bad rule id');
                    seen.add(r.id);
                    if (!String(r.instructions ?? '').trim()) throw new Error('empty instructions');
                    const action = r.action ?? 'block';
                    if (action !== 'block' && action !== 'warn') throw new Error('bad action');
                    const th = r.threshold ?? 0.8;
                    if (!(th > 0 && th <= 1)) throw new Error('bad threshold');
                }
                compact = JSON.stringify(parsed);
            } catch {
                toast.error(t('circuitBreaker.rules.invalid'));
                return;
            }
        }
        if (compact === initialAuditConfig.current) return;
        setSetting.mutate({ key: 'request_audit', value: compact, expected_revision: auditRevision }, {
            onSuccess: (saved) => {
                setAuditRevision(saved?.revision);
                toast.success(t('saved'));
                initialAuditConfig.current = compact;
            },
            onError: (error) => toast.error(error?.message || t('saveFailed')),
        });
    };

    const handleSaveRules = () => {
        if (setSetting.isPending) return;
        let compact = '[]';
        try {
            const parsed = rules.trim() === '' ? [] : JSON.parse(rules);
            if (!Array.isArray(parsed)) throw new Error('not an array');
            compact = JSON.stringify(parsed);
        } catch {
            toast.error(t('circuitBreaker.rules.invalid'));
            return;
        }
        if (compact === initialRules.current) return;
        setSetting.mutate({ key: SettingKey.CircuitBreakerErrorRules, value: compact }, {
            onSuccess: () => {
                toast.success(t('saved'));
                initialRules.current = compact;
            },
            // 服务端会严格校验（scope / cooldown_seconds / 条件），失败时保留输入方便修改。
            onError: (error) => toast.error(error?.message || t('saveFailed')),
        });
    };

    const handleSavePolicyKeywords = () => {
        if (setSetting.isPending) return;
        const compact = policyKeywords.split(',').map((k) => k.trim().toLowerCase()).filter(Boolean).join(',');
        if (compact === initialPolicyKeywords.current) return;
        setSetting.mutate({ key: 'relay_content_policy_keywords', value: compact }, {
            onSuccess: () => {
                toast.success(t('saved'));
                initialPolicyKeywords.current = compact;
                setPolicyKeywords(compact);
            },
            onError: (error) => toast.error(error?.message || t('saveFailed')),
        });
    };

    // 折叠标题行的摘要：开关状态 + 今日已用/上限，一眼就能判断要不要点开。
    // 取不到统计时显示破折号，不拿 0 冒充「今天一次都没探」。
    const probeCapFromSettings = Number(probeDailyCap);
    const probeTotals = probeStats?.totals ?? {
        used: 0,
        cap: Number.isFinite(probeCapFromSettings) ? probeCapFromSettings : 0,
        recovered: 0,
        failed: 0,
        skipped: 0,
    };
    const probeUsedText = probeStats ? String(probeTotals.used) : '—';
    const probeUsageNumbers = probeTotals.cap > 0 ? `${probeUsedText} / ${probeTotals.cap}` : probeUsedText;
    const probeUsageWidth = probeTotals.cap > 0
        ? Math.min(100, Math.round((probeTotals.used / probeTotals.cap) * 1000) / 10)
        : 0;
    const probeSummary = `${probeEnabled === 'true' ? t('circuitBreaker.probe.summaryOn') : t('circuitBreaker.probe.summaryOff')} · ${t('circuitBreaker.probe.usedToday')} ${probeUsageNumbers}`;

    return {
        t, setSetting,
        threshold, setThreshold, initialThreshold,
        cooldown, setCooldown, initialCooldown,
        maxCooldown, setMaxCooldown, initialMaxCooldown,
        rules, setRules, policyKeywords, setPolicyKeywords, auditConfig, setAuditConfig, auditRevision, setAuditRevision,
        probeOpen, setProbeOpen, probeEnabled, setProbeEnabled, initialProbeEnabled,
        probeDailyCap, setProbeDailyCap, initialProbeDailyCap,
        probeChannelCap, setProbeChannelCap, initialProbeChannelCap,
        probeMaxFailures, setProbeMaxFailures, initialProbeMaxFailures,
        probeEmbeddings, setProbeEmbeddings, initialProbeEmbeddings,
        handleSave, handleProbeSwitch, saveProbeNumber,
        handleSaveAuditConfig, handleSaveRules, handleSavePolicyKeywords,
        probeTotals, probeUsageNumbers, probeUsageWidth, probeSummary,
    };
}

const RULES_PLACEHOLDER = `[
  {"name": "quota", "keywords": ["insufficient_quota"], "scope": "key", "cooldown_seconds": 1800},
  {"name": "not-found", "status_codes": [404], "keywords": ["model_not_found"], "scope": "model", "cooldown_seconds": 600}
]`;

function prettyRules(value: string): string {
    try {
        const parsed = JSON.parse(value || '[]');
        return Array.isArray(parsed) && parsed.length === 0 ? '' : JSON.stringify(parsed, null, 2);
    } catch {
        return value;
    }
}
