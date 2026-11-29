'use client';

import { Fragment, useMemo, useState, type ReactNode } from 'react';
import { Activity, Ban, ChevronLeft, ChevronRight, CircleCheck, Loader2, Plus, ShieldCheck } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { useAPIKeyList } from '@/api/endpoints/apikey';
import { useChannelList } from '@/api/endpoints/channel';
import { useSetSetting } from '@/api/endpoints/setting';
import {
    REQUEST_AUDIT_RECORD_PAGE_SIZE,
    REQUEST_AUDIT_SETTING_KEY,
    blankRequestAuditRule,
    serializeRequestAuditConfig,
    useReleaseRequestAuditPolicyBlock,
    OPENAI_IMAGE_CATEGORIES,
    OPENAI_MODERATION_CATEGORIES,
    useRequestAuditCost,
    useRequestAuditRecords,
    useRequestAuditSetting,
    type RequestAuditConfig,
    type RequestAuditRecord,
    type RequestAuditRule,
} from '@/api/endpoints/request-audit';
import { toast } from '@/components/common/Toast';
import { SearchableSelect, type SearchableSelectOption } from '@/components/ui/searchable-select';
import { Switch } from '@/components/ui/switch';
import { getSelectedChannelModels } from '@/components/modules/channel/channel-utils';
import { HelpTip, Pill, btn, btnPrimary } from '@/components/modules/user/components/ui-bits';
import { cn } from '@/lib/utils';
import { pickChannelDraft, pickModelDraft, shouldPersist } from './channel-draft';
import { ChannelMultiSelect } from './channel-multiselect';
import { RuleDialog } from './rule-dialog';

// 风控审查页（稿 05）：管控组新增的一页，和提示词 / 检测 / 日志并列。
// 四块：① 决策模型（审查范围 + 渠道 + 模型 + 默认阈值 + 每天上限，总开关）
//      ② 规则表（行点击弹居中弹窗编辑，结构同错误规则表单）
//      ③ 拦截记录（GET /api/v1/request-audit/records，next-1129 第 5 件补完）
//      ④ 审查费用（统计卡 + 按天表的壳，数字等聚合接口）
// 数据来源：request_audit 设置（/setting/list + /setting/set）、api key 列表（/apikey/list，只用于拦截记录 Key 列的名字）、
// 审查记录（/request-audit/records）。审查范围改为关闭/全局/指定渠道（用户 11-28 12:10），
// 「哪些 Key 开了审查」整块连同写 Key 审查字段的接口调用已删除。

function Card({ title, desc, actions, footer, children }: {
    title: string;
    desc?: string;
    actions?: ReactNode;
    footer?: ReactNode;
    children: ReactNode;
}) {
    return (
        <section className="rounded-3xl border border-border bg-card">
            <div className="flex flex-wrap items-center gap-2 border-b border-border/60 px-4 py-3 sm:px-5">
                <h3 className="text-sm font-semibold">{title}</h3>
                {desc ? <span className="min-w-0 flex-1 truncate text-xs text-muted-foreground">{desc}</span> : <span className="min-w-0 flex-1" />}
                {actions}
            </div>
            {children}
            {footer ? (
                <div className="flex flex-wrap items-center gap-2 border-t border-border/60 px-4 py-2.5 text-xs text-muted-foreground sm:px-5">{footer}</div>
            ) : null}
        </section>
    );
}

function Field({ label, tip, hint, children }: { label: string; tip?: string; hint?: string; children: ReactNode }) {
    return (
        <div className="min-w-0">
            <div className="mb-1.5 flex items-center gap-1 text-xs font-medium text-muted-foreground">
                {label}
                {tip ? <HelpTip content={tip} /> : null}
            </div>
            {children}
            {hint ? <div className="mt-1.5 text-[11px] leading-5 text-muted-foreground">{hint}</div> : null}
        </div>
    );
}

const inputCls = 'h-9 w-full rounded-xl border border-input bg-background px-3 text-sm text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring';

/** RFC3339（后端 time.Time）→ 本地时间；空/解析不了显示「—」，不猜时间。 */
function formatRecordTime(iso?: string): string {
    if (!iso) return '—';
    const date = new Date(iso);
    if (Number.isNaN(date.getTime())) return '—';
    return date.toLocaleString();
}

