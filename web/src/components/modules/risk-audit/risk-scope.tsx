'use client';

import { useMemo, useState } from 'react';
import { useTranslations } from 'next-intl';
import { X } from 'lucide-react';
import { Seg } from '@/components/modules/user/components/ui-bits';
import { SearchableSelect } from '@/components/ui/searchable-select';
import { cn } from '@/lib/utils';
import { ChannelMultiSelect, type ChannelMultiSelectOption } from './channel-multiselect';
import {
    addScopeTarget, channelLabel, orderedComboChannels, parseScopeIDs, planLabel, refExcluded, refLabel, scopeExcludeTargets,
    scopePreviewText, scopeRefs, scopeTargets, showsExcludePriority, toggleScopeTarget, withScopeExcludeTargets,
    withScopeTargets, type ScopeLookups, type ScopeRef, type ScopeTargets,
} from './scope-draft';
import { Card, CardBody, Field, fieldGridCls } from './risk-fields';

import type { useRiskAuditPage } from './use-risk-audit-page';
type RiskAuditState = ReturnType<typeof useRiskAuditPage>;

// ② 审查范围卡（独立一张，不再锁在决策模型卡里）：三档范围 + 包含 / 排除三组目标。
//
// 口径：包含决定「哪些请求在发往上游前要审」，排除永远优先；三组目标都用「类型·真实名称/ID」显示，
// 药丸整颗就是移除按钮（手机 ≥44×44），下面一行实时人话摘要列出**具体**包含项与排除项。
// 所有改动走 saveScope：范围没配齐时留在草稿里并说明原因（卡底部预览的永远是草稿）。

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
                'inline-flex min-h-8 min-w-0 max-w-full items-center gap-1 rounded-full border px-2 py-1 text-xs font-medium transition-colors focus-visible:ring-2 focus-visible:ring-ring max-sm:min-h-11',
                tone === 'included' ? INCLUDED_CHIP : EXCLUDED_CHIP,
            )}
        >
            <span className="shrink-0 tabular-nums" aria-hidden="true">{tone === 'included' ? '+' : '−'}</span>
            <span className="min-w-0 truncate" title={label}>{label}</span>
            <X className="size-3 shrink-0 opacity-70" aria-hidden="true" />
        </button>
    );
}

function ScopeGroup({ tone, title, caption, targets, onChange, options, lookups, excluded }: {
    tone: 'included' | 'excluded';
    title: string;
    caption: string;
    targets: ScopeTargets;
    onChange: (next: ScopeTargets) => void;
    options: { plans: ChannelMultiSelectOption[]; channels: ChannelMultiSelectOption[] };
    lookups: ScopeLookups;
    /** 同时被排除覆盖的项：药丸上标「已排除」（整方案 / 整渠道 / 同名 pair 任一命中都算）。 */
    excluded: ScopeTargets | null;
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
        <section className="mt-4 min-w-0 max-w-full rounded-2xl border border-border/70 px-4 py-4">
            <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2">
                <h4 className="min-w-0 text-xs font-semibold leading-5">{title}</h4>
                <span className="min-w-0 max-w-full break-words text-[11px] leading-5 text-muted-foreground">{caption}</span>
            </div>
            <div className={cn(fieldGridCls, 'mt-4')}>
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
            <div className="mt-4 min-w-0 max-w-full rounded-2xl border border-border/60 px-4 py-4">
                <h5 className="min-w-0 text-xs font-semibold leading-5">{t('scope.comboTitle')}</h5>
                <div className={cn(fieldGridCls, 'mt-2')}>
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
            </div>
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

    return (
        <div className="min-w-0 max-w-full overflow-x-clip">
            <Card title={t('scope.title')}>
                <CardBody>
                    <Seg
                        value={draft.scope}
                        onChange={(scope) => saveScope({ ...draft, scope })}
                        className="w-full"
                        itemClassName="min-w-0 flex-1 whitespace-normal text-center leading-5"
                        options={[
                            { value: 'off' as const, label: t('decision.scopeOff') },
                            { value: 'global' as const, label: t('decision.scopeGlobal') },
                            { value: 'channels' as const, label: t('decision.scopeChannels') },
                        ]}
                    />
                    <p className="mt-2 min-w-0 max-w-full break-words text-[11px] leading-5 text-muted-foreground">{t('decision.scopeTip')}</p>

                    {draft.scope === 'channels' ? (
                        <ScopeGroup
                            tone="included"
                            title={t('scope.includes')}
                            caption={includes.plan_ids.length + includes.channel_ids.length + includes.plan_channels.length === 0
                                ? t('decision.scopeNeedChannel')
                                : t('scope.includesHint')}
                            targets={includes}
                            excluded={excludes}
                            onChange={(next) => saveScope(withScopeTargets(draft, next))}
                            options={options}
                            lookups={lookups}
                        />
                    ) : null}

                    {draft.scope !== 'off' ? (
                        <ScopeGroup
                            tone="excluded"
                            title={t('scope.excludes')}
                            caption={t('scope.excludesHint')}
                            targets={excludes}
                            excluded={null}
                            onChange={(next) => saveScope(withScopeExcludeTargets(draft, next))}
                            options={options}
                            lookups={lookups}
                        />
                    ) : null}

                    {/* 卡底部：草稿预览（列出具体包含项与排除项的真实名称/ID）。 */}
                    <p className="mt-4 min-w-0 max-w-full break-words text-xs leading-5 text-foreground">
                        {scopePreviewText(t, draft, lookups)}
                    </p>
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
