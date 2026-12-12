'use client';

import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { useTranslations } from 'next-intl';
import { useAPIKeyList } from '@/api/endpoints/apikey';
import type { AccessPlan } from '@/api/endpoints/access-plan';
import { useChannelList, type Channel } from '@/api/endpoints/channel';
import { useModelTest } from '@/api/endpoints/model';
import { useSetSetting } from '@/api/endpoints/setting';
import { REQUEST_AUDIT_RECORD_PAGE_SIZE, REQUEST_AUDIT_SETTING_KEY, effectiveRetentionDays, requestAuditDecisionNeedsRule, requestAuditSaveIssue, ruleHasUsableLiterals, serializeRequestAuditConfig, useReleaseRequestAuditPolicyBlock, useRequestAuditCost, useRequestAuditRecords, useRequestAuditSetting, type RequestAuditConfig, type RequestAuditRecord, type RequestAuditRule, type RequestAuditSaveIssue,
} from '@/api/endpoints/request-audit';
import { toast } from '@/components/common/Toast';
import { type SearchableSelectOption } from '@/components/ui/searchable-select';
import { getSelectedChannelModels } from '@/components/modules/channel/channel-utils';
import { DEFAULT_MODEL_TEST_TIMEOUT_SECONDS, channelTestUpstreamPath, sanitizeChannelTestError } from '@/lib/channel-test';
import { pickChannelDraft, shouldPersist } from './channel-draft';
import { RECORD_VERDICT_LABEL_KEY, recordPartiallyUncovered, recordVerdictKind, recordVerdictToneOf } from './record-view';
import { mergePresetPack, type PresetPackId } from './rule-presets';
import { createConfigSaveQueue } from './save-queue';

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

/**
 * 实际路径：能用真实 upstream_path 就用它（channelTestUpstreamPath 已把主机/凭据脱干净，
 * 只留 pathname），拿不到才退回这条方法固定的端点路径——不编，也不把完整网址显示出来。
 */
function connectivityPath(upstreamPath: string | undefined, fallback: string): string {
    return channelTestUpstreamPath(upstreamPath) || fallback;
}

/**
 * 作废时机必须是「提交同步」的：用 layout 阶段跑，赶在任何微任务（在飞请求的回调）
 * 之前——passive effect 晚一拍，那空档里旧请求的结果会被当成新的采信。
 * SSR 没有 layout 阶段（静态渲染也不需要这个作废），退化成 passive effect。
 */
const useCommitSyncEffect = typeof window === 'undefined' ? useEffect : useLayoutEffect;

