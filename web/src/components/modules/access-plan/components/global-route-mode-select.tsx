'use client';

import { ROUTE_MODE_OVERRIDE_VALUES, RouteModeOverrideValue, routeModeOverrideLabel, useRouteModeOverrideSetting } from '@/api/endpoints/setting';
import { cn } from '@/lib/utils';
import { accessPlanText } from '../text';

/** 默认只有轮询/优先填充两档；独立设置过模式的规则保持自己的选择。 */
export function GlobalRouteModeSelect({ className }: { className?: string }) {
    const { value, update, isPending, isReady } = useRouteModeOverrideSetting();
    if (!ROUTE_MODE_OVERRIDE_VALUES.includes(value as RouteModeOverrideValue)) {
        return <span className={cn('text-xs text-muted-foreground', className)} role="status">{accessPlanText('routes.defaultModeUnavailable')}</span>;
    }

    return (
        <label className={cn('flex min-w-0 items-center gap-2 text-xs text-muted-foreground', className)}>
            <span className="shrink-0 whitespace-nowrap" title={accessPlanText('routes.defaultModeHint')}>{accessPlanText('routes.defaultModeLabel')}</span>
            <select
                value={value}
                onChange={(event) => update(event.target.value as RouteModeOverrideValue)}
                disabled={isPending || !isReady}
                aria-label={accessPlanText('routes.defaultModeLabel')}
                title={accessPlanText('routes.defaultModeHint')}
                className="h-8 min-w-0 rounded-full border border-border/70 bg-background/60 px-2.5 text-xs text-foreground outline-none focus:border-primary/50"
            >
                {ROUTE_MODE_OVERRIDE_VALUES.map((option) => (
                    <option key={option} value={option}>
                        {routeModeOverrideLabel(option)}
                    </option>
                ))}
            </select>
        </label>
    );
}
