'use client';

import { PencilLine } from 'lucide-react';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { cn } from '@/lib/utils';
import { clampRoutePriority, isSpreadMode } from '../helpers';
import { displayPriority, rotatePeers } from '../route-mode';
import { activityTime, laneKey, type CanvasActivity } from '../canvas-activity';
import { accessPlanText } from '../text';
import type { RouteCanvasRow } from '../flow-types';

export type RouteMobileListProps = {
    /** 只吃已绑定目标的行（筛选后的 boundRows）：待配规则不在这里占位，它们都在顶栏入口里。 */
    rows: RouteCanvasRow[];
    activity?: CanvasActivity;
    channelNameByID: Map<number, string>;
    onEditRequest: (requestModel: string) => void;
    onPriorityChange?: (targetId: number, priority: number) => void;
};

/**
 * 手机主列表：全尺寸、不缩放的优先级和编辑都在这里；要看拓扑再一键切过去。
 * 停用的目标（渠道关了 / 这条线被停）也照旧列出来，但灰边框 + 虚线 + 「已停用」文字，手机上分得清。
 */
export function RouteMobileList({ rows, channelNameByID, onEditRequest, onPriorityChange, activity }: RouteMobileListProps) {
    const t = accessPlanText;
    return (
        <div className="grid min-w-0 grid-rows-[1fr] border-t border-hairline animate-[reveal-rows_280ms_var(--motion-enter-ease)] motion-reduce:animate-none md:hidden">
        <div className="-m-1 min-h-0 space-y-3 overflow-hidden px-4 py-5" aria-label={t('routes.canvasTitle')}>
            {rows.map((row) => (
                <article key={row.requestKey || row.requestModel} className="space-y-2 rounded-xl border border-border/70 bg-card p-3">
                    <div className="flex items-start justify-between gap-2">
                        <div className="min-w-0 flex-1">
                            <div className="break-all font-mono text-xs font-semibold" title={row.requestModel}>{row.requestModel}</div>
                            <div className="mt-1 flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
                                {t(isSpreadMode(row.mode) ? 'routes.modeSpread' : 'routes.modeFillFirst')}
                            </div>
                        </div>
                        <Button type="button" variant="outline" size="sm" className="h-11 shrink-0"
                            onClick={() => onEditRequest(row.requestModel)}>
                            <PencilLine className="size-4" />{t('routes.quickEdit')}
                        </Button>
                    </div>
                    {row.targets.map((target, index) => {
                        const priority = clampRoutePriority(displayPriority(target, row.mode));
                        const spread = isSpreadMode(row.mode);
                        const rotating = target.enabled !== false && spread &&
                            rotatePeers(target, row.ruleTargets ?? row.targets, row.mode).length > 0;
                        const mark = target.enabled !== false && activity?.get(laneKey(row.requestModel, target.channel_id, target.upstream_model));
                        const lower = spread ? priority - 1 : priority + 1;
                        const higher = spread ? priority + 1 : priority - 1;
                        const channelName = channelNameByID.get(target.channel_id) ?? t('routes.missingChannel', { id: target.channel_id });
                        return (
                            <div key={target.id || index}
                                className={cn(
                                    'flex min-w-0 flex-wrap items-center justify-between gap-2 rounded-lg bg-muted/40 p-2',
                                    target.enabled === false && 'border border-dashed border-border opacity-70',
                                )}>
                                <div className="min-w-0 max-w-full flex-1">
                                    <div className="flex min-w-0 max-w-full flex-wrap items-center gap-1.5">
                                        <span className="min-w-0 max-w-full break-words break-all text-sm font-medium" title={channelName}>{channelName}</span>
                                        {target.enabled === false ? (
                                            <Badge variant="outline" className="shrink-0 rounded-full px-1.5 text-[10px]">
                                                {t('routes.mappingDisabled')}
                                            </Badge>
                                        ) : null}
                                    </div>
                                    <div className="break-all text-xs text-muted-foreground" title={target.upstream_model}>{target.upstream_model}</div>
                                    <div className="mt-1 flex flex-wrap gap-x-2 text-xs font-medium tabular-nums text-primary">
                                        <span>{spread ? t('routes.priorityLabel') + ' ' + priority : t('routes.orderLabel', { order: row.ranks?.[index] ?? index + 1 })}</span>
                                        {rotating && <span>{t('routes.sameTierRotation')}</span>}
                                        {mark && <span className={mark.status === 'error' ? 'text-destructive' : undefined} data-attempt={mark.status}>
                                            {t('routes.attempt.' + mark.status)} · {activityTime(mark)}
                                        </span>}
                                    </div>
                                </div>
                                <div className="flex shrink-0 items-center gap-1">
                                    <Button type="button" variant="outline" size="icon" className="size-11"
                                        disabled={!target.id || (spread ? priority <= 1 : priority >= Number.MAX_SAFE_INTEGER)}
                                        aria-label={t(spread ? 'routes.tierDown' : 'routes.moveDown')}
                                        onClick={() => target.id && onPriorityChange?.(target.id, clampRoutePriority(lower))}>−</Button>
                                    <span className="min-w-5 text-center text-xs font-semibold"
                                        aria-label={t('routes.priorityLabel')}>{priority}</span>
                                    <Button type="button" variant="outline" size="icon" className="size-11"
                                        disabled={!target.id || (spread ? priority >= Number.MAX_SAFE_INTEGER : priority <= 1)}
                                        aria-label={t(spread ? 'routes.tierUp' : 'routes.moveUp')}
                                        onClick={() => target.id && onPriorityChange?.(target.id, clampRoutePriority(higher))}>+</Button>
                                </div>
                            </div>
                        );
                    })}
                </article>
            ))}
        </div>
        </div>
    );
}
