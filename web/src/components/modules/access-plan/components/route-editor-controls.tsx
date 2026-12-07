'use client';

import { ArrowUpToLine, Check, ListOrdered, Repeat } from 'lucide-react';
import type { AccessPlanRouteTarget } from '@/api/endpoints/access-plan';
import { Button } from '@/components/ui/button';
import { Switch } from '@/components/ui/switch';
import { cleanOneMillionModelName } from '@/lib/model-aliases';
import { cn } from '@/lib/utils';
import { isRouteTargetAtTopTier, normalizeRouteMode } from '../helpers';
import { simpleModeOf, sortByTryOrder, type SimpleRouteMode } from '../route-mode';
import { accessPlanText } from '../text';

/**
 * 编辑弹窗里的一行。渠道、实际模型只读：渠道一有变化（启用 / 停用 / 改模型）后端就会自动同步
 * （op.AccessPlanSyncEnabledChannels），在这里改渠道、改实际模型、删掉一行，下次同步都会被改回来
 * （删掉的还会以「开着」的状态加回来），所以只留真正存得住的：先后（拖动 / 数字）、开关、到顶。
 */
export function RouteTargetEditorCard({
    target,
    index,
    peerTargets,
    channelName,
    updateTarget,
    moveTargetToTop,
    leading,
    dragging = false,
}: {
    target: AccessPlanRouteTarget;
    index: number;
    /** 同一条规则（同 request_model）的全部候选，用来判断是否已经最先用。 */
    peerTargets?: AccessPlanRouteTarget[];
    channelName: string;
    updateTarget: (index: number, patch: Partial<AccessPlanRouteTarget>) => void;
    moveTargetToTop?: (index: number) => void;
    /** 行首：优先 = 拖动手柄 + 第 N 个；轮询 = 优先级步进器。 */
    leading?: React.ReactNode;
    dragging?: boolean;
}) {
    const t = accessPlanText;
    const rowMode = normalizeRouteMode(target.mode);
    const tieredMode = simpleModeOf(rowMode) === 'rotate';
    const tierPeers = peerTargets && peerTargets.length > 0 ? peerTargets : [target];
    const atTopTier = tieredMode && isRouteTargetAtTopTier(target, tierPeers);
    const firstInOrder = !tieredMode && sortByTryOrder(tierPeers, rowMode)[0] === target;
    const moveToTopDisabled = !moveTargetToTop
        || cleanOneMillionModelName(target.request_model).length === 0
        || atTopTier
        || firstInOrder;
    const moveToTopTitle = tieredMode
        ? (atTopTier ? t('routes.moveToTopAtTop') : t('routes.moveToTopTieredHint'))
        : t('routes.moveToTopFillFirstHint');
    const moveToTopLabel = tieredMode ? t('routes.moveToTopTiered') : t('routes.moveToTopFillFirst');
    const upstream = cleanOneMillionModelName(target.upstream_model);

    return (
        <div className={cn(
            'grid min-w-0 grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 gap-y-2 rounded-xl border border-border/80 bg-muted/15 p-2 sm:grid-cols-[auto_minmax(0,1fr)_auto]',
            !target.enabled && 'opacity-70',
            dragging && 'border-primary/50 bg-card shadow-lg',
        )}>
            {leading ? <div className="col-span-2 flex min-w-0 items-center gap-2 sm:col-span-1">{leading}</div> : null}
            <div className="min-w-0">
                <div className="flex min-w-0 items-center gap-1.5">
                    <span className={cn('size-2 shrink-0 rounded-full', target.enabled ? 'bg-emerald-500' : 'bg-muted-foreground')} />
                    <span className="truncate text-sm font-bold text-foreground">{channelName}</span>
                    <span className="shrink-0 text-[11px] text-muted-foreground">#{target.channel_id}</span>
                </div>
                <div className="mt-0.5 truncate text-[11px] text-muted-foreground" title={t('routes.upstreamModelHint')}>
                    {t('routes.upstreamModel')} <span className="font-mono text-foreground/80">{upstream || t('routes.unset')}</span>
                </div>
            </div>
            <div className="flex shrink-0 items-center gap-2">
                <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    data-compact="true"
                    className="h-8 shrink-0 gap-1 rounded-xl px-2 text-xs max-sm:min-h-0 max-sm:min-w-0"
                    disabled={moveToTopDisabled}
                    onClick={() => moveTargetToTop?.(index)}
                    title={moveToTopTitle}
                    aria-label={moveToTopLabel}
                >
                    <ArrowUpToLine className="size-3.5" />
                    <span className="hidden md:inline">{moveToTopLabel}</span>
                </Button>
                <label className="flex shrink-0 items-center gap-1.5 text-xs text-muted-foreground" title={t('routes.lineSwitchHint')}>
                    <Switch
                        checked={target.enabled}
                        onCheckedChange={(enabled) => updateTarget(index, { enabled })}
                    />
                    {t('status.enabled')}
                </label>
            </div>
        </div>
    );
}

