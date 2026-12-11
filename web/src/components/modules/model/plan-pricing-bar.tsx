'use client';

import { Percent } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { useAccessPlanList } from '@/api/endpoints/access-plan';
import { formatMultiplier, planTitle, sortedPlans } from '@/components/modules/access-plan/helpers';
import { cn } from '@/lib/utils';

/**
 * 模型价「方案预览」条（只读）：选中一档方案后，卡片上的价格按该方案倍率预览，
 * 不改 model、不发请求、不写任何价格。Base = 原价 1.0×（不套方案）。
 *
 * 只列启用中的方案：停用方案不参与计费，列出来等于给一个假的预览。
 * 一档启用方案都没有时整条不渲染（没有可预览的东西，也不留空控件占位）。
 */
interface PlanPricingBarProps {
    selectedPlanId: number | null;
    onSelectPlan: (planId: number | null) => void;
}

// Base 恒为 1.0×：formatMultiplier 只输出裸数字，整数倍率补一位小数读起来才不别扭。
const BASE_MULTIPLIER_LABEL = '1.0×';

function pillClass(active: boolean) {
    return cn(
        // 手机上每颗药丸都是 44px 命中区（max-sm:min-h-11），桌面回到紧凑高度。
        'inline-flex max-w-[11rem] items-center justify-center gap-1 rounded-full border px-4 py-1 text-xs font-medium transition-colors max-sm:min-h-11',
        active
            ? 'border-transparent bg-primary text-primary-foreground'
            : 'border-border text-muted-foreground hover:text-foreground',
    );
}

export function PlanPricingBar({ selectedPlanId, onSelectPlan }: PlanPricingBarProps) {
    const t = useTranslations('model.pricing');
    // 与模型页共用同一个 React Query 缓存：这一条和页面各自取一份，不会多打请求。
    const { data: plans = [] } = useAccessPlanList();
    const enabledPlans = sortedPlans(plans).filter((plan) => plan.enabled);
    if (enabledPlans.length === 0) return null;
    // 选中档已经停用/被删时按 Base 显示：卡片那边同样的回落（不能只亮一颗无效药丸）。
    const activeId = enabledPlans.some((plan) => plan.id === selectedPlanId) ? selectedPlanId : null;

    return (
        <section data-reveal="" style={{ animationDelay: '40ms' }} className="w-full min-w-0 shrink-0 animate-[reveal-in_240ms_var(--motion-enter-ease)_backwards] rounded-3xl border border-border bg-card p-3 motion-reduce:animate-none sm:px-4 sm:py-3">
            <div className="flex w-full min-w-0 flex-wrap items-center gap-x-3 gap-y-2">
                <span className="inline-flex shrink-0 items-center gap-1.5 text-xs font-semibold text-card-foreground">
                    <Percent className="size-4 shrink-0" />
                    {t('planLabel')}
                </span>
                <div role="group" aria-label={t('planLabel')} className="flex min-w-0 flex-1 flex-wrap items-center gap-2 max-sm:max-h-28 max-sm:overflow-y-auto">
                    <button
                        type="button"
                        aria-pressed={activeId === null}
                        className={pillClass(activeId === null)}
                        onClick={() => onSelectPlan(null)}
                    >
                        {t('basePrice')}
                        <span className="tabular-nums opacity-80">{BASE_MULTIPLIER_LABEL}</span>
                    </button>
                    {enabledPlans.map((plan) => {
                        const active = plan.id === activeId;
                        return (
                            <button
                                key={plan.id}
                                type="button"
                                aria-pressed={active}
                                title={plan.slug}
                                className={pillClass(active)}
                                onClick={() => onSelectPlan(plan.id)}
                            >
                                <span className="truncate">{planTitle(plan)}</span>
                                <span className="tabular-nums opacity-80">{formatMultiplier(plan.default_multiplier)}×</span>
                            </button>
                        );
                    })}
                </div>
            </div>
        </section>
    );
}
