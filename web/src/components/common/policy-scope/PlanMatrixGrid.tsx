'use client';

// 「整方案快捷卡矩阵」的通用实现：一块活方案一张卡，卡面点击只切一组，展开后再微调该方案的渠道。
// 所有标记都从 value 派生（不在这里复制一份已选状态），新方案 / 改名方案自动出现，绝不硬编码档名。
//
// 口径（与 risk-audit 原矩阵逐字一致）：
//   - global 模式：整块点击只切「整方案排除」（全站审查立刻跟随）；渠道芯片只切「方案内渠道排除」；
//   - channels 模式：整块点击只切「整方案包含」；渠道芯片只切「方案内渠道包含 / 排除」；
//   - 排除（琥珀）永远盖过包含（绿）；一次点击绝不清另一组。
// 文案由 copy 覆盖（risk-audit 传自己的 MATRIX_COPY），缺省走 policyScope 命名空间。

import { useId, useMemo, useState } from 'react';
import { useTranslations } from 'next-intl';
import { Check, ChevronRight, Minus } from 'lucide-react';
import { cn } from '@/lib/utils';
import { channelLabel, orderedComboChannels, planLabel } from './scope-labels';
import {
    channelChipState, planTileState, policyScopeAllows, toggleMatrixChannel, toggleMatrixPlan,
    type ChannelChipTag, type PlanTileStatus, type PolicyScope, type PolicyScopeAllows,
    type ScopeChannel, type ScopePlan, type ScopeTranslate,
} from './scope-logic';

export type PlanMatrixCopy = {
    title: string;
    hintGlobal: string;
    hintChannels: string;
    globalOn: string;
    globalOff: string;
    globalDetail: string;
    wholePlanOn: string;
    wholePlanOff: string;
    wholePlanBlocked: string;
    planBlockedHint: string;
    allChannels: string;
    channelCount: (n: number) => string;
    noChannels: string;
    fineTune: string;
    tagFollow: string;
    tagChannelIn: string;
    tagPairIn: string;
    tagNone: string;
    tagPlanOut: string;
    tagChannelOut: string;
    tagPairOut: string;
    clickExcludeHint: string;
    clickIncludeHint: string;
    exclusionPriority: string;
    showAll: (n: number) => string;
    showLess: string;
    noMembers: string;
};

/** 默认文案（policyScope 命名空间）：与 risk-audit 的 MATRIX_COPY 同一组相对 key 名。 */
export function matrixCopyFor(t: ScopeTranslate): PlanMatrixCopy {
    return {
        title: t('matrix.title'),
        hintGlobal: t('matrix.hintGlobal'),
        hintChannels: t('matrix.hintChannels'),
        globalOn: t('matrix.globalOn'),
        globalOff: t('matrix.globalOff'),
        globalDetail: t('matrix.globalDetail'),
        wholePlanOn: t('matrix.wholePlanOn'),
        wholePlanOff: t('matrix.wholePlanOff'),
        wholePlanBlocked: t('matrix.wholePlanBlocked'),
        planBlockedHint: t('matrix.planBlockedHint'),
        allChannels: t('matrix.allChannels'),
        channelCount: (n) => t('matrix.channelCount', { n }),
        noChannels: t('matrix.noChannels'),
        fineTune: t('matrix.fineTune'),
        tagFollow: t('matrix.tagFollow'),
        tagChannelIn: t('matrix.tagChannelIn'),
        tagPairIn: t('matrix.tagPairIn'),
        tagNone: t('matrix.tagNone'),
        tagPlanOut: t('matrix.tagPlanOut'),
        tagChannelOut: t('matrix.tagChannelOut'),
        tagPairOut: t('matrix.tagPairOut'),
        clickExcludeHint: t('matrix.clickExcludeHint'),
        clickIncludeHint: t('matrix.clickIncludeHint'),
        exclusionPriority: t('matrix.exclusionPriority'),
        showAll: (n) => t('matrix.showAll', { n }),
        showLess: t('matrix.showLess'),
        noMembers: t('matrix.noMembers'),
    };
}

const VISIBLE_CHANNELS = 12;
const MAIN_BUTTON = 'flex w-full min-w-0 items-start gap-2 rounded-xl text-left text-inherit transition-colors focus-visible:ring-2 focus-visible:ring-ring max-sm:min-h-11';
const TILE_TONE: Record<PlanTileStatus, string> = {
    planExcluded: 'border-amber-500/40 bg-amber-500/[0.06] text-amber-700 dark:text-amber-400',
    globalOn: 'border-emerald-500/40 bg-emerald-500/[0.08] text-emerald-700 dark:text-emerald-400',
    wholePlanOn: 'border-primary/50 bg-primary/10 text-primary',
    notSelected: 'border-border/70 bg-background/60 text-foreground',
};
const CHIP_TONE = {
    blocked: 'border-amber-500/40 bg-amber-500/[0.08] text-amber-700 dark:text-amber-400',
    effective: 'border-emerald-500/40 bg-emerald-500/[0.08] text-emerald-700 dark:text-emerald-400',
    idle: 'border-border/70 bg-background text-muted-foreground',
};

