'use client';

import { useMemo, useState } from 'react';
import { useTranslations } from 'next-intl';
import { useAPIKeyList } from '@/api/endpoints/apikey';
import { useChannelList } from '@/api/endpoints/channel';
import { useSetSetting } from '@/api/endpoints/setting';
import { REQUEST_AUDIT_RECORD_PAGE_SIZE, REQUEST_AUDIT_SETTING_KEY, effectiveRetentionDays, requestAuditSaveIssue, ruleHasUsableLiterals, serializeRequestAuditConfig, useReleaseRequestAuditPolicyBlock, useRequestAuditCost, useRequestAuditRecords, useRequestAuditSetting, type RequestAuditConfig, type RequestAuditRecord, type RequestAuditRule,
} from '@/api/endpoints/request-audit';
import { toast } from '@/components/common/Toast';
import { type SearchableSelectOption } from '@/components/ui/searchable-select';
import { getSelectedChannelModels } from '@/components/modules/channel/channel-utils';
import { pickChannelDraft, shouldPersist } from './channel-draft';

export function useRiskAuditPage() {
    const t = useTranslations('riskAudit');
    const { raw, config, error, isLoading } = useRequestAuditSetting();
    const setSetting = useSetSetting();
    const { data: channelItems = [] } = useChannelList();
    const { data: keys = [], isLoading: keysLoading } = useAPIKeyList();

    // 草稿：设置值变了（初次加载 / 保存回刷 / 别人改了）才跟上，本地没提交的改动不被打断。
    const [draft, setDraft] = useState<RequestAuditConfig>(config);
    const [syncedRaw, setSyncedRaw] = useState(raw);
    if (raw !== syncedRaw) {
        setSyncedRaw(raw);
        setDraft(config);
    }
    const [editing, setEditing] = useState<{ mode: 'create' | 'edit'; rule: RequestAuditRule } | null>(null);

    // 拦截记录：一页 20 条（与后端默认一致），翻页只换 query key，不重拉配置。
    const [recordsPage, setRecordsPage] = useState(1);
    const [expandedRecords, setExpandedRecords] = useState<Set<number>>(new Set());
    const recordsQuery = useRequestAuditRecords(recordsPage, REQUEST_AUDIT_RECORD_PAGE_SIZE);
    const records = recordsQuery.data?.items ?? [];
    const recordsTotal = recordsQuery.data?.total ?? 0;
    const recordsTotalPages = Math.max(1, Math.ceil(recordsTotal / REQUEST_AUDIT_RECORD_PAGE_SIZE));
    // 单条解除（next-1130 第 2 件）：按代 ID 解除，成功后刷新列表（解除动作本身会落一条
    // admin_release 记录）。已过期/已解除的重复点按幂等成功提示，不当错误。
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
    const costTotals = useMemo(() => {
        const openai = costRows.reduce((sum, row) => sum + row.openai_calls, 0);
        const decisions = costRows.reduce((sum, row) => sum + row.decisions_calls, 0);
        const blocked = costRows.reduce((sum, row) => sum + row.blocked, 0);
        return { openai, decisions, blocked };
    }, [costRows]);

    const channels = useMemo(
        // 渠道按 id 升序（= 创建顺序）：接口顺序来自后端内存表，每次可能不同。
        () => [...channelItems.map((item) => item.raw)].sort((a, b) => a.id - b.id),
        [channelItems],
    );
    // OpenAI 审查方法的渠道/模型候选（与决策模型同一路：渠道下拉复用现有渠道、
    // 模型取自所选渠道，Fusion 15:52 中-3）。
    const openaiChannel = draft.openai ? channels.find((channel) => channel.id === draft.openai?.channel_id) : undefined;
    const openaiModels = useMemo(() => {
        if (!openaiChannel) return [] as string[];
        const probe = (openaiChannel.probe_model ?? '').trim();
        const list = getSelectedChannelModels(openaiChannel);
        return [...new Set([probe, ...list].filter(Boolean))];
    }, [openaiChannel]);
    const currentChannel = channels.find((channel) => channel.id === draft.channel_id);
    const channelModels = useMemo(() => {
        if (!currentChannel) return [] as string[];
        const probe = (currentChannel.probe_model ?? '').trim();
        const list = getSelectedChannelModels(currentChannel);
        return [...new Set([probe, ...list].filter(Boolean))];
    }, [currentChannel]);
    const saveConfigRaw = (next: RequestAuditConfig, successMessage?: string) => {
        const previous = draft;
        setDraft(next);
        setSetting.mutate(
            { key: REQUEST_AUDIT_SETTING_KEY, value: serializeRequestAuditConfig(next) },
            {
                onSuccess: () => toast.success(successMessage ?? t('saved')),
                onError: (mutateError) => {
                    // 失败就退回上一个已确认值：不能假装设置已经存进去了。
                    setDraft(previous);
                    toast.error(t('saveFailed'), { description: (mutateError as { message?: string } | null)?.message });
                },
    },
        );
    };
    const pickChannel = (value: string) => {
        // 换渠道只更新草稿；重新选齐模型后才保存。
        setDraft({ ...draft, ...pickChannelDraft(Number(value) || 0) });
    };

    // OpenAI 方法：换渠道/选模型先更新草稿，选齐才持久化（Fusion 16:20 高-3）——
    // 首次从空配置打开时渠道/模型都空，直接走保存会被启用态校验拦死或后端打回，
    // 下拉随草稿回退消失、页面无法完成配置。阈值等非必填项仍即改即存。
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
    const toggleOpenAI = (on: boolean) => {
        if (on) {
            // 打开只进草稿（Fusion 16:20 高-3）：渠道/模型还没选，持久化必然半填。
            setDraft({ ...draft, openai: { channel_id: 0, model: '', category_thresholds: {} } });
            return;
        }
        saveConfig({ ...draft, openai: null }, t('openai.off'));
    };

    // 未选齐（渠道/模型缺一）不能启用也不能保存启用态（用户 11-28 14:21）：前端挡 + 后端保存校验拒。
    // 一套口径集中在 requestAuditSaveIssue（与 lane B 同一套语义），这里只负责 toast/return：
    //   - 决策模型半填 → 拒；OpenAI 块半填 → 拒；启用却一种完整方法都没有 → 拒（不是静默保存）；
    //   - 本地方法只看「启用规则 + 至少一条去空白后非空的字面词条」（只有空白不算）；
    //   - 总开关关着时什么都能存。
    const saveConfig = (next: RequestAuditConfig, successMessage?: string): boolean => {
        const issue = requestAuditSaveIssue(next);
        if (issue) {
            toast.error(
                issue === 'openaiIncomplete'
                    ? t('openai.incompleteRequired')
                    : issue === 'noMethod'
                        ? t('noMethodRequired')
                        : t('decision.incompleteRequired'),
            );
            // false = 没存：调用方（如规则弹窗）据此不关窗，不能让人以为已保存。
            return false;
        }
        saveConfigRaw(next, successMessage);
        return true;
    };
    const upsertRule = (next: RequestAuditRule) => {
        // 换 id 也算改同一条：按打开弹窗时那条的原 id 定位，不能按新 id 找（否则会多出一条）。
        const originalId = editing?.mode === 'edit' ? editing.rule.id : null;
        const rules = originalId
            ? draft.rules.map((rule) => (rule.id === originalId ? next : rule))
            : [...draft.rules, next];
        // 保存被闸门拦住时保留弹窗（不然输入白丢）。
        if (saveConfig({ ...draft, rules }, t('rules.saved', { name: next.name || next.id }))) setEditing(null);
    };
    const removeRule = (id: string) => {
        if (!saveConfig({ ...draft, rules: draft.rules.filter((rule) => rule.id !== id) }, t('rules.deleted'))) return;
        setEditing(null);
    };
    const toggleRule = (rule: RequestAuditRule, enabled: boolean) => {
        saveConfig({ ...draft, rules: draft.rules.map((item) => (item.id === rule.id ? { ...item, enabled } : item)) });
    };
    const enabledRules = draft.rules.filter((rule) => rule.enabled).length;
    // Key 列：能对上列表里的名字就用名字，对不上就按 id 后 4 位（不编名字、不露 key）。
    const recordKeyLabel = (apiKeyId: number): string => {
        if (!apiKeyId) return '—';
        const match = keys.find((apiKey) => apiKey.id === apiKeyId);
        if (match && match.name) return match.name;
        return `#${String(apiKeyId).slice(-4)}`;
    };
    const partiallyUncovered = (record: RequestAuditRecord) => record.verdict === 'pass' &&
        (record.reason?.startsWith('partially uncovered:') || record.reason?.startsWith('uncovered categories:'));
    const recordVerdictTone = (record: RequestAuditRecord): 'bad' | 'ok' | 'off' => {
        if (record.verdict === 'block') return 'bad';
        if (record.verdict === 'released') return 'ok';
        if (record.verdict === 'pass' && !partiallyUncovered(record)) return 'ok';
        return 'off';
    };
    const recordVerdictLabel = (record: RequestAuditRecord): string => {
        if (record.verdict === 'block') return t('records.verdictBlock');
        if (partiallyUncovered(record)) return t('records.verdictPartiallyUncovered');
        if (record.verdict === 'pass') return t('records.verdictPass');
        if (record.verdict === 'released') return t('records.verdictReleased');
        if (record.reason === 'config_incomplete') return t('records.verdictConfigIncomplete');
        return t('records.verdictUnaudited');
    };
    // 政策拒绝三类事件（next-1130 第 2 件）：初次拒绝 / 重发拦截 / 管理员解除。
    const recordPolicyEventLabel = (record: RequestAuditRecord): string => {
        if (record.policy_event === 'initial_rejection') return t('records.policyInitial');
        if (record.policy_event === 'replay_blocked') return t('records.policyReplay');
        if (record.policy_event === 'admin_release') return t('records.policyRelease');
        return '';
    };
    const channelOptions: SearchableSelectOption[] = channels.map((channel) => ({
        value: String(channel.id),
        label: `#${channel.id} ${channel.name}${channel.enabled ? '' : t('decision.disabledSuffix')}`,
        keywords: `#${channel.id} ${channel.name} ${(channel.selected_models ?? []).join(' ')}`,
    }));
    const modelOptions: SearchableSelectOption[] = channelModels.map((model) => ({ value: model, label: model }));
    const openaiModelOptions: SearchableSelectOption[] = openaiModels.map((model) => ({ value: model, label: model }));

    // 配置不完整红条（fix/audit-legacy-config + Fusion 18:01 合成口径）：启用但决策渠道/模型
    // 未选齐时顶置硬警告。其他方法（OpenAI/本地词条）已在审时，文案限定为决策方法——
    // 此时决策方法逐笔记「配置不完整·未审」，其余方法照常执行。
    const decisionsIncomplete = draft.enabled && (draft.channel_id <= 0 || !draft.model.trim());
    const otherMethodsActive = Boolean(draft.openai && draft.openai.channel_id > 0 && (draft.openai.model ?? '').trim())
        || draft.rules.some(ruleHasUsableLiterals);
    // 保留策略提示（页面只展示、不编辑）：缺省/非法值按后端默认 30/180 天。
    const retention = effectiveRetentionDays(draft);

    return { t, raw, config, error, isLoading, setSetting, channelItems, keys, keysLoading, draft, setDraft, syncedRaw, setSyncedRaw, editing, setEditing, recordsPage, setRecordsPage, expandedRecords, setExpandedRecords, recordsQuery, records, recordsTotal, recordsTotalPages, releasePolicyBlock, releasingBlockID, setReleasingBlockID, handleReleasePolicyBlock, toggleRecord, costQuery, costRows, costTotals, channels, openaiChannel, openaiModels, currentChannel, channelModels, saveConfigRaw, pickChannel, mutateOpenAI, pickOpenAIChannel, toggleOpenAI, saveConfig, upsertRule, removeRule, toggleRule, enabledRules, recordKeyLabel, partiallyUncovered, recordVerdictTone, recordVerdictLabel, recordPolicyEventLabel, channelOptions, modelOptions, openaiModelOptions, decisionsIncomplete, otherMethodsActive, retention };
}
