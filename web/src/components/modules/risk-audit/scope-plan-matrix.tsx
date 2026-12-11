'use client';

import { useMemo, useState } from 'react';
import { useLocale } from 'next-intl';
import { Check, ChevronRight, Minus } from 'lucide-react';
import type { AccessPlan } from '@/api/endpoints/access-plan';
import type { RequestAuditConfig, RequestAuditPlanChannel } from '@/api/endpoints/request-audit';
import { cn } from '@/lib/utils';
import { normalizePresetLocale } from './rule-presets';
import {
    channelLabel, comboRef, orderedComboChannels, planLabel, planRef, scopeExcludeTargets, scopeTargets,
    toggleScopeTarget, withScopeExcludeTargets, withScopeTargets,
} from './scope-draft';

type MatrixChannel = { id: number; name?: string };

type MatrixCopy = {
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

const MATRIX_COPY: Record<'zh_hans' | 'zh_hant' | 'en', MatrixCopy> = {
    zh_hans: {
        title: '整方案优先',
        hintGlobal: '全站模式：整块点击只切换「整方案排除」，全站审查会立即跟随；遗留的包含标记不参与判断。',
        hintChannels: '自定义范围：整块点击只切换「整方案包含」；渠道微调只写方案内渠道标记，排除始终优先。',
        globalOn: '全站审查中', globalOff: '− 已排除整方案',
        globalDetail: '整块点击只切换整方案排除，不改动其他组。',
        wholePlanOn: '整方案生效', wholePlanOff: '未选整方案', wholePlanBlocked: '整方案已被排除',
        planBlockedHint: '整方案排除优先；点整块只切换包含标记，不会解除排除。',
        allChannels: '全渠道 · 整方案包含', channelCount: (n) => `含 ${n} 个渠道`, noChannels: '尚未包含渠道',
        fineTune: '微调渠道',
        tagFollow: '跟随', tagChannelIn: '整渠道', tagPairIn: '方案内', tagNone: '未包含',
        tagPlanOut: '整方案排除', tagChannelOut: '整渠道排除', tagPairOut: '方案内排除',
        clickExcludeHint: '全站/整方案已包含：点渠道只切换「方案内渠道排除」（−），不动整方案与整渠道。',
        clickIncludeHint: '未整选方案：点渠道只切换「方案内渠道包含」（+），不动整方案与整渠道。',
        exclusionPriority: '排除优先：整方案、整渠道、方案内排除都会覆盖包含标记；按钮不会清除另一组。',
        showAll: (n) => `展开全部 ${n} 个渠道`, showLess: '收起渠道', noMembers: '该方案还没有真实渠道。',
    },
    zh_hant: {
        title: '整方案優先',
        hintGlobal: '全站模式：整塊點擊只切換「整方案排除」，全站審查會立即跟隨；既有的包含標記不參與判斷。',
        hintChannels: '自訂範圍：整塊點擊只切換「整方案包含」；渠道微調只寫方案內渠道標記，排除始終優先。',
        globalOn: '全站審查中', globalOff: '− 已排除整方案',
        globalDetail: '整塊點擊只切換整方案排除，不改動其他組。',
        wholePlanOn: '整方案生效', wholePlanOff: '未選整方案', wholePlanBlocked: '整方案已被排除',
        planBlockedHint: '整方案排除優先；點整塊只切換包含標記，不會解除排除。',
        allChannels: '全渠道 · 整方案包含', channelCount: (n) => `含 ${n} 個渠道`, noChannels: '尚未包含渠道',
        fineTune: '微調渠道',
        tagFollow: '跟隨', tagChannelIn: '整渠道', tagPairIn: '方案內', tagNone: '未包含',
        tagPlanOut: '整方案排除', tagChannelOut: '整渠道排除', tagPairOut: '方案內排除',
        clickExcludeHint: '全站/整方案已包含：點渠道只切換「方案內渠道排除」（−），不動整方案與整渠道。',
        clickIncludeHint: '未整選方案：點渠道只切換「方案內渠道包含」（+），不動整方案與整渠道。',
        exclusionPriority: '排除優先：整方案、整渠道、方案內排除都會覆蓋包含標記；按鈕不會清除另一組。',
        showAll: (n) => `展開全部 ${n} 個渠道`, showLess: '收起渠道', noMembers: '此方案還沒有真實渠道。',
    },
    en: {
        title: 'Plan shortcuts',
        hintGlobal: 'Global mode: the tile toggles whole-plan exclusions only; legacy include markers are ignored.',
        hintChannels: 'Custom scope: the tile toggles whole-plan includes only; channel chips write per-plan markers and exclusions win.',
        globalOn: 'Whole site under audit', globalOff: '− Plan excluded',
        globalDetail: 'The tile toggles the whole-plan exclusion only; other groups stay untouched.',
        wholePlanOn: 'Whole plan active', wholePlanOff: 'Whole plan not selected', wholePlanBlocked: 'Whole plan excluded',
        planBlockedHint: 'Plan exclusion wins; the tile only toggles the include marker and will not clear the exclusion.',
        allChannels: 'All channels · whole plan included', channelCount: (n) => `${n} channel${n === 1 ? '' : 's'} included`, noChannels: 'No channels included',
        fineTune: 'Channels',
        tagFollow: 'follow', tagChannelIn: 'whole channel', tagPairIn: 'per-plan', tagNone: 'not included',
        tagPlanOut: 'plan excluded', tagChannelOut: 'channel excluded', tagPairOut: 'per-plan excluded',
        clickExcludeHint: 'Global or whole plan included: a channel chip toggles only its per-plan exclusion (−).',
        clickIncludeHint: 'Whole plan not selected: a channel chip toggles only its per-plan include (+).',
        exclusionPriority: 'Exclusion wins over includes; buttons never clear another group.',
        showAll: (n) => `Show all ${n} channels`, showLess: 'Show fewer', noMembers: 'This plan has no real channels yet.',
    },
};

function copyFor(locale: string): MatrixCopy {
    return MATRIX_COPY[normalizePresetLocale(locale)];
}

const VISIBLE_CHANNELS = 12;
const MAIN_BUTTON = 'flex w-full min-w-0 items-start gap-2 rounded-xl text-left text-inherit transition-colors focus-visible:ring-2 focus-visible:ring-ring max-sm:min-h-11';

function hasPair(pairs: RequestAuditPlanChannel[], planID: number, channelID: number): boolean {
    return pairs.some((pair) => pair.plan_id === planID && pair.channel_id === channelID);
}

// 卡片只写一组：channels 模式整块写 plan_ids，渠道微调按当前覆盖关系只写 plan_channels
// 或 exclude_plan_channels；绿色 = 实际生效（整渠道/整方案包含），琥珀 = 任一排除优先。
// 所有标记都从 draft 派生，不在这里复制一份已选状态，也不清除别的组。

function PlanCard({ draft, plan, channels, copy, onSaveScope }: {
    draft: RequestAuditConfig; plan: AccessPlan; channels: MatrixChannel[];
    copy: MatrixCopy; onSaveScope: (next: RequestAuditConfig) => void;
}) {
    const [open, setOpen] = useState(false);
    const [showAll, setShowAll] = useState(false);
    const global = draft.scope === 'global';
    const includes = scopeTargets(draft);
    const excludes = scopeExcludeTargets(draft);
    const label = planLabel(plan.id, [plan]);
    const included = includes.plan_ids.includes(plan.id);
    const excluded = excludes.plan_ids.includes(plan.id);
    const active = global ? !excluded : included && !excluded;
    const ordered = orderedComboChannels(channels, plan);
    const includePairs = global ? [] : includes.plan_channels.filter((pair) => pair.plan_id === plan.id);
    const excludePairs = excludes.plan_channels.filter((pair) => pair.plan_id === plan.id);
    const candidates = [...new Set([...(plan.member_channel_ids ?? []), ...includePairs.map((pair) => pair.channel_id), ...includes.channel_ids])];
    const effectiveChannels = excluded ? 0 : candidates.filter((id) => (includes.channel_ids.includes(id) || hasPair(includes.plan_channels, plan.id, id))
        && !excludes.channel_ids.includes(id) && !hasPair(excludes.plan_channels, plan.id, id)).length;
    const status = global
        ? (excluded ? copy.globalOff : copy.globalOn)
        : (excluded ? copy.wholePlanBlocked : included ? copy.wholePlanOn : copy.wholePlanOff);
    const detail = global
        ? copy.globalDetail
        : excluded ? copy.planBlockedHint : included ? copy.allChannels
            : effectiveChannels > 0 ? copy.channelCount(effectiveChannels) : copy.noChannels;
    const tone = excluded
        ? 'border-amber-500/40 bg-amber-500/[0.06] text-amber-700 dark:text-amber-400'
        : global ? 'border-emerald-500/40 bg-emerald-500/[0.08] text-emerald-700 dark:text-emerald-400'
            : included ? 'border-primary/50 bg-primary/10 text-primary' : 'border-border/70 bg-background/60 text-foreground';
    const toggleWhole = () => onSaveScope(global
        ? withScopeExcludeTargets(draft, toggleScopeTarget(excludes, planRef(plan.id)))
        : withScopeTargets(draft, toggleScopeTarget(includes, planRef(plan.id))));
    const toggleChannel = (id: number) => {
        const pair = comboRef({ plan_id: plan.id, channel_id: id });
        onSaveScope(global || included
            ? withScopeExcludeTargets(draft, toggleScopeTarget(excludes, pair))
            : withScopeTargets(draft, toggleScopeTarget(includes, pair)));
    };
    const visible = showAll ? ordered : ordered.slice(0, VISIBLE_CHANNELS);

    return (
        <div className={cn('min-w-0 max-w-full rounded-xl border p-2', tone)}>
            <button type="button" onClick={toggleWhole} aria-pressed={global ? excluded : included}
                aria-label={`${label} · ${status}`} title={`${label} · ${status}`} className={MAIN_BUTTON}>
                <span aria-hidden="true" className="mt-1 inline-flex size-4 shrink-0 items-center justify-center">
                    {excluded ? <Minus className="size-4" /> : active ? <Check className="size-4" /> : null}
                </span>
                <span className="min-w-0 flex-1">
                    <span className="block min-w-0 truncate text-sm font-semibold" title={label}>{label}</span>
                    <span className="mt-1 block min-w-0 break-words text-[11px] leading-5">{status}</span>
                    <span className="mt-1 block min-w-0 break-words text-[11px] leading-5 opacity-80">{detail}</span>
                </span>
            </button>
            <button type="button" aria-expanded={open} aria-controls={`scope-plan-channels-${plan.id}`}
                onClick={() => setOpen((current) => !current)}
                className="mt-2 inline-flex min-h-8 min-w-0 max-w-full items-center gap-1 rounded-full border border-raised-border bg-raised shadow-raised px-2 py-1 text-[11px] font-medium text-muted-foreground transition-colors focus-visible:ring-2 focus-visible:ring-ring max-sm:min-h-11">
                <span className="min-w-0 truncate">{copy.fineTune} +{includePairs.length} / −{excludePairs.length}</span>
                <ChevronRight aria-hidden="true" className={cn('size-3.5 shrink-0 transition-transform', open && 'rotate-90')} />
            </button>
            {open ? (
                <div id={`scope-plan-channels-${plan.id}`} className="mt-2 min-w-0 max-w-full border-t border-border/50 pt-2">
                    <p className="min-w-0 break-words text-[11px] leading-5 text-muted-foreground">
                        {global || included ? copy.clickExcludeHint : copy.clickIncludeHint} {copy.exclusionPriority}
                    </p>
                    {ordered.length === 0 ? (
                        <p className="mt-2 min-w-0 break-words text-[11px] leading-5 text-muted-foreground">{copy.noMembers}</p>
                    ) : (
                        <div className="mt-2 flex min-w-0 max-w-full flex-wrap items-center gap-2">
                            {visible.map((channel) => {
                                const id = channel.id;
                                const inherited = global || included;
                                const wholeOut = excludes.channel_ids.includes(id);
                                const pairOut = hasPair(excludes.plan_channels, plan.id, id);
                                const blocked = excluded || wholeOut || pairOut;
                                const effective = (inherited || includes.channel_ids.includes(id) || hasPair(includes.plan_channels, plan.id, id)) && !blocked;
                                const tag = excluded ? copy.tagPlanOut : wholeOut ? copy.tagChannelOut : pairOut ? copy.tagPairOut
                                    : inherited ? copy.tagFollow : includes.channel_ids.includes(id) ? copy.tagChannelIn
                                        : hasPair(includes.plan_channels, plan.id, id) ? copy.tagPairIn : copy.tagNone;
                                const name = channelLabel(id, channels);
                                return (
                                    <button key={id} type="button"
                                        aria-pressed={inherited ? pairOut : hasPair(includes.plan_channels, plan.id, id)}
                                        aria-label={`${name} · ${tag}`} title={`${name} · ${tag}`}
                                        onClick={() => toggleChannel(id)}
                                        className={cn(
                                            'inline-flex min-h-8 min-w-0 max-w-full items-center gap-1 rounded-full border px-2 py-1 text-left text-xs font-medium transition-colors focus-visible:ring-2 focus-visible:ring-ring max-sm:min-h-11',
                                            blocked ? 'border-amber-500/40 bg-amber-500/[0.08] text-amber-700 dark:text-amber-400'
                                                : effective ? 'border-emerald-500/40 bg-emerald-500/[0.08] text-emerald-700 dark:text-emerald-400'
                                                    : 'border-border/70 bg-background text-muted-foreground',
                                        )}>
                                        <span className="shrink-0 tabular-nums" aria-hidden="true">{blocked ? '−' : '+'}</span>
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

export function ScopePlanMatrix({ draft, plans, channels, onSaveScope }: {
    draft: RequestAuditConfig; plans: AccessPlan[]; channels: MatrixChannel[];
    onSaveScope: (next: RequestAuditConfig) => void;
}) {
    const locale = useLocale();
    const copy = copyFor(locale);
    const realPlans = useMemo(() => plans.filter((plan) => Number.isInteger(plan.id) && plan.id > 0), [plans]);
    if (draft.scope === 'off' || realPlans.length === 0) return null;
    const global = draft.scope === 'global';
    return (
        <section data-slot="region" className="mt-4 min-w-0 max-w-full rounded-2xl bg-surface-region p-4">
            <div className="flex min-w-0 max-w-full flex-wrap items-start justify-between gap-2">
                <div className="min-w-0 flex-1">
                    <h4 className="min-w-0 text-sm font-semibold leading-5 text-foreground">{copy.title}</h4>
                    <p className="mt-1 min-w-0 break-words text-[11px] leading-5 text-muted-foreground">
                        {global ? copy.hintGlobal : copy.hintChannels}
                    </p>
                </div>
            </div>
            <div className="mt-4 grid min-w-0 max-w-full grid-cols-1 items-start gap-2 sm:grid-cols-2 lg:grid-cols-3">
                {realPlans.map((plan) => (
                    <PlanCard key={plan.id} draft={draft} plan={plan} channels={channels} copy={copy} onSaveScope={onSaveScope} />
                ))}
            </div>
        </section>
    );
}
