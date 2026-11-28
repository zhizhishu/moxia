'use client';

import { useMemo, useState, type ReactNode } from 'react';
import { Activity, Ban, ChevronRight, CircleCheck, Loader2, Plus, ShieldCheck } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { useAPIKeyList, useUpdateAPIKey, type APIKey } from '@/api/endpoints/apikey';
import { useChannelList } from '@/api/endpoints/channel';
import { useSetSetting } from '@/api/endpoints/setting';
import {
    REQUEST_AUDIT_SETTING_KEY,
    apiKeyAuditBody,
    blankRequestAuditRule,
    serializeRequestAuditConfig,
    useRequestAuditSetting,
    type RequestAuditConfig,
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
//      ④ 拦截记录（后端还没有查询接口：空态 + 一句说明）
//      ⑤ 审查费用（同上：统计卡 + 按天表的壳，数字等接口）
// 数据来源：request_audit 设置（/setting/list + /setting/set）与 api key 列表（/apikey/list），
// 写 Key 的开关/阈值走 /apikey/update（整行体，见 apiKeyAuditBody）。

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

            {/* ⑤ 拦截记录：后端没有查询接口，先空态 + 说明（形状写在 api/endpoints/request-audit.ts） */}
            <Card title={t('records.title')} desc={t('records.desc')}>
                <div className="flex flex-col items-center gap-2 px-4 py-10 text-center sm:px-5">
                    <ShieldCheck className="size-6 text-muted-foreground/60" />
                    <p className="text-sm text-muted-foreground">{t('records.empty')}</p>
                    <p className="max-w-xl text-xs leading-5 text-muted-foreground/80">{t('records.hint')}</p>
                </div>
            </Card>

            {/* ⑥ 审查费用：同上，统计卡与按天表的壳先摆好 */}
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
