'use client';

import { Fragment, useMemo, useState, type ReactNode } from 'react';
import { Activity, Ban, ChevronLeft, ChevronRight, CircleCheck, Loader2, Plus, ShieldCheck } from 'lucide-react';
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
import { HelpTip, Pill, btn, btnPrimary } from '@/components/modules/user/components/ui-bits';
import { cn } from '@/lib/utils';
import { KeyAuditSummary, KeyAuditTable } from './key-audit-table';
import { RuleDialog } from './rule-dialog';

// 风控审查页（稿 05）：管控组新增的一页，和提示词 / 检测 / 日志并列。
// 五块：① 决策模型（渠道 + 模型 + 默认阈值 + 每天上限，总开关）
//      ② 规则表（行点击弹居中弹窗编辑，结构同错误规则表单）
//      ③ 哪些 Key 开了审查（勾选 + 开关 + 阈值覆盖 + 批量）
//      ④ 拦截记录（GET /api/v1/request-audit/records，next-1129 第 5 件补完）
//      ⑤ 审查费用（统计卡 + 按天表的壳，数字等聚合接口）
// 数据来源：request_audit 设置（/setting/list + /setting/set）、api key 列表（/apikey/list）、
// 审查记录（/request-audit/records）。写 Key 的开关/阈值走 /apikey/update（整行体，见 apiKeyAuditBody）。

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
                        <Field label={t('decision.channel')} tip={t('decision.channelTip')}>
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
                        <Field label={t('decision.model')} tip={t('decision.modelTip')} hint={t('decision.modelHint')}>
                            <SearchableSelect
                                value={draft.model}
                                onValueChange={(model) => saveConfig({ ...draft, model })}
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
                                    value={draft.threshold}
                                    max={1}
                                    step={0.05}
                                    ariaLabel={t('decision.threshold')}
                                    onCommit={(threshold) => saveConfig({ ...draft, threshold })}
                                />
                                <span className="shrink-0 text-xs text-muted-foreground">{t('decision.thresholdUnit')}</span>
                            </div>
                        </Field>
                        <Field label={t('decision.dailyCap')} tip={t('decision.dailyCapTip')}>
                            <div className="flex items-center gap-2">
                                <NumberField
                                    value={draft.daily_cap}
                                    ariaLabel={t('decision.dailyCap')}
                                    onCommit={(daily_cap) => saveConfig({ ...draft, daily_cap })}
                                />
                                <span className="shrink-0 text-xs text-muted-foreground">{t('decision.capUnit')}</span>
                            </div>
                        </Field>
                    </div>
                    <p className="mt-3 text-[11px] leading-5 text-muted-foreground">{t('decision.note')}</p>
                    <p className="text-[11px] leading-5 text-muted-foreground">{t('decision.pendingNote')}</p>
                </div>
            </Card>

            {/* ③ 规则表 */}
            <Card
                title={t('rules.title')}
                desc={t('rules.desc')}
                actions={(
                    <button type="button" className={cn(btnPrimary, 'h-8')} onClick={() => setEditing({ mode: 'create', rule: blankRequestAuditRule(draft.rules.length + 1) })}>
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

            {/* ④ 哪些 Key 开了审查 */}
            <Card
                title={t('keys.title')}
                desc={t('keys.desc')}
                actions={(
                    <div className="flex shrink-0 items-center gap-2">
                        <span className="text-xs text-muted-foreground">{t('keys.selected', { n: selected.size })}</span>
                        <button type="button" className={cn(btn, 'h-8')} disabled={selected.size === 0} onClick={() => void batchAudit(true)}>
                            <CircleCheck className="size-4" />
                            {t('keys.batchOn')}
                        </button>
                        <button type="button" className={cn(btn, 'h-8')} disabled={selected.size === 0} onClick={() => void batchAudit(false)}>
                            <Ban className="size-4" />
                            {t('keys.batchOff')}
                        </button>
                    </div>
                )}
                footer={<KeyAuditSummary keys={keys} />}
            >
                {keysLoading ? (
                    <div className="flex justify-center py-10 text-muted-foreground"><Loader2 className="size-5 animate-spin" /></div>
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
                )}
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
                                <th className="w-[88px] py-2 pl-2 pr-4 text-right font-medium sm:pr-5">{t('records.colSample')}</th>
                            </tr>
                        </thead>
                        <tbody>
                            {recordsQuery.isLoading ? (
                                <tr>
                                    <td colSpan={5} className="px-4 py-10 text-center text-muted-foreground sm:px-5">
                                        <Loader2 className="mx-auto size-5 animate-spin" />
                                    </td>
                                </tr>
                            ) : recordsQuery.isError ? (
                                <tr>
                                    <td colSpan={5} className="px-4 py-10 text-center text-sm text-destructive sm:px-5">
                                        {t('records.loadFailed', { error: (recordsQuery.error as { message?: string } | null)?.message ?? '' })}
                                    </td>
                                </tr>
                            ) : records.length === 0 ? (
                                <tr>
                                    <td colSpan={5} className="px-4 py-10 text-center sm:px-5">
                                        <ShieldCheck className="mx-auto size-6 text-muted-foreground/60" />
                                        <p className="mt-2 text-sm text-muted-foreground">{t('records.empty')}</p>
                                        <p className="mx-auto mt-1 max-w-xl text-xs leading-5 text-muted-foreground/80">{t('records.hint')}</p>
                                    </td>
                                </tr>
                            ) : records.map((record) => {
                                const expanded = expandedRecords.has(record.id);
                                const sample = record.sample_text ?? '';
                                // 拦截记录分层保留（方案 A）：原文过 30 天就清空留行，所以拦截行的原文
                                // 可能是空串——展开区显示「原文已过保留期」；放行/未审查的行从来没有
                                // 原文，仍然显示「—」。
                                const expandable = sample !== '' || record.verdict === 'block';
                                return (
                                    <Fragment key={record.id}>
                                        <tr className="border-b border-border/50 align-top last:border-b-0">
                                            <td className="py-3 pl-4 pr-2 whitespace-nowrap sm:pl-5">
                                                <div className="text-xs tabular-nums text-muted-foreground">{formatRecordTime(record.created_at)}</div>
                                                <Pill tone={recordVerdictTone(record)} className="mt-1">{recordVerdictLabel(record)}</Pill>
                                            </td>
                                            <td className="max-w-0 px-2 py-3">
                                                <div className="truncate text-sm">{recordKeyLabel(record.api_key_id)}</div>
                                                <div className="truncate text-[11px] text-muted-foreground">#{record.api_key_id}</div>
                                            </td>
                                            <td className="max-w-0 px-2 py-3">
                                                <div className="truncate text-xs" title={formatRulesHit(record.rules_hit)}>{formatRulesHit(record.rules_hit)}</div>
                                                {record.reason ? <div className="truncate text-[11px] text-muted-foreground" title={record.reason}>{record.reason}</div> : null}
                                            </td>
                                            <td className="px-2 py-3 text-right text-sm tabular-nums">{formatScore(record.max_score)}</td>
                                            <td className="py-3 pl-2 pr-4 text-right sm:pr-5">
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
                                            <tr className="border-b border-border/50 last:border-b-0">
                                                <td colSpan={5} className="bg-muted/20 px-4 py-3 sm:px-5">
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
            </Card>

            {/* ⑥ 审查费用：还没有按天/按 Key 聚合接口，统计卡与按天表先留空态（不编数字） */}
            <Card title={t('cost.title')} desc={t('cost.desc')} footer={<span>{t('cost.hint')}</span>}>
                <div className="px-4 py-4 sm:px-5">
                    <div className="grid grid-cols-2 gap-2 lg:grid-cols-4">
                        {[
                            { label: t('cost.calls'), sub: t('cost.callsSub') },
                            { label: t('cost.cost'), sub: t('cost.costSub') },
                            { label: t('cost.cost7d'), sub: t('cost.cost7dSub') },
                            { label: t('cost.per1k'), sub: t('cost.per1kSub') },
                        ].map((item) => (
                            <div key={item.label} className="rounded-2xl border border-border/70 bg-muted/20 px-3.5 py-3">
                                <div className="text-xs text-muted-foreground">{item.label}</div>
                                <div className="mt-0.5 text-xl font-semibold tabular-nums">—</div>
                                <div className="text-[11px] text-muted-foreground">{item.sub}</div>
                            </div>
                        ))}
                    </div>
                    <p className="mt-2 text-[11px] leading-5 text-muted-foreground">
                        {t('cost.retention', { text: retention.text, row: retention.row })}
                    </p>
                </div>
                <div className="w-full overflow-x-auto">
                    <table className="w-full min-w-[36rem] text-sm">
                        <thead>
                            <tr className="border-y border-border/60 text-left text-xs text-muted-foreground">
                                <th className="py-2 pl-4 pr-2 font-medium sm:pl-5">{t('cost.colDate')}</th>
                                <th className="w-[120px] px-2 py-2 text-right font-medium">{t('cost.colCalls')}</th>
                                <th className="w-[140px] px-2 py-2 text-right font-medium">{t('cost.colInput')}</th>
                                <th className="w-[140px] px-2 py-2 text-right font-medium">{t('cost.colOutput')}</th>
                                <th className="w-[120px] px-2 py-2 text-right font-medium">{t('cost.colCost')}</th>
                                <th className="w-[120px] py-2 pl-2 pr-4 text-right font-medium sm:pr-5">{t('cost.colVerdict')}</th>
                            </tr>
                        </thead>
                        <tbody>
                            <tr>
                                <td colSpan={6} className="px-4 py-10 text-center text-sm text-muted-foreground sm:px-5">{t('cost.empty')}</td>
                            </tr>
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