/** 命中规则：后端存的是逗号串，这里拆成「·」分隔的一行。 */
function formatRulesHit(rulesHit?: string): string {
    const ids = (rulesHit ?? '').split(',').map((id) => id.trim()).filter(Boolean);
    return ids.length > 0 ? ids.join(' · ') : '—';
}

/** 分数：只显示真有的值（omitempty 时后端不发字段，0 也当没有）。 */
function formatScore(score?: number): string {
    return score && score > 0 ? score.toFixed(2) : '—';
}

/** 数值输入：失焦才提交，空 = 0；非法值原样退回已保存值（与熔断页的数值键同一套）。 */
function NumberField({ value, max, step, ariaLabel, className, onCommit }: {
    value: number;
    max?: number;
    step?: number;
    ariaLabel: string;
    className?: string;
    onCommit: (next: number) => void;
}) {
    const server = value > 0 ? String(value) : '';
    const [text, setText] = useState(server);
    const [seenServer, setSeenServer] = useState(server);
    if (server !== seenServer) {
        setSeenServer(server);
        setText(server);
    }
    const commit = () => {
        const raw = text.trim();
        const next = raw === '' ? 0 : Number(raw);
        if (!Number.isFinite(next) || next < 0 || (max !== undefined && next > max)) {
            setText(server);
            return;
        }
        if (next === value) return;
        onCommit(next);
    };
    return (
        <input
            value={text}
            onChange={(event) => setText(event.target.value)}
            onBlur={commit}
            onKeyDown={(event) => { if (event.key === 'Enter') event.currentTarget.blur(); }}
            aria-label={ariaLabel}
            inputMode="decimal"
            step={step}
            className={cn(inputCls, 'tabular-nums', className)}
        />
    );
}

