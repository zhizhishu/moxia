'use client';

import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { useTranslations } from 'next-intl';
import { useAPIKeyList } from '@/api/endpoints/apikey';
import type { AccessPlan } from '@/api/endpoints/access-plan';
import { useChannelList, type Channel } from '@/api/endpoints/channel';
import { useModelTest } from '@/api/endpoints/model';
import { DECISION_BASE_KEY, parseDecisionBase, buildDecisionBaseSetting, type DecisionBaseConfig } from '../../../api/endpoints/decision-base';
import { useSetSetting } from '@/api/endpoints/setting';
import { purgeDecisionCache, REQUEST_AUDIT_RECORD_PAGE_SIZE, REQUEST_AUDIT_SETTING_KEY, effectiveRetentionDays, requestAuditDecisionNeedsRule, requestAuditSaveIssue, ruleHasUsableLiterals, serializeRequestAuditConfig, useReleaseRequestAuditPolicyBlock, useRequestAuditCost, useRequestAuditRecords, useRequestAuditSetting, type RequestAuditConfig, type RequestAuditRecord, type RequestAuditRule, type RequestAuditSaveIssue,
} from '@/api/endpoints/request-audit';
import { toast } from '@/components/common/Toast';
import { type SearchableSelectOption } from '@/components/ui/searchable-select';
import { getSelectedChannelModels } from '@/components/modules/channel/channel-utils';
import { DEFAULT_MODEL_TEST_TIMEOUT_SECONDS, channelTestUpstreamPath, sanitizeChannelTestError } from '@/lib/channel-test';
import { pickChannelDraft, shouldPersist } from './channel-draft';
import { RECORD_VERDICT_LABEL_KEY, recordPartiallyUncovered, recordVerdictKind, recordVerdictToneOf } from './record-view';
import { mergePresetPack, type PresetPackId } from './rule-presets';
import { auditCostTotals } from './cost-series';
import { createConfigSaveQueue } from './save-queue';
import { useAuditVersion } from './use-audit-version';
import { buildChannelModelOptions, type AuditModels } from './model-options';
import { mappingExposure } from '../channel/form/model-mapping';

/** 一次连通性测试的结果（展示用，错误文本已脱敏）。 */
export type MethodConnectivityResult = {
    ok: boolean;
    /** 实际请求路径：成功时优先用真实 upstream_path，拿不到才退回该方法的固定端点。 */
    path: string;
    /** 耗时文本，两位小数秒（0.32 = 320ms）。 */
    seconds: string;
    /** 人类可读的失败原因（已脱敏；成功时为空）。 */
    reason: string;
};

/** 一次连通性测试的运行态：key = 发起时的「渠道:模型」快照，seq = 第几次发起。 */
export type MethodConnectivityRun = {
    seq: number;
    key: string;
    pending: boolean;
    result: MethodConnectivityResult | null;
};

/** 毫秒 → 两位小数秒文本（与渠道测试同一口径，如 320ms → 0.32）。 */
function connectivitySeconds(durationMs: number | undefined): string {
    const ms = typeof durationMs === 'number' && Number.isFinite(durationMs) && durationMs > 0 ? durationMs : 0;
    return (ms / 1000).toFixed(2);
}

/** 只显示实际路径中的 pathname，拿不到才用方法默认端点。 */
function connectivityPath(upstreamPath: string | undefined, fallback: string): string {
    return channelTestUpstreamPath(upstreamPath) || fallback;
}

/** 必须在 layout 阶段同步作废旧结果，避免在飞微任务抢先写回；SSR 退回 passive effect。 */
const useCommitSyncEffect = typeof window === 'undefined' ? useEffect : useLayoutEffect;

/** 保存闸门代码 → 白话文案键（一套映射，页面两处（saveConfig / saveScope）共用）。 */
const SAVE_ISSUE_KEY: Record<Exclude<RequestAuditSaveIssue, null>, string> = {
    decisionsIncomplete: 'decision.incompleteRequired',
    openaiIncomplete: 'openai.incompleteRequired',
    noMethod: 'noMethodRequired',
    scopeOff: 'scope.needScope',
    scopeEmpty: 'scope.needInclude',
    invalidRulePolicy: 'saveFailed',
};

