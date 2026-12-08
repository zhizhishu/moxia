'use client';

import { useTranslations } from 'next-intl';
import { cn } from '@/lib/utils';
import type { ChannelBoundPlan } from './channel-plan-utils';

/**
 * 渠道卡片上的方案徽章：前 maxVisible 档给药丸，剩下的折成 +N（title 里列全部方案名）。
 *
 * 空态只区分两件事：方案列表还没拉到（什么都不画，免得闪一下「未绑定」）和真的没绑（灰药丸）。
 */
export function ChannelPlanBadges({
    plans,
    plansLoaded,
    maxVisible = 3,
    className,
}: {
    plans: readonly ChannelBoundPlan[];
    plansLoaded: boolean;
    maxVisible?: number;
    className?: string;
}) {
    const t = useTranslations('channel.card');
    const limit = Math.max(0, Math.trunc(maxVisible));

    if (plans.length === 0) {
        if (!plansLoaded) return null;
        return (
            <span className={cn(
                'inline-flex shrink-0 items-center rounded-md border border-border/70 bg-muted/60 px-1.5 py-0.5 text-[11px] font-medium leading-none text-muted-foreground',
                className
            )}>
                {t('unboundPlan')}
            </span>
        );
    }

    const visible = plans.slice(0, limit);
    const overflow = plans.slice(limit);
    const allLabels = plans.map((plan) => plan.label).join(' / ');

    return (
        <span className={cn('inline-flex min-w-0 max-w-full flex-wrap items-center gap-1', className)}>
            {visible.map((plan) => (
                <span
                    key={`plan-${plan.id}`}
                    title={plan.label}
                    className="inline-flex items-center rounded-md border border-primary/25 bg-primary/10 px-1.5 py-0.5 text-[11px] font-medium leading-none text-primary max-w-[6.5rem] truncate shrink-0"
                >
                    {plan.label}
                </span>
            ))}
            {overflow.length > 0 && (
                <span
                    title={allLabels}
                    className="inline-flex shrink-0 items-center rounded-md border border-border/70 bg-muted/60 px-1.5 py-0.5 text-[11px] font-medium leading-none text-muted-foreground tabular-nums"
                >
                    +{overflow.length}
                </span>
            )}
        </span>
    );
}