export function RouteModeCards({ value, onChange }: { value: SimpleRouteMode; onChange: (next: SimpleRouteMode) => void }) {
    const t = accessPlanText;
    const options = [
        { key: 'first' as const, icon: ListOrdered, title: t('routes.modeFillFirst'), short: t('routes.modeFillFirstShort'), hint: t('routes.modeFillFirstHint') },
        { key: 'rotate' as const, icon: Repeat, title: t('routes.modeSpread'), short: t('routes.modeSpreadShort'), hint: t('routes.modeSpreadHint') },
    ];
    return (
        <div role="radiogroup" aria-label={t('routes.modeLabel')} className="grid grid-cols-4 gap-2 md:grid-cols-8 lg:grid-cols-12 [&>*]:col-span-2 [&>*]:min-w-0 md:[&>*]:col-span-4 lg:[&>*]:col-span-6">
            {options.map((option) => {
                const active = value === option.key;
                const Icon = option.icon;
                return (
                    <button
                        key={option.key}
                        type="button"
                        role="radio"
                        aria-checked={active}
                        title={option.hint}
                        onClick={() => onChange(option.key)}
                        className={cn(
                            'flex min-w-0 flex-col items-start gap-1 rounded-2xl border px-3 py-2 text-left transition-colors',
                            active
                                ? 'border-primary/60 bg-primary/10 text-foreground ring-1 ring-primary/30'
                                : 'border-border/80 bg-background/60 text-foreground hover:bg-muted/40',
                        )}
                    >
                        <span className="flex items-center gap-1.5 text-sm font-bold">
                            <span className={cn('flex size-4 items-center justify-center rounded-full border', active ? 'border-primary bg-primary text-primary-foreground' : 'border-muted-foreground/40')}>
                                {active ? <Check className="size-3" /> : null}
                            </span>
                            <Icon className={cn('size-4', active ? 'text-primary' : 'text-muted-foreground')} />
                            {option.title}
                        </span>
                        <span className="text-xs leading-snug text-muted-foreground">{option.short}</span>
                    </button>
                );
            })}
        </div>
    );
}

/** 「实际顺序」：一级一级写出来，比如 官方直连 → 都不能用时 → 中转 A、中转 B 轮流。 */
export function TryOrderSummary({ levels, nameOf }: { levels: AccessPlanRouteTarget[][]; nameOf: (channelId: number) => string }) {
    const t = accessPlanText;
    return (
        <div className="rounded-2xl border border-border/70 bg-background/40 px-3 py-2">
            <div className="text-xs font-medium text-muted-foreground">{t('routes.tryOrder')}</div>
            {levels.length === 0 ? (
                <div className="mt-1 text-sm text-muted-foreground">{t('routes.tryOrderNone')}</div>
            ) : (
                <ol className="mt-1.5 grid gap-1">
                    {levels.map((level, index) => (
                        <li key={index} className="grid gap-1">
                            {index > 0 ? <span className="pl-7 text-[11px] text-muted-foreground">↓ {t('routes.tryOrderThen')}</span> : null}
                            <span className="flex min-w-0 items-center gap-2 text-sm">
                                <span className={cn('flex size-5 shrink-0 items-center justify-center rounded-full text-[11px] font-bold', level.length > 1 ? 'bg-emerald-500/15 text-emerald-700 dark:text-emerald-300' : 'bg-primary/12 text-primary')}>{index + 1}</span>
                                <span className="min-w-0 truncate font-semibold text-foreground">{level.map((target) => nameOf(target.channel_id)).join('、')}</span>
                                {level.length > 1 ? (
                                    <span className="inline-flex shrink-0 items-center gap-0.5 rounded-full bg-emerald-500/12 px-1.5 py-0.5 text-[11px] font-semibold text-emerald-700 dark:text-emerald-300">
                                        <Repeat className="size-3" />{t('routes.tryOrderRotate')}
                                    </span>
                                ) : null}
                            </span>
                        </li>
                    ))}
                </ol>
            )}
        </div>
    );
}
