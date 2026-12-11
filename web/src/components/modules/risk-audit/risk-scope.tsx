'use client';

import { useMemo, useState } from 'react';
import { useTranslations } from 'next-intl';
import { X } from 'lucide-react';
import { Seg } from '@/components/modules/user/components/ui-bits';
import { SearchableSelect } from '@/components/ui/searchable-select';
import type { RequestAuditConfig } from '@/api/endpoints/request-audit';
import { cn } from '@/lib/utils';
import { ChannelMultiSelect, type ChannelMultiSelectOption } from './channel-multiselect';
import { ScopePlanMatrix } from './scope-plan-matrix';
import {
    addScopeTarget, channelLabel, orderedComboChannels, parseScopeIDs, planLabel, refExcluded, refLabel, scopeExcludeTargets,
    scopeFullyExcluded, scopePreviewText, scopeRefs, scopeTargets, showsExcludePriority, toggleScopeTarget,
    withScopeExcludeTargets, withScopeTargets, type ScopeLookups, type ScopeRef, type ScopeTargets,
} from './scope-draft';
import { normalizePresetLocale, type PresetLocale } from './rule-presets';
import { Card, CardBody, Disclosure, Field, halfFieldGridCls } from './risk-fields';

import type { useRiskAuditPage } from './use-risk-audit-page';
type RiskAuditState = ReturnType<typeof useRiskAuditPage>;

// ② 审查范围卡：三段（暂停审查 / 全部请求 / 自定义范围）+ 左右两栏（要查谁 / 不查谁）。
//
// 口径：包含决定「哪些请求在发往上游前要审」，排除永远优先；三组目标都用「类型·真实名称/ID」显示，
// 药丸整颗就是移除按钮（手机 ≥44×44），底部一行实时人话摘要列出**具体**包含项与排除项，
// 并单独说明「全部被排除（不会生效）」「包含与排除冲突时排除优先」两种情形。
// 所有改动走 saveScope：范围没配齐时留在草稿里并说明原因（卡底部预览的永远是草稿）。
// 「暂停审查」必须真的暂停：切到 off 时同一次保存里连总开关一起关掉，不能被 scopeOff 闸门
// 拦成「只有草稿、线上还在审」；之后再选范围也不擅自把总开关打开，交给用户自己开。
// 折叠口径：范围已配齐（启用 + 有范围 + 没被全排除）时默认收起，头部一行就是人话预览；
// 未启用/未配齐时默认展开，别让人对着一张写着「还没配好」的折叠卡猜。

/** 两栏精细配置的折叠标题：locale JSON 本轮锁定，按页面语言给三种写法（不新增词条键）。 */
const SCOPE_COPY: Record<PresetLocale, { advanced: string }> = {
    zh_hans: { advanced: '高级精准配置（整方案 / 整渠道 / 排除项）' },
    zh_hant: { advanced: '進階精準設定（整方案 / 整渠道 / 排除項）' },
    en: { advanced: 'Advanced targeting (plans / channels / exclusions)' },
};

const INCLUDED_CHIP = 'border-transparent bg-primary/15 text-primary';
const EXCLUDED_CHIP = 'border-transparent bg-amber-500/15 text-amber-700 dark:text-amber-400';

function ScopeChip({ label, tone, removeLabel, onRemove }: {
    label: string;
    tone: 'included' | 'excluded';
    removeLabel: string;
    onRemove: () => void;
}) {
    return (
        <button
            type="button"
            aria-label={removeLabel}
            title={removeLabel}
            onClick={onRemove}
            className={cn(
                'inline-flex min-h-8 min-w-0 max-w-full items-center gap-1 rounded-full border border-raised-border bg-raised px-2 py-1 text-xs font-medium text-foreground shadow-raised transition-[color,background-color,transform] duration-150 hover:bg-muted active:scale-[0.97] motion-reduce:active:scale-100 focus-visible:ring-2 focus-visible:ring-ring max-sm:min-h-11',
                tone === 'excluded' && 'text-amber-700 dark:text-amber-400',
            )}
        >
            <span className={cn('shrink-0 tabular-nums', tone === 'included' ? 'text-primary' : 'text-amber-700 dark:text-amber-400')} aria-hidden="true">{tone === 'included' ? '+' : '−'}</span>
            <span className="min-w-0 truncate" title={label}>{label}</span>
            <X className="size-3 shrink-0 opacity-70" aria-hidden="true" />
        </button>
    );
}