/** 渠道类型 8 / 9（与后端 OutboundType 对齐）：这里只比数字，不把运行时 ChannelType 拖进 hook。 */
const CHANNEL_TYPE_OPENAI_DECISIONS = 8;
const CHANNEL_TYPE_OPENAI_MODERATION = 9;

/** 选渠道候选（两条方法共用）：类型匹配的排前面，其余按原序跟在后面（两段各自仍是渠道 id 升序）；只给匹配项打 badge、不拼 label，不改入参，没有匹配项就原样返回。 */
function partitionChannelOptions(options: SearchableSelectOption[], channels: Channel[], type: number, badge: string): SearchableSelectOption[] {
    const typeOf = new Map(channels.map((channel) => [String(channel.id), channel.type]));
    const matched: SearchableSelectOption[] = [];
    const rest: SearchableSelectOption[] = [];
    for (const option of options) {
        if (typeOf.get(option.value) === type) matched.push({ ...option, badge });
        else rest.push(option);
    }
    return matched.length > 0 ? [...matched, ...rest] : options;
}

/** 保存入口两种写法：算好的下一份配置，或 updater（队列忙时必须叠在上一次的 next 上，不能读旧闭包）。 */
type ConfigUpdate = RequestAuditConfig | ((prev: RequestAuditConfig) => RequestAuditConfig);

/** 两种写法归一成 updater：值写法直接丢掉 prev。 */
const configUpdater = (update: ConfigUpdate) => (typeof update === 'function' ? update : () => update);

/** `plans` 由页面顶层一次性查好传进来（useAccessPlanList 在 index.tsx 调）：范围卡的方案选择器要用真实方案名。
 * `pageLocale` 是页面当前语言标签（zh-Hans / zh-Hant / en），给预设包挑语言；hook 自己不读 useLocale。 */