function PlanTile({ value, plan, channels, copy, onChange, allows, customAllows }: {
    value: PolicyScope; plan: ScopePlan; channels: ScopeChannel[];
    copy: PlanMatrixCopy; onChange: (next: PolicyScope) => void; allows: PolicyScopeAllows;
    /** 调用方换了自己的包含语义（提示词规则）：整方案包含不再等于「全渠道」。 */
    customAllows: boolean;
}) {
    const [open, setOpen] = useState(false);
    const [showAll, setShowAll] = useState(false);
    // 同一页可能挂两个选择器：区域 id 带 useId() 前缀，方案 id 相同也不会撞 aria-controls。
    const regionID = `${useId()}policy-scope-plan-${plan.id}`;
    const tile = planTileState(value, plan, allows);
    const label = planLabel(plan.id, [plan]);
    // 状态文案与细则照旧从 global / excluded / wholePlan 三个真值派生（与旧矩阵逐字一致）。
    const status = tile.global
        ? (tile.excluded ? copy.globalOff : copy.globalOn)
        : tile.excluded ? copy.wholePlanBlocked : tile.wholePlan ? copy.wholePlanOn : copy.wholePlanOff;
    // 自定义判定（提示词规则：整方案 ∩ 整渠道）下「整方案包含」未必覆盖全部候选渠道：如实报生效数，
    // 没有自定义判定（risk-audit / redact）时文案保持原样。
    const partialWholePlan = customAllows && tile.effectiveChannels < tile.candidates;
    const detail = tile.global ? copy.globalDetail
        : tile.excluded ? copy.planBlockedHint
            : tile.wholePlan ? (partialWholePlan ? copy.channelCount(tile.effectiveChannels) : copy.allChannels)
                : tile.effectiveChannels > 0 ? copy.channelCount(tile.effectiveChannels) : copy.noChannels;
    const ordered = orderedComboChannels(channels, plan);
    // global 模式下整方案已经包含：残留的包含标记不参与显示，也不会被这颗芯片动到。
    const includePairs = tile.global ? [] : (value.plan_channels ?? []).filter((pair) => pair.plan_id === plan.id);
    const excludePairs = (value.exclude_plan_channels ?? []).filter((pair) => pair.plan_id === plan.id);
    const visible = showAll ? ordered : ordered.slice(0, VISIBLE_CHANNELS);
    const tagText: Record<ChannelChipTag, string> = {
        follow: copy.tagFollow,
        wholeChannel: copy.tagChannelIn,
        perPlan: copy.tagPairIn,
        notIncluded: copy.tagNone,
        planExcluded: copy.tagPlanOut,
        channelExcluded: copy.tagChannelOut,
        perPlanExcluded: copy.tagPairOut,
    };

    return (
        <div className={cn('min-w-0 max-w-full rounded-xl border p-2', TILE_TONE[tile.status])}>
            <button type="button" onClick={() => onChange(toggleMatrixPlan(value, plan.id))}
                aria-pressed={tile.global ? tile.excluded : tile.wholePlan}
                aria-label={`${label} · ${status}`} title={`${label} · ${status}`} className={MAIN_BUTTON}>
                <span aria-hidden="true" className="mt-1 inline-flex size-4 shrink-0 items-center justify-center">
                    {tile.excluded ? <Minus className="size-4" /> : tile.status === 'notSelected' ? null : <Check className="size-4" />}
                </span>
                <span className="min-w-0 flex-1">
                    <span className="block min-w-0 truncate text-sm font-semibold" title={label}>{label}</span>
                    <span className="mt-1 block min-w-0 break-words text-[11px] leading-5">{status}</span>
                    <span className="mt-1 block min-w-0 break-words text-[11px] leading-5 opacity-80">{detail}</span>
                </span>
            </button>
            <button type="button" aria-expanded={open} aria-controls={regionID}
                onClick={() => setOpen((current) => !current)}
                className="mt-2 inline-flex min-h-8 min-w-0 max-w-full items-center gap-1 rounded-full border border-raised-border bg-raised px-2 py-1 text-[11px] font-medium text-muted-foreground shadow-raised transition-colors focus-visible:ring-2 focus-visible:ring-ring max-sm:min-h-11">
                <span className="min-w-0 truncate">{copy.fineTune} +{includePairs.length} / −{excludePairs.length}</span>
                <ChevronRight aria-hidden="true" className={cn('size-3.5 shrink-0 transition-transform', open && 'rotate-90')} />
            </button>
            {open ? (
                <div id={regionID} className="mt-2 min-w-0 max-w-full border-t border-border/50 pt-2">
                    <p className="min-w-0 break-words text-[11px] leading-5 text-muted-foreground">
                        {tile.global || tile.wholePlan ? copy.clickExcludeHint : copy.clickIncludeHint} {copy.exclusionPriority}
                    </p>
                    {ordered.length === 0 ? (
                        <p className="mt-2 min-w-0 break-words text-[11px] leading-5 text-muted-foreground">{copy.noMembers}</p>
                    ) : (
                        <div className="mt-2 flex min-w-0 max-w-full flex-wrap items-center gap-2">
                            {visible.map((channel) => {
                                const chip = channelChipState(value, plan.id, channel.id, allows);
                                const tag = tagText[chip.tag];
                                const name = channelLabel(channel.id, channels);
                                return (
                                    <button key={channel.id} type="button" aria-pressed={chip.pressed}
                                        aria-label={`${name} · ${tag}`} title={`${name} · ${tag}`}
                                        onClick={() => onChange(toggleMatrixChannel(value, plan.id, channel.id))}
                                        className={cn(
                                            'inline-flex min-h-8 min-w-0 max-w-full items-center gap-1 rounded-full border px-2 py-1 text-left text-xs font-medium transition-colors focus-visible:ring-2 focus-visible:ring-ring max-sm:min-h-11',
                                            chip.blocked ? CHIP_TONE.blocked : chip.effective ? CHIP_TONE.effective : CHIP_TONE.idle,
                                        )}>
                                        <span className="shrink-0 tabular-nums" aria-hidden="true">{chip.blocked ? '−' : '+'}</span>
                                        <span className="min-w-0 truncate" title={name}>{name}</span>
                                        <span className="shrink-0 text-[10px] opacity-80">{tag}</span>
                                    </button>
                                );
                            })}
                        </div>
                    )}
                    {ordered.length > VISIBLE_CHANNELS ? (
                        <button type="button" onClick={() => setShowAll((current) => !current)}
                            className="mt-2 inline-flex min-h-8 items-center rounded-full border border-raised-border bg-raised shadow-raised px-2 py-1 text-[11px] font-medium text-primary transition-colors focus-visible:ring-2 focus-visible:ring-ring max-sm:min-h-11">
                            {showAll ? copy.showLess : copy.showAll(ordered.length)}
                        </button>
                    ) : null}
                </div>
            ) : null}
        </div>
    );
}

