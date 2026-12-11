'use client';

// 高级精准配置的一侧（包含 / 排除）：三组目标（整方案 / 整渠道 / 方案内渠道）各有「选一项 → 加进来」，
// 已选项一律是药丸（整颗即移除按钮，手机 ≥44px）；一次改动只写自己这一侧的三组，绝不连带清另一侧。
//
// 不套卡片、不写解释段：调用方（PlanChannelScopePicker）已经在一个折叠区里给了标题与说明。
// 文案全部走 copy / translate，risk-audit 传自己的 riskAudit 词条时输出逐字不变。

import { useMemo, useState, type ReactNode } from 'react';
import { SearchableSelect } from '@/components/ui/searchable-select';
import { cn } from '@/lib/utils';
import { ScopeChip } from './ScopeChip';
import {
    addScopeTarget, channelLabel, orderedComboChannels, planLabel, refExcluded, refLabel, scopeRefs,
    toggleScopeTarget, type ScopeLookups, type ScopeRef, type ScopeRefKind, type ScopeTargets, type ScopeTranslate,
} from './scope-labels';

/** 共享选择器的可覆盖文案（risk-audit 用 riskAudit 词条填满它，其它模块可只覆盖需要的几项）。 */
export type PlanChannelScopeCopy = {
    title: string;
    includes: string;
    includesHint: string;
    needInclude: string;
    excludes: string;
    excludesHint: string;
    planTitle: string;
    channelTitle: string;
    comboTitle: string;
    pickPlan: string;
    searchPlan: string;
    noPlan: string;
    pickPlanFirst: string;
    pickChannelInPlan: string;
    pickChannel: string;
    pickChannels: string;
    searchChannel: string;
    noChannel: string;
    empty: string;
    remove: (name: string) => string;
    excludeTag: string;
    disabledSuffix: string;
    orphans: (n: number) => string;
    orphansClear: string;
};

/** 默认文案（policyScope 命名空间）。 */
export function advancedCopyFor(t: ScopeTranslate): PlanChannelScopeCopy {
    return {
        title: t('advanced.title'),
        includes: t('advanced.includes'),
        includesHint: t('advanced.includesHint'),
        needInclude: t('advanced.needInclude'),
        excludes: t('advanced.excludes'),
        excludesHint: t('advanced.excludesHint'),
        planTitle: t('scope.planTitle'),
        channelTitle: t('scope.channelTitle'),
        comboTitle: t('advanced.comboTitle'),
        pickPlan: t('advanced.pickPlan'),
        searchPlan: t('advanced.searchPlan'),
        noPlan: t('advanced.noPlan'),
        pickPlanFirst: t('advanced.pickPlanFirst'),
        pickChannelInPlan: t('advanced.pickChannelInPlan'),
        pickChannel: t('advanced.pickChannel'),
        pickChannels: t('advanced.pickChannels'),
        searchChannel: t('advanced.searchChannel'),
        noChannel: t('advanced.noChannel'),
        empty: t('advanced.empty'),
        remove: (name) => t('advanced.remove', { name }),
        excludeTag: t('advanced.excludeTag'),
        disabledSuffix: t('advanced.disabledSuffix'),
        orphans: (n) => t('advanced.orphans', { n }),
        orphansClear: t('advanced.orphansClear'),
    };
}

function ScopeField({ label, children }: { label: string; children: ReactNode }) {
    return (
        <div className="min-w-0">
            <div className="mb-2 flex min-h-5 min-w-0 items-center text-xs font-medium leading-5 text-muted-foreground">
                <span className="min-w-0 break-words" title={label}>{label}</span>
            </div>
            {children}
        </div>
    );
}

export type ScopeSideProps = {
    tone: 'included' | 'excluded';
    targets: ScopeTargets;
    onChange: (next: ScopeTargets) => void;
    lookups: ScopeLookups;
    /** 同时被排除覆盖的项（只在包含侧传）：药丸上追加「已排除」。 */
    excluded: ScopeTargets | null;
    copy: PlanChannelScopeCopy;
    translate: ScopeTranslate;
    /** 这一侧提供哪几组（plan / channel / combo）：规则模式可能只给渠道。 */
    kinds: ScopeRefKind[];
    disabled?: boolean;
    /** 与另一侧同排时用一条暖发丝分隔（两侧都在同一个折叠区里，不再套框）。 */
    divided?: boolean;
    className?: string;
};