export function RiskAudit() {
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

    // 未选齐（渠道/模型缺一）不能启用也不能保存启用态（用户 11-28 14:21）：前端挡 + 后端 ParseConfig 拒。
    // 决策模型半填、OpenAI 开了但渠道/模型缺一同样拒（Fusion 15:52 中-3：必选闭环）。
    const saveConfig = (next: RequestAuditConfig, successMessage?: string) => {
        if (next.enabled) {
            const decisionsHalf = (next.channel_id > 0) !== (next.model.trim() !== '');
            if (decisionsHalf || (next.channel_id <= 0 && !next.model.trim() && !next.openai && !next.rules.some((rule) => rule.enabled && rule.literals && rule.literals.length > 0))) {
                // 全无审查手段时启用总开关没意义；半填是坏配置。任一方法齐整即可启用。
                if (decisionsHalf) {
                    toast.error(t('decision.incompleteRequired'));
                    return;
                }
            }
            if (next.openai && (next.openai.channel_id <= 0 || !next.openai.model.trim())) {
                toast.error(t('openai.incompleteRequired'));
                return;
            }
        }
        saveConfigRaw(next, successMessage);
    };

    const upsertRule = (next: RequestAuditRule) => {
        // 换 id 也算改同一条：按打开弹窗时那条的原 id 定位，不能按新 id 找（否则会多出一条）。
        const originalId = editing?.mode === 'edit' ? editing.rule.id : null;
        const rules = originalId
            ? draft.rules.map((rule) => (rule.id === originalId ? next : rule))
            : [...draft.rules, next];
        saveConfig({ ...draft, rules }, t('rules.saved', { name: next.name || next.id }));
        setEditing(null);
    };

    const removeRule = (id: string) => {
        saveConfig({ ...draft, rules: draft.rules.filter((rule) => rule.id !== id) }, t('rules.deleted'));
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
        || draft.rules.some((rule) => rule.enabled && (rule.literals?.length ?? 0) > 0);

    if (isLoading) {
        return (
            <div className="flex h-full items-center justify-center text-muted-foreground">
                <Loader2 className="size-5 animate-spin" />
            </div>
        );
    }

    return (
        <div className="h-full min-h-0 space-y-3 overflow-y-auto overscroll-contain rounded-t-3xl px-1 pb-24 md:pb-4">
            {/* ① 页顶一句话 */}
            <p className="text-sm text-muted-foreground">{t('lead')}</p>

            {error ? (
                <p role="alert" className="rounded-xl border border-destructive/30 bg-destructive/5 px-3 py-2 text-sm text-destructive">
                    {t('invalidConfig', { error })}
                </p>
            ) : null}

            {decisionsIncomplete ? (
                <p role="alert" className="rounded-xl border border-destructive/30 bg-destructive/5 px-3 py-2 text-sm text-destructive">
                    {otherMethodsActive ? t('incompleteBannerDecisions') : t('incompleteBanner')}
                </p>
            ) : null}

            {/* ② 决策模型 */}
            <Card
                title={t('decision.title')}
                desc={t('decision.desc')}
                actions={(
                    <div className="flex shrink-0 items-center gap-2">
                        <button
                            type="button"
                            className={cn(btn, 'h-8')}
                            disabled
                            title={t('decision.sampleTestUnavailable')}
                        >
                            <Activity className="size-4" />
                            {t('decision.sampleTest')}
                        </button>
                        <span className="text-xs text-muted-foreground">{t('decision.master')}</span>
                        <Switch
                            checked={draft.enabled}
                            onCheckedChange={(enabled) => saveConfig({ ...draft, enabled }, enabled ? t('decision.masterOn') : t('decision.masterOff'))}
                            aria-label={t('decision.master')}
                        />
                    </div>
                )}
            >
                <div className="px-4 py-4 sm:px-5">
                    <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4 lg:items-start">
                        {/* 审查范围三档（用户 11-28 12:10 / 12:51）：与下面渠道/模型/阈值同一样式同一行，
                            放不下随网格自然换行但列对齐。 */}
                        <Field label={t('decision.scope')} tip={t('decision.scopeTip')}>
                            <SearchableSelect
                                value={draft.scope}
                                onValueChange={(scope) => saveConfig({ ...draft, scope: scope as RequestAuditConfig['scope'] })}
                                options={[
                                    { value: 'off', label: t('decision.scopeOff') },
                                    { value: 'global', label: t('decision.scopeGlobal') },
                                    { value: 'channels', label: t('decision.scopeChannels') },
                                ]}
                                placeholder={t('decision.scopeOff')}
                                searchPlaceholder={t('decision.scopeOff')}
                                emptyText={t('decision.scopeOff')}
                                className="h-9 w-full"
                            />
                        </Field>
                        {draft.scope === 'channels' ? (
                            <Field label={t('decision.scopePickChannels')} hint={draft.channel_ids.length === 0 ? t('decision.scopeNeedChannel') : undefined}>
                                <ChannelMultiSelect
                                    value={draft.channel_ids.map(String)}
                                    onChange={(next) => saveConfig({ ...draft, channel_ids: next.map(Number).filter((id) => id > 0) })}
                                    options={channelOptions}
                                    placeholder={t('decision.scopePickChannels')}
                                    searchPlaceholder={t('decision.scopeSearchChannel')}
                                    emptyText={t('decision.scopeNoChannel')}
                                    summary={(n) => t('decision.scopeSelected', { n })}
                                    className="h-9 w-full"
                                />
                            </Field>
                        ) : null}
                        <Field label={t('decision.channel')} tip={t('decision.channelTip')} hint={draft.channel_id > 0 ? undefined : t('decision.channelRequired')}>
                            <SearchableSelect
                                value={draft.channel_id > 0 ? String(draft.channel_id) : ''}
                                onValueChange={pickChannel}
                                options={channelOptions}
                                placeholder={t('decision.pickChannel')}
                                searchPlaceholder={t('decision.searchChannel')}
                                emptyText={t('decision.noChannel')}
                                className="h-9 w-full"
                            />
                        </Field>
                        <Field label={t('decision.model')} tip={t('decision.modelTip')} hint={draft.model ? undefined : t('decision.modelRequired')}>
                            <SearchableSelect
                                value={draft.model}
                                onValueChange={(model) => {
                                    const pick = pickModelDraft({ channel_id: draft.channel_id, model: draft.model }, model);
                                    const next = { ...draft, model: pick.model };
                                    if (shouldPersist(pick)) saveConfig(next);
                                    else setDraft(next);
                                }}
                                options={modelOptions}
                                placeholder={t('decision.pickModel')}
                                searchPlaceholder={t('decision.searchModel')}
                                emptyText={t('decision.noModel')}
                                className="h-9 w-full"
                                disabled={modelOptions.length === 0}
                            />
                        </Field>
                        <Field label={t('decision.threshold')} tip={t('decision.thresholdTip')}>
                            <div className="flex items-center gap-2">
                                <NumberField
                                    className="w-full"
                                    value={draft.threshold}
                                    max={1}
                                    step={0.05}
                                    ariaLabel={t('decision.threshold')}
                                    onCommit={(threshold) => saveConfig({ ...draft, threshold })}
                                />
                            </div>
                        </Field>
                    </div>
                    <p className="mt-3 text-[11px] leading-5 text-muted-foreground">{t('decision.note')}</p>
                </div>
            </Card>

            {/* ②-b OpenAI 审查（next-1130-3）：本地规则之后、决策模型之前的第二种方法。
                无独立凭据——复用现有渠道的 key 调 /v1/moderations，渠道+模型必选无默认。 */}
            <Card
                title={t('openai.title')}
                desc={t('openai.desc')}
                actions={(
                    <div className="flex shrink-0 items-center gap-2">
                        <span className="text-xs text-muted-foreground">{t('openai.toggle')}</span>
                        <Switch
                            checked={draft.openai != null}
                            onCheckedChange={toggleOpenAI}
                            aria-label={t('openai.toggle')}
                        />
                    </div>
                )}
                footer={<span>{t('openai.footer')} {t('openai.scopeShared')}</span>}
            >
                {draft.openai ? (
                    <div className="px-4 py-4 sm:px-5">
                        <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4 lg:items-start">
                            <Field label={t('openai.channel')} tip={t('openai.channelTip')} hint={draft.openai.channel_id > 0 ? undefined : t('openai.channelRequired')}>
                                <SearchableSelect
                                    value={draft.openai.channel_id > 0 ? String(draft.openai.channel_id) : ''}
                                    onValueChange={pickOpenAIChannel}
                                    options={channelOptions}
                                    placeholder={t('openai.pickChannel')}
                                    searchPlaceholder={t('decision.searchChannel')}
                                    emptyText={t('decision.noChannel')}
                                    className="h-9 w-full"
                                />
                            </Field>
                            <Field label={t('openai.model')} tip={t('openai.modelTip')} hint={draft.openai.model ? undefined : t('openai.modelRequired')}>
                                <SearchableSelect
                                    value={draft.openai.model}
                                    onValueChange={(model) => mutateOpenAI({ model })}
                                    options={openaiModelOptions}
                                    placeholder={t('openai.pickModel')}
                                    searchPlaceholder={t('decision.searchModel')}
                                    emptyText={t('decision.noModel')}
                                    className="h-9 w-full"
                                    disabled={openaiModelOptions.length === 0}
                                />
                            </Field>
                        </div>
                        <div className="mt-4">
                            <div className="mb-1.5 flex items-center gap-1 text-xs font-medium text-muted-foreground">
                                {t('openai.categories')}
                                <HelpTip content={t('openai.categoriesTip')} />
                            </div>
                            <div className="grid grid-cols-1 gap-2 sm:grid-cols-2 lg:grid-cols-3">
                                {OPENAI_MODERATION_CATEGORIES.map((category) => {
                                    const value = draft.openai?.category_thresholds?.[category] ?? 0;
                                    const imageCapable = OPENAI_IMAGE_CATEGORIES.includes(category);
                                    return (
                                        <div key={category} className="flex items-center gap-2">
                                            <span className="flex w-40 items-center gap-1 truncate text-xs text-muted-foreground" title={category}>
                                                {t(`openai.cat.${category.replace(/\//g, '_')}`)}
                                                {imageCapable ? <span className="shrink-0 rounded bg-muted px-1 text-[10px] leading-4 text-muted-foreground">{t('openai.catImage')}</span> : null}
                                            </span>
                                            <NumberField
                                                className="h-8 w-24"
                                                value={value}
                                                max={1}
                                                step={0.05}
                                                ariaLabel={`${t('openai.categories')} ${category}`}
                                                onCommit={(next) => {
                                                    const thresholds = { ...(draft.openai?.category_thresholds ?? {}) };
                                                    if (next > 0) thresholds[category] = next;
                                                    else delete thresholds[category];
                                                    mutateOpenAI({ category_thresholds: thresholds });
                                                }}
                                            />
                                        </div>
                                    );
                                })}
                            </div>
                            <p className="mt-2 text-[11px] leading-5 text-muted-foreground">{t('openai.categoriesHint')}</p>
                        </div>
                    </div>
                ) : (
                    <p className="px-4 py-6 text-sm text-muted-foreground sm:px-5">{t('openai.offHint')}</p>
                )}
            </Card>

            {/* ③ 规则表 */}
            <Card
                title={t('rules.title')}
                desc={t('rules.desc')}
                actions={(
                    <button type="button" className={cn(btnPrimary, 'h-8')} onClick={() => setEditing({ mode: 'create', rule: blankRequestAuditRule(draft.rules.length + 1, draft.threshold) })}>
                        <Plus className="size-4" />
                        {t('rules.new')}
                    </button>
                )}
                footer={(
                    <>
                        <span>{t('rules.footer', { n: draft.rules.length, on: enabledRules })}</span>
                        <span className="ml-auto flex min-w-0 items-center gap-1">
                            {t('rules.footerHint')}
                            <HelpTip content={t('rules.footerTip')} align="end" />
                        </span>
                    </>
                )}
            >
                <div className="w-full overflow-x-auto">
                    <table className="w-full min-w-[42rem] text-sm">
                        <thead>
                            <tr className="border-b border-border/60 text-left text-xs text-muted-foreground">
                                <th className="py-2 pl-4 pr-2 font-medium sm:pl-5">{t('rules.colRule')}</th>
                                <th className="w-[96px] px-2 py-2 font-medium">{t('rules.colAction')}</th>
                                <th className="w-[88px] px-2 py-2 font-medium">{t('rules.colThreshold')}</th>
                                <th className="w-[72px] px-2 py-2 font-medium">{t('rules.colEnabled')}</th>
                                <th className="w-[112px] px-2 py-2 text-right font-medium">{t('rules.colHits')}</th>
                                <th className="w-[56px] py-2 pl-2 pr-4 font-medium sm:pr-5"><span className="sr-only">{t('rules.colEdit')}</span></th>
                            </tr>
                        </thead>
                        <tbody>
                            {draft.rules.length === 0 ? (
                                <tr>
                                    <td colSpan={6} className="px-4 py-10 text-center text-sm text-muted-foreground sm:px-5">{t('rules.empty')}</td>
                                </tr>
                            ) : draft.rules.map((rule) => (
                                <tr
                                    key={rule.id}
                                    tabIndex={0}
                                    aria-label={t('rules.editRule', { name: rule.name || rule.id })}
                                    onClick={() => setEditing({ mode: 'edit', rule })}
                                    onKeyDown={(event) => {
                                        if (event.key === 'Enter' || event.key === ' ') {
                                            event.preventDefault();
                                            setEditing({ mode: 'edit', rule });
                                        }
                                    }}
                                    className="cursor-pointer border-b border-border/50 align-top transition-colors last:border-b-0 hover:bg-muted/40 focus-visible:bg-muted/40 focus-visible:outline-none"
                                >
                                    <td className="max-w-0 py-3 pl-4 pr-2 sm:pl-5">
                                        <div className="truncate text-sm font-semibold">{rule.name || rule.id}</div>
                                        <div className="truncate text-xs text-muted-foreground">{rule.instructions}</div>
                                    </td>
                                    <td className="px-2 py-3">
                                        <Pill tone={rule.action === 'warn' ? 'warn' : 'bad'}>{rule.action === 'warn' ? t('rules.warn') : t('rules.block')}</Pill>
                                    </td>
                                    <td className="px-2 py-3 text-sm tabular-nums">{rule.threshold.toFixed(2)}</td>
                                    <td className="px-2 py-3" onClick={(event) => event.stopPropagation()}>
                                        <Switch
                                            checked={rule.enabled}
                                            onCheckedChange={(enabled) => toggleRule(rule, enabled)}
                                            aria-label={`${rule.enabled ? t('rules.turnOff') : t('rules.turnOn')} ${rule.name || rule.id}`}
                                        />
                                    </td>
                                    <td className="px-2 py-3 text-right text-xs text-muted-foreground" title={t('rules.hitsUnavailable')}>—</td>
                                    <td className="py-3 pl-2 pr-4 sm:pr-5" onClick={(event) => event.stopPropagation()}>
                                        <button
                                            type="button"
                                            onClick={() => setEditing({ mode: 'edit', rule })}
                                            aria-label={t('rules.editRule', { name: rule.name || rule.id })}
                                            className="inline-flex size-8 items-center justify-center rounded-lg text-muted-foreground transition-colors hover:bg-muted hover:text-foreground max-sm:size-11"
                                        >
                                            <ChevronRight className="size-4" />
                                        </button>
                                    </td>
                                </tr>
                            ))}
                        </tbody>
                    </table>
                </div>
            </Card>

            {/* ⑤ 拦截记录：GET /api/v1/request-audit/records（next-1129 第 5 件补完） */}
            <Card
                title={t('records.title')}
                desc={t('records.desc')}
                footer={(
                    <>
                        <span>{t('records.total', { n: recordsTotal })}</span>
                        {recordsTotalPages > 1 ? (
                            <span className="ml-auto flex items-center gap-2">
                                <button
                                    type="button"
                                    className={cn(btn, 'h-8')}
                                    disabled={recordsPage <= 1 || recordsQuery.isFetching}
                                    onClick={() => setRecordsPage((value) => Math.max(1, value - 1))}
                                    aria-label={t('records.prev')}
                                >
                                    <ChevronLeft className="size-4" />
                                    {t('records.prev')}
                                </button>
                                <span className="tabular-nums">{t('records.pageOf', { current: recordsPage, total: recordsTotalPages })}</span>
                                <button
                                    type="button"
                                    className={cn(btn, 'h-8')}
                                    disabled={recordsPage >= recordsTotalPages || recordsQuery.isFetching}
                                    onClick={() => setRecordsPage((value) => Math.min(recordsTotalPages, value + 1))}
                                    aria-label={t('records.next')}
                                >
                                    {t('records.next')}
                                    <ChevronRight className="size-4" />
                                </button>
                            </span>
                        ) : null}
                    </>
                )}
            >
                <div className="w-full overflow-x-auto">
                    <table className="w-full min-w-[44rem] text-sm">
                        <thead>
                            <tr className="border-b border-border/60 text-left text-xs text-muted-foreground">
                                <th className="w-[152px] py-2 pl-4 pr-2 font-medium sm:pl-5">{t('records.colTime')}</th>
                                <th className="w-[168px] px-2 py-2 font-medium">{t('records.colKey')}</th>
                                <th className="px-2 py-2 font-medium">{t('records.colRules')}</th>
                                <th className="w-[72px] px-2 py-2 text-right font-medium">{t('records.colScore')}</th>
                                <th className="w-[88px] py-2 pl-2 pr-2 text-right font-medium">{t('records.colSample')}</th>
                                <th className="w-[96px] py-2 pl-2 pr-4 text-right font-medium sm:pr-5">{t('records.colAction')}</th>
                            </tr>
                        </thead>
                        <tbody>
                            {recordsQuery.isLoading ? (
                                <tr>
                                    <td colSpan={6} className="px-4 py-10 text-center text-muted-foreground sm:px-5">
                                        <Loader2 className="mx-auto size-5 animate-spin" />
                                    </td>
                                </tr>
                            ) : recordsQuery.isError ? (
                                <tr>
                                    <td colSpan={6} className="px-4 py-10 text-center text-sm text-destructive sm:px-5">
                                        {t('records.loadFailed', { error: (recordsQuery.error as { message?: string } | null)?.message ?? '' })}
                                    </td>
                                </tr>
                            ) : records.length === 0 ? (
                                <tr>
                                    <td colSpan={6} className="px-4 py-10 text-center sm:px-5">
                                        <ShieldCheck className="mx-auto size-6 text-muted-foreground/60" />
                                        <p className="mt-2 text-sm text-muted-foreground">{t('records.empty')}</p>
                                        <p className="mx-auto mt-1 max-w-xl text-xs leading-5 text-muted-foreground/80">{t('records.hint')}</p>
                                    </td>
                                </tr>
                            ) : records.map((record) => {
                                const expanded = expandedRecords.has(record.id);
                                const sample = record.sample_text ?? '';
                                return (
                                    <Fragment key={record.id}>
                                        <tr className="border-b border-border/50 align-top last:border-b-0">
                                            <td className="py-3 pl-4 pr-2 whitespace-nowrap sm:pl-5">
                                                <div className="text-xs tabular-nums text-muted-foreground">{formatRecordTime(record.created_at)}</div>
                                                <div className="mt-1 flex flex-wrap items-center gap-1">
                                                    <Pill tone={recordVerdictTone(record)}>{recordVerdictLabel(record)}</Pill>
                                                    {record.policy_event ? <Pill tone="off">{recordPolicyEventLabel(record)}</Pill> : null}
                                                </div>
                                            </td>
                                            <td className="max-w-0 px-2 py-3">
                                                <div className="truncate text-sm">{recordKeyLabel(record.api_key_id)}</div>
                                                <div className="truncate text-[11px] text-muted-foreground">#{record.api_key_id}</div>
                                            </td>
                                            <td className="max-w-0 px-2 py-3">
                                                <div className="truncate text-xs" title={formatRulesHit(record.rules_hit)}>{formatRulesHit(record.rules_hit)}</div>
                                                {record.reason ? <div className="truncate text-[11px] text-muted-foreground" title={record.reason}>{record.reason}</div> : null}
                                                {record.policy_block_id ? (
                                                    <div className="truncate text-[11px] text-muted-foreground" title={record.policy_block_id}>
                                                        {t('records.policyBlockID', { id: record.policy_block_id })}
                                                        {' · '}
                                                        {t('records.policyExpiresAt', { time: formatRecordTime(record.expires_at) })}
                                                    </div>
                                                ) : null}
                                            </td>
                                            <td className="px-2 py-3 text-right text-sm tabular-nums">{formatScore(record.max_score)}</td>
                                            <td className="py-3 pl-2 pr-4 text-right sm:pr-5">
                                                {sample ? (
                                                    <button
                                                        type="button"
                                                        className={cn(btn, 'h-7 px-2 text-xs')}
                                                        aria-expanded={expanded}
                                                        aria-label={expanded ? t('records.collapse') : t('records.expand')}
                                                        onClick={() => toggleRecord(record.id)}
                                                    >
                                                        {expanded ? t('records.collapse') : t('records.expand')}
                                                    </button>
                                                ) : (
                                                    <span className="text-xs text-muted-foreground" title={t('records.noSampleTip')}>{t('records.noSample')}</span>
                                                )}
                                            </td>
                                            <td className="py-3 pl-2 pr-4 text-right sm:pr-5">
                                                {record.policy_block_id && record.policy_event !== 'admin_release' ? (
                                                    <button
                                                        type="button"
                                                        className={cn(btn, 'h-7 px-2 text-xs')}
                                                        disabled={releasingBlockID === record.policy_block_id}
                                                        aria-label={t('records.release')}
                                                        onClick={() => {
                                                            if (record.policy_block_id) handleReleasePolicyBlock(record.policy_block_id);
                                                        }}
                                                    >
                                                        {releasingBlockID === record.policy_block_id ? (
                                                            <Loader2 className="size-3.5 animate-spin" />
                                                        ) : (
                                                            t('records.release')
                                                        )}
                                                    </button>
                                                ) : (
                                                    <span className="text-xs text-muted-foreground">—</span>
                                                )}
                                            </td>
                                        </tr>
                                        {expanded && sample ? (
                                            <tr className="border-b border-border/50 last:border-b-0">
                                                <td colSpan={6} className="bg-muted/20 px-4 py-3 sm:px-5">
                                                    <pre className="max-h-64 overflow-auto rounded-lg border border-border/60 bg-background p-3 text-xs leading-5 whitespace-pre-wrap break-words text-foreground [overflow-wrap:anywhere]">{sample}</pre>
                                                </td>
                                            </tr>
                                        ) : null}
                                    </Fragment>
                                );
                            })}
                        </tbody>
                    </table>
                </div>
            </Card>

            {/* ⑥ 审查费用（next-1130-3 接线 GET /api/v1/request-audit/cost）：OpenAI 是
                精确零费用（真 0），决策模型费用估算未实现——cost 列展示 0 但必须带口径说明，
                不拿未估算冒充零。 */}
            <Card title={t('cost.title')} desc={t('cost.desc')} footer={<span>{t('cost.hint')}</span>}>
                <div className="px-4 py-4 sm:px-5">
                    <div className="grid grid-cols-2 gap-2 lg:grid-cols-4">
                        {[
                            { label: t('cost.openaiCalls'), value: String(costTotals.openai), sub: t('cost.openaiCallsSub') },
                            { label: t('cost.decisionsCalls'), value: String(costTotals.decisions), sub: t('cost.decisionsCallsSub') },
                            { label: t('cost.cost'), value: t('cost.unestimated'), sub: t('cost.costSub') },
                            { label: t('cost.blocked'), value: String(costTotals.blocked), sub: t('cost.blockedSub') },
                        ].map((item) => (
                            <div key={item.label} className="rounded-2xl border border-border/70 bg-muted/20 px-3.5 py-3">
                                <div className="text-xs text-muted-foreground">{item.label}</div>
                                <div className="mt-0.5 text-xl font-semibold tabular-nums">{costQuery.isLoading ? '—' : item.value}</div>
                                <div className="text-[11px] text-muted-foreground">{item.sub}</div>
                            </div>
                        ))}
                    </div>
                </div>
                <div className="w-full overflow-x-auto">
                    <table className="w-full min-w-[36rem] text-sm">
                        <thead>
                            <tr className="border-y border-border/60 text-left text-xs text-muted-foreground">
                                <th className="py-2 pl-4 pr-2 font-medium sm:pl-5">{t('cost.colDate')}</th>
                                <th className="w-[120px] px-2 py-2 text-right font-medium">{t('cost.colOpenai')}</th>
                                <th className="w-[120px] px-2 py-2 text-right font-medium">{t('cost.colDecisions')}</th>
                                <th className="w-[100px] px-2 py-2 text-right font-medium">{t('cost.colLocal')}</th>
                                <th className="w-[110px] px-2 py-2 text-right font-medium">{t('cost.colIncomplete')}</th>
                                <th className="w-[100px] px-2 py-2 text-right font-medium">{t('cost.colBlocked')}</th>
                                <th className="w-[100px] py-2 pl-2 pr-4 text-right font-medium sm:pr-5">{t('cost.colCost')}</th>
                            </tr>
                        </thead>
                        <tbody>
                            {costRows.length === 0 ? (
                                <tr>
                                    <td colSpan={7} className="px-4 py-10 text-center text-sm text-muted-foreground sm:px-5">{t('cost.empty')}</td>
                                </tr>
                            ) : costRows.map((row) => (
                                <tr key={row.date} className="border-b border-border/50 last:border-b-0">
                                    <td className="py-2.5 pl-4 pr-2 text-xs tabular-nums sm:pl-5">{row.date}</td>
                                    <td className="px-2 py-2.5 text-right text-sm tabular-nums">{row.openai_calls}</td>
                                    <td className="px-2 py-2.5 text-right text-sm tabular-nums">{row.decisions_calls}</td>
                                    <td className="px-2 py-2.5 text-right text-sm tabular-nums">{row.local_runs}</td>
                                    <td className="px-2 py-2.5 text-right text-sm tabular-nums">{row.config_incomplete}</td>
                                    <td className="px-2 py-2.5 text-right text-sm tabular-nums">{row.blocked}</td>
                                    <td className="py-2.5 pl-2 pr-4 text-right text-sm text-muted-foreground sm:pr-5" title={t('cost.costZeroTip')}>{t('cost.unestimated')}</td>
                                </tr>
                            ))}
                        </tbody>
                    </table>
                </div>
            </Card>

            {editing ? (
                <RuleDialog
                    key={`${editing.mode}-${editing.rule.id}`}
                    mode={editing.mode}
                    rule={editing.rule}
                    others={draft.rules.filter((rule) => rule.id !== editing.rule.id)}
                    saving={setSetting.isPending}
                    onSave={upsertRule}
                    onDelete={() => removeRule(editing.rule.id)}
                    onClose={() => setEditing(null)}
                />
            ) : null}
        </div>
    );
}
