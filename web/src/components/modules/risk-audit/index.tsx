'use client';

import { Fragment, useMemo, useState, type ReactNode } from 'react';
import { Activity, Ban, ChevronRight, CircleCheck, Loader2, Plus, ShieldCheck } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { useAPIKeyList, useUpdateAPIKey, type APIKey } from '@/api/endpoints/apikey';
import { useChannelList } from '@/api/endpoints/channel';
import { useSetSetting } from '@/api/endpoints/setting';
import {
    REQUEST_AUDIT_RECORD_PAGE_SIZE,
    REQUEST_AUDIT_SETTING_KEY,
    apiKeyAuditBody,
    blankRequestAuditRule,
    serializeRequestAuditConfig,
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
import { HelpTip, Pill, Seg, btn } from '@/components/modules/user/components/ui-bits';
import { Pager } from '@/components/modules/user/components/pager';
import { cn } from '@/lib/utils';
import { KeyAuditSummary, KeyAuditTable } from './key-audit-table';
import { RuleDialog } from './rule-dialog';

// 风控审查页（稿 05，ui-polish-1129-plan「风控审查页」），排版对齐「用户页」这套标准样子：
// ① 页头一句说明 ② 决策模型 = 顶部紧凑设置条（一行内联控件，不是大卡）
// ③ 一张白卡：灰底分段标签（规则 / Key 审查 / 拦截记录）一页一视图，视图里只有一张通栏表
// ④ 审查费用 = 一行内联数字，不成卡。
// 手机（<768px）：设置条按「标题 + 开关 / 全宽渠道 / 全宽模型 / 阈值 + 日上限」四组折行，
// 三张表都换成用户页那种叠排卡片（同一批回调，同屏只有一套可交互控件），页面不横向滚动。
// 数据来源：request_audit 设置（/setting/list + /setting/set）、api key 列表（/apikey/list）、
// 审查记录（/request-audit/records）。写 Key 的开关/阈值走 /apikey/update（整行体，见 apiKeyAuditBody）。

/** 内联控件 + 小字标签：紧凑设置条里用，一行能塞下四五个；手机上可以整组占满一行。 */
function InlineField({ label, tip, className, children }: { label: string; tip?: string; className?: string; children: ReactNode }) {
    return (
        <div className={cn('flex shrink-0 items-center gap-1.5', className)}>
            <span className="inline-flex shrink-0 items-center gap-0.5 text-xs whitespace-nowrap text-muted-foreground">
                {label}
                {tip ? <HelpTip content={tip} /> : null}
            </span>
            {children}
        </div>
    );
}

// 表格密度照用户页那张表：表头 40 高、单元格 px-3 py-3、行分隔线 border-border/70。
const th = 'h-10 px-3 text-left align-middle text-xs font-medium whitespace-nowrap text-muted-foreground';
const td = 'px-3 py-3 align-middle';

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

/**
 * 保留期默认天数：与 internal/relay/requestaudit 的 DefaultTextRetentionDays /
 * DefaultRowRetentionDays 一致（设置里 0/缺省/负值都按这个算）。
 */
const DEFAULT_TEXT_RETENTION_DAYS = 30;
const DEFAULT_ROW_RETENTION_DAYS = 180;

/**
 * 从设置原文里读保留期天数。这两个键没有编辑入口（写在同一份 request_audit JSON 里），
 * 坏 JSON / 没写就按后端默认口径显示——这里只负责说人话，不代替后端校验。
 */
function retentionDays(raw: string): { text: number; row: number } {
    let parsed: Record<string, unknown> = {};
    try {
        const value: unknown = raw.trim() ? JSON.parse(raw) : null;
        if (value && typeof value === 'object' && !Array.isArray(value)) {
            parsed = value as Record<string, unknown>;
        }
    } catch {
        // 设置值不是合法 JSON 时页面别处已提示，这里按默认天数显示。
    }
    const pick = (value: unknown, fallback: number): number => {
        const n = typeof value === 'number' ? value : Number(value);
        return Number.isInteger(n) && n > 0 ? n : fallback;
    };
    return {
        text: pick(parsed.text_retention_days, DEFAULT_TEXT_RETENTION_DAYS),
        row: pick(parsed.row_retention_days, DEFAULT_ROW_RETENTION_DAYS),
    };
}

/**
 * 存回设置时把保留期两个键按原值带回：serializeRequestAuditConfig 只写它认识的键，
 * 而保留期（text_retention_days / row_retention_days）没有编辑入口、是运维写进设置 JSON 的，
 * 不带回的话改一条规则保存一次就把天数冲回默认。
 */
function withRetentionDays(value: string, raw: string): string {
    if (!raw.trim()) return value;
    try {
        const source = JSON.parse(raw) as Record<string, unknown>;
        const merged = JSON.parse(value) as Record<string, unknown>;
        for (const key of ['text_retention_days', 'row_retention_days']) {
            if (source[key] !== undefined) merged[key] = source[key];
        }
        return JSON.stringify(merged);
    } catch {
        return value;
    }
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

type RiskView = 'rules' | 'keys' | 'records';

export function RiskAudit() {
    const t = useTranslations('riskAudit');
    const { raw, config, error, isLoading } = useRequestAuditSetting();
    const setSetting = useSetSetting();
    const updateKey = useUpdateAPIKey();
    const { data: channelItems = [] } = useChannelList();
    const { data: keys = [], isLoading: keysLoading } = useAPIKeyList();

    // 草稿：设置值变了（初次加载 / 保存回刷 / 别人改了）才跟上，本地没提交的改动不被打断。
    const [draft, setDraft] = useState<RequestAuditConfig>(config);
    const [syncedRaw, setSyncedRaw] = useState(raw);
    if (raw !== syncedRaw) {
        setSyncedRaw(raw);
        setDraft(config);
    }

    // 一张白卡里三块内容，灰底分段标签切换：一页一视图，不再三张大白卡往下堆。
    const [view, setView] = useState<RiskView>('rules');
    const [editing, setEditing] = useState<{ mode: 'create' | 'edit'; rule: RequestAuditRule } | null>(null);
    const [selected, setSelected] = useState<Set<number>>(new Set());
    const [pendingKeyId, setPendingKeyId] = useState<number | null>(null);

    // 拦截记录：一页 20 条（与后端默认一致），翻页只换 query key，不重拉配置。
    const [recordsPage, setRecordsPage] = useState(1);
    const [expandedRecords, setExpandedRecords] = useState<Set<number>>(new Set());
    const recordsQuery = useRequestAuditRecords(recordsPage, REQUEST_AUDIT_RECORD_PAGE_SIZE);
    const records = recordsQuery.data?.items ?? [];
    const recordsTotal = recordsQuery.data?.total ?? 0;
    const recordsTotalPages = Math.max(1, Math.ceil(recordsTotal / REQUEST_AUDIT_RECORD_PAGE_SIZE));
    const toggleRecord = (id: number) => setExpandedRecords((current) => {
        const next = new Set(current);
        if (next.has(id)) next.delete(id);
        else next.add(id);
        return next;
    });
    // 保留期说明用：天数写在 request_audit 设置里，没写就是后端默认 30/180。
    const retention = useMemo(() => retentionDays(raw), [raw]);

    const channels = useMemo(
        // 渠道按 id 升序（= 创建顺序）：接口顺序来自后端内存表，每次可能不同。
        () => [...channelItems.map((item) => item.raw)].sort((a, b) => a.id - b.id),
        [channelItems],
    );
    const currentChannel = channels.find((channel) => channel.id === draft.channel_id);
    const channelModels = useMemo(() => {
        if (!currentChannel) return [] as string[];
        const probe = (currentChannel.probe_model ?? '').trim();
        const list = getSelectedChannelModels(currentChannel);
        return [...new Set([probe, ...list].filter(Boolean))];
    }, [currentChannel]);

    const saveConfig = (next: RequestAuditConfig, successMessage?: string) => {
        const previous = draft;
        setDraft(next);
        setSetting.mutate(
            { key: REQUEST_AUDIT_SETTING_KEY, value: withRetentionDays(serializeRequestAuditConfig(next), raw) },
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
        const id = Number(value) || 0;
        const channel = channels.find((item) => item.id === id);
        const models = channel
            ? [...new Set([(channel.probe_model ?? '').trim(), ...getSelectedChannelModels(channel)].filter(Boolean))]
            : [];
        const model = models.includes(draft.model) ? draft.model : (models[0] ?? '');
        saveConfig({ ...draft, channel_id: id, model });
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

    const auditKey = (apiKey: APIKey, enabled: boolean) => {
        setPendingKeyId(apiKey.id);
        updateKey.mutate(apiKeyAuditBody(apiKey, { request_audit: enabled }), {
            onSuccess: () => toast.success(enabled ? t('keys.turnedOn', { name: apiKey.name }) : t('keys.turnedOff', { name: apiKey.name })),
            onError: (mutateError) => toast.error(t('keys.saveFailed'), { description: (mutateError as { message?: string } | null)?.message }),
            onSettled: () => setPendingKeyId(null),
        });
    };

    const auditThreshold = (apiKey: APIKey, threshold: number) => {
        setPendingKeyId(apiKey.id);
        updateKey.mutate(apiKeyAuditBody(apiKey, { request_audit_threshold: threshold }), {
            onSuccess: () => toast.success(t('keys.thresholdSaved', { name: apiKey.name })),
            onError: (mutateError) => toast.error(t('keys.saveFailed'), { description: (mutateError as { message?: string } | null)?.message }),
            onSettled: () => setPendingKeyId(null),
        });
    };

    const batchAudit = async (enabled: boolean) => {
        const ids = [...selected].filter((id) => keys.some((apiKey) => apiKey.id === id));
        if (ids.length === 0) return;
        let failed = 0;
        for (const id of ids) {
            const apiKey = keys.find((item) => item.id === id);
            if (!apiKey) continue;
            try {
                await updateKey.mutateAsync(apiKeyAuditBody(apiKey, { request_audit: enabled }));
            } catch {
                failed += 1;
            }
        }
        if (failed > 0) toast.error(t('keys.batchFailed', { n: failed }));
        else toast.success(enabled ? t('keys.batchDoneOn', { n: ids.length }) : t('keys.batchDoneOff', { n: ids.length }));
        setSelected(new Set());
    };

    const toggleOne = (id: number, on: boolean) => setSelected((current) => {
        const next = new Set(current);
        if (on) next.add(id);
        else next.delete(id);
        return next;
    });
    const togglePage = (on: boolean) => setSelected((current) => {
        const next = new Set(current);
        for (const apiKey of keys) {
            if (on) next.add(apiKey.id);
            else next.delete(apiKey.id);
        }
        return next;
    });

    const enabledRules = draft.rules.filter((rule) => rule.enabled).length;
    // Key 列：能对上列表里的名字就用名字，对不上就按 id 后 4 位（不编名字、不露 key）。
    const recordKeyLabel = (apiKeyId: number): string => {
        if (!apiKeyId) return '—';
        const match = keys.find((apiKey) => apiKey.id === apiKeyId);
        if (match && match.name) return match.name;
        return `#${String(apiKeyId).slice(-4)}`;
    };
    const recordVerdictTone = (record: RequestAuditRecord): 'bad' | 'ok' | 'off' => {
        if (record.verdict === 'block') return 'bad';
        if (record.verdict === 'pass') return 'ok';
        return 'off';
    };
    const recordVerdictLabel = (record: RequestAuditRecord): string => {
        if (record.verdict === 'block') return t('records.verdictBlock');
        if (record.verdict === 'pass') return t('records.verdictPass');
        return t('records.verdictUnaudited');
    };
    const channelOptions: SearchableSelectOption[] = channels.map((channel) => ({
        value: String(channel.id),
        label: `#${channel.id} ${channel.name}${channel.enabled ? '' : t('decision.disabledSuffix')}`,
        keywords: `#${channel.id} ${channel.name} ${(channel.selected_models ?? []).join(' ')}`,
    }));
    const modelOptions: SearchableSelectOption[] = channelModels.map((model) => ({ value: model, label: model }));

    // 分段标签：三块内容各一个视图，数字放在标签里（同用户页「全部 12」）。
    const auditedKeys = keys.filter((apiKey) => apiKey.request_audit === true).length;
    const tabCount = 'ml-1 text-xs tabular-nums text-muted-foreground';
    const viewOptions: { value: RiskView; label: ReactNode }[] = [
        { value: 'rules', label: <>{t('rules.title')}<span className={tabCount}>{draft.rules.length}</span></> },
        { value: 'keys', label: <>{t('keys.tab')}<span className={tabCount}>{auditedKeys}</span></> },
        { value: 'records', label: <>{t('records.title')}<span className={tabCount}>{recordsTotal}</span></> },
    ];
    const viewDesc = view === 'rules' ? t('rules.desc') : view === 'keys' ? t('keys.desc') : t('records.desc');
    const openCreate = () => setEditing({ mode: 'create', rule: blankRequestAuditRule(draft.rules.length + 1) });
    const openEdit = (rule: RequestAuditRule) => setEditing({ mode: 'edit', rule });

    if (isLoading) {
        return (
            <div className="flex h-full items-center justify-center text-muted-foreground">
                <Loader2 className="size-5 animate-spin" />
            </div>
        );
    }

    return (
        <div className="h-full min-h-0 space-y-4 overflow-y-auto overscroll-contain rounded-t-3xl px-1 pb-24 md:pb-4">
            {/* ① 页头一句说明 */}
            <p className="px-1 text-sm leading-5 text-muted-foreground">{t('lead')}</p>

            {error ? (
                <p role="alert" className="rounded-xl border border-destructive/30 bg-destructive/5 px-3 py-2 text-sm text-destructive">
                    {t('invalidConfig', { error })}
                </p>
            ) : null}

            {/* ② 决策模型：顶部一小条，桌面一行内联控件；手机上排成「标题 + 开关 / 全宽渠道 / 全宽模型 / 阈值 + 日上限」 */}
            <section aria-label={t('decision.title')} className="flex flex-wrap items-center gap-x-3 gap-y-2 rounded-2xl border border-border bg-card px-3 py-2">
                <span className="inline-flex shrink-0 items-center gap-1 text-xs font-semibold max-sm:flex-1">
                    {t('decision.title')}
                    <HelpTip content={<>{t('decision.desc')} {t('decision.note')} {t('decision.pendingNote')}</>} />
                </span>
                <span className="flex shrink-0 items-center gap-1.5">
                    <Switch
                        checked={draft.enabled}
                        onCheckedChange={(enabled) => saveConfig({ ...draft, enabled }, enabled ? t('decision.masterOn') : t('decision.masterOff'))}
                        aria-label={t('decision.master')}
                    />
                    <span className="text-xs whitespace-nowrap text-muted-foreground">{t('decision.master')}</span>
                </span>
                <span aria-hidden className="hidden h-4 w-px shrink-0 bg-border sm:block" />
                <InlineField label={t('decision.channel')} tip={t('decision.channelTip')} className="max-sm:w-full">
                    <SearchableSelect
                        value={draft.channel_id > 0 ? String(draft.channel_id) : ''}
                        onValueChange={pickChannel}
                        options={channelOptions}
                        placeholder={t('decision.pickChannel')}
                        searchPlaceholder={t('decision.searchChannel')}
                        emptyText={t('decision.noChannel')}
                        className="h-8 min-w-0 text-xs max-sm:h-11 max-sm:flex-1 sm:w-40"
                    />
                </InlineField>
                <InlineField label={t('decision.model')} tip={`${t('decision.modelTip')} ${t('decision.modelHint')}`} className="max-sm:w-full">
                    <SearchableSelect
                        value={draft.model}
                        onValueChange={(model) => saveConfig({ ...draft, model })}
                        options={modelOptions}
                        placeholder={t('decision.pickModel')}
                        searchPlaceholder={t('decision.searchModel')}
                        emptyText={t('decision.noModel')}
                        className="h-8 min-w-0 text-xs max-sm:h-11 max-sm:flex-1 sm:w-40"
                        disabled={modelOptions.length === 0}
                    />
                </InlineField>
                <InlineField label={t('decision.threshold')} tip={t('decision.thresholdTip')}>
                    <span className="flex items-center gap-1">
                        <NumberField
                            value={draft.threshold}
                            max={1}
                            step={0.05}
                            ariaLabel={t('decision.threshold')}
                            className="h-8 w-16 px-2 text-right text-xs max-sm:h-11"
                            onCommit={(threshold) => saveConfig({ ...draft, threshold })}
                        />
                        <span className="text-[11px] whitespace-nowrap text-muted-foreground">{t('decision.thresholdUnit')}</span>
                    </span>
                </InlineField>
                <InlineField label={t('decision.dailyCap')} tip={t('decision.dailyCapTip')}>
                    <span className="flex items-center gap-1">
                        <NumberField
                            value={draft.daily_cap}
                            ariaLabel={t('decision.dailyCap')}
                            className="h-8 w-16 px-2 text-right text-xs max-sm:h-11"
                            onCommit={(daily_cap) => saveConfig({ ...draft, daily_cap })}
                        />
                        <span className="text-[11px] whitespace-nowrap text-muted-foreground">{t('decision.capUnit')}</span>
                    </span>
                </InlineField>
                {/* 试审查：接口还没有，禁用原因放进同一组可点的帮助（手机上 title 读不到） */}
                <span className="flex shrink-0 items-center gap-1 max-sm:ml-auto">
                    <button
                        type="button"
                        className={cn(btn, 'h-8 max-sm:h-11')}
                        disabled
                        title={t('decision.sampleTestUnavailable')}
                    >
                        <Activity className="size-4" />
                        {t('decision.sampleTest')}
                    </button>
                    <HelpTip content={t('decision.sampleTestUnavailable')} align="end" />
                </span>
            </section>

            {/* ③④⑤ 一张白卡：卡顶灰底分段标签（规则 / Key 审查 / 拦截记录），下一行是本视图的一句说明 */}
            <section className="rounded-3xl border border-border bg-card">
                <div className="border-b border-border/70">
                    <div className="flex flex-wrap items-center gap-2 px-3 pt-3 sm:px-4 sm:pt-4">
                        <Seg value={view} options={viewOptions} onChange={setView} className="max-w-full max-sm:w-full" itemClassName="max-sm:flex-1" />
                        <div className="min-w-0 flex-1" />
                        {view === 'rules' ? (
                            <button type="button" className={cn(btn, 'shrink-0 max-sm:h-11 max-sm:w-full')} onClick={openCreate}>
                                <Plus className="size-4" />
                                {t('rules.new')}
                            </button>
                        ) : null}
                        {view === 'keys' ? (
                            <div className="flex shrink-0 flex-wrap items-center gap-2 max-sm:w-full">
                                <span className="text-xs text-muted-foreground">{t('keys.selected', { n: selected.size })}</span>
                                <button type="button" className={cn(btn, 'max-sm:h-11 max-sm:flex-1')} disabled={selected.size === 0} onClick={() => void batchAudit(true)}>
                                    <CircleCheck className="size-4" />
                                    {t('keys.batchOn')}
                                </button>
                                <button type="button" className={cn(btn, 'max-sm:h-11 max-sm:flex-1')} disabled={selected.size === 0} onClick={() => void batchAudit(false)}>
                                    <Ban className="size-4" />
                                    {t('keys.batchOff')}
                                </button>
                            </div>
                        ) : null}
                    </div>
                    <p className="px-3 pt-2 pb-3 text-xs leading-5 text-muted-foreground sm:px-4">{viewDesc}</p>
                </div>

                {view === 'rules' ? (draft.rules.length === 0 ? (
                    <div className="px-3 py-12 text-center text-sm text-muted-foreground">{t('rules.empty')}</div>
                ) : (
                    <>
                        {/* 桌面：通栏表 */}
                        <div className="hidden w-full overflow-x-auto md:block">
                            <table className="w-full min-w-[42rem] text-sm">
                                <thead>
                                    <tr className="border-b border-border/70">
                                        <th className={th}>{t('rules.colRule')}</th>
                                        <th className={cn(th, 'w-[96px]')}>{t('rules.colAction')}</th>
                                        <th className={cn(th, 'w-[88px]')}>{t('rules.colThreshold')}</th>
                                        <th className={cn(th, 'w-[72px]')}>{t('rules.colEnabled')}</th>
                                        <th className={cn(th, 'w-[112px] text-right')}>{t('rules.colHits')}</th>
                                        <th className={cn(th, 'w-[56px]')}><span className="sr-only">{t('rules.colEdit')}</span></th>
                                    </tr>
                                </thead>
                                <tbody>
                                    {draft.rules.map((rule) => (
                                        <tr
                                            key={rule.id}
                                            tabIndex={0}
                                            aria-label={t('rules.editRule', { name: rule.name || rule.id })}
                                            onClick={() => openEdit(rule)}
                                            onKeyDown={(event) => {
                                                if (event.key === 'Enter' || event.key === ' ') {
                                                    event.preventDefault();
                                                    openEdit(rule);
                                                }
                                            }}
                                            className="cursor-pointer border-b border-border/70 transition-colors last:border-b-0 hover:bg-muted/30 focus-visible:bg-muted/30 focus-visible:outline-none"
                                        >
                                            <td className={cn(td, 'max-w-0')}>
                                                <div className="truncate text-sm font-medium">{rule.name || rule.id}</div>
                                                <div className="truncate text-xs text-muted-foreground">{rule.instructions}</div>
                                            </td>
                                            <td className={td}>
                                                <Pill tone={rule.action === 'warn' ? 'warn' : 'bad'}>{rule.action === 'warn' ? t('rules.warn') : t('rules.block')}</Pill>
                                            </td>
                                            <td className={cn(td, 'tabular-nums')}>{rule.threshold.toFixed(2)}</td>
                                            <td className={td} onClick={(event) => event.stopPropagation()}>
                                                <Switch
                                                    checked={rule.enabled}
                                                    onCheckedChange={(enabled) => toggleRule(rule, enabled)}
                                                    aria-label={`${rule.enabled ? t('rules.turnOff') : t('rules.turnOn')} ${rule.name || rule.id}`}
                                                />
                                            </td>
                                            <td className={cn(td, 'text-right text-xs text-muted-foreground')} title={t('rules.hitsUnavailable')}>—</td>
                                            <td className={cn(td, 'text-right')} onClick={(event) => event.stopPropagation()}>
                                                <button
                                                    type="button"
                                                    onClick={() => openEdit(rule)}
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
                        {/* 手机：一条规则一张卡，动作 / 阈值是摘要，开关和编辑在可见区 */}
                        <div className="space-y-2.5 p-3 md:hidden">
                            {draft.rules.map((rule) => (
                                <div key={rule.id} data-audit-rule-card={rule.id} className="rounded-2xl border border-border px-3 py-2.5">
                                    <div className="flex min-w-0 items-center gap-2">
                                        <span className="min-w-0 flex-1 truncate text-sm font-medium">{rule.name || rule.id}</span>
                                        <span className="shrink-0">
                                            <Pill tone={rule.action === 'warn' ? 'warn' : 'bad'}>{rule.action === 'warn' ? t('rules.warn') : t('rules.block')}</Pill>
                                        </span>
                                    </div>
                                    <p className="mt-1 line-clamp-2 text-xs leading-5 text-muted-foreground">{rule.instructions}</p>
                                    <div className="mt-2 flex items-center gap-2">
                                        <span className="min-w-0 flex-1 text-xs text-muted-foreground tabular-nums">
                                            {t('rules.colThreshold')} {rule.threshold.toFixed(2)}
                                            <span className="mx-1" aria-hidden>·</span>
                                            {t('rules.colHits')} <span title={t('rules.hitsUnavailable')}>—</span>
                                        </span>
                                        <label className="flex min-h-11 shrink-0 items-center" onClick={(event) => event.stopPropagation()}>
                                            <Switch
                                                checked={rule.enabled}
                                                onCheckedChange={(enabled) => toggleRule(rule, enabled)}
                                                aria-label={`${rule.enabled ? t('rules.turnOff') : t('rules.turnOn')} ${rule.name || rule.id}`}
                                            />
                                        </label>
                                        <button
                                            type="button"
                                            onClick={() => openEdit(rule)}
                                            aria-label={t('rules.editRule', { name: rule.name || rule.id })}
                                            className={cn(btn, 'h-11 shrink-0 px-2.5')}
                                        >
                                            {t('rules.colEdit')}
                                            <ChevronRight className="size-4" />
                                        </button>
                                    </div>
                                </div>
                            ))}
                        </div>
                    </>
                )) : null}

                {view === 'keys' ? (
                    keysLoading ? (
                        <div className="flex justify-center py-12 text-muted-foreground"><Loader2 className="size-5 animate-spin" /></div>
                    ) : (
                        <KeyAuditTable
                            keys={keys}
                            selected={selected}
                            onSelect={toggleOne}
                            onSelectPage={togglePage}
                            onAudit={auditKey}
                            onThreshold={auditThreshold}
                            pendingKeyId={pendingKeyId}
                        />
                    )
                ) : null}

                {/* 拦截记录：GET /api/v1/request-audit/records（next-1129 第 5 件补完） */}
                {view === 'records' ? (recordsQuery.isLoading ? (
                    <div className="flex justify-center py-12 text-muted-foreground"><Loader2 className="size-5 animate-spin" /></div>
                ) : recordsQuery.isError ? (
                    <div className="px-3 py-12 text-center text-sm text-destructive">
                        {t('records.loadFailed', { error: (recordsQuery.error as { message?: string } | null)?.message ?? '' })}
                    </div>
                ) : records.length === 0 ? (
                    <div className="px-3 py-12 text-center">
                        <ShieldCheck className="mx-auto size-6 text-muted-foreground/60" />
                        <p className="mt-2 text-sm text-muted-foreground">{t('records.empty')}</p>
                        <p className="mx-auto mt-1 max-w-xl text-xs leading-5 text-muted-foreground/80">{t('records.hint')}</p>
                    </div>
                ) : (
                    <>
                        {/* 桌面：通栏表，原文在当前条下面展开 */}
                        <div className="hidden w-full overflow-x-auto md:block">
                            <table className="w-full min-w-[44rem] text-sm">
                                <thead>
                                    <tr className="border-b border-border/70">
                                        <th className={cn(th, 'w-[152px]')}>{t('records.colTime')}</th>
                                        <th className={cn(th, 'w-[168px]')}>{t('records.colKey')}</th>
                                        <th className={th}>{t('records.colRules')}</th>
                                        <th className={cn(th, 'w-[72px] text-right')}>{t('records.colScore')}</th>
                                        <th className={cn(th, 'w-[88px] text-right')}>{t('records.colSample')}</th>
                                    </tr>
                                </thead>
                                <tbody>
                                    {records.map((record) => {
                                        const expanded = expandedRecords.has(record.id);
                                        const sample = record.sample_text ?? '';
                                        // 拦截记录分层保留（方案 A）：原文过 30 天就清空留行，所以拦截行的原文
                                        // 可能是空串——展开区显示「原文已过保留期」；放行/未审查的行从来没有
                                        // 原文，仍然显示「—」。
                                        const expandable = sample !== '' || record.verdict === 'block';
                                        return (
                                            <Fragment key={record.id}>
                                                <tr className="border-b border-border/70 last:border-b-0">
                                                    <td className={cn(td, 'whitespace-nowrap')}>
                                                        <div className="text-xs tabular-nums text-muted-foreground">{formatRecordTime(record.created_at)}</div>
                                                        <Pill tone={recordVerdictTone(record)} className="mt-1">{recordVerdictLabel(record)}</Pill>
                                                    </td>
                                                    <td className={cn(td, 'max-w-0')}>
                                                        <div className="truncate text-sm">{recordKeyLabel(record.api_key_id)}</div>
                                                        <div className="truncate text-[11px] text-muted-foreground">#{record.api_key_id}</div>
                                                    </td>
                                                    <td className={cn(td, 'max-w-0')}>
                                                        <div className="truncate text-xs" title={formatRulesHit(record.rules_hit)}>{formatRulesHit(record.rules_hit)}</div>
                                                        {record.reason ? <div className="truncate text-[11px] text-muted-foreground" title={record.reason}>{record.reason}</div> : null}
                                                    </td>
                                                    <td className={cn(td, 'text-right tabular-nums')}>{formatScore(record.max_score)}</td>
                                                    <td className={cn(td, 'text-right')}>
                                                        {expandable ? (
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
                                                </tr>
                                                {expanded && expandable ? (
                                                    <tr className="border-b border-border/70 last:border-b-0">
                                                        <td colSpan={5} className="bg-muted/20 px-3 py-3">
                                                            {sample ? (
                                                                <pre className="max-h-64 overflow-auto rounded-lg border border-border/60 bg-background p-3 text-xs leading-5 whitespace-pre-wrap break-words text-foreground [overflow-wrap:anywhere]">{sample}</pre>
                                                            ) : (
                                                                <p className="text-xs text-muted-foreground">{t('records.textExpired')}</p>
                                                            )}
                                                        </td>
                                                    </tr>
                                                ) : null}
                                            </Fragment>
                                        );
                                    })}
                                </tbody>
                            </table>
                        </div>
                        {/* 手机：一条记录一张卡（第一行时间 / 结论，随后 Key、规则、分数，展开按钮明确可点） */}
                        <div className="space-y-2.5 p-3 md:hidden">
                            {records.map((record) => {
                                const expanded = expandedRecords.has(record.id);
                                const sample = record.sample_text ?? '';
                                const expandable = sample !== '' || record.verdict === 'block';
                                return (
                                    <div key={record.id} data-audit-record-card={record.id} className="rounded-2xl border border-border px-3 py-2.5">
                                        <div className="flex min-w-0 flex-wrap items-center gap-2">
                                            <span className="min-w-0 text-xs tabular-nums text-muted-foreground">{formatRecordTime(record.created_at)}</span>
                                            <Pill tone={recordVerdictTone(record)}>{recordVerdictLabel(record)}</Pill>
                                            <span className="ml-auto shrink-0">
                                                {expandable ? (
                                                    <button
                                                        type="button"
                                                        className={cn(btn, 'h-11 px-2.5 text-xs')}
                                                        aria-expanded={expanded}
                                                        aria-label={expanded ? t('records.collapse') : t('records.expand')}
                                                        onClick={() => toggleRecord(record.id)}
                                                    >
                                                        {expanded ? t('records.collapse') : t('records.expand')}
                                                    </button>
                                                ) : (
                                                    <span className="text-xs text-muted-foreground" title={t('records.noSampleTip')}>{t('records.noSample')}</span>
                                                )}
                                            </span>
                                        </div>
                                        <div className="mt-1.5 flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-muted-foreground">
                                            <span className="min-w-0 truncate">
                                                {t('records.colKey')} {recordKeyLabel(record.api_key_id)}
                                                <span className="ml-1 text-[11px]">#{record.api_key_id}</span>
                                            </span>
                                            <span aria-hidden>·</span>
                                            <span className="min-w-0 break-words">
                                                {t('records.colRules')} {formatRulesHit(record.rules_hit)}
                                            </span>
                                            <span aria-hidden>·</span>
                                            <span className="shrink-0 tabular-nums">{t('records.colScore')} {formatScore(record.max_score)}</span>
                                        </div>
                                        {record.reason ? <p className="mt-1 line-clamp-2 text-[11px] leading-5 text-muted-foreground">{record.reason}</p> : null}
                                        {expanded && expandable ? (
                                            sample ? (
                                                <pre className="mt-2 max-h-64 overflow-auto rounded-lg border border-border/60 bg-background p-3 text-xs leading-5 whitespace-pre-wrap break-words text-foreground [overflow-wrap:anywhere]">{sample}</pre>
                                            ) : (
                                                <p className="mt-2 text-xs text-muted-foreground">{t('records.textExpired')}</p>
                                            )
                                        ) : null}
                                    </div>
                                );
                            })}
                        </div>
                    </>
                )) : null}

                {/* 卡底一行：本视图的一句话 + 需要的翻页（拦截记录用用户页同款 Pager） */}
                {view === 'rules' ? (
                    <div className="flex flex-wrap items-center gap-2 border-t border-border/70 px-4 py-2.5 text-xs text-muted-foreground">
                        <span>{t('rules.footer', { n: draft.rules.length, on: enabledRules })}</span>
                        <span className="ml-auto flex min-w-0 items-center gap-1">
                            {t('rules.footerHint')}
                            <HelpTip content={t('rules.footerTip')} align="end" />
                        </span>
                    </div>
                ) : null}
                {view === 'keys' ? (
                    <div className="flex flex-wrap items-center gap-2 border-t border-border/70 px-4 py-2.5 text-xs text-muted-foreground">
                        <KeyAuditSummary keys={keys} />
                    </div>
                ) : null}
                {view === 'records' ? (
                    <Pager
                        size={REQUEST_AUDIT_RECORD_PAGE_SIZE}
                        page={recordsPage}
                        pages={recordsTotalPages}
                        total={recordsTotal}
                        onPage={setRecordsPage}
                        summary={t('records.total', { n: recordsTotal })}
                    />
                ) : null}
            </section>

            {/* ⑥ 审查费用：主卡下一行内联统计，不成卡（后端还没有按天聚合接口，数字先留「—」） */}
            <div className="flex flex-wrap items-center gap-x-3 gap-y-1 px-1 text-xs text-muted-foreground">
                <span className="inline-flex items-center gap-1 font-semibold text-foreground">
                    {t('cost.title')}
                    <HelpTip content={<>{t('cost.desc')} {t('cost.hint')} {t('cost.costSub')}</>} />
                </span>
                {[
                    { label: t('cost.calls'), sub: t('cost.callsSub') },
                    { label: t('cost.cost'), sub: t('cost.costSub') },
                    { label: t('cost.cost7d'), sub: t('cost.cost7dSub') },
                    { label: t('cost.per1k'), sub: t('cost.per1kSub') },
                ].map((item) => (
                    <span key={item.label} title={item.sub} className="inline-flex items-baseline gap-1 whitespace-nowrap">
                        {item.label}
                        <b className="text-sm font-semibold tabular-nums text-foreground">—</b>
                    </span>
                ))}
                <span className="ml-auto max-sm:w-full">{t('cost.retention', { text: retention.text, row: retention.row })}</span>
            </div>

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