export type PlanMatrixGridProps = {
    value: PolicyScope;
    onChange: (next: PolicyScope) => void;
    plans: ScopePlan[];
    channels: ScopeChannel[];
    /** 文案覆盖（risk-audit 传自己的 MATRIX_COPY）：缺省走 policyScope 命名空间。 */
    copy?: PlanMatrixCopy;
    /** 可替换的「会不会处理」判定（提示词规则等不同包含语义）：缺省是后端口径。 */
    allows?: PolicyScopeAllows;
};

export function PlanMatrixGrid({ value, onChange, plans, channels, copy, allows }: PlanMatrixGridProps) {
    const t = useTranslations('policyScope');
    const resolved = copy ?? matrixCopyFor(t);
    const evaluate = allows ?? policyScopeAllows;
    const realPlans = useMemo(() => plans.filter((plan) => Number.isInteger(plan.id) && plan.id > 0), [plans]);
    if (value.scope === 'off' || realPlans.length === 0) return null;
    const global = value.scope === 'global';
    return (
        <section data-slot="matrix" className="mt-4 min-w-0 max-w-full">
            <h4 className="min-w-0 text-sm font-semibold leading-5 text-foreground">{resolved.title}</h4>
            <p className="mt-1 min-w-0 break-words text-[11px] leading-5 text-muted-foreground">
                {global ? resolved.hintGlobal : resolved.hintChannels}
            </p>
            <div className="mt-4 grid min-w-0 max-w-full grid-cols-1 items-start gap-2 sm:grid-cols-2 lg:grid-cols-3">
                {realPlans.map((plan) => (
                    <PlanTile key={plan.id} value={value} plan={plan} channels={channels} copy={resolved}
                        allows={evaluate} customAllows={allows !== undefined} onChange={onChange} />
                ))}
            </div>
        </section>
    );
}