/** 一侧（要查谁 / 不查谁）：整方案多选 + 整渠道多选 + 指定方案渠道行 + 已选标签。 */
function ScopeSide({ tone, title, caption, targets, onChange, options, lookups, excluded, divided = false, className }: {
    tone: 'included' | 'excluded';
    title: string;
    caption: string;
    targets: ScopeTargets;
    onChange: (next: ScopeTargets) => void;
    options: { plans: ChannelMultiSelectOption[]; channels: ChannelMultiSelectOption[] };
    lookups: ScopeLookups;
    /** 同时被排除覆盖的项：药丸上标「已排除」（整方案 / 整渠道 / 同名 pair 任一命中都算）。 */
    excluded: ScopeTargets | null;
    /** 与左侧一栏同排时用一条暖发丝分隔（两侧已在 D3 区块里，不再套框）。 */
    divided?: boolean;
    className?: string;
}) {
    const t = useTranslations('riskAudit');
    const [comboPlan, setComboPlan] = useState(0);
    const refs = scopeRefs(targets);
    const summary = (n: number) => t('decision.scopeSelected', { n });
    const label = (ref: ScopeRef) => refLabel(t, ref, lookups);
    const comboSources = useMemo(() => {
        const plan = (lookups.plans ?? []).find((item) => item.id === comboPlan);
        // 已选的 pair 不再出现在候选里：选择器只能添加，删除一律走药丸。
        const taken = new Set(targets.plan_channels.filter((pair) => pair.plan_id === comboPlan).map((pair) => pair.channel_id));
        return orderedComboChannels(lookups.channels ?? [], plan).filter((channel) => !taken.has(channel.id));
    }, [lookups, comboPlan, targets.plan_channels]);

    return (
        <section className={cn(
            'min-w-0 max-w-full',
            divided && 'border-t border-hairline pt-4 md:border-l md:border-t-0 md:pl-4 md:pt-0',
            className,
        )}>
            <div className="flex min-w-0 max-w-full items-start gap-2">
                <span
                    aria-hidden="true"
                    className={cn(
                        'inline-flex size-6 shrink-0 items-center justify-center rounded-full text-sm font-semibold leading-none',
                        tone === 'included' ? INCLUDED_CHIP : EXCLUDED_CHIP,
                    )}
                >
                    {tone === 'included' ? '+' : '−'}
                </span>
                <div className="min-w-0 flex-1">
                    <h4 className={cn('min-w-0 text-sm font-semibold leading-6', tone === 'included' ? 'text-primary' : 'text-amber-700 dark:text-amber-400')}>{title}</h4>
                    <p className="min-w-0 max-w-full break-words text-[11px] leading-5 text-muted-foreground">{caption}</p>
                </div>
            </div>
            <div className={cn(halfFieldGridCls, 'mt-4')}>
                <Field label={t('scope.planTitle')}>
                    <ChannelMultiSelect
                        value={targets.plan_ids.map(String)}
                        onChange={(next) => onChange({ ...targets, plan_ids: parseScopeIDs(next) })}
                        options={options.plans}
                        ariaLabel={t('scope.planTitle')}
                        placeholder={t('scope.pickPlan')}
                        searchPlaceholder={t('scope.searchPlan')}
                        emptyText={t('scope.noPlan')}
                        summary={summary}
                        className="h-9 w-full"
                    />
                </Field>
                <Field label={t('scope.channelTitle')}>
                    <ChannelMultiSelect
                        value={targets.channel_ids.map(String)}
                        onChange={(next) => onChange({ ...targets, channel_ids: parseScopeIDs(next) })}
                        options={options.channels}
                        ariaLabel={t('scope.channelTitle')}
                        placeholder={tone === 'included' ? t('decision.scopePickChannels') : t('decision.pickChannel')}
                        searchPlaceholder={t('decision.scopeSearchChannel')}
                        emptyText={t('decision.scopeNoChannel')}
                        summary={summary}
                        className="h-9 w-full"
                    />
                </Field>
            </div>
            {/* 方案内渠道：先选一个方案，再从真实渠道里挑（同方案成员优先，不预展开、不做笛卡尔积）。 */}
            <Disclosure
                className="mt-4 bg-raised"
                title={t('scope.comboTitle')}
                summary={targets.plan_channels.length > 0 ? String(targets.plan_channels.length) : undefined}
            >
                <div className={halfFieldGridCls}>
                    <Field label={t('scope.planTitle')}>
                        <SearchableSelect
                            value={comboPlan > 0 ? String(comboPlan) : ''}
                            onValueChange={(value) => setComboPlan(Number(value) || 0)}
                            options={(lookups.plans ?? []).map((plan) => ({ value: String(plan.id), label: planLabel(plan.id, lookups.plans) }))}
                            placeholder={t('scope.pickPlan')}
                            searchPlaceholder={t('scope.searchPlan')}
                            emptyText={t('scope.noPlan')}
                            className="h-9 w-full"
                        />
                    </Field>
                    <Field label={t('scope.channelTitle')}>
                        <SearchableSelect
                            value=""
                            onValueChange={(value) => {
                                const channelID = Number(value) || 0;
                                if (comboPlan <= 0 || channelID <= 0) return;
                                // 只加不减：同一个 pair 再选一次不改变任何东西（删除只走药丸）。
                                onChange(addScopeTarget(targets, { kind: 'combo', id: channelID, plan_id: comboPlan, channel_id: channelID }));
                            }}
                            options={comboSources.map((channel) => ({ value: String(channel.id), label: channelLabel(channel.id, lookups.channels) }))}
                            placeholder={comboPlan > 0 ? t('scope.pickChannelInPlan') : t('scope.pickPlanFirst')}
                            searchPlaceholder={t('decision.scopeSearchChannel')}
                            emptyText={t('decision.scopeNoChannel')}
                            className="h-9 w-full"
                            disabled={comboPlan <= 0}
                        />
                    </Field>
                </div>
            </Disclosure>
            <div className="mt-4 flex min-w-0 max-w-full flex-wrap items-center gap-2">
                {refs.length === 0 ? (
                    <span className="min-w-0 max-w-full break-words text-[11px] leading-5 text-muted-foreground">{t('scope.groupEmpty')}</span>
                ) : refs.map((ref) => (
                    <ScopeChip
                        key={`${ref.kind}-${ref.plan_id ?? 0}-${ref.id}`}
                        tone={tone}
                        label={excluded && refExcluded(ref, excluded) ? `${label(ref)} · ${t('scope.excludeTag')}` : label(ref)}
                        removeLabel={t('scope.remove', { name: label(ref) })}
                        onRemove={() => onChange(toggleScopeTarget(targets, ref))}
                    />
                ))}
            </div>
        </section>
    );
}

