'use client';

// 规则编辑器里的「作用范围」控件：整方案 / 整渠道 / 方案内渠道 + 三组排除全部交给共享选择器
// （common/policy-scope 的 PlanChannelScopePicker，rule 模式：全部 | 自定义）。
// 本层只做三件事：把规则草稿映射成选择器范围（promptRuleToPickerScope）、把选择器的结果写回草稿
// （applyPickerScope），以及给「没选方案的 Key」留一个开关（它不在范围七键里）。
// 不套外层卡片：编辑弹窗已经提供唯一的表面，这里只用留白。

import { useMemo } from 'react';
import { useTranslations } from 'next-intl';
import { cn } from '@/lib/utils';
import { PlanChannelScopePicker, type PolicyScope, type ScopeChannel, type ScopePlan } from '../../common/policy-scope';
import type { PromptRuleDraft } from './rule-model';
import {
    applyPickerScope, promptRuleScopeAllows, promptRuleScopeSummary, promptRuleToPickerScope,
    promptRuleWithIncludeNoPlan,
} from './rule-scope';

/** 方案选项：name 是显示名（display_name 缺省时兜底），member_channel_ids 让矩阵把成员渠道排前面。 */
export type RuleScopePlan = { id: number; name: string; display_name?: string; member_channel_ids?: number[] };
/** 渠道选项：选择器只读 id 与名字。 */
export type RuleScopeChannel = { id: number; name: string };

export type RuleScopeSectionProps = {
    value: PromptRuleDraft;
    plans: RuleScopePlan[];
    channels: RuleScopeChannel[];
    disabled?: boolean;
    onChange: (mutate: (current: PromptRuleDraft) => PromptRuleDraft) => void;
};

export function RuleScopeSection({ value, plans, channels, disabled = false, onChange }: RuleScopeSectionProps) {
    const t = useTranslations('prompt');
    const scopePlans = useMemo<ScopePlan[]>(() => plans.map((plan) => ({
        id: plan.id,
        display_name: plan.display_name ?? plan.name,
        member_channel_ids: plan.member_channel_ids,
    })), [plans]);
    const scopeChannels = useMemo<ScopeChannel[]>(() => channels.map((channel) => ({ id: channel.id, name: channel.name })), [channels]);
    const planNames = useMemo(
        () => new Map(scopePlans.map((plan) => [plan.id, plan.display_name ?? `#${plan.id}`] as const)),
        [scopePlans],
    );
    const channelNames = useMemo(
        () => new Map(scopeChannels.map((channel) => [channel.id, channel.name || `#${channel.id}`] as const)),
        [scopeChannels],
    );
    const scope = useMemo(() => promptRuleToPickerScope(value), [value]);
    const summary = useMemo(() => promptRuleScopeSummary(value, planNames, channelNames), [value, planNames, channelNames]);
    // 选择器只发范围七键；判定按「这次改完会存成什么样」算，矩阵与芯片上的生效标记才和保存结果一致。
    const allows = useMemo(() => (picker: PolicyScope, planId: number, channelId: number) => (
        promptRuleScopeAllows(applyPickerScope(value, picker, value.include_no_plan), planId, channelId)
    ), [value]);
    // 规则模式永远没有 off：全部 = 所有方案（自动含没选方案的 Key），自定义才谈得上这个开关。
    const custom = scope.scope !== 'global';
    // 方案侧是「全部」时开关恒为开且不可点：全部本来就含没选方案的 Key，再写 selected 会把
    // 有方案的 Key 全掐掉（静默收窄）。
    const planAll = value.plan_mode === 'all';
    const planSideFixed = !custom || planAll;
    const noPlanKey = custom && (planAll || value.include_no_plan);
    const inert = disabled || planSideFixed;

    return (
        <PlanChannelScopePicker
            mode="rule"
            value={scope}
            onChange={(next) => onChange((current) => ({ ...current, ...applyPickerScope(current, next, current.include_no_plan) }))}
            plans={scopePlans}
            channels={scopeChannels}
            lookupsReady={scopePlans.length > 0 && scopeChannels.length > 0}
            disabled={disabled}
            includeKinds={['plan', 'channel', 'combo']}
            allows={allows}
            summary={summary}
            extra={(
                <div className="mt-2 flex min-w-0 max-w-full flex-wrap items-center gap-2">
                    <button
                        type="button"
                        role="checkbox"
                        aria-checked={noPlanKey}
                        aria-label={t('ruleScope.noPlanKey')}
                        disabled={inert}
                        onClick={() => onChange((current) => ({
                            ...current,
                            ...promptRuleWithIncludeNoPlan(current, !current.include_no_plan),
                        }))}
                        title={planSideFixed ? t('ruleScope.noPlanKeyDisabled') : t('ruleScope.noPlanKeyTitle')}
                        className={cn(
                            'inline-flex min-h-9 shrink-0 items-center rounded-full border px-3 text-[13px] transition-colors max-md:min-h-11',
                            noPlanKey
                                ? 'border-primary/50 bg-primary/10 font-semibold text-primary before:content-["✓_"]'
                                : 'border-raised-border bg-raised text-muted-foreground shadow-raised',
                            inert && 'cursor-not-allowed opacity-50',
                        )}
                    >
                        {t('ruleScope.noPlanKey')}
                    </button>
                    {inert && !disabled ? (
                        <span className="min-w-0 break-words text-[11px] leading-5 text-muted-foreground">
                            {t('ruleScope.noPlanKeyDisabled')}
                        </span>
                    ) : null}
                </div>
            )}
        />
    );
}