export function ScopeSide({ tone, targets, onChange, lookups, excluded, copy, translate, kinds, disabled, divided, className }: ScopeSideProps) {
    const [comboPlan, setComboPlan] = useState(0);
    const refs = scopeRefs(targets);
    const label = (ref: ScopeRef) => refLabel(translate, ref, lookups);
    const plans = lookups.plans ?? [];
    const channels = lookups.channels ?? [];
    // 已在该侧的目标不再出现在候选里：选择器只能添加，删除一律走药丸。
    const planChoices = useMemo(() => plans
        .filter((plan) => !targets.plan_ids.includes(plan.id))
        .map((plan) => ({ value: String(plan.id), label: planLabel(plan.id, plans), keywords: `${plan.id} ${plan.display_name ?? ''} ${plan.slug ?? ''}` })), [plans, targets.plan_ids]);
    const channelChoices = useMemo(() => channels
        .filter((channel) => !targets.channel_ids.includes(channel.id))
        .map((channel) => ({
            value: String(channel.id),
            label: `${channelLabel(channel.id, channels)}${channel.enabled === false ? copy.disabledSuffix : ''}`,
            keywords: `${channel.id} ${channel.name ?? ''} ${(channel.selected_models ?? []).join(' ')}`,
        })), [channels, targets.channel_ids, copy.disabledSuffix]);
    const comboSources = useMemo(() => {
        const plan = plans.find((item) => item.id === comboPlan);
        const taken = new Set(targets.plan_channels.filter((pair) => pair.plan_id === comboPlan).map((pair) => pair.channel_id));
        return orderedComboChannels(channels, plan).filter((channel) => !taken.has(channel.id));
    }, [plans, channels, comboPlan, targets.plan_channels]);
    const addPlan = (value: string) => {
        const id = Number(value) || 0;
        if (id > 0) onChange(addScopeTarget(targets, { kind: 'plan', id }));
    };
    const addChannel = (value: string) => {
        const id = Number(value) || 0;
        if (id > 0) onChange(addScopeTarget(targets, { kind: 'channel', id }));
    };
    const addPair = (value: string) => {
        const channelID = Number(value) || 0;
        if (comboPlan <= 0 || channelID <= 0) return;
        onChange(addScopeTarget(targets, { kind: 'combo', id: channelID, plan_id: comboPlan, channel_id: channelID }));
    };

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
                        tone === 'included' ? 'border-transparent bg-primary/15 text-primary' : 'border-transparent bg-amber-500/15 text-amber-700 dark:text-amber-400',
                    )}
                >
                    {tone === 'included' ? '+' : '−'}
                </span>
                <div className="min-w-0 flex-1">
                    <h4 className={cn('min-w-0 text-sm font-semibold leading-6', tone === 'included' ? 'text-primary' : 'text-amber-700 dark:text-amber-400')}>
                        {tone === 'included' ? copy.includes : copy.excludes}
                    </h4>
                    <p className="min-w-0 max-w-full break-words text-[11px] leading-5 text-muted-foreground">
                        {tone === 'included'
                            ? (refs.length === 0 ? copy.needInclude : copy.includesHint)
                            : copy.excludesHint}
                    </p>
                </div>
            </div>
            <div className="mt-4 grid min-w-0 max-w-full grid-cols-1 gap-4 sm:grid-cols-2">
                {kinds.includes('plan') ? (
                    <ScopeField label={copy.planTitle}>
                        <SearchableSelect
                            value=""
                            onValueChange={addPlan}
                            options={planChoices}
                            ariaLabel={copy.planTitle}
                            placeholder={copy.pickPlan}
                            searchPlaceholder={copy.searchPlan}
                            emptyText={copy.noPlan}
                            className="h-9 w-full"
                            disabled={disabled}
                        />
                    </ScopeField>
                ) : null}
                {kinds.includes('channel') ? (
                    <ScopeField label={copy.channelTitle}>
                        <SearchableSelect
                            value=""
                            onValueChange={addChannel}
                            options={channelChoices}
                            ariaLabel={copy.channelTitle}
                            placeholder={tone === 'included' ? copy.pickChannels : copy.pickChannel}
                            searchPlaceholder={copy.searchChannel}
                            emptyText={copy.noChannel}
                            className="h-9 w-full"
                            disabled={disabled}
                        />
                    </ScopeField>
                ) : null}
                {kinds.includes('combo') ? (
                    <>
                        {/* 方案内渠道：先选方案，再挑这个方案下的一个真实渠道（同方案成员优先，不做笛卡尔积）。 */}
                        <ScopeField label={copy.comboTitle}>
                            <SearchableSelect
                                value={comboPlan > 0 ? String(comboPlan) : ''}
                                onValueChange={(value) => setComboPlan(Number(value) || 0)}
                                options={plans.map((plan) => ({ value: String(plan.id), label: planLabel(plan.id, plans) }))}
                                ariaLabel={copy.comboTitle}
                                placeholder={copy.pickPlan}
                                searchPlaceholder={copy.searchPlan}
                                emptyText={copy.noPlan}
                                className="h-9 w-full"
                                disabled={disabled}
                            />
                        </ScopeField>
                        <ScopeField label={copy.channelTitle}>
                            <SearchableSelect
                                value=""
                                onValueChange={addPair}
                                options={comboSources.map((channel) => ({ value: String(channel.id), label: channelLabel(channel.id, channels) }))}
                                ariaLabel={copy.channelTitle}
                                placeholder={comboPlan > 0 ? copy.pickChannelInPlan : copy.pickPlanFirst}
                                searchPlaceholder={copy.searchChannel}
                                emptyText={copy.noChannel}
                                className="h-9 w-full"
                                disabled={disabled || comboPlan <= 0}
                            />
                        </ScopeField>
                    </>
                ) : null}
            </div>
            <div className="mt-4 flex min-w-0 max-w-full flex-wrap items-center gap-2">
                {refs.length === 0 ? (
                    <span className="min-w-0 max-w-full break-words text-[11px] leading-5 text-muted-foreground">{copy.empty}</span>
                ) : refs.map((ref) => (
                    <ScopeChip
                        key={`${ref.kind}-${ref.plan_id ?? 0}-${ref.id}`}
                        tone={tone}
                        label={excluded && refExcluded(ref, excluded) ? `${label(ref)} · ${copy.excludeTag}` : label(ref)}
                        removeLabel={copy.remove(label(ref))}
                        onRemove={() => onChange(toggleScopeTarget(targets, ref))}
                        disabled={disabled}
                    />
                ))}
            </div>
        </section>
    );
}