export function RiskScope({ state }: { state: RiskAuditState }) {
    const t = useTranslations('riskAudit');
    const { draft, saveScope, channels, plans } = state;
    const includes = scopeTargets(draft);
    const excludes = scopeExcludeTargets(draft);
    const lookups = useMemo<ScopeLookups>(() => ({ plans, channels }), [plans, channels]);
    const options = useMemo(() => ({
        plans: plans.map((plan) => ({
            value: String(plan.id),
            label: planLabel(plan.id, plans),
            keywords: `${plan.id} ${plan.display_name ?? ''} ${plan.slug ?? ''}`,
        })),
        channels: channels.map((channel) => ({
            value: String(channel.id),
            label: `${channelLabel(channel.id, channels)}${channel.enabled ? '' : t('decision.disabledSuffix')}`,
            keywords: `${channel.id} ${channel.name} ${(channel.selected_models ?? []).join(' ')}`,
        })),
    }), [lookups, channels, plans, t]);
    const includeCount = includes.plan_ids.length + includes.channel_ids.length + includes.plan_channels.length;
    const excludeCount = excludes.plan_ids.length + excludes.channel_ids.length + excludes.plan_channels.length;
    const configured = draft.scope === 'global' || (draft.scope === 'channels' && includeCount !== 0);
    const settled = draft.enabled && draft.scope !== 'off' && configured && !scopeFullyExcluded(draft);
    const preview = scopePreviewText(t, draft, lookups);
    const copy = SCOPE_COPY[normalizePresetLocale(state.locale)];
    const sideSummary = draft.scope === 'channels' ? `+${includeCount} / −${excludeCount}` : `−${excludeCount}`;
    // 三段切换：暂停审查 = 范围 off + 总开关关，一次保存真停；恢复范围不擅自开总开关。
    const changeScope = (scope: RequestAuditConfig['scope']) => {
        if (scope === 'off') saveScope({ ...draft, enabled: false, scope });
        else saveScope({ ...draft, scope });
    };

    return (
        <div className="min-w-0 max-w-full overflow-x-clip">
            <Card title={t('scope.title')} collapsible defaultOpen={!settled} summary={draft.scope === 'off' ? t('decision.scopeOff') : sideSummary}>
                <CardBody>
                    <Seg
                        value={draft.scope}
                        onChange={changeScope}
                        glide
                        className="w-full"
                        itemClassName="min-w-0 flex-1 whitespace-normal text-center leading-5"
                        options={[
                            { value: 'off' as const, label: t('decision.scopeOff') },
                            { value: 'global' as const, label: t('decision.scopeGlobal') },
                            { value: 'channels' as const, label: t('decision.scopeChannels') },
                        ]}
                    />
                    <p className="mt-2 min-w-0 max-w-full break-words text-[11px] leading-5 text-muted-foreground">{t('decision.scopeTip')}</p>

                    {draft.scope !== 'off' ? (
                        <>
                            <ScopePlanMatrix draft={draft} plans={plans} channels={channels} onSaveScope={saveScope} />
                            <Disclosure className="mt-4" title={copy.advanced} summary={sideSummary} defaultOpen={draft.scope === 'channels' && plans.length === 0}>
                                <div className="grid min-w-0 max-w-full grid-cols-4 gap-4 md:grid-cols-8 lg:grid-cols-12">
                                    {draft.scope === 'channels' ? (
                                        <ScopeSide
                                            tone="included"
                                            className="col-span-4 md:col-span-4 lg:col-span-6"
                                            title={t('scope.includes')}
                                            caption={includeCount === 0
                                                ? t('decision.scopeNeedChannel')
                                                : t('scope.includesHint')}
                                            targets={includes}
                                            excluded={excludes}
                                            onChange={(next) => saveScope(withScopeTargets(draft, next))}
                                            options={options}
                                            lookups={lookups}
                                        />
                                    ) : null}
                                    <ScopeSide
                                        tone="excluded"
                                        // 全部请求模式没有包含栏：排除栏独占整行，不留空栏，也不画分隔线。
                                        divided={draft.scope === 'channels'}
                                        className={draft.scope === 'global' ? 'col-span-4 md:col-span-8 lg:col-span-12' : 'col-span-4 md:col-span-4 lg:col-span-6'}
                                        title={t('scope.excludes')}
                                        caption={t('scope.excludesHint')}
                                        targets={excludes}
                                        excluded={null}
                                        onChange={(next) => saveScope(withScopeExcludeTargets(draft, next))}
                                        options={options}
                                        lookups={lookups}
                                    />
                                </div>
                            </Disclosure>
                        </>
                    ) : null}

                    {/* 卡底部：展开时唯一的一句完整预览（列出具体包含项与排除项的真实名称/ID），不再是嵌套盒子。 */}
                    <p className="mt-4 min-w-0 max-w-full break-words text-xs leading-5 text-foreground">
                        {preview}
                    </p>
                    {scopeFullyExcluded(draft) ? (
                        <p role="status" className="mt-2 min-w-0 max-w-full break-words text-[11px] leading-5 text-amber-700 dark:text-amber-400">
                            {t('scope.previewExcludedAll')}
                        </p>
                    ) : null}
                    {showsExcludePriority(draft) ? (
                        <p className="mt-2 min-w-0 max-w-full break-words text-[11px] leading-5 text-amber-700 dark:text-amber-400">
                            {t('scope.excludeWins')}
                        </p>
                    ) : null}
                </CardBody>
            </Card>
        </div>
    );
}