/** 保存闸门代码 → 白话文案键（一套映射，页面两处（saveConfig / saveScope）共用）。 */
const SAVE_ISSUE_KEY: Record<Exclude<RequestAuditSaveIssue, null>, string> = {
    decisionsIncomplete: 'decision.incompleteRequired',
    openaiIncomplete: 'openai.incompleteRequired',
    noMethod: 'noMethodRequired',
    scopeOff: 'scope.needScope',
    scopeEmpty: 'scope.needInclude',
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
export function useRiskAuditPage(plans: AccessPlan[] = [], pageLocale = 'en') {
    const t = useTranslations('riskAudit');
    const { raw, config, error, isLoading } = useRequestAuditSetting();
    const setSetting = useSetSetting();
    const { data: channelItems = [] } = useChannelList();
    const { data: keys = [], isLoading: keysLoading } = useAPIKeyList();

    // 草稿：设置值变了（初次加载 / 保存回刷 / 别人改了）才跟上，本地没提交的改动不被打断。
    const [draft, setDraft] = useState<RequestAuditConfig>(config);
    const [syncedRaw, setSyncedRaw] = useState(raw);
    // 保存串行队列：连点两个开关时第二次叠在第一次的 next 上，同一时刻最多一个在途。
    const [saveQueue] = useState(() => createConfigSaveQueue<RequestAuditConfig>());
    // 保存在途时不让旧回读盖掉草稿；队列空了之后下一次渲染自然跟上。
    if (raw !== syncedRaw && !saveQueue.busy()) {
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
        const cost = costRows.reduce((sum, row) => sum + row.cost, 0);
        const unpriced = costRows.reduce((sum, row) => sum + row.unpriced_calls, 0);
        const estimated = costRows.reduce((sum, row) => sum + (row.estimated_calls ?? 0), 0);
        return { openai, decisions, blocked, cost, unpriced, estimated };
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
    const saveConfigRaw = (update: ConfigUpdate, successMessage?: string, onSaved?: () => void) => {
        const next = saveQueue.enqueue(configUpdater(update), draft, (value, done) => setSetting.mutate(
            { key: REQUEST_AUDIT_SETTING_KEY, value: serializeRequestAuditConfig(value) },
            {
                onSuccess: () => { done(true); onSaved?.(); toast.success(successMessage ?? t('saved')); },
                onError: (mutateError) => {
                    // 失败就退回最后一个已确认值（队列空时 latest 就是它）：不能假装设置已经存进去了。
                    done(false);
                    if (!saveQueue.busy()) setDraft(saveQueue.latest() ?? config);
                    toast.error(t('saveFailed'), { description: (mutateError as { message?: string } | null)?.message });
                },
            },
        ));
        setDraft(next);
    };
    const pickChannel = (value: string) => {
        // 换渠道只更新草稿；重新选齐模型后才保存。
        setDraft({ ...draft, ...pickChannelDraft(Number(value) || 0) });
    };

    // OpenAI 方法：换渠道/选模型先更新草稿，选齐才持久化。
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
    const saveConfig = (update: ConfigUpdate, successMessage?: string, onSaved?: () => void): boolean => {
        // 预演按 enqueue 的同一口径算 next：闸门看的就是真会发出去的那份配置。
        const next = saveQueue.peek(configUpdater(update), draft);
        const issue = requestAuditSaveIssue(next);
        if (issue) {
            toast.error(t(SAVE_ISSUE_KEY[issue]));
            return false;
        }
        // 决策方法只在有「启用 + 自然语言说明非空」的规则时才真调 /v1/decisions：只提示不拦（纯本地/OpenAI 照旧能存）。
        if (requestAuditDecisionNeedsRule(next)) toast.warning(t('decision.rulesRequired'));
        saveConfigRaw(() => next, successMessage, onSaved);
        return true;
    };
    // 范围改动：能存就存；被闸门拦住时仍把意图留在草稿里并说清原因（总览卡的状态徽标会是「草稿」）。
    const saveScope = (next: RequestAuditConfig): boolean => {
        const saved = saveConfig(next);
        if (!saved) setDraft(next);
        return saved;
    };
    // 预设包（快速开始卡 / 决策卡一键导入共用）：并进草稿再走同一套保存闸门；没有新增就不保存、不提示。
    const applyPresetPack = (packId: PresetPackId, locale: string = pageLocale): number => {
        const { rules, added } = mergePresetPack(draft.rules, packId, locale);
        if (added === 0) return 0;
        saveConfig({ ...draft, rules });
        return added;
    };
    const upsertRule = (next: RequestAuditRule) => {
        // 换 id 也算改同一条：按打开弹窗时那条的原 id 定位，不能按新 id 找（否则会多出一条）。
        const originalId = editing?.mode === 'edit' ? editing.rule.id : null;
        const rules = originalId
            ? draft.rules.map((rule) => (rule.id === originalId ? next : rule))
            : [...draft.rules, next];
        saveConfig({ ...draft, rules }, t('rules.saved', { name: next.name || next.id }), () => {
            setEditing((current) => current === editing ? null : current);
        });
    };
    const removeRule = (id: string) => {
        if (!saveConfig({ ...draft, rules: draft.rules.filter((rule) => rule.id !== id) }, t('rules.deleted'))) return;
        setEditing(null);
    };
    const toggleRule = (rule: RequestAuditRule, enabled: boolean) => {
        saveConfig((prev) => ({ ...prev, rules: prev.rules.map((item) => (item.id === rule.id ? { ...item, enabled } : item)) }));
    };
    const patchRule = (rule: RequestAuditRule, patch: Partial<RequestAuditRule>) => {
        saveConfig((prev) => ({ ...prev, rules: prev.rules.map((item) => (item.id === rule.id ? { ...item, ...patch } : item)) }));
    };
    // 拦截反馈（方式 + 文案）：走同一个保存队列，连点两个开关也只能按顺序落库。
    const saveBlockResponse = (patch: Pick<RequestAuditConfig, 'block_response_mode' | 'block_message'>) => saveConfig((prev) => ({ ...prev, ...patch }));
    const enabledRules = draft.rules.filter((rule) => rule.enabled).length;
    // Key 列：能对上列表里的名字就用名字，对不上就按 id 后 4 位（不编名字、不露 key）。
    const recordKeyLabel = (apiKeyId: number): string => {
        if (!apiKeyId) return '—';
        const match = keys.find((apiKey) => apiKey.id === apiKeyId);
        if (match && match.name) return match.name;
        return `#${String(apiKeyId).slice(-4)}`;
    };
    // 归属用户：优先 Key 上的真实用户名，其次记录或 Key 上的用户 ID；不脱敏、不造假名。
    const recordOwnerLabel = (record: RequestAuditRecord): string => {
        const match = record.api_key_id ? keys.find((apiKey) => apiKey.id === record.api_key_id) : undefined;
        const name = (match?.user_name ?? '').trim();
        const userID = record.user_id || match?.user_id || 0;
        if (name && userID > 0) return `${name} (#${userID})`;
        if (name) return name;
        if (userID > 0) return `#${userID}`;
        return '';
    };
    // 记录徽标一律走 record-view 的纯函数（拦截 > 部分未覆盖 > 放行但命中(warn) > 放行 > 已解除 > 配置不完整 > 未审）。
    const partiallyUncovered = (record: RequestAuditRecord): boolean => recordPartiallyUncovered(record);
    const recordVerdictTone = (record: RequestAuditRecord) => recordVerdictToneOf(recordVerdictKind(record));
    const recordVerdictLabel = (record: RequestAuditRecord): string => t(RECORD_VERDICT_LABEL_KEY[recordVerdictKind(record)]);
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
    // 两条方法的下拉先列「类型对得上的渠道」（8 = OpenAI 决策 / 9 = OpenAI 审查），其余照常跟在后面。
    const decisionChannelOptions = partitionChannelOptions(channelOptions, channels, CHANNEL_TYPE_OPENAI_DECISIONS, 'Decisions');
    const openaiChannelOptions = partitionChannelOptions(channelOptions, channels, CHANNEL_TYPE_OPENAI_MODERATION, 'Moderation');

    // ── 一次性连通性测试（Track 12）───────────────────────────────────────────
    // 决策模型 → /v1/decisions，OpenAI 审查 → /v1/moderations。两条方法各持一份
    // useModelTest()：pending 与结果互不影响，一条在飞不会把另一条按灰。
    //
    // 结果按发起时的「渠道:模型」快照 key 绑定：选中的渠道/模型一变（含设置回刷把草稿
    // 整个换掉、OpenAI 被关掉），旧结果立刻不再显示，且在飞的请求回来也不采信
    // （seq 失效 = 不写状态、不 toast）——A→B→A 也不能把上一轮旧测试的绿灯接回来。
    const decisionModelTest = useModelTest();
    const openaiModelTest = useModelTest();
    const decisionModelTestSeq = useRef(0);
    const openaiModelTestSeq = useRef(0);
    const [decisionConnRun, setDecisionConnRun] = useState<MethodConnectivityRun | null>(null);
    const [openaiConnRun, setOpenaiConnRun] = useState<MethodConnectivityRun | null>(null);

    const decisionTestModel = (draft.model ?? '').trim();
    const openaiTestModel = (draft.openai?.model ?? '').trim();
    const decisionConnKey = draft.channel_id > 0 && decisionTestModel !== '' ? `${draft.channel_id}:${decisionTestModel}` : '';
    const openaiConnKey = draft.openai && draft.openai.channel_id > 0 && openaiTestModel !== ''
        ? `${draft.openai.channel_id}:${openaiTestModel}`
        : '';

    // key 一变就作废旧结果与在飞请求。用提交同步的 layout 阶段（见 useCommitSyncEffect）：
    // render 期不改 ref/state（React Compiler 开着，render 必须是纯的），
    // 但也不能等到 passive effect 那一拍——否则写完选择到 effect 之间的微任务里
    // 抵达的旧请求结果会被当成当前选择的结果。
    useCommitSyncEffect(() => {
        decisionModelTestSeq.current += 1;
        setDecisionConnRun((current) => (current && current.key === decisionConnKey ? current : null));
    }, [decisionConnKey]);
    useCommitSyncEffect(() => {
        openaiModelTestSeq.current += 1;
        setOpenaiConnRun((current) => (current && current.key === openaiConnKey ? current : null));
    }, [openaiConnKey]);

    // 只有「当前这个 key」的运行态可见：换掉之后即使 state 还没清，也不会闪一下旧结果。
    const decisionConnView = decisionConnRun && decisionConnRun.key === decisionConnKey ? decisionConnRun : null;
    const openaiConnView = openaiConnRun && openaiConnRun.key === openaiConnKey ? openaiConnRun : null;
    // 真正的「在飞」权威口径是各自那份 mutation 的 isPending：选中的渠道/模型换掉后，
    // 旧请求仍在这条方法上跑（本地 run 已被 key 作废清空），按钮必须继续按灰直到它落地，
    // 否则同一条方法能被连点出两次并行上游请求。另一条方法有自己的一份，互不影响。
    const decisionTesting = decisionModelTest.isPending || decisionConnView?.pending === true;
    const openaiTesting = openaiModelTest.isPending || openaiConnView?.pending === true;
    // 未选齐 / OpenAI 关掉的按钮要能自己解释为什么点不动（文案都在 riskAudit 命名空间）。
    const decisionConnTitle = decisionConnKey === '' ? t('connectivity.selectRequired') : '';
    const openaiConnTitle = !draft.openai
        ? t('connectivity.openaiDisabled')
        : openaiConnKey === '' ? t('connectivity.selectRequired') : '';

    const runDecisionConnectivityTest = () => {
        const model = decisionTestModel;
        const channelID = draft.channel_id;
        // 没选齐、或在测：按钮本来就是 disabled，这里再兜一层（回车/代码调用也不发）；
        // isPending 是权威口径（选中的渠道/模型换掉后旧请求还在跑也算在测）。
        if (channelID <= 0 || model === '' || decisionModelTest.isPending || decisionConnView?.pending) return;
        const key = decisionConnKey;
        const seq = decisionModelTestSeq.current + 1;
        decisionModelTestSeq.current = seq;
        setDecisionConnRun({ seq, key, pending: true, result: null });
        // 每次回调都现取「当前」seq：选中的渠道/模型换掉（或又发起了一次）之后才到的
        // 结果一律丢弃——不写状态、不 toast，免得给 B 看到 A 的绿灯。
        const accept = (result: MethodConnectivityResult): boolean => {
            if (decisionModelTestSeq.current !== seq) return false;
            setDecisionConnRun((current) => (current && current.seq === seq ? { ...current, pending: false, result } : current));
            return true;
        };
        decisionModelTest.mutate(
            {
                // 单模型也走 models 数组（与渠道测试同一口径，后端按 models fan-out）；
                // 不再发单数 model。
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
                    // 后端回了结果但这次测试没过：原因同样要脱敏（可能带上游地址/凭据）。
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
        if (!openai || openai.channel_id <= 0 || model === '' || openaiModelTest.isPending || openaiConnView?.pending) return;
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

    // 配置不完整红条（fix/audit-legacy-config + Fusion 18:01 合成口径）：启用但决策渠道/模型
    // 未选齐时顶置硬警告。其他方法（OpenAI/本地词条）已在审时，文案限定为决策方法——
    // 此时决策方法逐笔记「配置不完整·未审」，其余方法照常执行。
    const decisionsIncomplete = draft.enabled && (draft.channel_id <= 0 || !draft.model.trim());
    const otherMethodsActive = Boolean(draft.openai && draft.openai.channel_id > 0 && (draft.openai.model ?? '').trim())
        || draft.rules.some(ruleHasUsableLiterals);
    // 保留策略提示（页面只展示、不编辑）：缺省/非法值按后端默认 30/180 天。
    const retention = effectiveRetentionDays(draft);

    return { t, raw, config, error, isLoading, setSetting, channelItems, keys, keysLoading, plans, draft, setDraft, syncedRaw, setSyncedRaw, editing, setEditing, recordsPage, setRecordsPage, expandedRecords, setExpandedRecords, recordsQuery, records, recordsTotal, recordsTotalPages, releasePolicyBlock, releasingBlockID, setReleasingBlockID, handleReleasePolicyBlock, toggleRecord, costQuery, costRows, costTotals, channels, openaiChannel, openaiModels, currentChannel, channelModels, saveConfigRaw, pickChannel, mutateOpenAI, pickOpenAIChannel, toggleOpenAI, saveConfig, saveScope, upsertRule, removeRule, toggleRule, patchRule, saveBlockResponse, enabledRules, recordKeyLabel, recordOwnerLabel, partiallyUncovered, recordVerdictTone, recordVerdictLabel, recordPolicyEventLabel, channelOptions, modelOptions, openaiModelOptions, decisionChannelOptions, openaiChannelOptions, locale: pageLocale, applyPresetPack, decisionsIncomplete, otherMethodsActive, retention,
        // Track 12 一次性连通性测试：两条方法各自的 pending / 结果 / 按钮文案。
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