export function useRiskAuditPage(plans: AccessPlan[] = [], pageLocale = 'en', presetLogID?: number) {
    const t = useTranslations('riskAudit');
    const { raw, config, error, isLoading, refetch, baseRaw = '', auditRevision, baseRevision } = useRequestAuditSetting();
    const setSetting = useSetSetting();
    const { data: channelItems = [], isLoading: channelsLoading } = useChannelList();
    const { data: keys = [], isLoading: keysLoading } = useAPIKeyList();

    const [draft, setDraft] = useState<RequestAuditConfig>(config);
    const revision = JSON.stringify([raw, baseRaw, auditRevision, baseRevision]);
    const [syncedRaw, setSyncedRaw] = useState(revision);
    const [baseDraft, setBaseDraft] = useState<DecisionBaseConfig | null>(null);
    const base = baseDraft ?? { channel_id: config.channel_id, model: config.model, timeout_seconds: parseDecisionBase(baseRaw).timeout_seconds };
    const [baseSaving, setBaseSaving] = useState(false);
    const [clearing, setClearing] = useState(false);
    const [recordLogID, setRecordLogID] = useState(presetLogID);
    const [detailLogID, setDetailLogID] = useState<number>();
    const [saveQueue] = useState(() => createConfigSaveQueue<RequestAuditConfig>());
    const [editing, setEditing] = useState<{ mode: 'create' | 'edit'; rule: RequestAuditRule } | null>(null);
    const versions = useAuditVersion(auditRevision, baseRevision, refetch);
    if (revision !== syncedRaw && !saveQueue.busy() && !baseSaving && !editing && !baseDraft) {
        versions.sync(auditRevision, baseRevision);
        setSyncedRaw(revision);
        setDraft(config);
    }

    const [recordsPage, setRecordsPage] = useState(1);
    const [expandedRecords, setExpandedRecords] = useState<Set<number>>(new Set());
    const [recordMethodFilter, selectMethod] = useState<'' | 'decisions' | 'openai' | 'local' | 'reply_local' | 'policy'>('');
    const [recordVerdictFilter, selectVerdict] = useState<'' | 'abnormal'>('');
    const setRecordMethodFilter = (method: typeof recordMethodFilter) => { selectMethod(method); setRecordsPage(1); };
    const setRecordVerdictFilter = (verdict: typeof recordVerdictFilter) => { selectVerdict(verdict); setRecordsPage(1); };
    const recordsQuery = useRequestAuditRecords(recordsPage, REQUEST_AUDIT_RECORD_PAGE_SIZE, {
        method: recordMethodFilter || undefined, verdict: recordVerdictFilter || undefined, relay_log_id: recordLogID,
    });
    const records = recordsQuery.data?.items ?? [];
    const recordsTotal = recordsQuery.data?.total ?? 0;
    const recordsTotalPages = Math.max(1, Math.ceil(recordsTotal / REQUEST_AUDIT_RECORD_PAGE_SIZE));
    const releasePolicyBlock = useReleaseRequestAuditPolicyBlock();
    const [releasingBlockID, setReleasingBlockID] = useState('');
    const handleReleasePolicyBlock = (blockID: string) => {
        setReleasingBlockID(blockID);
        releasePolicyBlock.mutate(blockID, {
            onSuccess: (result) => {
                setReleasingBlockID('');
                if (result.released) toast.success(t('records.releaseDone'));
                else toast.success(t('records.releaseIdempotent'));
            },
            onError: (error) => {
                setReleasingBlockID('');
                toast.error(t('records.releaseFailed'), { description: (error as { message?: string } | null)?.message });
            },
        });
    };
    const toggleRecord = (id: number) => setExpandedRecords((current) => {
        const next = new Set(current);
        if (next.has(id)) next.delete(id);
        else next.add(id);
        return next;
    });
    const costQuery = useRequestAuditCost(7);
    const costRows = useMemo(() => [...(costQuery.data?.rows ?? [])].sort((a, b) => (a.date < b.date ? 1 : -1)), [costQuery.data]);
    const costTotals = useMemo(() => auditCostTotals(costRows), [costRows]);

    const channels = useMemo(
        () => [...channelItems.map((item) => item.raw)].sort((a, b) => a.id - b.id),
        [channelItems],
    );
    const openaiChannel = draft.openai ? channels.find((channel) => channel.id === draft.openai?.channel_id) : undefined;
    const currentChannel = channels.find((channel) => channel.id === base.channel_id);
    const modelsFor = (channel: Channel | undefined, chosen: string, decision: boolean): AuditModels => {
        if (!channel) return { options: [], stale: Boolean(!channelsLoading && chosen.trim()) };
        return buildChannelModelOptions(getSelectedChannelModels(channel), channel.model_mapping, {
            probe: channel.probe_model ?? '', chosen,
            excludeModeration: decision && channel.type === CHANNEL_TYPE_OPENAI_DECISIONS,
            aliasLabel: t('modelAlias'), directLabel: t('modelDirect'),
        });
    };
    const decisionSelection = modelsFor(currentChannel, base.model, true);
    const openaiSelection = modelsFor(openaiChannel, draft.openai?.model ?? '', false);
    const modelOptions = decisionSelection.options;
    const openaiModelOptions = openaiSelection.options;
    const channelModels = modelOptions.filter((o) => !o.disabled).map((o) => o.value);
    const openaiModels = openaiModelOptions.filter((o) => !o.disabled).map((o) => o.value);
    const saveConfigRaw = (update: ConfigUpdate, successMessage?: string, onSaved?: () => void) => {
        if (error) return;
        const candidate = saveQueue.peek(configUpdater(update), draft);
        let payload: string;
        try { payload = serializeRequestAuditConfig(candidate, Boolean(baseRaw)); }
        catch (err) { toast.error(t('saveFailed'), { description: (err as Error).message }); return; }
        const next = saveQueue.enqueue(() => candidate, draft, (_value, done) => setSetting.mutate(
            { key: REQUEST_AUDIT_SETTING_KEY, value: payload, expected_revision: versions.audit },
            {
                onSuccess: (saved) => { versions.accept(saved); done(true); onSaved?.(); toast.success(successMessage ?? t('saved')); },
                onError: (mutateError) => {
                    done(false, versions.onFailure(mutateError));
                    if (!saveQueue.busy()) setDraft(saveQueue.latest() ?? config);
                    toast.error(t('saveFailed'), { description: (mutateError as { message?: string } | null)?.message });
                },
            },
        ));
        setDraft(next);
    };
    const pickChannel = (value: string) => setBaseDraft({ ...base, ...pickChannelDraft(Number(value) || 0) });
    const saveBase = async () => {
        if (saveQueue.busy() || baseSaving || error || !base.channel_id || !base.model.trim()) return;
        if (!Number.isInteger(base.timeout_seconds) || base.timeout_seconds < 1 || base.timeout_seconds > 60) {
            toast.error(t('decision.timeoutInvalid'));
            return;
        }
        setBaseSaving(true);
        let stored = false;
        try {
            versions.acceptBase(await setSetting.mutateAsync({ key: DECISION_BASE_KEY, value: buildDecisionBaseSetting(base), expected_revision: versions.base }));
            stored = true;
            const previous = JSON.parse(raw.trim() || '{}');
            if ('channel_id' in previous || 'model' in previous) {
                delete previous.channel_id;
                delete previous.model;
                previous.decision ??= config.decision ?? { mode: 'block', trigger: 'always' };
                versions.accept(await setSetting.mutateAsync({ key: REQUEST_AUDIT_SETTING_KEY, value: JSON.stringify(previous), expected_revision: versions.audit }));
            }
            await refetch?.();
            setBaseDraft(null);
            toast.success(t('saved'));
        } catch (err) {
            versions.onFailure(err);
            toast.error(t(stored ? 'decision.cleanupFailed' : 'saveFailed'), { description: (err as Error).message });
        } finally { setBaseSaving(false); }
    };
    const clearCache = async () => {
        setClearing(true);
        try { toast.success(t('records.cleared', { n: (await purgeDecisionCache()).cleared })); }
        catch (err) { toast.error((err as Error).message); }
        finally { setClearing(false); }
    };

    const mutateOpenAI = (patch: Partial<NonNullable<RequestAuditConfig['openai']>>) => {
        const current = draft.openai ?? { channel_id: 0, model: '', category_thresholds: {} };
        const merged = { ...current, ...patch };
        const next = { ...draft, openai: merged };
        if (shouldPersist(merged)) saveConfig(next);
        else setDraft(next);
    };
    const pickOpenAIChannel = (value: string) => {
        const current = draft.openai ?? { category_thresholds: {} };
        setDraft({ ...draft, openai: { ...current, ...pickChannelDraft(Number(value) || 0) } });
    };
    const setOpenAIMode = (mode: 'off' | 'observe' | 'block') => {
        const source = draft.openai;
        if (source && shouldPersist(source)) saveScope({ ...draft, openai: { ...source, mode } });
        else if (mode === 'off') saveScope({ ...draft, openai: null });
        else mutateOpenAI({ mode });
    };

    const saveConfig = (update: ConfigUpdate, successMessage?: string, onSaved?: () => void): boolean => {
        if (baseSaving || error) return false;
        const next = saveQueue.peek(configUpdater(update), draft);
        const issue = requestAuditSaveIssue(next);
        if (issue) {
            toast.error(t(SAVE_ISSUE_KEY[issue]));
            return false;
        }
        if (requestAuditDecisionNeedsRule(next)) toast.warning(t('decision.rulesRequired'));
        saveConfigRaw(() => next, successMessage, onSaved);
        return true;
    };
    const saveScope = (next: RequestAuditConfig): boolean => {
        const saved = saveConfig(next);
        if (!saved && !error && requestAuditSaveIssue(next) !== 'invalidRulePolicy') setDraft(next);
        return saved;
    };
    const applyPresetPack = (packId: PresetPackId, locale: string = pageLocale): number => {
        const latest = saveQueue.peek((prev) => prev, draft);
        const { rules, added } = mergePresetPack(latest.rules, packId, locale);
        return added && saveConfig({ ...latest, rules }) ? added : 0;
    };
    const upsertRule = (next: RequestAuditRule) => {
        const originalId = editing?.mode === 'edit' ? editing.rule.id : null;
        // Missing policy keys in older editors inherit the latest queued rule.
        // Explicit own undefined from the scoped editor clears only that key.
        saveConfig((prev) => ({ ...prev, rules: originalId
            ? prev.rules.map((rule) => rule.id === originalId ? { ...rule, ...next } : rule)
            : [...prev.rules, next] }), t('rules.saved', { name: next.name || next.id }), () => {
            setEditing((current) => current === editing ? null : current);
        });
    };
    const removeRule = (id: string) => {
        saveConfig({ ...draft, rules: draft.rules.filter((rule) => rule.id !== id) }, t('rules.deleted'), () => setEditing(null));
    };
    const toggleRule = (rule: RequestAuditRule, enabled: boolean) => {
        saveConfig((prev) => ({ ...prev, rules: prev.rules.map((item) => (item.id === rule.id ? { ...item, enabled } : item)) }));
    };
    const patchRule = (rule: RequestAuditRule, patch: Partial<RequestAuditRule>) => {
        saveConfig((prev) => ({ ...prev, rules: prev.rules.map((item) => (item.id === rule.id ? { ...item, ...patch } : item)) }));
    };
    const saveBlockResponse = (patch: Pick<RequestAuditConfig, 'block_response_mode' | 'block_message'>) => saveConfig((prev) => ({ ...prev, ...patch }));
    const enabledRules = draft.rules.filter((rule) => rule.enabled).length;
    const recordKeyLabel = (apiKeyId: number): string => {
        if (!apiKeyId) return '—';
        const match = keys.find((apiKey) => apiKey.id === apiKeyId);
        if (match && match.name) return match.name;
        return `#${String(apiKeyId).slice(-4)}`;
    };
    const recordOwnerLabel = (record: RequestAuditRecord): string => {
        const match = record.api_key_id ? keys.find((apiKey) => apiKey.id === record.api_key_id) : undefined;
        const name = (match?.user_name ?? '').trim();
        const userID = record.user_id || match?.user_id || 0;
        if (name && userID > 0) return `${name} (#${userID})`;
        if (name) return name;
        if (userID > 0) return `#${userID}`;
        return '';
    };
    const partiallyUncovered = (record: RequestAuditRecord): boolean => recordPartiallyUncovered(record);
    const recordVerdictTone = (record: RequestAuditRecord) => recordVerdictToneOf(recordVerdictKind(record));
    const recordVerdictLabel = (record: RequestAuditRecord): string => t(RECORD_VERDICT_LABEL_KEY[recordVerdictKind(record)]);
    const recordPolicyEventLabel = (record: RequestAuditRecord): string => {
        if (record.policy_event === 'initial_rejection') return t('records.policyInitial');
        if (record.policy_event === 'replay_blocked') return t('records.policyReplay');
        if (record.policy_event === 'admin_release') return t('records.policyRelease');
        return '';
    };
    const channelOptions = useMemo<SearchableSelectOption[]>(() => channels.map((channel) => {
        const selected = getSelectedChannelModels(channel);
        const { aliases } = mappingExposure(selected, { model_mapping: channel.model_mapping });
        return {
            value: String(channel.id),
            label: `#${channel.id} ${channel.name}${channel.enabled ? '' : t('decision.disabledSuffix')}`,
            keywords: [`#${channel.id}`, channel.name, ...selected, ...aliases].join(' '),
        };
    }), [channels, t]);
    const decisionChannelOptions = partitionChannelOptions(channelOptions, channels, CHANNEL_TYPE_OPENAI_DECISIONS, 'Decisions');
    const openaiChannelOptions = partitionChannelOptions(channelOptions, channels, CHANNEL_TYPE_OPENAI_MODERATION, 'Moderation');

    const decisionModelTest = useModelTest();
    const openaiModelTest = useModelTest();
    const decisionModelTestSeq = useRef(0);
    const openaiModelTestSeq = useRef(0);
    const [decisionConnRun, setDecisionConnRun] = useState<MethodConnectivityRun | null>(null);
    const [openaiConnRun, setOpenaiConnRun] = useState<MethodConnectivityRun | null>(null);

    const decisionTestModel = base.model.trim();
    const openaiTestModel = (draft.openai?.model ?? '').trim();
    const decisionConnKey = base.channel_id > 0 && decisionTestModel !== ''
        ? JSON.stringify([base.channel_id, decisionTestModel, decisionSelection.upstream, decisionSelection.stale]) : '';
    const openaiConnKey = draft.openai && draft.openai.mode !== 'off' && draft.openai.channel_id > 0 && openaiTestModel !== ''
        ? JSON.stringify([draft.openai.channel_id, openaiTestModel, openaiSelection.upstream, openaiSelection.stale])
        : '';

    useCommitSyncEffect(() => {
        decisionModelTestSeq.current += 1;
        setDecisionConnRun((current) => (current && current.key === decisionConnKey ? current : null));
    }, [decisionConnKey]);
    useCommitSyncEffect(() => {
        openaiModelTestSeq.current += 1;
        setOpenaiConnRun((current) => (current && current.key === openaiConnKey ? current : null));
    }, [openaiConnKey]);

    const decisionConnView = decisionConnRun && decisionConnRun.key === decisionConnKey ? decisionConnRun : null;
    const openaiConnView = openaiConnRun && openaiConnRun.key === openaiConnKey ? openaiConnRun : null;
    const decisionTesting = decisionModelTest.isPending || decisionConnView?.pending === true;
    const openaiTesting = openaiModelTest.isPending || openaiConnView?.pending === true;
    const decisionConnTitle = decisionConnKey === '' ? t('connectivity.selectRequired') : '';
    const openaiConnTitle = !draft.openai || draft.openai.mode === 'off'
        ? t('connectivity.openaiDisabled')
        : openaiConnKey === '' ? t('connectivity.selectRequired') : '';

    const runDecisionConnectivityTest = () => {
        const model = decisionTestModel;
        const channelID = base.channel_id;
        if (channelID <= 0 || model === '' || decisionModelTest.isPending || decisionConnView?.pending) return;
        const key = decisionConnKey;
        const seq = decisionModelTestSeq.current + 1;
        decisionModelTestSeq.current = seq;
        setDecisionConnRun({ seq, key, pending: true, result: null });
        const accept = (result: MethodConnectivityResult): boolean => {
            if (decisionModelTestSeq.current !== seq) return false;
            setDecisionConnRun((current) => (current && current.seq === seq ? { ...current, pending: false, result } : current));
            return true;
        };
        decisionModelTest.mutate(
            {
                models: [model],
                channel_id: channelID,
                test_upstream_endpoint: true,
                endpoint: 'openai_decisions',
                stream: false,
                timeout_seconds: DEFAULT_MODEL_TEST_TIMEOUT_SECONDS,
                audit_log: true,
            },
            {
                onSuccess: (data) => {
                    const result = data?.results?.[0];
                    if (result?.success) {
                        const outcome: MethodConnectivityResult = {
                            ok: true,
                            path: connectivityPath(result.upstream_path, '/v1/decisions'),
                            seconds: connectivitySeconds(result.duration_ms),
                            reason: '',
                        };
                        if (!accept(outcome)) return;
                        toast.success(t('connectivity.success'), {
                            description: `${t('connectivity.actualPath', { path: outcome.path })} · ${t('connectivity.elapsed', { seconds: outcome.seconds })}`,
                        });
                        return;
                    }
                    const reason = sanitizeChannelTestError((result?.error ?? '').trim()) || t('connectivity.unknownError');
                    if (!accept({ ok: false, path: '', seconds: '', reason })) return;
                    toast.error(t('connectivity.failed'), { description: reason });
                },
                onError: (error) => {
                    const reason = sanitizeChannelTestError((error?.message ?? '').trim()) || t('connectivity.unknownError');
                    if (!accept({ ok: false, path: '', seconds: '', reason })) return;
                    toast.error(t('connectivity.failed'), { description: reason });
                },
            },
        );
    };

    const runOpenAIConnectivityTest = () => {
        const openai = draft.openai;
        const model = openaiTestModel;
        if (!openai || openai.mode === 'off' || openai.channel_id <= 0 || model === '' || openaiModelTest.isPending || openaiConnView?.pending) return;
        const key = openaiConnKey;
        const seq = openaiModelTestSeq.current + 1;
        openaiModelTestSeq.current = seq;
        setOpenaiConnRun({ seq, key, pending: true, result: null });
        const accept = (result: MethodConnectivityResult): boolean => {
            if (openaiModelTestSeq.current !== seq) return false;
            setOpenaiConnRun((current) => (current && current.seq === seq ? { ...current, pending: false, result } : current));
            return true;
        };
        openaiModelTest.mutate(
            {
                models: [model],
                channel_id: openai.channel_id,
                test_upstream_endpoint: true,
                endpoint: 'openai_moderations',
                stream: false,
                timeout_seconds: DEFAULT_MODEL_TEST_TIMEOUT_SECONDS,
                audit_log: true,
            },
            {
                onSuccess: (data) => {
                    const result = data?.results?.[0];
                    if (result?.success) {
                        const outcome: MethodConnectivityResult = {
                            ok: true,
                            path: connectivityPath(result.upstream_path, '/v1/moderations'),
                            seconds: connectivitySeconds(result.duration_ms),
                            reason: '',
                        };
                        if (!accept(outcome)) return;
                        toast.success(t('connectivity.success'), {
                            description: `${t('connectivity.actualPath', { path: outcome.path })} · ${t('connectivity.elapsed', { seconds: outcome.seconds })}`,
                        });
                        return;
                    }
                    const reason = sanitizeChannelTestError((result?.error ?? '').trim()) || t('connectivity.unknownError');
                    if (!accept({ ok: false, path: '', seconds: '', reason })) return;
                    toast.error(t('connectivity.failed'), { description: reason });
                },
                onError: (error) => {
                    const reason = sanitizeChannelTestError((error?.message ?? '').trim()) || t('connectivity.unknownError');
                    if (!accept({ ok: false, path: '', seconds: '', reason })) return;
                    toast.error(t('connectivity.failed'), { description: reason });
                },
            },
        );
    };

    const decisionsIncomplete = draft.enabled && draft.decision?.mode !== 'off' && (draft.channel_id <= 0 || !draft.model.trim());
    const otherMethodsActive = Boolean(draft.openai && draft.openai.mode !== 'off' && draft.openai.channel_id > 0 && (draft.openai.model ?? '').trim())
        || (draft.local?.mode !== 'off' && draft.rules.some(ruleHasUsableLiterals));
    const retention = effectiveRetentionDays(draft);

    return {
        t, raw, config, error, isLoading, setSetting, channelItems, keys, keysLoading, plans, draft, setDraft, syncedRaw, setSyncedRaw, editing, setEditing,
        base, setBaseDraft, saveBase, baseSaving, clearing, clearCache, recordLogID, setRecordLogID, detailLogID, setDetailLogID,
        recordMethodFilter, setRecordMethodFilter, recordVerdictFilter, setRecordVerdictFilter,
        recordsPage, setRecordsPage, expandedRecords, setExpandedRecords, recordsQuery, records, recordsTotal, recordsTotalPages,
        releasePolicyBlock, releasingBlockID, setReleasingBlockID, handleReleasePolicyBlock, toggleRecord, costQuery, costRows, costTotals,
        channels, openaiChannel, openaiModels, currentChannel, channelModels, saveConfigRaw, pickChannel, mutateOpenAI, pickOpenAIChannel, setOpenAIMode,
        saveConfig, saveScope, upsertRule, removeRule, toggleRule, patchRule, saveBlockResponse, enabledRules, recordKeyLabel, recordOwnerLabel,
        partiallyUncovered, recordVerdictTone, recordVerdictLabel, recordPolicyEventLabel, channelOptions, modelOptions, openaiModelOptions,
        decisionSelection, openaiSelection, decisionChannelOptions, openaiChannelOptions, locale: pageLocale, applyPresetPack, decisionsIncomplete, otherMethodsActive, retention,
        connectivity: {
            decision: {
                testing: decisionTesting,
                disabled: decisionConnKey === '' || decisionTesting,
                disabledTitle: decisionConnTitle,
                result: decisionConnView?.result ?? null,
                run: runDecisionConnectivityTest,
            },
            openai: {
                testing: openaiTesting,
                disabled: openaiConnKey === '' || openaiTesting,
                disabledTitle: openaiConnTitle,
                result: openaiConnView?.result ?? null,
                run: runOpenAIConnectivityTest,
            },
        },
    };
}
