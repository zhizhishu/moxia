'use client';

import { ROUTE_MODE_OVERRIDE_VALUES, RouteModeOverrideValue, routeModeOverrideLabel, useRouteModeOverrideSetting } from '@/api/endpoints/setting';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { cn } from '@/lib/utils';
import { accessPlanText } from '../text';

/** 默认只有轮询/优先填充两档；独立设置过模式的规则保持自己的选择。 */
export function GlobalRouteModeSelect({ className }: { className?: string }) {
    const { value, update, isPending, isReady } = useRouteModeOverrideSetting();
    if (!ROUTE_MODE_OVERRIDE_VALUES.includes(value as RouteModeOverrideValue)) {
        return <span className={cn('text-xs text-muted-foreground', className)} role="status">{accessPlanText('routes.defaultModeUnavailable')}</span>;
    }

    return (
        <div className={cn('flex min-w-0 items-center gap-2 text-xs text-muted-foreground', className)}>
            <span className="shrink-0 whitespace-nowrap" title={accessPlanText('routes.defaultModeHint')}>{accessPlanText('routes.defaultModeLabel')}</span>
            <Select value={value} onValueChange={(next) => update(next as RouteModeOverrideValue)} disabled={isPending || !isReady}>
                <SelectTrigger
                    size="sm"
                    aria-label={accessPlanText('routes.defaultModeLabel')}
                    title={accessPlanText('routes.defaultModeHint')}
                    className="rounded-full border-border/70 bg-background/60 px-2 text-xs text-foreground max-sm:min-h-11"
                >
                    <SelectValue />
                </SelectTrigger>
                <SelectContent align="end">
                    {ROUTE_MODE_OVERRIDE_VALUES.map((option) => (
                        <SelectItem key={option} value={option}>{routeModeOverrideLabel(option)}</SelectItem>
                    ))}
                </SelectContent>
            </Select>
        </div>
    );
}
